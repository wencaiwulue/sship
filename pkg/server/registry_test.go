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

	"github.com/hashicorp/yamux"

	"github.com/wencaiwulue/sship/pkg/peer"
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
		version: 1, sessionID: sessionID, clientID: clientID, displayName: clientID,
		preferredAddress: preferred, share: true, control: control,
	}
}

type registryTestControl struct {
	net.Conn
	peer net.Conn
}

func newRegistryTestControl(t *testing.T) *registryTestControl {
	t.Helper()
	serverSide, clientSide := net.Pipe()
	t.Cleanup(func() { _ = serverSide.Close(); _ = clientSide.Close() })
	return &registryTestControl{Conn: serverSide, peer: clientSide}
}

func testSharedRegistration(t *testing.T, sessionID, clientID string) peerRegistration {
	t.Helper()
	control := newRegistryTestControl(t)
	return peerRegistration{
		sessionID: sessionID, clientID: clientID, displayName: clientID,
		control: control, version: peer.ControlProtocolVersion, share: true,
	}
}

func readOneCompleteSnapshot(t *testing.T, control *registryTestControl) peer.PeerSnapshot {
	t.Helper()
	return readCompleteSnapshot(t, control.peer)
}

func readCompleteSnapshot(t *testing.T, control net.Conn) peer.PeerSnapshot {
	t.Helper()
	if err := control.SetReadDeadline(time.Now().Add(sessionTestTimeout)); err != nil {
		t.Fatal(err)
	}
	defer control.SetReadDeadline(time.Time{})
	var result peer.PeerSnapshot
	for {
		var chunk peer.PeerSnapshot
		if err := peer.ReadControlMessage(control, &chunk); err != nil {
			t.Fatal(err)
		}
		result.Addresses = append(result.Addresses, chunk.Addresses...)
		result.Revision = chunk.Revision
		result.Version = chunk.Version
		if chunk.Complete {
			result.Complete = true
			return result
		}
	}
}

func assertCurrentSnapshot(t *testing.T, registry *PeerRegistry, revision uint64, addresses ...string) {
	t.Helper()
	snapshot := registry.CurrentSnapshot()
	if snapshot.Version != peer.ControlProtocolVersion || !snapshot.Complete || snapshot.Revision != revision || strings.Join(snapshot.Addresses, ",") != strings.Join(addresses, ",") {
		t.Fatalf("CurrentSnapshot = %#v, want revision %d addresses %v", snapshot, revision, addresses)
	}
}

func TestRegistrySubscribeStartsWithEmptySnapshot(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	control := newRegistryTestControl(t)
	if err := registry.Subscribe("session-1", "client-1", "first", control); err != nil {
		t.Fatal(err)
	}
	snapshot := readOneCompleteSnapshot(t, control)
	if snapshot.Version != peer.ControlProtocolVersion || snapshot.Revision != 0 || !snapshot.Complete || len(snapshot.Addresses) != 0 {
		t.Fatalf("initial snapshot = %#v", snapshot)
	}
	assertCurrentSnapshot(t, registry, 0)
	if err := registry.Unregister("session-1"); err != nil {
		t.Fatal(err)
	}
	assertPeerClosed(t, control.peer)
	assertCurrentSnapshot(t, registry, 0)

	replacement := newRegistryTestControl(t)
	if err := registry.Subscribe("session-1", "client-1", "replacement", replacement); err != nil {
		t.Fatalf("subscription after unregister: %v", err)
	}
	if snapshot := readOneCompleteSnapshot(t, replacement); snapshot.Revision != 0 || len(snapshot.Addresses) != 0 {
		t.Fatalf("replacement initial snapshot = %#v", snapshot)
	}
}

