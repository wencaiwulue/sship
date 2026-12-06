package server

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/netstack"
	"github.com/wencaiwulue/sship/pkg/peer"
)

const sessionTestTimeout = 3 * time.Second

type peerSessionFixture struct {
	peer    *PeerSession
	client  *yamux.Session
	rawConn net.Conn
}

func newPeerSessionFixture(t *testing.T, ctx context.Context, registry *PeerRegistry, id string) *peerSessionFixture {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	client := newTestYamuxClient(t, clientConn)
	peerSession := newPeerSession(ctx, id, serverConn, registry)
	fixture := &peerSessionFixture{peer: peerSession, client: client, rawConn: clientConn}
	t.Cleanup(func() {
		_ = peerSession.Close()
		_ = client.Close()
		_ = clientConn.Close()
	})
	return fixture
}

func newTestYamuxClient(t *testing.T, conn net.Conn) *yamux.Session {
	t.Helper()
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = false
	cfg.StreamCloseTimeout = 0
	cfg.ConnectionWriteTimeout = sessionTestTimeout
	session, err := yamux.Client(conn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func newTestYamuxServer(t *testing.T, conn net.Conn) *yamux.Session {
	t.Helper()
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = false
	cfg.StreamCloseTimeout = 0
	cfg.ConnectionWriteTimeout = sessionTestTimeout
	session, err := yamux.Server(conn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return session
}

func newTestYamuxPair(t *testing.T) (*yamux.Session, *yamux.Session) {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	client := newTestYamuxClient(t, clientConn)
	server := newTestYamuxServer(t, serverConn)
	t.Cleanup(func() {
		_ = client.Close()
		_ = server.Close()
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	return client, server
}

func sendTestRegistration(t *testing.T, session *yamux.Session, clientID, preferred string) (net.Conn, RegisterResponse) {
	t.Helper()
	return sendTestRegistrationVersion(t, session, clientID, preferred, peer.ControlProtocolVersion)
}

func sendTestRegistrationVersion(t *testing.T, session *yamux.Session, clientID, preferred string, version int) (net.Conn, RegisterResponse) {
	t.Helper()
	return sendTestRegistrationVersionShare(t, session, clientID, preferred, version, true)
}

func sendTestRegistrationShare(t *testing.T, session *yamux.Session, clientID, preferred string, share bool) (net.Conn, RegisterResponse) {
	t.Helper()
	return sendTestRegistrationVersionShare(t, session, clientID, preferred, peer.ControlProtocolVersion, share)
}

func sendTestRegistrationVersionShare(t *testing.T, session *yamux.Session, clientID, preferred string, version int, share bool) (net.Conn, RegisterResponse) {
	t.Helper()
	control, err := session.Open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := control.Write([]byte{peer.ProtoControl}); err != nil {
		t.Fatal(err)
	}
	request := peer.RegisterRequest{
		Version:          version,
		ClientID:         clientID,
		DisplayName:      clientID + " display",
		PreferredAddress: preferred,
		Share:            share,
	}
	if err := peer.WriteControlMessage(control, request); err != nil {
		t.Fatal(err)
	}
	if err := control.SetReadDeadline(time.Now().Add(sessionTestTimeout)); err != nil {
		t.Fatal(err)
	}
	var response RegisterResponse
	if err := peer.ReadControlMessage(control, &response); err != nil {
		t.Fatal(err)
	}
	if err := control.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	return control, response
}

func registerTestClient(t *testing.T, session *yamux.Session, clientID, preferred string) (net.Conn, RegisterResponse) {
	t.Helper()
	control, response := sendTestRegistration(t, session, clientID, preferred)
	if response.Error != nil {
		t.Fatalf("registration error = %+v", response.Error)
	}
	t.Cleanup(func() { _ = control.Close() })
	return control, response
}

func testFlowID(address string, port int) stack.TransportEndpointID {
	return stack.TransportEndpointID{
		LocalAddress:  tcpip.AddrFromSlice(net.ParseIP(address).To4()),
		LocalPort:     uint16(port),
		RemoteAddress: tcpip.AddrFromSlice(net.ParseIP("192.0.2.10").To4()),
		RemotePort:    4567,
	}
}

type reverseHeader struct {
	proto byte
	id    stack.TransportEndpointID
	err   error
}

func acceptOneReverseFlow(t *testing.T, session *yamux.Session) (<-chan reverseHeader, <-chan struct{}) {
	t.Helper()
	headers := make(chan reverseHeader, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		stream, err := session.Accept()
		if err != nil {
			headers <- reverseHeader{err: err}
			return
		}
		proto, id, err := netstack.ReadProxyInfo(stream)
		headers <- reverseHeader{proto: proto, id: id, err: err}
		if err != nil {
			_ = stream.Close()
			return
		}
		netstack.HandleFlow(stream, proto, id)
	}()
	t.Cleanup(func() {
		_ = session.Close()
		select {
		case <-done:
		case <-time.After(sessionTestTimeout):
			t.Error("reverse host worker did not exit")
		}
	})
	return headers, done
}

func startTCPEcho(t *testing.T, address string) (net.Listener, int) {
	t.Helper()
	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = io.Copy(conn, conn)
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		select {
		case <-done:
		case <-time.After(sessionTestTimeout):
			t.Error("TCP echo worker did not exit")
		}
	})
	return listener, listener.Addr().(*net.TCPAddr).Port
}

func startUDPEcho(t *testing.T) (*net.UDPConn, int) {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		buffer := make([]byte, netstack.MaxDatagram)
		n, address, err := conn.ReadFromUDP(buffer)
		if err != nil {
			return
		}
		_, _ = conn.WriteToUDP(buffer[:n], address)
	}()
	t.Cleanup(func() {
		_ = conn.Close()
		select {
		case <-done:
		case <-time.After(sessionTestTimeout):
			t.Error("UDP echo worker did not exit")
		}
	})
	return conn, conn.LocalAddr().(*net.UDPAddr).Port
}

func registerTargetRecord(t *testing.T, registry *PeerRegistry, session *yamux.Session, address string) peerRecord {
	t.Helper()
	control, controlPeer := net.Pipe()
	registration := testRegistration("target-session", "target-client", address, control)
	registration.session = session
	if _, err := registry.Register(registration); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controlPeer.Close() })
	record, ok := registry.Lookup(address)
	if !ok {
		t.Fatal("target record was not published")
	}
	return record
}

