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
		Enabled: true, ClientID: "client-1",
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

func TestPeerClientRenewsLeaseAfterHello(t *testing.T) {
	shortenClientLeaseTimings(t)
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
