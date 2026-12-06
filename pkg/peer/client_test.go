package peer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	"go.uber.org/goleak"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/netstack"
)

const peerClientTestTimeout = 2 * time.Second

type peerClientFixture struct {
	client        *Client
	clientSession *yamux.Session
	serverSession *yamux.Session
	requests      chan RegisterRequest
	statuses      chan Status
	controls      chan net.Conn
	serverErrors  chan error
	serverDone    chan struct{}
}

func newPeerClientFixture(t *testing.T, options Options, respond func(RegisterRequest) *RegisterResponse) *peerClientFixture {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	newSession := func(conn net.Conn, server bool) *yamux.Session {
		cfg := yamux.DefaultConfig()
		cfg.EnableKeepAlive = false
		cfg.StreamCloseTimeout = 0
		cfg.ConnectionWriteTimeout = peerClientTestTimeout
		var session *yamux.Session
		var err error
		if server {
			session, err = yamux.Server(conn, cfg)
		} else {
			session, err = yamux.Client(conn, cfg)
		}
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	fixture := &peerClientFixture{
		clientSession: newSession(clientConn, false),
		serverSession: newSession(serverConn, true),
		requests:      make(chan RegisterRequest, 1),
		statuses:      make(chan Status, 4),
		controls:      make(chan net.Conn, 1),
		serverErrors:  make(chan error, 1),
		serverDone:    make(chan struct{}),
	}
	options.OnUpdate = func(status Status) { fixture.statuses <- status }
	fixture.client = newClient(context.Background(), fixture.clientSession, options)

	go func() {
		defer close(fixture.serverDone)
		stream, err := fixture.serverSession.Accept()
		if err != nil {
			fixture.serverErrors <- err
			return
		}
		defer stream.Close()
		var protocol [1]byte
		if _, err := io.ReadFull(stream, protocol[:]); err != nil {
			fixture.serverErrors <- err
			return
		}
		if protocol[0] != ProtoControl {
			fixture.serverErrors <- errors.New("first stream is not a control stream")
			return
		}
		var request RegisterRequest
		if err := ReadControlMessage(stream, &request); err != nil {
			fixture.serverErrors <- err
			return
		}
		fixture.requests <- request
		response := respond(request)
		if response == nil {
			// Withhold the response until the client times out and closes control.
			_, _ = io.Copy(io.Discard, stream)
			return
		}
		if err := WriteControlMessage(stream, response); err != nil {
			fixture.serverErrors <- err
			return
		}
		if response.Error == nil {
			// A successful registration control stream remains open for snapshots.
			fixture.controls <- stream
			_, _ = io.Copy(io.Discard, stream)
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
			t.Error("fake registration server did not exit")
		}
	})
	return fixture
}

func successfulRegistration(RegisterRequest) *RegisterResponse {
	return &RegisterResponse{
		Version: ControlProtocolVersion, VirtualAddress: "198.18.0.23", PeerAddressPool: "198.18.0.0/16",
	}
}

func waitPeerStatus(t *testing.T, fixture *peerClientFixture) Status {
	t.Helper()
	select {
	case status := <-fixture.statuses:
		return status
	case err := <-fixture.serverErrors:
		t.Fatalf("fake registration server: %v", err)
	case <-time.After(peerClientTestTimeout):
		t.Fatal("timed out waiting for registration status")
	}
	return Status{}
}