func waitPeerSessionDone(t *testing.T, session *PeerSession) {
	t.Helper()
	select {
	case <-session.Done():
	case <-time.After(sessionTestTimeout):
		t.Fatal("peer session did not stop")
	}
}

func waitPeerRelayDone(t *testing.T, relay *peerRelay) {
	t.Helper()
	select {
	case <-relay.Done():
	case <-time.After(sessionTestTimeout):
		t.Fatal("peer relay did not stop")
	}
}

func TestPeerSessionRegistersControlAndRejectsSecondControl(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	fixture := newPeerSessionFixture(t, context.Background(), registry, "session-1")

	_, response := registerTestClient(t, fixture.client, "client-1", "198.18.0.20")
	if response.Version != peer.ControlProtocolVersion || response.VirtualAddress != "198.18.0.20" || response.PeerAddressPool != "198.18.0.0/16" {
		t.Fatalf("registration response = %#v", response)
	}
	record, ok := registry.Lookup("198.18.0.20")
	if !ok || record.sessionID != "session-1" || record.session == nil {
		t.Fatalf("registered record = %#v, %v", record, ok)
	}

	secondControl, secondResponse := sendTestRegistration(t, fixture.client, "client-2", "")
	defer secondControl.Close()
	if secondResponse.Error == nil || secondResponse.Error.Code != "invalid_request" {
		t.Fatalf("second control response = %#v, want invalid_request", secondResponse)
	}
	if _, ok := registry.Lookup("198.18.0.20"); !ok {
		t.Fatal("second control disturbed the active registration")
	}

	if err := fixture.peer.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
	waitPeerSessionDone(t, fixture.peer)
	if _, ok := registry.Lookup("198.18.0.20"); ok {
		t.Fatal("Close left the peer registration active")
	}
	if err := fixture.peer.Close(); err != nil {
		t.Fatalf("second Close = %v", err)
	}
}

