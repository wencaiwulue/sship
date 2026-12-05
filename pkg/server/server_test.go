package server

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/netstack"
)

func availableServerAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return address
}

func startTestServer(t *testing.T, cfg *config.ServerConfig) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() { errCh <- Serve(ctx, cfg) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-errCh:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("Serve cleanup returned %v", err)
			}
		case <-time.After(sessionTestTimeout):
			t.Error("Serve did not stop during cleanup")
		}
	})
	return cancel, errCh
}

func dialTestServer(t *testing.T, address string, serveErrors <-chan error) *yamux.Session {
	t.Helper()
	deadline := time.Now().Add(sessionTestTimeout)
	var conn net.Conn
	for {
		var err error
		conn, err = net.DialTimeout("tcp", address, 100*time.Millisecond)
		if err == nil {
			break
		}
		select {
		case serveErr := <-serveErrors:
			t.Fatalf("Serve exited before accepting a client: %v", serveErr)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("dial server %s: %v", address, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	client := newTestYamuxClient(t, conn)
	t.Cleanup(func() {
		_ = client.Close()
		_ = conn.Close()
	})
	return client
}

func TestServeEndToEndTCPFlow(t *testing.T) {
	_, targetPort := startTCPEcho(t, "127.0.0.1:0")
	cfg := config.DefaultServerConfig()
	cfg.ListenAddr = availableServerAddress(t)
	cancel, serveErrors := startTestServer(t, cfg)
	client := dialTestServer(t, cfg.ListenAddr, serveErrors)

	stream, err := client.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if err := netstack.WriteProxyInfo(stream, netstack.ProtoTCP, testFlowID("127.0.0.1", targetPort)); err != nil {
		t.Fatal(err)
	}
	message := []byte("round trip through server")
	if _, err := stream.Write(message); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(message))
	_ = stream.SetReadDeadline(time.Now().Add(sessionTestTimeout))
	if _, err := io.ReadFull(stream, got); err != nil {
		t.Fatal(err)
	}
	if string(got) != string(message) {
		t.Errorf("got %q, want %q", got, message)
	}

	cancel()
	deadline := time.Now().Add(sessionTestTimeout)
	for !client.IsClosed() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !client.IsClosed() {
		t.Fatal("Serve returned before the accepted yamux transport closed")
	}
}

func TestServeRevocationClosesRelayForInitiatorOrTarget(t *testing.T) {
	for _, revokedSide := range []string{"initiator", "target"} {
		t.Run(revokedSide, func(t *testing.T) {
			_, targetPort := startTCPEcho(t, "127.0.0.1:0")
			cfg := config.DefaultServerConfig()
			cfg.ListenAddr = availableServerAddress(t)
			cancel, serveErrors := startTestServer(t, cfg)
			targetClient := dialTestServer(t, cfg.ListenAddr, serveErrors)
			initiatorClient := dialTestServer(t, cfg.ListenAddr, serveErrors)
			targetControl, targetRegistration := registerTestClient(t, targetClient, "target-client", "198.18.0.2")
			initiatorControl, _ := registerTestClient(t, initiatorClient, "initiator-client", "198.18.0.3")
			_, reverseDone := acceptOneReverseFlow(t, targetClient)

			stream, err := initiatorClient.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer stream.Close()
			if err := netstack.WriteProxyInfo(stream, netstack.ProtoTCP, testFlowID(targetRegistration.VirtualAddress, targetPort)); err != nil {
				t.Fatal(err)
			}
			message := []byte("active peer relay")
			if _, err := stream.Write(message); err != nil {
				t.Fatal(err)
			}
			got := make([]byte, len(message))
			_ = stream.SetReadDeadline(time.Now().Add(sessionTestTimeout))
			if _, err := io.ReadFull(stream, got); err != nil {
				t.Fatal(err)
			}

			if revokedSide == "initiator" {
				_ = initiatorControl.Close()
			} else {
				_ = targetControl.Close()
			}
			if _, err := stream.Read(make([]byte, 1)); err == nil {
				t.Fatal("relay remained open after revocation")
			}
			select {
			case <-reverseDone:
			case <-time.After(sessionTestTimeout):
				t.Fatal("reverse copier did not exit after revocation")
			}
			select {
			case err := <-serveErrors:
				t.Fatalf("peer revocation stopped Serve: %v", err)
			default:
			}

			cancel()
		})
	}
}

func TestServeRejectsInvalidPeerPoolBeforeListening(t *testing.T) {
	cfg := config.DefaultServerConfig()
	cfg.ListenAddr = availableServerAddress(t)
	cfg.PeerAddressPool = "not-a-cidr"
	if err := Serve(context.Background(), cfg); err == nil {
		t.Fatal("Serve accepted an invalid peer pool")
	}
	listener, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		t.Fatalf("invalid Serve retained its listener: %v", err)
	}
	_ = listener.Close()
}