func assertOnePeerStatus(t *testing.T, fixture *peerClientFixture) {
	t.Helper()
	select {
	case status := <-fixture.statuses:
		t.Fatalf("unexpected extra status update: %+v", status)
	case err := <-fixture.serverErrors:
		t.Fatalf("fake registration server: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
}

func waitPeerControl(t *testing.T, fixture *peerClientFixture) net.Conn {
	t.Helper()
	select {
	case control := <-fixture.controls:
		return control
	case err := <-fixture.serverErrors:
		t.Fatalf("fake registration server: %v", err)
	case <-time.After(peerClientTestTimeout):
		t.Fatal("timed out waiting for registration control stream")
	}
	return nil
}

func waitPeerClientDone(t *testing.T, client *Client) {
	t.Helper()
	select {
	case <-client.Done():
	case <-time.After(peerClientTestTimeout):
		t.Fatal("timed out waiting for peer client shutdown")
	}
}

func installPeerClientRouteRecorder(t *testing.T, device string) *routeRecorder {
	t.Helper()
	recorder := &routeRecorder{calls: make(chan string, 128)}
	oldAdd, oldDelete := addPeerHostRoute, deletePeerHostRoute
	addPeerHostRoute = func(gotDevice string, address net.IP) (bool, error) {
		if gotDevice != device {
			t.Errorf("add device = %q, want %q", gotDevice, device)
		}
		return recorder.add(address)
	}
	deletePeerHostRoute = func(gotDevice string, address net.IP) error {
		if gotDevice != device {
			t.Errorf("delete device = %q, want %q", gotDevice, device)
		}
		return recorder.delete(address)
	}
	t.Cleanup(func() { addPeerHostRoute, deletePeerHostRoute = oldAdd, oldDelete })
	return recorder
}

func assertNoPeerRouteCall(t *testing.T, recorder *routeRecorder) {
	t.Helper()
	select {
	case call := <-recorder.calls:
		t.Fatalf("unexpected route operation %q", call)
	case <-time.After(30 * time.Millisecond):
	}
}

func TestPeerClientShareFalseSubscribesWithoutReverseHost(t *testing.T) {
	recorder := installPeerClientRouteRecorder(t, "no-route-device")
	fixture := newPeerClientFixture(t, Options{
		Enabled: false, ClientID: "client-1", RouteDevice: "",
	}, func(RegisterRequest) *RegisterResponse {
		return &RegisterResponse{Version: ControlProtocolVersion}
	})

	status := waitPeerStatus(t, fixture)
	if status.Err != nil || status.Address != "" {
		t.Fatalf("outbound-only registration status = %+v, want success without allocation", status)
	}
	request := <-fixture.requests
	if request.Share || request.PreferredAddress != "" {
		t.Fatalf("outbound-only request = %+v, want share=false and no preferred address", request)
	}
	control := waitPeerControl(t, fixture)
	if err := WriteControlMessage(control, PeerSnapshot{
		Version: ControlProtocolVersion, Revision: 1, Addresses: []string{"198.18.0.2"}, Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	assertNoPeerRouteCall(t, recorder)

	reverse, err := fixture.serverSession.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer reverse.Close()
	if err := reverse.SetDeadline(time.Now().Add(75 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := netstack.WriteProxyInfo(reverse, netstack.ProtoTCP, reverseTestID("127.0.0.1", 80)); err != nil {
		t.Fatal(err)
	}
	var one [1]byte
	if _, err := reverse.Read(one[:]); err == nil {
		t.Fatal("outbound-only client accepted a reverse flow")
	} else if netErr, ok := err.(net.Error); !ok || !netErr.Timeout() {
		t.Fatalf("outbound-only reverse read = %v, want timeout with no ReverseHost", err)
	}

	_ = control.Close()
	waitPeerClientDone(t, fixture.client)
}

func TestPeerClientSubscriptionAppliesOnlyCompleteSnapshots(t *testing.T) {
	const device = "tun-subscription"
	recorder := installPeerClientRouteRecorder(t, device)
	fixture := newPeerClientFixture(t, Options{
		Enabled: true, ClientID: "client-1", RouteDevice: device,
	}, successfulRegistration)
	if status := waitPeerStatus(t, fixture); status.Err != nil {
		t.Fatal(status.Err)
	}
	control := waitPeerControl(t, fixture)
	if err := WriteControlMessage(control, PeerSnapshot{
		Version: ControlProtocolVersion, Revision: 7, Addresses: []string{"198.18.0.2"}, Complete: false,
	}); err != nil {
		t.Fatal(err)
	}
	assertNoPeerRouteCall(t, recorder)

	if err := WriteControlMessage(control, PeerSnapshot{
		Version: ControlProtocolVersion, Revision: 7,
		Addresses: []string{"198.18.0.23", "198.18.0.3"}, Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	recorder.nextCall(t, "add 198.18.0.2")
	recorder.nextCall(t, "add 198.18.0.3")
	assertNoPeerRouteCall(t, recorder) // The registered own address is excluded.
}

func TestPeerClientMalformedOrInterruptedSubscriptionClearsRoutes(t *testing.T) {
	for _, test := range []struct {
		name      string
		interrupt func(net.Conn) error
	}{
		{name: "malformed", interrupt: func(control net.Conn) error {
			return WriteControlMessage(control, PeerSnapshot{
				Version: ControlProtocolVersion, Revision: 8,
				Addresses: []string{"not-an-ip"}, Complete: true,
			})
		}},
		{name: "interrupted", interrupt: func(control net.Conn) error { return control.Close() }},
	} {
		t.Run(test.name, func(t *testing.T) {
			const device = "tun-clear"
			recorder := installPeerClientRouteRecorder(t, device)
			fixture := newPeerClientFixture(t, Options{
				Enabled: true, ClientID: "client-1", RouteDevice: device,
			}, successfulRegistration)
			if status := waitPeerStatus(t, fixture); status.Err != nil {
				t.Fatal(status.Err)
			}
			control := waitPeerControl(t, fixture)
			if err := WriteControlMessage(control, PeerSnapshot{
				Version: ControlProtocolVersion, Revision: 7,
				Addresses: []string{"198.18.0.2"}, Complete: true,
			}); err != nil {
				t.Fatal(err)
			}
			recorder.nextCall(t, "add 198.18.0.2")

			if err := test.interrupt(control); err != nil {
				t.Fatal(err)
			}
			recorder.nextCall(t, "delete 198.18.0.2")
			waitPeerClientDone(t, fixture.client)
			if err := fixture.client.Wait(); !errors.Is(err, ErrPeerSubscription) {
				t.Fatalf("Wait = %v, want ErrPeerSubscription", err)
			}
			if fixture.clientSession.IsClosed() {
				t.Fatal("control-only interruption closed the underlying yamux session")
			}

			// The normal outer reconnect creates a fresh session and registration.
			// Its first complete snapshot must rebuild routes without old revisions.
			recovered := newPeerClientFixture(t, Options{
				Enabled: true, ClientID: "client-1", RouteDevice: device,
			}, successfulRegistration)
			if status := waitPeerStatus(t, recovered); status.Err != nil {
				t.Fatalf("fresh registration: %v", status.Err)
			}
			recoveredControl := waitPeerControl(t, recovered)
			if err := WriteControlMessage(recoveredControl, PeerSnapshot{
				Version: ControlProtocolVersion, Revision: 1,
				Addresses: []string{"198.18.0.3"}, Complete: true,
			}); err != nil {
				t.Fatal(err)
			}
			recorder.nextCall(t, "add 198.18.0.3")
			if err := recovered.client.Close(); err != nil {
				t.Fatalf("recovered client Close: %v", err)
			}
		})
	}
}

func TestPeerClientRoutePanicIsTerminal(t *testing.T) {
	for _, operation := range []string{"add", "delete"} {
		t.Run(operation, func(t *testing.T) {
			const device = "tun-panic"
			recorder := installPeerClientRouteRecorder(t, device)
			fixture := newPeerClientFixture(t, Options{
				Enabled: true, ClientID: "client-1", RouteDevice: device,
			}, successfulRegistration)
			if status := waitPeerStatus(t, fixture); status.Err != nil {
				t.Fatal(status.Err)
			}
			control := waitPeerControl(t, fixture)
			want := "route " + operation + " boom"
			if operation == "add" {
				addPeerHostRoute = func(string, net.IP) (bool, error) { panic(want) }
			}
			if err := WriteControlMessage(control, PeerSnapshot{
				Version: ControlProtocolVersion, Revision: 7,
				Addresses: []string{"198.18.0.2"}, Complete: true,
			}); err != nil {
				t.Fatal(err)
			}
			if operation == "delete" {
				recorder.nextCall(t, "add 198.18.0.2")
				deletePeerHostRoute = func(string, net.IP) error { panic(want) }
				if err := WriteControlMessage(control, PeerSnapshot{
					Version: ControlProtocolVersion, Revision: 8,
					Addresses: []string{}, Complete: true,
				}); err != nil {
					t.Fatal(err)
				}
			}
			waitPeerClientDone(t, fixture.client)
			var panicErr *lifecycle.PanicError
			if err := fixture.client.Wait(); !errors.As(err, &panicErr) || panicErr.Value != want || panicErr.Worker != "peer-route-manager" {
				t.Fatalf("Wait = %v, want peer-route-manager %s panic", err, operation)
			}
		})
	}
}

func TestPeerClientCloseJoinsSnapshotReaderBeforeRouteCleanup(t *testing.T) {
	const device = "tun-close"
	recorder := installPeerClientRouteRecorder(t, device)
	fixture := newPeerClientFixture(t, Options{
		Enabled: true, ClientID: "client-1", RouteDevice: device,
	}, successfulRegistration)
	if status := waitPeerStatus(t, fixture); status.Err != nil {
		t.Fatal(status.Err)
	}
	control := waitPeerControl(t, fixture)
	if err := WriteControlMessage(control, PeerSnapshot{
		Version: ControlProtocolVersion, Revision: 7,
		Addresses: []string{"198.18.0.2"}, Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	recorder.nextCall(t, "add 198.18.0.2")

	recorder.deleteStarted = make(chan string, 1)
	recorder.deleteGate = make(chan struct{})
	closed := make(chan error, 1)
	go func() { closed <- fixture.client.Close() }()
	select {
	case address := <-recorder.deleteStarted:
		if address != "198.18.0.2" {
			t.Fatalf("cleanup address = %q, want 198.18.0.2", address)
		}
	case <-time.After(peerClientTestTimeout):
		t.Fatal("Close did not unblock the snapshot reader")
	}
	select {
	case err := <-closed:
		t.Fatalf("Close returned before route cleanup finished: %v", err)
	default:
	}
	close(recorder.deleteGate)
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(peerClientTestTimeout):
		t.Fatal("Close did not join the reader and route manager")
	}
	_, deleted, _ := recorder.snapshot()
	if len(deleted) != 1 || deleted[0] != "198.18.0.2" {
		t.Fatalf("Close route deletions = %v, want exactly one owned route", deleted)
	}
}

func TestPeerClientRegistrationSuccess(t *testing.T) {
	fixture := newPeerClientFixture(t, Options{
		Enabled: true, ClientID: "client-1", DisplayName: "laptop", PreferredAddress: "198.18.0.23",
	}, successfulRegistration)

	status := waitPeerStatus(t, fixture)
	if status.Err != nil || status.Address != "198.18.0.23" || status.Pool != "198.18.0.0/16" {
		t.Fatalf("status = %+v, want successful assignment", status)
	}
	request := <-fixture.requests
	if request.Version != ControlProtocolVersion || request.ClientID != "client-1" || request.DisplayName != "laptop" || request.PreferredAddress != "198.18.0.23" || !request.Share {
		t.Fatalf("registration request = %+v", request)
	}
	assertOnePeerStatus(t, fixture)
	if err := fixture.client.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if fixture.clientSession.IsClosed() {
		t.Fatal("peer client closed the Engine-owned yamux session")
	}
}

func TestPeerClientRegistrationErrorResponse(t *testing.T) {
	for _, code := range []string{"invalid_request", "duplicate_client"} {
		t.Run(code, func(t *testing.T) {
			peerErr := &PeerError{Code: code, Message: "registration rejected"}
			fixture := newPeerClientFixture(t, Options{Enabled: true, ClientID: "client-1"}, func(RegisterRequest) *RegisterResponse {
				return &RegisterResponse{Version: ControlProtocolVersion, Error: peerErr}
			})
			status := waitPeerStatus(t, fixture)
			var got *PeerError
			if !errors.As(status.Err, &got) || got.Code != code || got.Message != peerErr.Message {
				t.Fatalf("status error = %v, want %s PeerError", status.Err, code)
			}
			if status.Address != "" || status.Pool != "" {
				t.Fatalf("failed registration returned assignment: %+v", status)
			}
			assertOnePeerStatus(t, fixture)
			if fixture.clientSession.IsClosed() {
				t.Fatal("registration error closed the ordinary VPN session")
			}
		})
	}
}

func TestPeerClientRegistrationTimeout(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	if registrationTimeout != 10*time.Second {
		t.Fatalf("registration timeout = %v, want 10s", registrationTimeout)
	}
	oldTimeout := registrationTimeout
	registrationTimeout = 25 * time.Millisecond
	t.Cleanup(func() { registrationTimeout = oldTimeout })
	fixture := newPeerClientFixture(t, Options{Enabled: true, ClientID: "client-1"}, func(RegisterRequest) *RegisterResponse {
		return nil
	})

	started := time.Now()
	status := waitPeerStatus(t, fixture)
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("injected registration timeout took %v", elapsed)
	}
	var got *PeerError
	if !errors.As(status.Err, &got) || got.Code != "registration_timeout" {
		t.Fatalf("timeout status error = %v, want registration_timeout", status.Err)
	}
	assertOnePeerStatus(t, fixture)
	if fixture.clientSession.IsClosed() {
		t.Fatal("registration timeout closed the ordinary VPN session")
	}
}

func TestPeerClientRegistrationValidationError(t *testing.T) {
	fixture := newPeerClientFixture(t, Options{Enabled: true, ClientID: ""}, successfulRegistration)
	status := waitPeerStatus(t, fixture)
	if status.Err == nil {
		t.Fatal("invalid registration unexpectedly succeeded")
	}
	select {
	case request := <-fixture.requests:
		t.Fatalf("invalid request was sent: %+v", request)
	default:
	}
	assertOnePeerStatus(t, fixture)
	if fixture.clientSession.IsClosed() {
		t.Fatal("validation error closed the ordinary VPN session")
	}
}

func reverseTestID(address string, port int) stack.TransportEndpointID {
	localAddress := net.ParseIP(address)
	if ipv4 := localAddress.To4(); ipv4 != nil {
		localAddress = ipv4
	}
	return stack.TransportEndpointID{
		LocalAddress:  tcpip.AddrFromSlice(localAddress),
		LocalPort:     uint16(port),
		RemoteAddress: tcpip.AddrFromSlice(net.ParseIP("192.0.2.10").To4()),
		RemotePort:    4567,
	}
}

func startPeerTCPEcho(t *testing.T) (int, <-chan struct{}) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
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
		case <-time.After(peerClientTestTimeout):
			t.Error("TCP echo worker did not exit")
		}
	})
	return listener.Addr().(*net.TCPAddr).Port, done
}

func startPeerUDPEcho(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		buffer := make([]byte, netstack.MaxDatagram)
		n, address, err := conn.ReadFromUDP(buffer)
		if err == nil {
			_, _ = conn.WriteToUDP(buffer[:n], address)
		}
	}()
	t.Cleanup(func() {
		_ = conn.Close()
		select {
		case <-done:
		case <-time.After(peerClientTestTimeout):
			t.Error("UDP echo worker did not exit")
		}
	})
	return conn.LocalAddr().(*net.UDPAddr).Port
}

func TestReverseHostTCP(t *testing.T) {
	fixture := newPeerClientFixture(t, Options{Enabled: true, ClientID: "client-1"}, successfulRegistration)
	if status := waitPeerStatus(t, fixture); status.Err != nil {
		t.Fatal(status.Err)
	}
	port, _ := startPeerTCPEcho(t)
	stream, err := fixture.serverSession.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if err := stream.SetDeadline(time.Now().Add(peerClientTestTimeout)); err != nil {
		t.Fatal(err)
	}
	if err := netstack.WriteProxyInfo(stream, netstack.ProtoTCP, reverseTestID("127.0.0.1", port)); err != nil {
		t.Fatal(err)
	}
	payload := []byte("reverse tcp")
	if _, err := stream.Write(payload); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(stream, got); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("echo = %q, want %q", got, payload)
	}
}

func TestReverseHostUDP(t *testing.T) {
	fixture := newPeerClientFixture(t, Options{Enabled: true, ClientID: "client-1"}, successfulRegistration)
	if status := waitPeerStatus(t, fixture); status.Err != nil {
		t.Fatal(status.Err)
	}
	port := startPeerUDPEcho(t)
	stream, err := fixture.serverSession.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if err := stream.SetDeadline(time.Now().Add(peerClientTestTimeout)); err != nil {
		t.Fatal(err)
	}
	if err := netstack.WriteProxyInfo(stream, netstack.ProtoUDP, reverseTestID("127.0.0.1", port)); err != nil {
		t.Fatal(err)
	}
	payload := []byte("reverse udp")
	if err := netstack.WriteDatagram(stream, payload); err != nil {
		t.Fatal(err)
	}
	got, err := netstack.ReadDatagram(stream)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("echo = %q, want %q", got, payload)
	}
}

func TestReverseHostRejectsTargetsWithoutDialing(t *testing.T) {
	fixture := newPeerClientFixture(t, Options{Enabled: true, ClientID: "client-1"}, successfulRegistration)
	if status := waitPeerStatus(t, fixture); status.Err != nil {
		t.Fatal(status.Err)
	}
	tests := []struct {
		name  string
		proto byte
		id    stack.TransportEndpointID
	}{
		{name: "other IPv4 loopback", proto: netstack.ProtoTCP, id: reverseTestID("127.0.0.2", 8080)},
		{name: "LAN address", proto: netstack.ProtoTCP, id: reverseTestID("192.168.1.20", 8080)},
		{name: "IPv6 loopback", proto: netstack.ProtoTCP, id: reverseTestID("::1", 8080)},
		{name: "zero port", proto: netstack.ProtoUDP, id: reverseTestID("127.0.0.1", 0)},
		{name: "unknown protocol", proto: 0x7f, id: reverseTestID("127.0.0.1", 8080)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if err := allowReverseTarget(test.proto, test.id); err == nil {
				t.Fatal("reverse target policy accepted a forbidden target")
			}
			stream, err := fixture.serverSession.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			if err := stream.SetDeadline(time.Now().Add(peerClientTestTimeout)); err != nil {
				t.Fatal(err)
			}
			if test.proto == netstack.ProtoTCP || test.proto == netstack.ProtoUDP {
				err = netstack.WriteProxyInfo(stream, test.proto, test.id)
			} else {
				_, err = stream.Write([]byte{test.proto})
			}
			if err != nil {
				t.Fatal(err)
			}
			var one [1]byte
			if _, err := stream.Read(one[:]); err == nil {
				t.Fatal("forbidden reverse stream remained open")
			}
		})
	}
}