func TestPeerSessionShareFalseSubscribesWithoutAddressOrReverseHost(t *testing.T) {
	pool := newTestPool(t)
	registry := newPeerRegistry(context.Background(), pool)
	t.Cleanup(func() { _ = registry.Close() })
	shared := newPeerSessionFixture(t, context.Background(), registry, "session-1")
	sharedControl, _ := registerTestClient(t, shared.client, "client-1", "198.18.0.20")
	if snapshot := readCompleteSnapshot(t, sharedControl); snapshot.Revision != 1 || strings.Join(snapshot.Addresses, ",") != "198.18.0.20" {
		t.Fatalf("shared initial snapshot = %#v", snapshot)
	}

	fixture := newPeerSessionFixture(t, context.Background(), registry, "session-2")
	control, response := sendTestRegistrationShare(t, fixture.client, "client-2", "", false)
	defer control.Close()
	if response.Error != nil || response.VirtualAddress != "" || response.PeerAddressPool != "198.18.0.0/16" {
		t.Fatalf("share=false response = %#v", response)
	}
	if snapshot := readCompleteSnapshot(t, control); snapshot.Revision != 1 || strings.Join(snapshot.Addresses, ",") != "198.18.0.20" {
		t.Fatalf("share=false initial snapshot = %#v", snapshot)
	}
	address, err := pool.Allocate("198.18.0.2")
	if err != nil || address != "198.18.0.2" {
		t.Fatalf("share=false retained address lease: %q, %v", address, err)
	}
	pool.Release(address)
	if _, ok := registry.Lookup("198.18.0.2"); ok {
		t.Fatal("share=false client acquired a ReverseHost address record")
	}

	secondControl, secondResponse := sendTestRegistrationShare(t, fixture.client, "other-client", "", false)
	defer secondControl.Close()
	if secondResponse.Error == nil || secondResponse.Error.Code != "invalid_request" {
		t.Fatalf("second share=false control response = %#v", secondResponse)
	}

	third := newPeerSessionFixture(t, context.Background(), registry, "session-3")
	_, thirdResponse := registerTestClient(t, third.client, "client-3", "198.18.0.3")
	if thirdResponse.Error != nil {
		t.Fatalf("third registration = %+v", thirdResponse.Error)
	}
	if snapshot := readCompleteSnapshot(t, control); snapshot.Revision != 2 || strings.Join(snapshot.Addresses, ",") != "198.18.0.20,198.18.0.3" {
		t.Fatalf("share=false update = %#v", snapshot)
	}
}

func TestPeerSessionShareDuplicateClientAcrossModes(t *testing.T) {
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
				first := newPeerSessionFixture(t, context.Background(), registry, "session-1")
				firstControl, firstResponse := sendTestRegistrationShare(t, first.client, "client-1", "", existingShared)
				defer firstControl.Close()
				if firstResponse.Error != nil {
					t.Fatalf("first registration = %+v", firstResponse.Error)
				}
				initial := readCompleteSnapshot(t, firstControl)

				second := newPeerSessionFixture(t, context.Background(), registry, "session-2")
				duplicateControl, duplicateResponse := sendTestRegistrationShare(t, second.client, "client-1", "", duplicateShared)
				defer duplicateControl.Close()
				if duplicateResponse.Error == nil || duplicateResponse.Error.Code != "duplicate_client" {
					t.Fatalf("duplicate response = %#v, want duplicate_client", duplicateResponse)
				}
				assertCurrentSnapshot(t, registry, initial.Revision, initial.Addresses...)
			})
		}
	}
}