func TestRegistryBroadcastsFullSnapshotOnPeerChanges(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	first := newRegistryTestControl(t)
	second := newRegistryTestControl(t)
	if err := registry.Subscribe("session-1", "client-1", "first", first); err != nil {
		t.Fatal(err)
	}
	if snapshot := readOneCompleteSnapshot(t, first); len(snapshot.Addresses) != 0 {
		t.Fatalf("first initial snapshot = %#v", snapshot)
	}
	if err := registry.Subscribe("session-2", "client-2", "second", second); err != nil {
		t.Fatal(err)
	}
	if snapshot := readOneCompleteSnapshot(t, second); len(snapshot.Addresses) != 0 {
		t.Fatalf("second initial snapshot = %#v", snapshot)
	}

	registration := testSharedRegistration(t, "session-3", "client-3")
	response, err := registry.Register(registration)
	if err != nil || response.VirtualAddress == "" {
		t.Fatalf("Register = %#v, %v", response, err)
	}
	for _, control := range []*registryTestControl{first, second, registration.control.(*registryTestControl)} {
		snapshot := readOneCompleteSnapshot(t, control)
		if snapshot.Revision != 1 || len(snapshot.Addresses) != 1 || snapshot.Addresses[0] != response.VirtualAddress {
			t.Fatalf("snapshot = %#v", snapshot)
		}
	}

	if err := registry.Unregister("session-3"); err != nil {
		t.Fatal(err)
	}
	for _, control := range []*registryTestControl{first, second} {
		snapshot := readOneCompleteSnapshot(t, control)
		if snapshot.Revision != 2 || !snapshot.Complete || len(snapshot.Addresses) != 0 {
			t.Fatalf("unregister snapshot = %#v", snapshot)
		}
	}
	if revoked := nextRegistryRevocation(t, registry); revoked != "session-3" {
		t.Fatalf("revoked session = %q", revoked)
	}
	assertCurrentSnapshot(t, registry, 2)
}

func TestRegistryNewSubscriberReceivesCurrentSortedSnapshot(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	first := testSharedRegistration(t, "session-1", "client-1")
	first.preferredAddress = "198.18.0.20"
	second := testSharedRegistration(t, "session-2", "client-2")
	second.preferredAddress = "198.18.0.3"
	for _, registration := range []peerRegistration{first, second} {
		if _, err := registry.Register(registration); err != nil {
			t.Fatal(err)
		}
		if snapshot := readOneCompleteSnapshot(t, registration.control.(*registryTestControl)); !snapshot.Complete {
			t.Fatalf("shared initial snapshot = %#v", snapshot)
		}
	}
	// Drain the first subscriber's update for the second registration.
	if snapshot := readOneCompleteSnapshot(t, first.control.(*registryTestControl)); snapshot.Revision != 2 {
		t.Fatalf("first update = %#v", snapshot)
	}

	subscriber := newRegistryTestControl(t)
	if err := registry.Subscribe("session-3", "client-3", "third", subscriber); err != nil {
		t.Fatal(err)
	}
	snapshot := readOneCompleteSnapshot(t, subscriber)
	if snapshot.Revision != 2 || strings.Join(snapshot.Addresses, ",") != "198.18.0.20,198.18.0.3" {
		t.Fatalf("catch-up snapshot = %#v", snapshot)
	}
	assertCurrentSnapshot(t, registry, 2, "198.18.0.20", "198.18.0.3")
	if err := registry.Unregister("session-3"); err != nil {
		t.Fatal(err)
	}
	assertCurrentSnapshot(t, registry, 2, "198.18.0.20", "198.18.0.3")
}