func TestPeerClientCloseJoinsWorkersAndPreservesSession(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	fixture := newPeerClientFixture(t, Options{Enabled: true, ClientID: "client-1"}, successfulRegistration)
	if status := waitPeerStatus(t, fixture); status.Err != nil {
		t.Fatal(status.Err)
	}
	port, _ := startPeerTCPEcho(t)
	reverse, err := fixture.serverSession.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer reverse.Close()
	if err := netstack.WriteProxyInfo(reverse, netstack.ProtoTCP, reverseTestID("127.0.0.1", port)); err != nil {
		t.Fatal(err)
	}
	if _, err := reverse.Write([]byte("open flow")); err != nil {
		t.Fatal(err)
	}

	closed := make(chan error, 8)
	for range 8 {
		go func() { closed <- fixture.client.Close() }()
	}
	for range 8 {
		select {
		case err := <-closed:
			if err != nil {
				t.Fatalf("Close: %v", err)
			}
		case <-time.After(peerClientTestTimeout):
			t.Fatal("Close did not unblock Accept and join reverse workers")
		}
	}
	if fixture.clientSession.IsClosed() || fixture.serverSession.IsClosed() {
		t.Fatal("Client.Close closed the Engine-owned session")
	}
	if err := reverse.SetReadDeadline(time.Now().Add(peerClientTestTimeout)); err != nil {
		t.Fatal(err)
	}
	var one [1]byte
	for {
		// Echo bytes may already be buffered when Close completes. Drain those
		// bytes and require the terminal read error instead of assuming the first
		// read cannot return data.
		if _, err := reverse.Read(one[:]); err != nil {
			break
		}
	}

	// The same yamux session remains usable for ordinary Engine flows.
	ordinary, err := fixture.clientSession.Open()
	if err != nil {
		t.Fatalf("ordinary Open after peer Close: %v", err)
	}
	defer ordinary.Close()
	ctx, cancel := context.WithTimeout(context.Background(), peerClientTestTimeout)
	defer cancel()
	accepted, err := fixture.serverSession.AcceptStreamWithContext(ctx)
	if err != nil {
		t.Fatalf("ordinary stream was not accepted after peer Close: %v", err)
	}
	_ = accepted.Close()
}

