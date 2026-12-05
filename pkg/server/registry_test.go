package server

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func newTestPool(t *testing.T) *addressPool {
	t.Helper()
	pool, err := newAddressPool("198.18.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	return pool
}

func testRegistration(sessionID, clientID, preferred string, control net.Conn) peerRegistration {
	return peerRegistration{
		sessionID: sessionID, clientID: clientID, displayName: clientID,
		preferredAddress: preferred, control: control,
	}
}

func TestRegistryRegisterAndLookup(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	stream, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })

	response, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", stream))
	if err != nil {
		t.Fatal(err)
	}
	if response.Version != 1 || response.VirtualAddress != "198.18.0.2" || response.PeerAddressPool != "198.18.0.0/16" {
		t.Fatalf("Register response = %#v", response)
	}
	record, ok := registry.Lookup("198.18.0.2")
	if !ok {
		t.Fatal("registered address did not resolve")
	}
	if record.sessionID != "session-1" || record.clientID != "client-1" || record.displayName != "client-1" || record.address != "198.18.0.2" {
		t.Fatalf("Lookup record = %#v", record)
	}
	if _, ok := registry.Lookup("198.18.0.3"); ok {
		t.Fatal("unregistered address resolved")
	}
}

func TestRegistryRejectsInvalidRegistrationAndClosesStream(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*peerRegistration)
	}{
		{name: "empty client ID", mutate: func(r *peerRegistration) { r.clientID = "" }},
		{name: "oversized client ID", mutate: func(r *peerRegistration) { r.clientID = strings.Repeat("x", 65) }},
		{name: "malformed preferred address", mutate: func(r *peerRegistration) { r.preferredAddress = "bad" }},
		{name: "empty session ID", mutate: func(r *peerRegistration) { r.sessionID = "" }},
		{name: "nil control", mutate: func(r *peerRegistration) { r.control = nil }},
	} {
		t.Run(test.name, func(t *testing.T) {
			pool := newTestPool(t)
			registry := newPeerRegistry(context.Background(), pool)
			t.Cleanup(func() { _ = registry.Close() })
			stream, peer := net.Pipe()
			t.Cleanup(func() { _ = peer.Close() })
			registration := testRegistration("session-1", "client-1", "", stream)
			test.mutate(&registration)

			response, err := registry.Register(registration)
			if err == nil {
				t.Fatalf("Register = %#v, nil; want validation error", response)
			}
			if registration.control != nil {
				assertPeerClosed(t, peer)
			}
			if _, ok := registry.Lookup("198.18.0.2"); ok {
				t.Fatal("failed registration published an address")
			}
			address, allocateErr := pool.Allocate("198.18.0.2")
			if allocateErr != nil || address != "198.18.0.2" {
				t.Fatalf("failed registration retained its lease: %q, %v", address, allocateErr)
			}
			pool.Release(address)
		})
	}
}

func TestRegistryRejectsDuplicateActiveClientID(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	first, firstPeer := net.Pipe()
	t.Cleanup(func() { _ = firstPeer.Close() })
	if _, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", first)); err != nil {
		t.Fatal(err)
	}

	second, secondPeer := net.Pipe()
	t.Cleanup(func() { _ = secondPeer.Close() })
	closeErr := errors.New("duplicate control close")
	wrapped := &closeErrorConn{Conn: second, err: closeErr}
	response, err := registry.Register(testRegistration("session-2", "client-1", "198.18.0.3", wrapped))
	if !errors.Is(err, errDuplicateClient) || !errors.Is(err, closeErr) {
		t.Fatalf("duplicate Register = %#v, %v; want duplicate_client and close error", response, err)
	}
	assertPeerClosed(t, secondPeer)
	record, ok := registry.Lookup("198.18.0.2")
	if !ok || record.sessionID != "session-1" {
		t.Fatalf("original registration was disturbed: %#v, %v", record, ok)
	}
	if _, ok := registry.Lookup("198.18.0.3"); ok {
		t.Fatal("duplicate registration published its preferred address")
	}

	if err := registry.Unregister("session-1"); err != nil {
		t.Fatal(err)
	}
	third, thirdPeer := net.Pipe()
	t.Cleanup(func() { _ = thirdPeer.Close() })
	response, err = registry.Register(testRegistration("session-2", "client-1", "198.18.0.2", third))
	if err != nil || response.VirtualAddress != "198.18.0.2" {
		t.Fatalf("re-registration = %#v, %v", response, err)
	}
}