func TestPeerSessionShareFalseValidationLeavesNoPartialState(t *testing.T) {
	pool := newTestPool(t)
	registry := newPeerRegistry(context.Background(), pool)
	t.Cleanup(func() { _ = registry.Close() })
	invalid := newPeerSessionFixture(t, context.Background(), registry, "session-1")
	control, response := sendTestRegistrationShare(t, invalid.client, "client-1", "198.18.0.2", false)
	defer control.Close()
	if response.Error == nil || response.Error.Code != "invalid_request" {
		t.Fatalf("invalid share=false response = %#v", response)
	}
	assertCurrentSnapshot(t, registry, 0)
	address, err := pool.Allocate("198.18.0.2")
	if err != nil || address != "198.18.0.2" {
		t.Fatalf("invalid share=false retained address lease: %q, %v", address, err)
	}
	pool.Release(address)

	valid := newPeerSessionFixture(t, context.Background(), registry, "session-2")
	validControl, validResponse := sendTestRegistrationShare(t, valid.client, "client-1", "", false)
	defer validControl.Close()
	if validResponse.Error != nil {
		t.Fatalf("same client after rejected request = %+v", validResponse.Error)
	}
	if snapshot := readCompleteSnapshot(t, validControl); snapshot.Revision != 0 || len(snapshot.Addresses) != 0 {
		t.Fatalf("valid subscription snapshot = %#v", snapshot)
	}
}

func TestPeerSessionRejectsVersionTwoWithoutAllocatingAddress(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	fixture := newPeerSessionFixture(t, context.Background(), registry, "version-2-session")

	control, response := sendTestRegistrationVersion(t, fixture.client, "version-2-client", "", peer.ControlProtocolVersion+1)
	defer control.Close()
	if response.Error == nil || response.Error.Code != "invalid_request" {
		t.Fatalf("version 2 response = %#v, want invalid_request", response)
	}
	if response.VirtualAddress != "" {
		t.Fatalf("version 2 response allocated address %q", response.VirtualAddress)
	}

	valid := newPeerSessionFixture(t, context.Background(), registry, "valid-session")
	_, validResponse := registerTestClient(t, valid.client, "valid-client", "")
	if validResponse.VirtualAddress != "198.18.0.2" {
		t.Fatalf("first valid allocation = %q, want unused first address 198.18.0.2", validResponse.VirtualAddress)
	}
}

func TestPeerSessionIncompleteProtocolDoesNotBlockSubsequentStreams(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	fixture := newPeerSessionFixture(t, context.Background(), registry, "session-1")
	quiet, err := fixture.client.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer quiet.Close()

	_, response := registerTestClient(t, fixture.client, "client-1", "198.18.0.2")
	if response.Error != nil {
		t.Fatalf("subsequent control response = %+v", response.Error)
	}
}

func TestPeerSessionDuplicateClientReturnsProtocolError(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	first := newPeerSessionFixture(t, context.Background(), registry, "session-1")
	second := newPeerSessionFixture(t, context.Background(), registry, "session-2")
	registerTestClient(t, first.client, "client-1", "198.18.0.2")

	control, response := sendTestRegistration(t, second.client, "client-1", "198.18.0.3")
	defer control.Close()
	if response.Error == nil || response.Error.Code != "duplicate_client" {
		t.Fatalf("duplicate response = %#v, want duplicate_client", response)
	}
	record, ok := registry.Lookup("198.18.0.2")
	if !ok || record.sessionID != "session-1" {
		t.Fatalf("duplicate changed original record: %#v, %v", record, ok)
	}
}

func TestPeerSessionContextCancellationClosesAndUnregisters(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	fixture := newPeerSessionFixture(t, ctx, registry, "session-1")
	registerTestClient(t, fixture.client, "client-1", "")

	cancel()
	waitPeerSessionDone(t, fixture.peer)
	if _, ok := registry.Lookup("198.18.0.2"); ok {
		t.Fatal("context cancellation left the peer registered")
	}
	if err := fixture.peer.Close(); err != nil {
		t.Fatalf("Close after cancellation = %v", err)
	}
}

