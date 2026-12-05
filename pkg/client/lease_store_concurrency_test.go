package client

import (
	"errors"
	"fmt"
	"sync"
	"testing"
)

func setPeerLeaseHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	return home
}

func TestPeerLeaseConcurrentFirstRunAndServerKeys(t *testing.T) {
	setPeerLeaseHome(t)
	keys := []string{"same.example.com:22\x00root", "same.example.com:22\x00alice"}
	const workers = 16
	start := make(chan struct{})
	errs := make(chan error, workers*len(keys))
	ids := make(map[string]chan string, len(keys))
	var wg sync.WaitGroup
	for _, key := range keys {
		ids[key] = make(chan string, workers)
		for range workers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				id, _, err := loadPeerLease(key)
				if err == nil {
					err = savePeerLease(key, id, "198.18.0.30")
				}
				if err != nil {
					errs <- fmt.Errorf("key %q: %w", key, err)
					return
				}
				ids[key] <- id
			}()
		}
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	for _, key := range keys {
		close(ids[key])
		var stableID string
		for id := range ids[key] {
			if stableID == "" {
				stableID = id
			}
			if id != stableID {
				t.Errorf("concurrent first run for %q generated IDs %q and %q", key, stableID, id)
			}
		}
		id, preferred, err := loadPeerLease(key)
		if err != nil {
			t.Fatal(err)
		}
		if id != stableID || preferred != "198.18.0.30" {
			t.Errorf("final lease for %q = %q, %q; want %q, 198.18.0.30", key, id, preferred, stableID)
		}
	}
}

func TestPeerLeaseConcurrentResetAndStaleSave(t *testing.T) {
	setPeerLeaseHome(t)
	resetKey := "reset.example.com:22\x00root"
	otherKey := "reset.example.com:22\x00alice"
	otherID, _, err := loadPeerLease(otherKey)
	if err != nil {
		t.Fatal(err)
	}
	for range 20 {
		old, err := loadPeerLeaseState(resetKey)
		if err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		errs := make(chan error, 2)
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			if err := savePeerLeaseRevision(resetKey, old.ClientID, "198.18.0.40", old.Revision); err != nil && !errors.Is(err, errStalePeerLease) {
				errs <- err
			}
		}()
		go func() {
			defer wg.Done()
			<-start
			if err := resetPeerLease(resetKey); err != nil {
				errs <- err
			}
			if err := savePeerLease(otherKey, otherID, "198.18.0.41"); err != nil {
				errs <- err
			}
		}()
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
		newID, preferred, err := loadPeerLease(resetKey)
		if err != nil {
			t.Fatal(err)
		}
		if newID == old.ClientID || preferred != "" {
			t.Fatalf("late save undid reset: ID %q, preferred %q", newID, preferred)
		}
		gotOtherID, otherPreferred, err := loadPeerLease(otherKey)
		if err != nil {
			t.Fatal(err)
		}
		if gotOtherID != otherID || otherPreferred != "198.18.0.41" {
			t.Fatalf("concurrent reset lost other lease: %q, %q", gotOtherID, otherPreferred)
		}
	}
}

func TestPeerLeaseRejectsStaleCallbacks(t *testing.T) {
	setPeerLeaseHome(t)
	serverKey := "stale.example.com:22\x00root"
	original, err := loadPeerLeaseState(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := resetPeerLease(serverKey); err != nil {
		t.Fatal(err)
	}
	if err := savePeerLeaseRevision(serverKey, original.ClientID, "198.18.0.50", original.Revision); !errors.Is(err, errStalePeerLease) {
		t.Fatalf("pre-reset callback error = %v, want errStalePeerLease", err)
	}
	current, err := loadPeerLeaseState(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	if current.ClientID == original.ClientID || current.PreferredAddress != "" || current.Revision <= original.Revision {
		t.Fatalf("lease after reset/load = %+v, original = %+v", current, original)
	}
	if err := savePeerLeaseRevision(serverKey, current.ClientID, "198.18.0.51", current.Revision); err != nil {
		t.Fatal(err)
	}
	if err := savePeerLeaseRevision(serverKey, current.ClientID, "198.18.0.52", current.Revision); !errors.Is(err, errStalePeerLease) {
		t.Fatalf("late callback after newer save error = %v, want errStalePeerLease", err)
	}
	_, preferred, err := loadPeerLease(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	if preferred != "198.18.0.51" {
		t.Fatalf("late callback replaced newer address with %q", preferred)
	}
}
