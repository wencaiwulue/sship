package client

import (
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/peer"
)

func TestPeerOptionsResetBeforeLoadIsOneShot(t *testing.T) {
	setPeerLeaseHome(t)
	cfg := config.DefaultClientConfig()
	cfg.SSH.Addr = "reset-options.example.com:22"
	cfg.SSH.User = "root"
	serverKey := cfg.SSH.Addr + "\x00" + cfg.SSH.User
	oldID, _, err := loadPeerLease(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	if err := savePeerLease(serverKey, oldID, "198.18.0.60"); err != nil {
		t.Fatal(err)
	}
	cfg.ResetPeerLease = true

	options, err := peerOptionsForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ResetPeerLease {
		t.Fatal("reset flag remained set after being applied")
	}
	if options == nil || !options.Enabled {
		t.Fatal("enabled peer sharing produced no options")
	}
	if options.ClientID == oldID || options.PreferredAddress != "" {
		t.Fatalf("options after reset = %q, %q; old ID %q", options.ClientID, options.PreferredAddress, oldID)
	}
}

func TestPeerOptionsDisabledDoesNotLoadLease(t *testing.T) {
	home := setPeerLeaseHome(t)
	cfg := config.DefaultClientConfig()
	cfg.PeerSharing = false
	options, err := peerOptionsForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if options != nil {
		t.Fatalf("disabled peer sharing options = %+v, want nil", options)
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "state", "sship", "peer-lease.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("disabled peer sharing touched lease file: %v", err)
	}
}

func TestPeerOptionsSuccessfulCallbackPersistsAddress(t *testing.T) {
	setPeerLeaseHome(t)
	cfg := config.DefaultClientConfig()
	cfg.SSH.Addr = "callback.example.com:22"
	cfg.SSH.User = "root"
	options, err := peerOptionsForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	options.OnUpdate(peer.Status{Address: "198.18.0.61", Pool: "198.18.0.0/16"})
	id, preferred, err := loadPeerLease(cfg.SSH.Addr + "\x00" + cfg.SSH.User)
	if err != nil {
		t.Fatal(err)
	}
	if id != options.ClientID || preferred != "198.18.0.61" {
		t.Fatalf("persisted callback lease = %q, %q", id, preferred)
	}
}

func TestPeerOptionsCallbackSaveFailureIsNonfatal(t *testing.T) {
	setPeerLeaseHome(t)
	cfg := config.DefaultClientConfig()
	cfg.SSH.Addr = "save-failure.example.com:22"
	cfg.SSH.User = "root"
	options, err := peerOptionsForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	originalRename := renamePeerLease
	renamePeerLease = func(string, string) error { return errors.New("simulated save failure") }
	t.Cleanup(func() { renamePeerLease = originalRename })

	// OnUpdate has no error path by design: a local persistence failure is logged
	// and returned from without tearing down the already-running ordinary VPN.
	options.OnUpdate(peer.Status{Address: "198.18.0.62"})
	id, preferred, err := loadPeerLease(cfg.SSH.Addr + "\x00" + cfg.SSH.User)
	if err != nil {
		t.Fatal(err)
	}
	if id != options.ClientID || preferred != "" {
		t.Fatalf("failed callback save changed lease to %q, %q", id, preferred)
	}
}

func TestPeerSharingDisabledKeepsYamuxOutboundOpen(t *testing.T) {
	setPeerLeaseHome(t)
	cfg := config.DefaultClientConfig()
	cfg.PeerSharing = false
	options, err := peerOptionsForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if options != nil {
		t.Fatal("disabled sharing unexpectedly constructed inbound registration")
	}

	clientConn, serverConn := net.Pipe()
	deadline := time.Now().Add(5 * time.Second)
	_ = clientConn.SetDeadline(deadline)
	_ = serverConn.SetDeadline(deadline)
	yamuxConfig := yamux.DefaultConfig()
	yamuxConfig.EnableKeepAlive = false
	clientSession, err := yamux.Client(clientConn, yamuxConfig)
	if err != nil {
		t.Fatal(err)
	}
	serverSession, err := yamux.Server(serverConn, yamuxConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = clientSession.Close()
		_ = serverSession.Close()
		_ = clientConn.Close()
		_ = serverConn.Close()
	})

	// A nil Runtime.Peer disables only inbound registration/reverse Accept. The
	// existing outbound yamux session remains available for reaching other peers.
	serverResult := make(chan error, 1)
	go func() {
		stream, err := serverSession.Accept()
		if err != nil {
			serverResult <- err
			return
		}
		defer stream.Close()
		request, err := io.ReadAll(io.LimitReader(stream, 4))
		if err == nil && string(request) != "ping" {
			err = errors.New("unexpected outbound request")
		}
		if err == nil {
			_, err = stream.Write([]byte("pong"))
		}
		serverResult <- err
	}()
	stream, err := clientSession.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	if _, err := stream.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	response := make([]byte, 4)
	if _, err := io.ReadFull(stream, response); err != nil {
		t.Fatal(err)
	}
	if string(response) != "pong" {
		t.Fatalf("outbound response = %q", response)
	}
	if err := <-serverResult; err != nil {
		t.Fatal(err)
	}
}