func TestRegistryRejectsDuplicateClientIDForSharedAndSubscriptionOnly(t *testing.T) {
	for _, existingShared := range []bool{false, true} {
		for _, duplicateShared := range []bool{false, true} {
			name := "existing_subscription"
			if existingShared {
				name = "existing_shared"
			}
			if duplicateShared {
				name += "_duplicate_shared"
			} else {
				name += "_duplicate_subscription"
			}
			t.Run(name, func(t *testing.T) {
				registry := newPeerRegistry(context.Background(), newTestPool(t))
				t.Cleanup(func() { _ = registry.Close() })
				original := newRegistryTestControl(t)
				if existingShared {
					registration := testSharedRegistration(t, "session-1", "client-1")
					original = registration.control.(*registryTestControl)
					if _, err := registry.Register(registration); err != nil {
						t.Fatal(err)
					}
				} else if err := registry.Subscribe("session-1", "client-1", "first", original); err != nil {
					t.Fatal(err)
				}
				initial := readOneCompleteSnapshot(t, original)

				duplicate := newRegistryTestControl(t)
				var err error
				if duplicateShared {
					registration := testSharedRegistration(t, "session-2", "client-1")
					registration.control = duplicate
					_, err = registry.Register(registration)
				} else {
					err = registry.Subscribe("session-2", "client-1", "duplicate", duplicate)
				}
				if !errors.Is(err, errDuplicateClient) {
					t.Fatalf("duplicate error = %v, want duplicate_client", err)
				}
				assertPeerClosed(t, duplicate.peer)
				assertCurrentSnapshot(t, registry, initial.Revision, initial.Addresses...)
			})
		}
	}
}