func TestRegistryPreferredConflictDoesNotDisturbLease(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	first, firstPeer := net.Pipe()
	t.Cleanup(func() { _ = firstPeer.Close() })
	if _, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", first)); err != nil {
		t.Fatal(err)
	}
	second, secondPeer := net.Pipe()
	t.Cleanup(func() { _ = secondPeer.Close() })

	response, err := registry.Register(testRegistration("session-2", "client-2", "198.18.0.2", second))
	if !errors.Is(err, errAddressConflict) {
		t.Fatalf("conflicting Register = %#v, %v; want address_conflict", response, err)
	}
	assertPeerClosed(t, secondPeer)
	record, ok := registry.Lookup("198.18.0.2")
	if !ok || record.clientID != "client-1" {
		t.Fatalf("preferred conflict changed original record: %#v, %v", record, ok)
	}
}

func TestRegistryPoolExhaustionClosesStreamWithoutPartialRecord(t *testing.T) {
	pool, err := newAddressPool("198.18.0.0/30")
	if err != nil {
		t.Fatal(err)
	}
	registry := newPeerRegistry(context.Background(), pool)
	t.Cleanup(func() { _ = registry.Close() })
	first, firstPeer := net.Pipe()
	t.Cleanup(func() { _ = firstPeer.Close() })
	if _, err := registry.Register(testRegistration("session-1", "client-1", "", first)); err != nil {
		t.Fatal(err)
	}
	second, secondPeer := net.Pipe()
	t.Cleanup(func() { _ = secondPeer.Close() })

	response, err := registry.Register(testRegistration("session-2", "client-2", "", second))
	if !errors.Is(err, errPoolExhausted) {
		t.Fatalf("exhausted Register = %#v, %v; want pool_exhausted", response, err)
	}
	assertPeerClosed(t, secondPeer)
	if _, ok := registry.Lookup("198.18.0.2"); !ok {
		t.Fatal("pool exhaustion removed the existing record")
	}
	if err := registry.Unregister("session-2"); err != nil {
		t.Fatalf("unknown Unregister = %v, want nil", err)
	}
}

func TestRegistryConcurrentDuplicateClientHasOneWinner(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	const contenders = 16
	type result struct {
		response RegisterResponse
		err      error
		peer     net.Conn
	}
	results := make(chan result, contenders)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < contenders; i++ {
		stream, peer := net.Pipe()
		t.Cleanup(func() { _ = peer.Close() })
		wg.Add(1)
		go func(sessionID string) {
			defer wg.Done()
			<-start
			response, err := registry.Register(testRegistration(sessionID, "client-1", "", stream))
			results <- result{response: response, err: err, peer: peer}
		}("session-" + strconv.Itoa(i))
	}
	close(start)
	wg.Wait()
	close(results)

	successes := 0
	for result := range results {
		if result.err == nil {
			successes++
			if result.response.VirtualAddress != "198.18.0.2" {
				t.Errorf("winning response = %#v", result.response)
			}
			continue
		}
		if !errors.Is(result.err, errDuplicateClient) {
			t.Errorf("losing Register error = %v", result.err)
		}
		assertPeerClosed(t, result.peer)
	}
	if successes != 1 {
		t.Fatalf("successful duplicate registrations = %d, want 1", successes)
	}
}