func TestPeerSessionAcceptErrorIsReturnedAfterCleanup(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	fixture := newPeerSessionFixture(t, context.Background(), registry, "session-1")
	registerTestClient(t, fixture.client, "client-1", "198.18.0.2")

	acceptErr := errors.New("accept sentinel")
	fixture.peer.acceptEnd <- acceptErr
	waitPeerSessionDone(t, fixture.peer)
	if err := fixture.peer.Wait(); !errors.Is(err, acceptErr) {
		t.Fatalf("Wait error = %v, want accept sentinel", err)
	}
	if _, ok := registry.Lookup("198.18.0.2"); ok {
		t.Fatal("accept failure left the peer registered")
	}
	if !fixture.peer.session.IsClosed() {
		t.Fatal("accept failure left the yamux session open")
	}
}

func TestPeerRelayTCPRewritesTargetAndPreservesPayload(t *testing.T) {
	_, port := startTCPEcho(t, "127.0.0.1:0")
	targetClient, targetServer := newTestYamuxPair(t)
	headers, _ := acceptOneReverseFlow(t, targetClient)
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	record := registerTargetRecord(t, registry, targetServer, "198.18.0.2")

	initiator, initiatorPeer := net.Pipe()
	defer initiatorPeer.Close()
	originalID := testFlowID(record.address, port)
	relay := newPeerRelay(context.Background(), initiator, originalID, record)
	t.Cleanup(func() { _ = relay.Close() })

	payload := []byte("reverse TCP payload")
	writeDone := make(chan error, 1)
	go func() {
		_, err := initiatorPeer.Write(payload)
		writeDone <- err
	}()
	response := make([]byte, len(payload))
	_ = initiatorPeer.SetReadDeadline(time.Now().Add(sessionTestTimeout))
	if _, err := io.ReadFull(initiatorPeer, response); err != nil {
		t.Fatal(err)
	}
	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
	if string(response) != string(payload) {
		t.Fatalf("response = %q, want %q", response, payload)
	}

	select {
	case header := <-headers:
		if header.err != nil {
			t.Fatal(header.err)
		}
		if header.proto != netstack.ProtoTCP {
			t.Fatalf("reverse protocol = %#x, want TCP", header.proto)
		}
		if got := net.IP(header.id.LocalAddress.AsSlice()); !got.Equal(net.IPv4(127, 0, 0, 1)) {
			t.Fatalf("reverse local address = %s, want 127.0.0.1", got)
		}
		if header.id.LocalPort != originalID.LocalPort || header.id.RemoteAddress != originalID.RemoteAddress || header.id.RemotePort != originalID.RemotePort {
			t.Fatalf("reverse ID = %#v, original = %#v", header.id, originalID)
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("target did not receive a reverse stream")
	}
}

func TestPeerSessionReverseUDPPreservesDatagrams(t *testing.T) {
	_, port := startUDPEcho(t)
	targetClient, targetServer := newTestYamuxPair(t)
	headers, _ := acceptOneReverseFlow(t, targetClient)
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	record := registerTargetRecord(t, registry, targetServer, "198.18.0.2")
	initiator := newPeerSessionFixture(t, context.Background(), registry, "initiator-session")

	stream, err := initiator.client.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if err := netstack.WriteProxyInfo(stream, netstack.ProtoUDP, testFlowID(record.address, port)); err != nil {
		t.Fatal(err)
	}
	payload := []byte("one UDP datagram")
	if err := netstack.WriteDatagram(stream, payload); err != nil {
		t.Fatal(err)
	}
	if err := stream.SetReadDeadline(time.Now().Add(sessionTestTimeout)); err != nil {
		t.Fatal(err)
	}
	response, err := netstack.ReadDatagram(stream)
	if err != nil {
		t.Fatal(err)
	}
	if string(response) != string(payload) {
		t.Fatalf("UDP response = %q, want %q", response, payload)
	}

	select {
	case header := <-headers:
		if header.err != nil {
			t.Fatal(header.err)
		}
		if header.proto != netstack.ProtoUDP {
			t.Fatalf("reverse protocol = %#x, want UDP", header.proto)
		}
		if got := net.IP(header.id.LocalAddress.AsSlice()); !got.Equal(net.IPv4(127, 0, 0, 1)) || header.id.LocalPort != uint16(port) {
			t.Fatalf("reverse UDP target = %s:%d, want 127.0.0.1:%d", got, header.id.LocalPort, port)
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("target did not receive a UDP reverse stream")
	}
}

func TestPeerSessionUnregisteredPoolAddressDoesNotFallBack(t *testing.T) {
	pool, err := newAddressPool("127.0.0.1/32")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	registry := newPeerRegistry(context.Background(), pool)
	t.Cleanup(func() { _ = registry.Close() })
	fixture := newPeerSessionFixture(t, context.Background(), registry, "initiator-session")

	stream, err := fixture.client.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if err := netstack.WriteProxyInfo(stream, netstack.ProtoTCP, testFlowID("127.0.0.1", port)); err != nil {
		t.Fatal(err)
	}
	if err := stream.SetReadDeadline(time.Now().Add(sessionTestTimeout)); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Read(make([]byte, 1)); err == nil {
		t.Fatal("unregistered pool flow remained open")
	}
	if err := listener.(*net.TCPListener).SetDeadline(time.Now().Add(150 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	conn, err := listener.Accept()
	if err == nil {
		_ = conn.Close()
		t.Fatal("unregistered pool flow reached the ordinary egress listener")
	}
	if netErr, ok := err.(net.Error); !ok || !netErr.Timeout() {
		t.Fatalf("listener Accept = %v, want timeout (no egress)", err)
	}
}

func TestPeerRelayDisconnectedTargetClosesInitiator(t *testing.T) {
	_, targetServer := newTestYamuxPair(t)
	if err := targetServer.Close(); err != nil {
		t.Fatal(err)
	}
	initiator, initiatorPeer := net.Pipe()
	defer initiatorPeer.Close()
	relay := newPeerRelay(context.Background(), initiator, testFlowID("198.18.0.2", 8080), peerRecord{
		sessionID: "target-session",
		address:   "198.18.0.2",
		session:   targetServer,
	})
	waitPeerRelayDone(t, relay)
	_ = initiatorPeer.SetReadDeadline(time.Now().Add(sessionTestTimeout))
	if _, err := initiatorPeer.Read(make([]byte, 1)); err == nil {
		t.Fatal("initiator remained open after target Open failed")
	}
	if err := relay.Close(); err != nil {
		t.Fatalf("Close = %v", err)
	}
}

// blockedWriteConn lets registration complete, then makes the next target Open
// block until the relay timeout closes the target session.
type blockedWriteConn struct {
	net.Conn
	block      chan struct{}
	closed     chan struct{}
	blockOnce  sync.Once
	startOnce  sync.Once
	closeOnce  sync.Once
	blockStart chan struct{}
}

func newBlockedWriteConn(conn net.Conn) *blockedWriteConn {
	return &blockedWriteConn{Conn: conn, block: make(chan struct{}), closed: make(chan struct{}), blockStart: make(chan struct{})}
}

func (c *blockedWriteConn) blockWrites() { c.blockOnce.Do(func() { close(c.block) }) }

func (c *blockedWriteConn) Write(p []byte) (int, error) {
	select {
	case <-c.block:
		c.startOnce.Do(func() { close(c.blockStart) })
		<-c.closed
		return 0, net.ErrClosed
	default:
		return c.Conn.Write(p)
	}
}

func (c *blockedWriteConn) Close() error {
	c.closeOnce.Do(func() { close(c.closed) })
	return c.Conn.Close()
}

func TestPeerRelayOpenTimeoutClosesAndRevokesTarget(t *testing.T) {
	oldTimeout := reverseOperationTimeout
	reverseOperationTimeout = 75 * time.Millisecond
	t.Cleanup(func() { reverseOperationTimeout = oldTimeout })

	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	clientConn, serverConn := net.Pipe()
	client := newTestYamuxClient(t, clientConn)
	blocked := newBlockedWriteConn(serverConn)
	target := newPeerSession(context.Background(), "target-session", blocked, registry)
	t.Cleanup(func() {
		_ = target.Close()
		_ = client.Close()
		_ = clientConn.Close()
	})
	registerTestClient(t, client, "target-client", "198.18.0.2")
	record, ok := registry.Lookup("198.18.0.2")
	if !ok {
		t.Fatal("target record missing")
	}
	blocked.blockWrites()

	initiator, initiatorPeer := net.Pipe()
	defer initiatorPeer.Close()
	relay := newPeerRelay(context.Background(), initiator, testFlowID(record.address, 8080), record)
	t.Cleanup(func() { _ = relay.Close() })
	select {
	case <-blocked.blockStart:
	case <-time.After(sessionTestTimeout):
		t.Fatal("target Open did not block in the transport write")
	}
	waitPeerRelayDone(t, relay)
	waitPeerSessionDone(t, target)
	if !record.session.IsClosed() {
		t.Fatal("Open timeout did not close the dead target session")
	}
	if revoked := nextRegistryRevocation(t, registry); revoked != "target-session" {
		t.Fatalf("revoked session = %q, want target-session", revoked)
	}
	_ = initiatorPeer.SetReadDeadline(time.Now().Add(sessionTestTimeout))
	if _, err := initiatorPeer.Read(make([]byte, 1)); err == nil {
		t.Fatal("Open timeout left the initiator open")
	}
}

type firstCloseErrorConn struct {
	net.Conn
	mu  sync.Mutex
	err error
}

func (c *firstCloseErrorConn) Close() error {
	c.mu.Lock()
	err := c.err
	c.err = nil
	c.mu.Unlock()
	return errors.Join(c.Conn.Close(), err)
}

func TestPeerSessionRejectsRelayWhoseTargetWasRevokedBeforeAdmission(t *testing.T) {
	_, port := startTCPEcho(t, "127.0.0.1:0")
	targetClient, targetServer := newTestYamuxPair(t)
	headers, _ := acceptOneReverseFlow(t, targetClient)
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	record := registerTargetRecord(t, registry, targetServer, "198.18.0.2")
	fixture := newPeerSessionFixture(t, context.Background(), registry, "initiator-session")
	initiator, initiatorPeer := net.Pipe()
	defer initiatorPeer.Close()
	relay := newPeerRelay(context.Background(), initiator, testFlowID(record.address, port), record)
	t.Cleanup(func() { _ = relay.Close() })
	select {
	case header := <-headers:
		if header.err != nil {
			t.Fatal(header.err)
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("reverse stream was not established")
	}

	if err := registry.Unregister(record.sessionID); err != nil {
		t.Fatal(err)
	}
	fixture.peer.starts <- peerRelayStart{relay: relay}
	waitPeerRelayDone(t, relay)
}

func assertPeerRelayPanic(t *testing.T, relay *peerRelay, message string) {
	t.Helper()
	waitPeerRelayDone(t, relay)
	var panicErr *lifecycle.PanicError
	if err := relay.Close(); !errors.As(err, &panicErr) {
		t.Fatalf("Close error = %v, want *lifecycle.PanicError", err)
	} else if !strings.Contains(panicErr.Error(), message) {
		t.Fatalf("panic error = %v, want %q", panicErr, message)
	}
}

func TestPeerRelayOpenWorkerPanicIsReturned(t *testing.T) {
	_, targetServer := newTestYamuxPair(t)
	initiator, initiatorPeer := net.Pipe()
	defer initiatorPeer.Close()
	relay := newPeerRelayWithOperations(context.Background(), initiator, netstack.ProtoTCP,
		testFlowID("198.18.0.2", 8080), peerRecord{sessionID: "target-session", session: targetServer}, "",
		peerRelayOperations{open: func() (net.Conn, error) { panic("open worker boom") }})
	assertPeerRelayPanic(t, relay, "open worker boom")
}

func TestPeerRelayPipeWorkerPanicIsReturned(t *testing.T) {
	_, port := startTCPEcho(t, "127.0.0.1:0")
	targetClient, targetServer := newTestYamuxPair(t)
	acceptOneReverseFlow(t, targetClient)
	initiator, initiatorPeer := net.Pipe()
	defer initiatorPeer.Close()
	relay := newPeerRelayWithOperations(context.Background(), initiator, netstack.ProtoTCP,
		testFlowID("198.18.0.2", port), peerRecord{sessionID: "target-session", session: targetServer}, "",
		peerRelayOperations{pipe: func(net.Conn, net.Conn) error { panic("pipe worker boom") }})
	assertPeerRelayPanic(t, relay, "pipe worker boom")
}

func TestPeerRelayCloseReturnsInitiatorCloseError(t *testing.T) {
	_, port := startTCPEcho(t, "127.0.0.1:0")
	targetClient, targetServer := newTestYamuxPair(t)
	headers, _ := acceptOneReverseFlow(t, targetClient)
	initiator, initiatorPeer := net.Pipe()
	defer initiatorPeer.Close()
	closeErr := errors.New("initiator close failure")
	wrapped := &firstCloseErrorConn{Conn: initiator, err: closeErr}
	relay := newPeerRelay(context.Background(), wrapped, testFlowID("198.18.0.2", port), peerRecord{
		sessionID: "target-session", session: targetServer,
	})
	select {
	case header := <-headers:
		if header.err != nil {
			t.Fatal(header.err)
		}
	case <-time.After(sessionTestTimeout):
		t.Fatal("reverse stream was not established")
	}
	if err := relay.Close(); !errors.Is(err, closeErr) {
		t.Fatalf("Close error = %v, want initiator close failure", err)
	}
}

func TestPeerRelayMatchesInitiatorOrTarget(t *testing.T) {
	relay := &peerRelay{initiatorID: "initiator", target: peerRecord{sessionID: "target"}}
	for _, sessionID := range []string{"initiator", "target"} {
		if !relay.matches(sessionID) {
			t.Errorf("relay did not match %q", sessionID)
		}
	}
	if relay.matches("other") {
		t.Fatal("relay matched an unrelated session")
	}
}

func TestPeerSessionRejectsMalformedControlWithoutStoppingOrdinaryFlows(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	fixture := newPeerSessionFixture(t, context.Background(), registry, "session-1")
	control, err := fixture.client.Open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := control.Write([]byte{peer.ProtoControl, 0, 2, '{', '}'}); err != nil {
		t.Fatal(err)
	}
	var response RegisterResponse
	_ = control.SetReadDeadline(time.Now().Add(sessionTestTimeout))
	if err := peer.ReadControlMessage(control, &response); err != nil {
		t.Fatal(err)
	}
	_ = control.Close()
	if response.Error == nil || response.Error.Code != "invalid_request" {
		t.Fatalf("malformed control response = %#v", response)
	}

	_, port := startTCPEcho(t, "127.0.0.1:0")
	stream, err := fixture.client.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if err := netstack.WriteProxyInfo(stream, netstack.ProtoTCP, testFlowID("127.0.0.1", port)); err != nil {
		t.Fatal(err)
	}
	message := []byte("ordinary flow still works")
	if _, err := stream.Write(message); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(message))
	_ = stream.SetReadDeadline(time.Now().Add(sessionTestTimeout))
	if _, err := io.ReadFull(stream, got); err != nil {
		t.Fatal(err)
	}
	if string(got) != string(message) {
		t.Fatalf("ordinary response = %q, want %q", got, message)
	}
}

func TestPeerSessionUnknownProtocolClosesOnlyThatStream(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	fixture := newPeerSessionFixture(t, context.Background(), registry, "session-1")
	stream, err := fixture.client.Open()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Write([]byte{0xff}); err != nil {
		t.Fatal(err)
	}
	_ = stream.SetReadDeadline(time.Now().Add(sessionTestTimeout))
	if _, err := stream.Read(make([]byte, 1)); err == nil {
		t.Fatal("unknown protocol stream remained open")
	}
	if fixture.client.IsClosed() {
		t.Fatal("unknown protocol closed the whole yamux session")
	}
}