func TestRegistrySharedRegisterAndSubscribeAreAtomic(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	existing := newRegistryTestControl(t)
	if err := registry.Subscribe("session-1", "client-1", "existing", existing); err != nil {
		t.Fatal(err)
	}
	_ = readOneCompleteSnapshot(t, existing)

	started := make(chan struct{})
	release := make(chan struct{})
	startWatcher := registry.startWatcher
	var once sync.Once
	registry.startWatcher = func(run func()) bool {
		once.Do(func() {
			close(started)
			<-release
		})
		return startWatcher(run)
	}
	shared := testSharedRegistration(t, "session-2", "client-2")
	registered := make(chan error, 1)
	go func() {
		_, err := registry.Register(shared)
		registered <- err
	}()
	<-started

	joining := newRegistryTestControl(t)
	subscribed := make(chan error, 1)
	go func() { subscribed <- registry.Subscribe("session-3", "client-3", "joining", joining) }()
	select {
	case err := <-subscribed:
		t.Fatalf("Subscribe completed during partial registration: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	close(release)
	if err := <-registered; err != nil {
		t.Fatal(err)
	}
	if err := <-subscribed; err != nil {
		t.Fatal(err)
	}
	for _, control := range []*registryTestControl{existing, joining, shared.control.(*registryTestControl)} {
		snapshot := readOneCompleteSnapshot(t, control)
		if snapshot.Revision != 1 || len(snapshot.Addresses) != 1 || snapshot.Addresses[0] != "198.18.0.2" {
			t.Fatalf("atomic snapshot = %#v", snapshot)
		}
	}
}

func TestRegistrySlowSubscriberDoesNotBlockCommandsAndCloseJoinsWriter(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	slow := newRegistryBlockingWriteControl(t)
	if err := registry.Subscribe("session-1", "client-1", "slow", slow); err != nil {
		t.Fatal(err)
	}
	select {
	case <-slow.writeStarted:
	case <-time.After(sessionTestTimeout):
		t.Fatal("slow subscriber did not enter its initial write")
	}

	registered := make(chan error, 1)
	shared := testSharedRegistration(t, "session-2", "client-2")
	go func() {
		_, err := registry.Register(shared)
		registered <- err
	}()
	select {
	case err := <-registered:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("slow subscriber blocked Register")
	}
	assertCurrentSnapshot(t, registry, 1, "198.18.0.2")

	closed := make(chan error, 1)
	go func() { closed <- registry.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("Close did not interrupt and join the slow writer")
	}
	select {
	case <-slow.writeExited:
	default:
		t.Fatal("Close returned before the slow writer exited Write")
	}
	if err := registry.Subscribe("session-3", "client-3", "late", newRegistryTestControl(t)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Subscribe after Close = %v, want net.ErrClosed", err)
	}
}

func TestRegistryWriterFailureRevokesWhileControlReadStaysOpen(t *testing.T) {
	writeErr := errors.New("injected snapshot write failure")
	for _, tt := range []struct {
		name       string
		writeErr   error
		panicValue any
	}{
		{name: "write error", writeErr: writeErr},
		{name: "write panic", panicValue: "snapshot write boom"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			registry := newPeerRegistry(context.Background(), newTestPool(t))
			t.Cleanup(func() { _ = registry.Close() })
			observer := newRegistryTestControl(t)
			if err := registry.Subscribe("observer-session", "observer-client", "observer", observer); err != nil {
				t.Fatal(err)
			}
			if snapshot := readOneCompleteSnapshot(t, observer); snapshot.Revision != 0 || len(snapshot.Addresses) != 0 {
				t.Fatalf("observer initial snapshot = %#v", snapshot)
			}

			control := &registryWriteFailureControl{
				registryTestControl: newRegistryTestControl(t), writeErr: tt.writeErr, panicValue: tt.panicValue,
			}
			registration := testSharedRegistration(t, "failed-session", "failed-client")
			registration.control = control
			registration.preferredAddress = "198.18.0.2"
			response, err := registry.Register(registration)
			if err != nil || response.VirtualAddress != "198.18.0.2" {
				t.Fatalf("Register = %#v, %v", response, err)
			}

			// The client side deliberately remains open and readable. Revocation
			// must come from supervising the failed writer, not from read EOF.
			if revoked := nextRegistryRevocation(t, registry); revoked != "failed-session" {
				t.Fatalf("revoked session = %q, want failed-session", revoked)
			}
			if _, ok := registry.Lookup("198.18.0.2"); ok {
				t.Fatal("failed writer left its Registry entry and address lease published")
			}
			assertPeerClosed(t, control.peer)
			assertCurrentSnapshot(t, registry, 2)
			// A busy observer writer may still hold revision 1 when revision 2
			// replaces it, because pending snapshots are coalesced. What must
			// hold is that the observer converges on the empty address set.
			var snapshot peer.PeerSnapshot
			for len(snapshot.Addresses) != 0 || snapshot.Revision == 0 {
				snapshot = readOneCompleteSnapshot(t, observer)
			}
			if snapshot.Revision != 2 {
				t.Fatalf("observer converged on revision %d, want 2", snapshot.Revision)
			}

			replacement := testSharedRegistration(t, "replacement-session", "replacement-client")
			replacement.preferredAddress = "198.18.0.2"
			response, err = registry.Register(replacement)
			if err != nil || response.VirtualAddress != "198.18.0.2" {
				t.Fatalf("replacement Register = %#v, %v; lease was not released", response, err)
			}
		})
	}
}

func TestRegistryCloseJoinsSubscriptionWriterErrors(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	firstErr := errors.New("first subscriber close")
	secondErr := errors.New("second subscriber close")
	for _, test := range []struct {
		sessionID string
		clientID  string
		err       error
	}{{"session-1", "client-1", firstErr}, {"session-2", "client-2", secondErr}} {
		control := newRegistryTestControl(t)
		wrapped := &closeErrorConn{Conn: control.Conn, err: test.err}
		if err := registry.Subscribe(test.sessionID, test.clientID, test.clientID, wrapped); err != nil {
			t.Fatal(err)
		}
	}
	if err := registry.Close(); !errors.Is(err, firstErr) || !errors.Is(err, secondErr) {
		t.Fatalf("Close error = %v, want both subscriber close errors", err)
	}
}

type registryWriteFailureControl struct {
	*registryTestControl
	writeErr   error
	panicValue any
}

func (c *registryWriteFailureControl) Write([]byte) (int, error) {
	if c.panicValue != nil {
		panic(c.panicValue)
	}
	return 0, c.writeErr
}

type registryBlockingWriteControl struct {
	*registryTestControl
	startOnce    sync.Once
	closeOnce    sync.Once
	writeOnce    sync.Once
	closed       chan struct{}
	writeStarted chan struct{}
	writeExited  chan struct{}
}

func newRegistryBlockingWriteControl(t *testing.T) *registryBlockingWriteControl {
	t.Helper()
	return &registryBlockingWriteControl{
		registryTestControl: newRegistryTestControl(t), closed: make(chan struct{}),
		writeStarted: make(chan struct{}), writeExited: make(chan struct{}),
	}
}

func (c *registryBlockingWriteControl) Write([]byte) (int, error) {
	c.startOnce.Do(func() { close(c.writeStarted) })
	defer c.writeOnce.Do(func() { close(c.writeExited) })
	<-c.closed
	return 0, net.ErrClosed
}

func (c *registryBlockingWriteControl) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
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

func TestRegistryShareFalseDoesNotAllocateOrPublish(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	startWatcher := registry.startWatcher
	watcherStarts := 0
	registry.startWatcher = func(run func()) bool {
		watcherStarts++
		return startWatcher(run)
	}

	nonSharingControl, nonSharingPeer := net.Pipe()
	t.Cleanup(func() {
		_ = nonSharingControl.Close()
		_ = nonSharingPeer.Close()
	})
	registration := testRegistration("session-1", "client-1", "", nonSharingControl)
	registration.share = false
	response, err := registry.Register(registration)
	if err != nil {
		t.Fatal(err)
	}
	if response.Version != 1 || response.VirtualAddress != "" || response.PeerAddressPool != "198.18.0.0/16" {
		t.Fatalf("non-sharing response = %#v", response)
	}
	if watcherStarts != 0 {
		t.Fatalf("non-sharing registration started %d watchers", watcherStarts)
	}
	if _, ok := registry.Lookup("198.18.0.2"); ok {
		t.Fatal("non-sharing registration published an address record")
	}

	sharedControl, sharedPeer := net.Pipe()
	t.Cleanup(func() { _ = sharedPeer.Close() })
	shared := testRegistration("session-1", "client-1", "", sharedControl)
	shared.share = true
	response, err = registry.Register(shared)
	if err != nil {
		t.Fatalf("shared registration after non-sharing request: %v", err)
	}
	if response.VirtualAddress != "198.18.0.2" {
		t.Fatalf("first shared address = %q, want 198.18.0.2", response.VirtualAddress)
	}
	if watcherStarts != 2 {
		t.Fatalf("watcher starts = %d, want control and snapshot-writer supervision for only the shared registration", watcherStarts)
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

func TestRegistryPreferredConflictAllocatesAnotherAddress(t *testing.T) {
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
	if err != nil || response.VirtualAddress != "198.18.0.3" {
		t.Fatalf("conflicting Register = %#v, %v; want address 198.18.0.3", response, err)
	}
	record, ok := registry.Lookup("198.18.0.2")
	if !ok || record.clientID != "client-1" {
		t.Fatalf("preferred conflict changed the original record: %#v, %v", record, ok)
	}
	record, ok = registry.Lookup("198.18.0.3")
	if !ok || record.clientID != "client-2" {
		t.Fatalf("fallback address was not published for client-2: %#v, %v", record, ok)
	}
	assertCurrentSnapshot(t, registry, 2, "198.18.0.2", "198.18.0.3")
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
	if err := registry.Unregister("session-1"); err != nil {
		t.Fatal(err)
	}
	if _, ok := registry.Lookup("198.18.0.2"); ok {
		t.Fatal("unregistered address still resolves")
	}
	assertPeerClosed(t, peer)
	revoked := nextRegistryRevocation(t, registry)
	if revoked != "session-1" {
		t.Fatalf("revoked session = %q", revoked)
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
	stream, peer := net.Pipe()
	if _, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", stream)); err != nil {
		t.Fatal(err)
	}
	if err := peer.Close(); err != nil {
		t.Fatal(err)
	}

	if sessionID := nextRegistryRevocation(t, registry); sessionID != "session-1" {
		t.Fatalf("revoked session = %q", sessionID)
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

func TestRegistryRevocationConsumerMayCallRegistry(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	first := newRegistryTrackingConn(nil)
	if _, err := registry.Register(testRegistration("session-1", "client-1", "", first)); err != nil {
		t.Fatal(err)
	}
	if err := registry.Unregister("session-1"); err != nil {
		t.Fatal(err)
	}

	consumerDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		sessionID, err := registry.NextRevocation(ctx)
		if err != nil || sessionID != "session-1" {
			consumerDone <- errors.Join(errors.New("first revocation"), err)
			return
		}
		if _, ok := registry.Lookup(controlAddress); ok {
			consumerDone <- errors.New("revoked address still resolves")
			return
		}
		if err := registry.Unregister("missing"); err != nil {
			consumerDone <- err
			return
		}
		second, secondPeer := net.Pipe()
		defer secondPeer.Close()
		if _, err := registry.Register(testRegistration("session-2", "client-2", "198.18.0.2", second)); err != nil {
			consumerDone <- err
			return
		}
		if err := registry.Close(); err != nil {
			consumerDone <- err
			return
		}
		sessionID, err = registry.NextRevocation(ctx)
		if err != nil || sessionID != "session-2" {
			consumerDone <- errors.Join(errors.New("second revocation"), err)
			return
		}
		if _, err := registry.NextRevocation(ctx); !errors.Is(err, net.ErrClosed) {
			consumerDone <- errors.Join(errors.New("duplicate revocation"), err)
			return
		}
		consumerDone <- nil
	}()
	select {
	case err := <-consumerDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("revocation consumer reentered the registry and deadlocked")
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

func TestRegistryCloseWithYamuxControlDoesNotWaitForRemoteClose(t *testing.T) {
	clientConn, serverConn := net.Pipe()
	clientSession, err := yamux.Client(clientConn, nil)
	if err != nil {
		t.Fatal(err)
	}
	serverSession, err := yamux.Server(serverConn, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = clientSession.Close()
		_ = serverSession.Close()
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	clientControl, err := clientSession.Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = clientControl.Close() })
	serverControl, err := serverSession.Accept()
	if err != nil {
		t.Fatal(err)
	}
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	if _, err := registry.Register(testRegistration("session-1", "client-1", "", serverControl)); err != nil {
		t.Fatal(err)
	}

	closed := make(chan error, 1)
	go func() { closed <- registry.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close = %v", err)
		}
	case <-time.After(500 * time.Millisecond):
		_ = clientSession.Close()
		_ = serverSession.Close()
		<-closed
		t.Fatal("Close waited for the remote yamux stream to close")
	}
	if clientSession.IsClosed() || serverSession.IsClosed() {
		t.Fatal("registry Close shut down unrelated yamux session traffic")
	}
}

func TestRegistryWatcherUnregisterErrorIsStoredForClose(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	closeErr := errors.New("watcher close failure")
	control := newRegistryTrackingConn(closeErr)
	if _, err := registry.Register(testRegistration("session-1", "client-1", "", control)); err != nil {
		t.Fatal(err)
	}
	control.endRead()
	if sessionID := nextRegistryRevocation(t, registry); sessionID != "session-1" {
		t.Fatalf("revoked session = %q", sessionID)
	}
	if err := registry.Close(); !errors.Is(err, closeErr) {
		t.Fatalf("Close = %v, want watcher-driven close error", err)
	}
}

func TestRegistryWatcherStartPanicRollsBackLeaseAndIndexes(t *testing.T) {
	pool := newTestPool(t)
	registry := newPeerRegistry(context.Background(), pool)
	registry.startWatcher = func(func()) bool { panic("watcher start boom") }
	stream, peer := net.Pipe()
	closeErr := errors.New("panic rollback close")
	control := &closeErrorConn{Conn: stream, err: closeErr}
	_, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", control))
	if err == nil || !strings.Contains(err.Error(), "watcher start boom") || !errors.Is(err, closeErr) {
		t.Fatalf("Register error = %v, want watcher-start panic and rollback close error", err)
	}
	assertPeerClosed(t, peer)
	_ = peer.Close()
	if closeResult := registry.Close(); closeResult == nil || !strings.Contains(closeResult.Error(), "watcher start boom") || !errors.Is(closeResult, closeErr) {
		t.Fatalf("Close = %v, want watcher-start panic and rollback close error", closeResult)
	}
	address, allocateErr := pool.Allocate("198.18.0.2")
	if allocateErr != nil || address != "198.18.0.2" {
		t.Fatalf("lease after panic = %q, %v; want released 198.18.0.2", address, allocateErr)
	}
	pool.Release(address)
}

func TestRegistryWatcherStartFailureRollsBackAdmissionAndAllowsRetry(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	startWatcher := registry.startWatcher
	registry.startWatcher = func(func()) bool { return false }
	stream, peer := net.Pipe()
	if _, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", stream)); err == nil {
		t.Fatal("Register succeeded without a control watcher")
	}
	assertPeerClosed(t, peer)
	_ = peer.Close()

	registry.startWatcher = startWatcher
	retry, retryPeer := net.Pipe()
	response, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", retry))
	if err != nil || response.VirtualAddress != "198.18.0.2" {
		t.Fatalf("retry Register = %#v, %v", response, err)
	}
	closed := make(chan error, 1)
	go func() { closed <- registry.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close retained a phantom watcher count")
	}
	_ = retryPeer.Close()
}

func TestRegistryCloseWinsWatcherPanic(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	firstWatcherDone := make(chan struct{})
	var firstControlWatcher sync.Once
	registry.startWatcher = func(run func()) bool {
		controlWatcher := false
		firstControlWatcher.Do(func() { controlWatcher = true })
		go func() {
			if controlWatcher {
				defer close(firstWatcherDone)
			}
			run()
		}()
		return true
	}
	control := newRegistryPanicReadConn()
	if _, err := registry.Register(testRegistration("session-1", "client-1", "", control)); err != nil {
		t.Fatal(err)
	}

	secondStarted := make(chan struct{})
	releaseSecond := make(chan struct{})
	var secondControlWatcher sync.Once
	registry.startWatcher = func(run func()) bool {
		controlWatcher := false
		secondControlWatcher.Do(func() { controlWatcher = true })
		if controlWatcher {
			close(secondStarted)
			<-releaseSecond
		}
		go run()
		return true
	}
	second := newRegistryTrackingConn(nil)
	secondRegistered := make(chan error, 1)
	go func() {
		_, err := registry.Register(testRegistration("session-2", "client-2", "", second))
		secondRegistered <- err
	}()
	<-secondStarted
	control.releaseRead()
	<-firstWatcherDone

	closed := make(chan error, 1)
	go func() { closed <- registry.Close() }()
	<-registry.ctx.Done()
	close(releaseSecond)
	select {
	case err := <-closed:
		if err != nil && strings.Contains(err.Error(), "watcher read boom") {
			t.Fatalf("administrative Close returned watcher panic: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Close did not finish")
	}
	<-secondRegistered
}

const controlAddress = "198.18.0.2"

func nextRegistryRevocation(t *testing.T, registry *PeerRegistry) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sessionID, err := registry.NextRevocation(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return sessionID
}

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

func (c *registryTrackingConn) endRead() {
	c.closeOnce.Do(func() { close(c.closed) })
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

type registryPanicReadConn struct {
	*registryTrackingConn
	releaseOnce sync.Once
	startedOnce sync.Once
	started     chan struct{}
	release     chan struct{}
}

func newRegistryPanicReadConn() *registryPanicReadConn {
	return &registryPanicReadConn{
		registryTrackingConn: newRegistryTrackingConn(nil),
		started:              make(chan struct{}),
		release:              make(chan struct{}),
	}
}

func (c *registryPanicReadConn) Read([]byte) (int, error) {
	c.startedOnce.Do(func() { close(c.started) })
	<-c.release
	panic("watcher read boom")
}

func (c *registryPanicReadConn) releaseRead() {
	<-c.started
	c.releaseOnce.Do(func() { close(c.release) })
}

type registryTestAddr string

func (a registryTestAddr) Network() string { return string(a) }
func (a registryTestAddr) String() string  { return string(a) }