func TestRegistryUnregisterClosesRegistrationAndReleasesAddress(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	stream, peer := net.Pipe()
	registration := testRegistration("session-1", "client-1", "198.18.0.2", stream)
	response, err := registry.Register(registration)
	if err != nil || response.VirtualAddress != "198.18.0.2" {
		t.Fatalf("Register = %#v, %v", response, err)
	}
	revoked := make(chan string, 1)
	registry.onRevoke = func(sessionID string) { revoked <- sessionID }
	if err := registry.Unregister("session-1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := registry.Lookup("198.18.0.2"); ok {
		t.Fatal("unregistered address still resolves")
	}
	assertPeerClosed(t, peer)
	if sessionID := <-revoked; sessionID != "session-1" {
		t.Fatalf("onRevoke session = %q", sessionID)
	}
	if err := registry.Unregister("session-1"); err != nil {
		t.Fatalf("stale Unregister = %v", err)
	}
	replacement, replacementPeer := net.Pipe()
	t.Cleanup(func() { _ = replacementPeer.Close() })
	response, err = registry.Register(testRegistration("session-2", "client-2", "198.18.0.2", replacement))
	if err != nil || response.VirtualAddress != "198.18.0.2" {
		t.Fatalf("Register after release = %#v, %v", response, err)
	}
	_ = peer.Close()
}

func TestRegistryControlStreamCloseRevokesRecord(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	revoked := make(chan string, 2)
	registry.onRevoke = func(sessionID string) { revoked <- sessionID }
	stream, peer := net.Pipe()
	if _, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", stream)); err != nil {
		t.Fatal(err)
	}
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}

	select {
	case sessionID := <-revoked:
		if sessionID != "session-1" {
			t.Fatalf("onRevoke session = %q", sessionID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("closing the control stream did not revoke the registration")
	}
	if _, ok := registry.Lookup("198.18.0.2"); ok {
		t.Fatal("closed control stream left its record published")
	}
	replacement, replacementPeer := net.Pipe()
	t.Cleanup(func() { _ = replacementPeer.Close() })
	response, err := registry.Register(testRegistration("session-2", "client-1", "198.18.0.2", replacement))
	if err != nil || response.VirtualAddress != "198.18.0.2" {
		t.Fatalf("Register after control close = %#v, %v", response, err)
	}
}

func TestRegistryCloseIsSynchronousAndJoinsErrors(t *testing.T) {
	pool := newTestPool(t)
	registry := newPeerRegistry(context.Background(), pool)
	firstErr := errors.New("first close")
	secondErr := errors.New("second close")
	first := newRegistryTrackingConn(firstErr)
	second := newRegistryTrackingConn(secondErr)
	if _, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", first)); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Register(testRegistration("session-2", "client-2", "198.18.0.3", second)); err != nil {
		t.Fatal(err)
	}

	err := registry.Close()
	if !errors.Is(err, firstErr) || !errors.Is(err, secondErr) {
		t.Fatalf("Close error = %v, want both control close errors", err)
	}
	first.assertReadExited(t)
	second.assertReadExited(t)
	if _, ok := registry.Lookup("198.18.0.2"); ok {
		t.Fatal("Close left a lookup record")
	}
	if secondClose := registry.Close(); secondClose == nil || secondClose.Error() != err.Error() {
		t.Fatalf("second Close = %v, first = %v", secondClose, err)
	}
	stream, peer := net.Pipe()
	t.Cleanup(func() { _ = peer.Close() })
	if _, err := registry.Register(testRegistration("session-3", "client-3", "", stream)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Register after Close error = %v, want net.ErrClosed", err)
	}
	assertPeerClosed(t, peer)
	address, allocateErr := pool.Allocate("198.18.0.2")
	if allocateErr != nil || address != "198.18.0.2" {
		t.Fatalf("Close retained address lease: %q, %v", address, allocateErr)
	}
	pool.Release(address)
}