type pendingOpenConn struct {
	net.Conn
	writeStarted chan struct{}
	done         chan struct{}
	writeOnce    sync.Once
	closeOnce    sync.Once
	closeErr     error
}

func (c *pendingOpenConn) Write([]byte) (int, error) {
	c.writeOnce.Do(func() { close(c.writeStarted) })
	<-c.done
	return 0, net.ErrClosed
}

func (c *pendingOpenConn) Close() error {
	c.closeOnce.Do(func() {
		close(c.done)
		c.closeErr = c.Conn.Close()
	})
	return c.closeErr
}

func newPendingOpenPeerClient(t *testing.T) (*Client, *yamux.Session, <-chan struct{}, chan Status) {
	t.Helper()
	left, right := net.Pipe()
	conn := &pendingOpenConn{Conn: left, writeStarted: make(chan struct{}), done: make(chan struct{})}
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = false
	cfg.StreamOpenTimeout = 0
	cfg.StreamCloseTimeout = 0
	cfg.ConnectionWriteTimeout = time.Hour
	cfg.LogOutput = io.Discard
	session, err := yamux.Client(conn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	statuses := make(chan Status, 2)
	client := newClient(context.Background(), session, Options{
		Enabled: true, ClientID: "client-1", OnUpdate: func(status Status) { statuses <- status },
	})
	t.Cleanup(func() {
		_ = client.Close()
		_ = session.Close()
		_ = right.Close()
	})
	select {
	case <-conn.writeStarted:
	case <-time.After(peerClientTestTimeout):
		t.Fatal("registration Open did not reach the controlled pending write")
	}
	return client, session, conn.done, statuses
}

func TestPeerClientCloseAfterOpenPublicationPreservesSession(t *testing.T) {
	fixture := newPeerClientFixture(t, Options{Enabled: true, ClientID: "client-1"}, func(RegisterRequest) *RegisterResponse {
		return nil // Hold the response after the server has received the request.
	})
	select {
	case <-fixture.requests:
		// Receiving the request proves the Open outcome was published and consumed.
	case err := <-fixture.serverErrors:
		t.Fatalf("fake registration server: %v", err)
	case <-time.After(peerClientTestTimeout):
		t.Fatal("registration did not publish and consume its Open outcome")
	}
	if err := fixture.client.Close(); err != nil {
		t.Fatalf("Close after Open publication: %v", err)
	}
	if fixture.clientSession.IsClosed() || fixture.serverSession.IsClosed() {
		t.Fatal("Close after Open publication closed the session")
	}

	ordinary, err := fixture.clientSession.Open()
	if err != nil {
		t.Fatalf("ordinary Open after published-Open Close: %v", err)
	}
	defer ordinary.Close()
	ctx, cancel := context.WithTimeout(context.Background(), peerClientTestTimeout)
	defer cancel()
	accepted, err := fixture.serverSession.AcceptStreamWithContext(ctx)
	if err != nil {
		t.Fatalf("session was not usable after published-Open Close: %v", err)
	}
	_ = accepted.Close()
}

func TestPeerClientCloseBeforeOpenPublicationClosesSession(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	oldHook := openOutcomePublicationHook
	t.Cleanup(func() { openOutcomePublicationHook = oldHook })
	openReturned := make(chan struct{})
	publish := make(chan struct{})
	var publishOnce sync.Once
	allowPublication := func() { publishOnce.Do(func() { close(publish) }) }
	openOutcomePublicationHook = func() {
		close(openReturned)
		<-publish
	}
	fixture := newPeerClientFixture(t, Options{Enabled: true, ClientID: "client-1"}, successfulRegistration)
	// Cleanup must release the hook before Client.Close joins the open worker.
	t.Cleanup(allowPublication)
	select {
	case <-openReturned:
		// yamux Open has returned, but the outcome is deliberately unpublished.
	case <-time.After(peerClientTestTimeout):
		t.Fatal("Open did not reach the pre-publication test point")
	}

	closed := make(chan error, 1)
	go func() { closed <- fixture.client.Close() }()
	select {
	case <-fixture.clientSession.CloseChan():
		// The cancellation branch observed no published outcome and applied the
		// approved in-flight recovery before publication was released.
	case <-time.After(200 * time.Millisecond):
		allowPublication()
		_ = fixture.clientSession.Close()
		<-closed
		t.Fatal("unpublished Open outcome did not follow in-flight cancellation")
	}
	allowPublication()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close before Open publication: %v", err)
		}
	case <-time.After(peerClientTestTimeout):
		t.Fatal("Close did not join the pre-publication Open worker")
	}
	if !fixture.clientSession.IsClosed() {
		t.Fatal("in-flight cancellation did not close the session")
	}
	select {
	case status := <-fixture.statuses:
		if status.Err == nil {
			t.Fatal("pre-publication cancellation reported successful registration")
		}
	case <-time.After(peerClientTestTimeout):
		t.Fatal("pre-publication cancellation did not emit terminal status")
	}
}

