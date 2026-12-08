package peer

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

// leaseServerFixture is a fake registration server that reads the control
// stream instead of discarding it, so tests can answer lease messages.
type leaseServerFixture struct {
	client        *Client
	clientSession *yamux.Session
	serverSession *yamux.Session
	stream        net.Conn // the control stream, server side
	messages      chan LeaseMessage
	statuses      chan Status
	serverErrors  chan error
	serverDone    chan struct{}
}

func newLeaseClientFixture(t *testing.T) *leaseServerFixture {
	t.Helper()
	return newLeaseClientFixtureWithDevice(t, "")
}

func newLeaseClientFixtureWithDevice(t *testing.T, device string) *leaseServerFixture {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	newSession := func(conn net.Conn, server bool) *yamux.Session {
		cfg := yamux.DefaultConfig()
		cfg.EnableKeepAlive = false
		cfg.StreamCloseTimeout = 0
		cfg.ConnectionWriteTimeout = peerClientTestTimeout
		if server {
			session, err := yamux.Server(conn, cfg)
			if err != nil {
				t.Fatal(err)
			}
			return session
		}
		session, err := yamux.Client(conn, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	fixture := &leaseServerFixture{
		clientSession: newSession(clientConn, false),
		serverSession: newSession(serverConn, true),
		messages:      make(chan LeaseMessage, 16),
		statuses:      make(chan Status, 4),
		serverErrors:  make(chan error, 1),
		serverDone:    make(chan struct{}),
	}
	fixture.client = newClient(context.Background(), fixture.clientSession, Options{
		Enabled: true, ClientID: "client-1", RouteDevice: device,
		OnUpdate: func(status Status) { fixture.statuses <- status },
	})
	go func() {
		defer close(fixture.serverDone)
		stream, err := fixture.serverSession.Accept()
		if err != nil {
			fixture.serverErrors <- err
			return
		}
		var protocol [1]byte
		if _, err := io.ReadFull(stream, protocol[:]); err != nil || protocol[0] != ProtoControl {
			fixture.serverErrors <- errors.New("first stream is not a control stream")
			return
		}
		var request RegisterRequest
		if err := ReadControlMessage(stream, &request); err != nil {
			fixture.serverErrors <- err
			return
		}
		err = WriteControlMessage(stream, &RegisterResponse{
			Version: ControlProtocolVersion, VirtualAddress: "198.19.0.23", PeerAddressPool: "198.19.0.0/16",
		})
		if err != nil {
			fixture.serverErrors <- err
			return
		}
		fixture.stream = stream
		for {
			var lease LeaseMessage
			var snapshot PeerSnapshot
			isLease, err := ReadLeaseOrSnapshot(stream, &lease, &snapshot)
			if err != nil {
				return
			}
			if isLease {
				fixture.messages <- lease
			}
		}
	}()
	t.Cleanup(func() {
		_ = fixture.client.Close()
		_ = fixture.clientSession.Close()
		_ = fixture.serverSession.Close()
		_ = clientConn.Close()
		_ = serverConn.Close()
		select {
		case <-fixture.serverDone:
		case <-time.After(peerClientTestTimeout):
			t.Error("fake lease server did not exit")
		}
	})
	return fixture
}

func waitLeaseMessage(t *testing.T, fixture *leaseServerFixture) LeaseMessage {
	t.Helper()
	select {
	case message := <-fixture.messages:
		return message
	case err := <-fixture.serverErrors:
		t.Fatalf("fake lease server: %v", err)
	case <-time.After(peerClientTestTimeout):
		t.Fatal("timed out waiting for a lease message")
	}
	return LeaseMessage{}
}

func assertNoLeaseMessage(t *testing.T, fixture *leaseServerFixture) {
	t.Helper()
	select {
	case message := <-fixture.messages:
		t.Fatalf("unexpected lease message %#v", message)
	case err := <-fixture.serverErrors:
		t.Fatalf("fake lease server: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
}

func waitLeaseStatus(t *testing.T, fixture *leaseServerFixture) Status {
	t.Helper()
	select {
	case status := <-fixture.statuses:
		return status
	case err := <-fixture.serverErrors:
		t.Fatalf("fake lease server: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a peer status")
	}
	return Status{}
}

func shortenClientLeaseTimings(t *testing.T) {
	t.Helper()
	oldHello, oldReply, oldRetry := leaseHelloTimeout, leaseRenewTimeout, leaseRenewRetry
	oldDuration, oldDelay := leaseDuration, leaseRenewDelay
	leaseHelloTimeout, leaseRenewTimeout, leaseRenewRetry = 100*time.Millisecond, 40*time.Millisecond, 20*time.Millisecond
	leaseDuration = func(int) time.Duration { return 120 * time.Millisecond }
	leaseRenewDelay = func(time.Duration) time.Duration { return 20 * time.Millisecond }
	t.Cleanup(func() {
		leaseHelloTimeout, leaseRenewTimeout, leaseRenewRetry = oldHello, oldReply, oldRetry
		leaseDuration, leaseRenewDelay = oldDuration, oldDelay
	})
}

func writeLease(t *testing.T, conn net.Conn, message LeaseMessage) {
	t.Helper()
	if err := WriteControlMessage(conn, message); err != nil {
		t.Fatal(err)
	}
}

func TestPeerClientAnswersServerProbe(t *testing.T) {
	fixture := newLeaseClientFixture(t)
	if hello := waitLeaseMessage(t, fixture); hello.Type != LeaseHello {
		t.Fatalf("first lease message = %#v, want lease_hello", hello)
	}
	writeLease(t, fixture.stream, LeaseMessage{Type: LeaseProbe, ProbeID: 7})
	ack := waitLeaseMessage(t, fixture)
	if ack.Type != LeaseProbeAck || ack.ProbeID != 7 {
		t.Fatalf("probe reply = %#v, want probe_ack 7", ack)
	}
}

// longLease keeps renewals frequent while making the lease itself long, for
// tests that leave a renewal unanswered on purpose.
func longLease(t *testing.T) {
	t.Helper()
	old := leaseDuration
	leaseDuration = func(int) time.Duration { return 10 * time.Second }
	t.Cleanup(func() { leaseDuration = old })
}

func TestPeerClientRenewsLeaseAfterHello(t *testing.T) {
	shortenClientLeaseTimings(t)
	// The second renewal below is not answered. With the shortened lease it
	// would expire during the final wait and publish lease_expired, so the
	// lease is long here and only the renewal timing is short.
	longLease(t)
	fixture := newLeaseClientFixture(t)
	if status := waitLeaseStatus(t, fixture); status.Err != nil || status.Address != "198.19.0.23" {
		t.Fatalf("registration status = %+v; want address 198.19.0.23", status)
	}
	if hello := waitLeaseMessage(t, fixture); hello.Type != LeaseHello {
		t.Fatalf("first lease message = %#v, want lease_hello", hello)
	}
	writeLease(t, fixture.stream, LeaseMessage{Type: LeaseAck, LeaseTTLSeconds: 60})

	first := waitLeaseMessage(t, fixture)
	if first.Type != LeaseRenew || first.RenewID != 1 {
		t.Fatalf("first renewal = %#v, want renew 1", first)
	}
	writeLease(t, fixture.stream, LeaseMessage{Type: LeaseRenewAck, RenewID: 1, LeaseTTLSeconds: 60})
	second := waitLeaseMessage(t, fixture)
	if second.Type != LeaseRenew || second.RenewID != 2 {
		t.Fatalf("second renewal = %#v, want renew 2 after a successful renewal", second)
	}
	select {
	case status := <-fixture.statuses:
		t.Fatalf("unexpected status update after a successful renewal: %+v", status)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestPeerClientReportsExpiredLeaseWithoutEndingSession(t *testing.T) {
	shortenClientLeaseTimings(t)
	fixture := newLeaseClientFixture(t)
	if status := waitLeaseStatus(t, fixture); status.Err != nil {
		t.Fatalf("registration status = %+v; want success", status)
	}
	if hello := waitLeaseMessage(t, fixture); hello.Type != LeaseHello {
		t.Fatalf("first lease message = %#v, want lease_hello", hello)
	}
	// The server confirms the lease and then never answers a renewal.
	writeLease(t, fixture.stream, LeaseMessage{Type: LeaseAck, LeaseTTLSeconds: 60})

	status := waitLeaseStatus(t, fixture)
	var peerErr *PeerError
	if !errors.As(status.Err, &peerErr) || peerErr.Code != "lease_expired" {
		t.Fatalf("status after unanswered renewals = %+v; want lease_expired", status)
	}
	// An unanswered renewal is retried, with the same RenewID, until the lease
	// expires. Both were written before the status was published; the fake
	// server may still be forwarding them.
	first := waitLeaseMessage(t, fixture)
	second := waitLeaseMessage(t, fixture)
	if first.Type != LeaseRenew || second.Type != LeaseRenew || first.RenewID != second.RenewID {
		t.Fatalf("renewals before expiry = %#v, %#v; want two renew messages with the same RenewID", first, second)
	}
	// A lost lease disables the peer function only. The peer client and the
	// tunnel session stay up, so the VPN keeps working.
	select {
	case <-fixture.client.Done():
		t.Fatal("an expired lease ended the peer client")
	case <-time.After(100 * time.Millisecond):
	}
	select {
	case <-fixture.clientSession.CloseChan():
		t.Fatal("an expired lease closed the tunnel session")
	default:
	}
}

func TestPeerClientKeepsPeerRoutesRevokedAfterLeaseExpiry(t *testing.T) {
	shortenClientLeaseTimings(t)
	const device = "tun-lease-expiry"
	recorder := installPeerClientRouteRecorder(t, device)
	fixture := newLeaseClientFixtureWithDevice(t, device)
	if status := waitLeaseStatus(t, fixture); status.Err != nil {
		t.Fatalf("registration status = %+v; want success", status)
	}
	if hello := waitLeaseMessage(t, fixture); hello.Type != LeaseHello {
		t.Fatalf("first lease message = %#v, want lease_hello", hello)
	}
	writeLease(t, fixture.stream, LeaseMessage{Type: LeaseAck, LeaseTTLSeconds: 60})
	// The server confirms the lease and then never answers a renewal.
	if status := waitLeaseStatus(t, fixture); status.Err == nil {
		t.Fatalf("status after unanswered renewals = %+v; want lease_expired", status)
	}

	// A snapshot that arrives after the expiry must not bring peer routes back.
	// The probe answer is written by the snapshot reader after that snapshot,
	// so it proves the reader has processed the snapshot.
	snapshot := PeerSnapshot{
		Version: ControlProtocolVersion, Revision: 1, Addresses: []string{"198.19.0.2"}, Complete: true,
	}
	if err := WriteControlMessage(fixture.stream, snapshot); err != nil {
		t.Fatal(err)
	}
	waitProbeAck(t, fixture)
	added, deleted, _ := recorder.snapshot()
	if len(added) != len(deleted) {
		t.Fatalf("peer routes after the lease expired: added %v, deleted %v", added, deleted)
	}
}

func TestPeerClientCloseDuringUnansweredRenewalReportsNoExpiredLease(t *testing.T) {
	shortenClientLeaseTimings(t)
	// A reply wait that outlasts the lease leaves the client waiting for the
	// answer throughout the lease's last retry interval, where an unanswered
	// renewal does expire it. shortenClientLeaseTimings restores these too.
	leaseRenewTimeout, leaseRenewRetry = time.Second, 300*time.Millisecond
	leaseDuration = func(int) time.Duration { return 600 * time.Millisecond }
	fixture := newLeaseClientFixture(t)
	if status := waitLeaseStatus(t, fixture); status.Err != nil {
		t.Fatalf("registration status = %+v; want success", status)
	}
	if hello := waitLeaseMessage(t, fixture); hello.Type != LeaseHello {
		t.Fatalf("first lease message = %#v, want lease_hello", hello)
	}
	writeLease(t, fixture.stream, LeaseMessage{Type: LeaseAck, LeaseTTLSeconds: 60})
	if renew := waitLeaseMessage(t, fixture); renew.Type != LeaseRenew {
		t.Fatalf("lease message after lease_ack = %#v, want lease_renew", renew)
	}

	// The reply never comes. Close while the client is still waiting for it,
	// after the lease has entered its last retry interval.
	time.Sleep(500 * time.Millisecond)
	_ = fixture.client.Close()

	// Close joins the lease worker, so every status has been published by now.
	// Closing is administrative: a lease that was not renewed in time because
	// the client went away has not expired.
	for {
		select {
		case status := <-fixture.statuses:
			var peerErr *PeerError
			if errors.As(status.Err, &peerErr) && peerErr.Code == "lease_expired" {
				t.Fatalf("closing the client reported an expired lease: %+v", status)
			}
		default:
			return
		}
	}
}

func TestPeerClientStaysQuietWithServerWithoutLeaseSupport(t *testing.T) {
	shortenClientLeaseTimings(t)
	fixture := newLeaseClientFixture(t)
	if status := waitLeaseStatus(t, fixture); status.Err != nil {
		t.Fatalf("registration status = %+v; want success", status)
	}
	if hello := waitLeaseMessage(t, fixture); hello.Type != LeaseHello {
		t.Fatalf("first lease message = %#v, want lease_hello", hello)
	}
	// No lease_ack: an older server. Nothing else is sent and nothing fails.
	assertNoLeaseMessage(t, fixture)
	select {
	case status := <-fixture.statuses:
		t.Fatalf("unexpected status update with an older server: %+v", status)
	case err := <-fixture.serverErrors:
		t.Fatalf("fake lease server: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
}

// waitProbeAck sends a probe and waits for its answer. Renewal messages that
// the lease worker wrote earlier may still be in flight and are skipped.
func waitProbeAck(t *testing.T, fixture *leaseServerFixture) {
	t.Helper()
	writeLease(t, fixture.stream, LeaseMessage{Type: LeaseProbe, ProbeID: 7})
	deadline := time.After(peerClientTestTimeout)
	for {
		var message LeaseMessage
		select {
		case message = <-fixture.messages:
		case err := <-fixture.serverErrors:
			t.Fatalf("fake lease server: %v", err)
		case <-deadline:
			t.Fatal("timed out waiting for probe_ack")
		}
		if message.Type == LeaseRenew {
			continue
		}
		if message.Type != LeaseProbeAck || message.ProbeID != 7 {
			t.Fatalf("probe reply = %#v, want probe_ack 7", message)
		}
		return
	}
}