func TestRegistryConcurrentCloseReturnsSameResult(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	closeErr := errors.New("close failure")
	control := newRegistryTrackingConn(closeErr)
	if _, err := registry.Register(testRegistration("session-1", "client-1", "", control)); err != nil {
		t.Fatal(err)
	}

	const callers = 12
	start := make(chan struct{})
	results := make(chan error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- registry.Close()
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	var first string
	for err := range results {
		if !errors.Is(err, closeErr) {
			t.Errorf("concurrent Close error = %v", err)
		}
		if first == "" {
			first = err.Error()
		} else if err.Error() != first {
			t.Errorf("concurrent Close error = %q, want %q", err, first)
		}
	}
	control.assertReadExited(t)
}

func TestRegistryRevokePanicIsReturnedAndCleanupIsJoined(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	closeErr := errors.New("revoked control close")
	control := newRegistryTrackingConn(closeErr)
	registry.onRevoke = func(string) { panic("revoke boom") }
	if _, err := registry.Register(testRegistration("session-1", "client-1", "", control)); err != nil {
		t.Fatal(err)
	}

	err := registry.Unregister("session-1")
	if err == nil || !strings.Contains(err.Error(), "revoke boom") || !errors.Is(err, closeErr) {
		t.Fatalf("Unregister error = %v, panic and close error", err)
	}
	control.assertReadExited(t)
	if _, ok := registry.Lookup(controlAddress); ok {
		t.Fatal("panic left the revoked record published")
	}
	closeResult := registry.Close()
	if closeResult == nil || !strings.Contains(closeResult.Error(), "revoke boom") || !errors.Is(closeResult, closeErr) {
		t.Fatalf("Close after panic = %v", closeResult)
	}
}

func TestRegistryParentCancellationClosesAndJoinsWatcher(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	registry := newPeerRegistry(ctx, newTestPool(t))
	control := newRegistryTrackingConn(nil)
	if _, err := registry.Register(testRegistration("session-1", "client-1", "", control)); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := registry.Close(); err != nil {
		t.Fatalf("Close after parent cancellation = %v", err)
	}
	control.assertReadExited(t)
	if err := registry.Unregister("session-1"); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Unregister after cancellation = %v, want net.ErrClosed", err)
	}
}

const controlAddress = "198.18.0.2"

func assertPeerClosed(t *testing.T, peer net.Conn) {
	t.Helper()
	_ = peer.SetWriteDeadline(time.Now().Add(time.Second))
	if _, err := peer.Write([]byte{0}); err == nil {
		t.Fatal("registration peer write succeeded; control stream was not closed")
	}
}

type closeErrorConn struct {
	net.Conn
	err error
}

func (c *closeErrorConn) Close() error {
	return errors.Join(c.Conn.Close(), c.err)
}

type registryTrackingConn struct {
	closeOnce sync.Once
	readOnce  sync.Once
	closed    chan struct{}
	readExit  chan struct{}
	closeErr  error
}

func newRegistryTrackingConn(closeErr error) *registryTrackingConn {
	return &registryTrackingConn{
		closed:   make(chan struct{}),
		readExit: make(chan struct{}),
		closeErr: closeErr,
	}
}

func (c *registryTrackingConn) Read([]byte) (int, error) {
	<-c.closed
	c.readOnce.Do(func() { close(c.readExit) })
	return 0, io.EOF
}

func (c *registryTrackingConn) Write(p []byte) (int, error) {
	select {
	case <-c.closed:
		return 0, net.ErrClosed
	default:
		return len(p), nil
	}
}

func (c *registryTrackingConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.closeErr
}

func (c *registryTrackingConn) LocalAddr() net.Addr              { return registryTestAddr("local") }
func (c *registryTrackingConn) RemoteAddr() net.Addr             { return registryTestAddr("remote") }
func (c *registryTrackingConn) SetDeadline(time.Time) error      { return nil }
func (c *registryTrackingConn) SetReadDeadline(time.Time) error  { return nil }
func (c *registryTrackingConn) SetWriteDeadline(time.Time) error { return nil }
func (c *registryTrackingConn) assertReadExited(t *testing.T) {
	t.Helper()
	select {
	case <-c.readExit:
	default:
		t.Fatal("registry returned before the control watcher exited")
	}
}

type registryTestAddr string

func (a registryTestAddr) Network() string { return string(a) }
func (a registryTestAddr) String() string  { return string(a) }