func TestPeerClientCloseDuringPendingOpenClosesSession(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	client, session, _, statuses := newPendingOpenPeerClient(t)
	closed := make(chan error, 1)
	go func() { closed <- client.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(200 * time.Millisecond):
		// Unblock the broken implementation before failing so RED has no leak.
		_ = session.Close()
		<-closed
		t.Fatal("Close remained blocked in cancellation-unaware yamux Open")
	}
	if !session.IsClosed() {
		t.Fatal("stuck Open was abandoned without closing the session for reconnect")
	}
	if _, err := session.Open(); !errors.Is(err, yamux.ErrSessionShutdown) {
		t.Fatalf("Open after stuck-Open Close = %v, want session shutdown", err)
	}
	select {
	case status := <-statuses:
		if status.Err == nil {
			t.Fatal("canceled pending Open reported successful registration")
		}
	case <-time.After(peerClientTestTimeout):
		t.Fatal("pending Open Close did not emit its terminal status")
	}
}

func TestPeerClientPendingOpenDeadlineClosesSession(t *testing.T) {
	t.Cleanup(func() { goleak.VerifyNone(t) })
	oldTimeout := registrationTimeout
	registrationTimeout = 25 * time.Millisecond
	t.Cleanup(func() { registrationTimeout = oldTimeout })
	client, session, _, statuses := newPendingOpenPeerClient(t)
	select {
	case status := <-statuses:
		var peerErr *PeerError
		if !errors.As(status.Err, &peerErr) || peerErr.Code != "registration_timeout" {
			t.Fatalf("pending Open status = %+v, want registration_timeout", status)
		}
	case <-time.After(200 * time.Millisecond):
		_ = session.Close()
		_ = client.Close()
		t.Fatal("registration deadline did not interrupt pending yamux Open")
	}
	if !session.IsClosed() {
		t.Fatal("pending Open deadline did not close the session for reconnect")
	}
	if err := client.Close(); err != nil {
		t.Fatalf("Close after pending Open timeout: %v", err)
	}
}

