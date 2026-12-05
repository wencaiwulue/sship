package client

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestPeerLeaseRoundTrip(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	serverKey := "example.com:22\x00root"
	id, preferred, err := loadPeerLease(serverKey)
	if err != nil || id == "" || preferred != "" {
		t.Fatalf("initial lease = %q, %q, %v", id, preferred, err)
	}
	if _, err := uuid.Parse(id); err != nil {
		t.Fatalf("generated client ID %q is not a UUID: %v", id, err)
	}
	if err := savePeerLease(serverKey, id, "198.18.0.2"); err != nil {
		t.Fatal(err)
	}
	gotID, gotPreferred, err := loadPeerLease(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	if gotID != id {
		t.Fatalf("client ID changed from %q to %q", id, gotID)
	}
	if gotPreferred != "198.18.0.2" {
		t.Fatalf("load preferred = %q, want 198.18.0.2", gotPreferred)
	}
}

func TestPeerLeaseServerKeyIsolation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	firstKey := "first.example.com:22\x00root"
	secondKey := "second.example.com:22\x00root"

	firstID, _, err := loadPeerLease(firstKey)
	if err != nil {
		t.Fatal(err)
	}
	secondID, secondPreferred, err := loadPeerLease(secondKey)
	if err != nil {
		t.Fatal(err)
	}
	if secondPreferred != "" {
		t.Fatalf("new server preferred address = %q, want empty", secondPreferred)
	}
	if firstID == secondID {
		t.Fatalf("different servers share client ID %q", firstID)
	}
	if err := savePeerLease(firstKey, firstID, "198.18.0.2"); err != nil {
		t.Fatal(err)
	}
	if err := savePeerLease(secondKey, secondID, "198.18.0.3"); err != nil {
		t.Fatal(err)
	}

	gotFirstID, firstPreferred, err := loadPeerLease(firstKey)
	if err != nil {
		t.Fatal(err)
	}
	gotSecondID, secondPreferred, err := loadPeerLease(secondKey)
	if err != nil {
		t.Fatal(err)
	}
	if gotFirstID != firstID || firstPreferred != "198.18.0.2" {
		t.Fatalf("first lease = %q, %q", gotFirstID, firstPreferred)
	}
	if gotSecondID != secondID || secondPreferred != "198.18.0.3" {
		t.Fatalf("second lease = %q, %q", gotSecondID, secondPreferred)
	}
}

func TestPeerLeaseReset(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	resetKey := "reset.example.com:22\x00root"
	otherKey := "other.example.com:22\x00root"
	oldID, _, err := loadPeerLease(resetKey)
	if err != nil {
		t.Fatal(err)
	}
	otherID, _, err := loadPeerLease(otherKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePeerLease(resetKey, oldID, "198.18.0.10"); err != nil {
		t.Fatal(err)
	}
	if err := savePeerLease(otherKey, otherID, "198.18.0.11"); err != nil {
		t.Fatal(err)
	}

	if err := resetPeerLease(resetKey); err != nil {
		t.Fatal(err)
	}
	newID, preferred, err := loadPeerLease(resetKey)
	if err != nil {
		t.Fatal(err)
	}
	if newID == oldID {
		t.Fatalf("reset reused client ID %q", oldID)
	}
	if _, err := uuid.Parse(newID); err != nil {
		t.Fatalf("reset client ID %q is not a UUID: %v", newID, err)
	}
	if preferred != "" {
		t.Fatalf("reset preferred address = %q, want empty", preferred)
	}
	gotOtherID, otherPreferred, err := loadPeerLease(otherKey)
	if err != nil {
		t.Fatal(err)
	}
	if gotOtherID != otherID || otherPreferred != "198.18.0.11" {
		t.Fatalf("reset changed other server lease to %q, %q", gotOtherID, otherPreferred)
	}
}

func TestPeerLeaseMissingFilePermissions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".local", "state", "sship", "peer-lease.json")
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("initial lease file stat error = %v, want not exist", err)
	}

	id, preferred, err := loadPeerLease("missing.example.com:22\x00root")
	if err != nil {
		t.Fatal(err)
	}
	if id == "" || preferred != "" {
		t.Fatalf("missing-file lease = %q, %q", id, preferred)
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(filepath.Dir(path)); err != nil {
			t.Fatal(err)
		} else if got := info.Mode().Perm(); got != 0o700 {
			t.Fatalf("lease directory mode = %04o, want 0700", got)
		}
		if info, err := os.Stat(path); err != nil {
			t.Fatal(err)
		} else if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("lease file mode = %04o, want 0600", got)
		}
	}
}

func TestPeerLeaseMalformedJSON(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".local", "state", "sship", "peer-lease.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	contents := []byte("{not valid JSON")
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}

	id, preferred, err := loadPeerLease("broken.example.com:22\x00root")
	if err == nil {
		t.Fatal("malformed lease file was accepted")
	}
	if id != "" || preferred != "" {
		t.Fatalf("malformed file generated replacement identity %q, %q", id, preferred)
	}
	if !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "remove") {
		t.Fatalf("error is not actionable: %v", err)
	}
	got, readErr := os.ReadFile(path)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if string(got) != string(contents) {
		t.Fatalf("malformed file was modified: %q", got)
	}
}

func TestPeerLeaseAtomicSavePreservesPreviousRecord(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	serverKey := "atomic.example.com:22\x00root"
	id, _, err := loadPeerLease(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePeerLease(serverKey, id, "198.18.0.20"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, ".local", "state", "sship", "peer-lease.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	originalRename := renamePeerLease
	renamePeerLease = func(string, string) error { return errors.New("simulated interruption") }
	t.Cleanup(func() { renamePeerLease = originalRename })
	if err := savePeerLease(serverKey, id, "198.18.0.21"); err == nil {
		t.Fatal("save succeeded despite simulated rename interruption")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("interrupted save replaced old lease:\nbefore: %s\nafter: %s", before, after)
	}
	gotID, preferred, err := loadPeerLease(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	if gotID != id || preferred != "198.18.0.20" {
		t.Fatalf("lease after interruption = %q, %q", gotID, preferred)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "peer-lease.json" {
		t.Fatalf("interrupted save left temporary files: %v", entries)
	}
}
