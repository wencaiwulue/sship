package server

import (
	"context"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wencaiwulue/sship/pkg/peer"
)

func writeLease(t *testing.T, conn net.Conn, message peer.LeaseMessage) {
	t.Helper()
	if err := peer.WriteControlMessage(conn, message); err != nil {
		t.Fatal(err)
	}
}

// readLease reads the next typed message on a registration's client side,
// skipping the address snapshots that precede it.
func readLease(t *testing.T, conn net.Conn) peer.LeaseMessage {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(sessionTestTimeout)); err != nil {
		t.Fatal(err)
	}
	defer conn.SetReadDeadline(time.Time{})
	for {
		var lease peer.LeaseMessage
		var snapshot peer.PeerSnapshot
		isLease, err := peer.ReadLeaseOrSnapshot(conn, &lease, &snapshot)
		if err != nil {
			t.Fatal(err)
		}
		if isLease {
			return lease
		}
	}
}

func shortenLeaseTimings(t *testing.T) {
	t.Helper()
	oldTTL, oldDelay := leaseTTL, leaseExpiryDelay
	leaseTTL, leaseExpiryDelay = time.Minute, func(time.Time) time.Duration { return 20 * time.Millisecond }
	t.Cleanup(func() { leaseTTL, leaseExpiryDelay = oldTTL, oldDelay })
}

// testClock backs registryNow for tests that advance the registry's clock.
// The event loop reads the clock on its own goroutine, including from the
// expiry timer, so the offset is stored atomically rather than by reassigning
// the registryNow variable while the loop is running.
type testClockType struct {
	once   sync.Once
	offset atomic.Int64
}

var testClock testClockType

func (c *testClockType) now() time.Time {
	return time.Now().Add(time.Duration(c.offset.Load()))
}

// advanceRegistryClock moves the registry's clock forward by d.
func advanceRegistryClock(t *testing.T, d time.Duration) {
	t.Helper()
	testClock.once.Do(func() { registryNow = testClock.now })
	t.Cleanup(func() { testClock.offset.Store(0) })
	testClock.offset.Add(int64(d))
}

func waitReleased(t *testing.T, registry *PeerRegistry, address string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, ok := registry.Lookup(address); !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("address %s was not released", address)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRegistryLeaseHelloRenewAndExpiry(t *testing.T) {
	shortenLeaseTimings(t)
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	control := newRegistryTestControl(t)
	if _, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", control)); err != nil {
		t.Fatal(err)
	}
	_ = readOneCompleteSnapshot(t, control)

	// Without lease_hello the registration is bound to the session only and
	// never expires.
	advanceRegistryClock(t, 2*time.Minute)
	time.Sleep(60 * time.Millisecond)
	if _, ok := registry.Lookup("198.18.0.2"); !ok {
		t.Fatal("a registration without lease_hello expired")
	}

	writeLease(t, control.peer, peer.LeaseMessage{Type: peer.LeaseHello})
	ack := readLease(t, control.peer)
	if ack.Type != peer.LeaseAck || ack.LeaseTTLSeconds != 60 {
		t.Fatalf("hello reply = %#v, want lease_ack with 60 seconds", ack)
	}

	advanceRegistryClock(t, 30*time.Second)
	writeLease(t, control.peer, peer.LeaseMessage{Type: peer.LeaseRenew, RenewID: 4})
	renewed := readLease(t, control.peer)
	if renewed.Type != peer.LeaseRenewAck || renewed.RenewID != 4 || renewed.LeaseTTLSeconds != 60 {
		t.Fatalf("renew reply = %#v, want renew_ack for renew 4", renewed)
	}

	// Past the first deadline but before the renewed one: still registered.
	advanceRegistryClock(t, 40*time.Second)
	time.Sleep(60 * time.Millisecond)
	if _, ok := registry.Lookup("198.18.0.2"); !ok {
		t.Fatal("a renewed lease expired at its old deadline")
	}

	// Past the renewed deadline: released like a closed session.
	advanceRegistryClock(t, 30*time.Second)
	waitReleased(t, registry, "198.18.0.2")
	assertPeerClosed(t, control.peer)
}

func TestRegistryControlReaderDiscardsUntypedData(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	control := newRegistryTestControl(t)
	if _, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", control)); err != nil {
		t.Fatal(err)
	}
	_ = readOneCompleteSnapshot(t, control)

	// A frame without a type is not a lease message. It is discarded and the
	// registration stays, as it was when the server discarded everything.
	if _, err := control.peer.Write([]byte{0x00, 0x02, '{', '}'}); err != nil {
		t.Fatal(err)
	}
	writeLease(t, control.peer, peer.LeaseMessage{Type: peer.LeaseHello})
	if ack := readLease(t, control.peer); ack.Type != peer.LeaseAck {
		t.Fatalf("hello reply = %#v; the control reader stopped after untyped data", ack)
	}
	if _, ok := registry.Lookup("198.18.0.2"); !ok {
		t.Fatal("untyped data on the control stream removed the registration")
	}
}