type closeSentinelConn struct {
	err   error
	calls atomic.Int32
}

func (c *closeSentinelConn) Read([]byte) (int, error)         { return 0, io.EOF }
func (c *closeSentinelConn) Write(p []byte) (int, error)      { return len(p), nil }
func (c *closeSentinelConn) Close() error                     { c.calls.Add(1); return c.err }
func (c *closeSentinelConn) LocalAddr() net.Addr              { return &net.IPAddr{} }
func (c *closeSentinelConn) RemoteAddr() net.Addr             { return &net.IPAddr{} }
func (c *closeSentinelConn) SetDeadline(time.Time) error      { return nil }
func (c *closeSentinelConn) SetReadDeadline(time.Time) error  { return nil }
func (c *closeSentinelConn) SetWriteDeadline(time.Time) error { return nil }

func TestPeerClientAutomaticCleanupErrorSurvivesClose(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseUpdate := func() { releaseOnce.Do(func() { close(release) }) }
	client := newClient(context.Background(), nil, Options{Enabled: true, OnUpdate: func(Status) {
		close(entered)
		<-release
	}})
	t.Cleanup(func() {
		releaseUpdate()
		_ = client.Close()
	})
	select {
	case <-entered:
	case <-time.After(peerClientTestTimeout):
		t.Fatal("client did not reach the controlled automatic-cleanup point")
	}
	sentinel := errors.New("automatic stream close sentinel")
	stream := &closeSentinelConn{err: sentinel}
	if !client.addStream(stream) {
		t.Fatal("stream was not admitted before automatic cleanup")
	}
	releaseUpdate()
	<-client.actor.Done() // Automatic deferred cleanup has completed before Close.
	if got := stream.calls.Load(); got != 1 {
		t.Fatalf("automatic stream Close calls = %d, want 1", got)
	}

	results := make(chan error, 8)
	for range 8 {
		go func() { results <- client.Close() }()
	}
	for range 8 {
		if err := <-results; !errors.Is(err, sentinel) {
			t.Fatalf("Close after automatic cleanup = %v, want sentinel", err)
		}
	}
	if got := stream.calls.Load(); got != 1 {
		t.Fatalf("stream Close calls after repeated Close = %d, want 1", got)
	}
}
