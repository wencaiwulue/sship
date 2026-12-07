package engine

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/hashicorp/yamux"
	gossh "golang.org/x/crypto/ssh"

	"github.com/wencaiwulue/sship/pkg/ssh"
	"github.com/wencaiwulue/sship/pkg/update"
)

// stubVersionProbeRoute replaces every network seam Prepare uses with
// in-process fakes, so a test can drive the version probe without an SSH
// server. Peers of the in-process tunnel are closed when the test ends.
func stubVersionProbeRoute(t *testing.T, probe serverVersionProbeFunc) {
	t.Helper()
	oldDial, oldRun, oldTunnel, oldV6, oldProbe := dialSSHRemote, remoteRun, openTunnel, probeV6, serverVersionProbe
	t.Cleanup(func() {
		dialSSHRemote, remoteRun, openTunnel, probeV6, serverVersionProbe = oldDial, oldRun, oldTunnel, oldV6, oldProbe
	})
	dialSSHRemote = func(context.Context, *ssh.SshConfig, <-chan struct{}) (*gossh.Client, error) {
		return &gossh.Client{Conn: &fakeSSHConn{}}, nil
	}
	var peers []net.Conn
	t.Cleanup(func() {
		for _, peer := range peers {
			_ = peer.Close()
		}
	})
	openTunnel = func(*gossh.Client, string) (*yamux.Session, error) {
		tunnel, peer := net.Pipe()
		peers = append(peers, peer)
		return yamux.Client(tunnel, nil)
	}
	probeV6 = func(context.Context, *gossh.Client) (bool, error) { return false, nil }
	remoteRun = func(context.Context, *gossh.Client, string, map[string]string) ([]byte, []byte, error) {
		return []byte("nameserver 1.1.1.1\n"), nil, nil
	}
	serverVersionProbe = probe
}

func TestPrepareReportsServerCompatibilityWithoutBlocking(t *testing.T) {
	var probedClientVersion string
	stubVersionProbeRoute(t, func(_ context.Context, _ *gossh.Client, clientVersion string) (update.ServerStatus, error) {
		probedClientVersion = clientVersion
		return update.ServerStatus{ClientVersion: clientVersion, ServerVersion: "v1.2.3", Compatibility: update.Incompatible}, nil
	})
	engine := New()
	defer engine.Close()
	info, err := engine.Prepare(context.Background(), Config{ClientVersion: "v1.3.0"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if info.ServerCompatibility != update.Incompatible || info.ServerVersion != "v1.2.3" {
		t.Fatalf("server compatibility=%v version=%q", info.ServerCompatibility, info.ServerVersion)
	}
	if probedClientVersion != "v1.3.0" {
		t.Fatalf("probe received client version %q", probedClientVersion)
	}
}

// An Info that never reached the probe must not claim compatibility.
func TestInfoZeroValueIsUnknown(t *testing.T) {
	if (Info{}).ServerCompatibility != update.Unknown {
		t.Fatalf("zero value = %v, want unknown", (Info{}).ServerCompatibility)
	}
}

// An unknown server version is informational: startup continues and the
// tunnel still comes up.
func TestPrepareContinuesWhenServerVersionUnknown(t *testing.T) {
	stubVersionProbeRoute(t, func(context.Context, *gossh.Client, string) (update.ServerStatus, error) {
		return update.ServerStatus{}, errors.New("query failed")
	})
	engine := New()
	defer engine.Close()
	info, err := engine.Prepare(context.Background(), Config{ClientVersion: "v1.3.0"}, nil)
	if err != nil {
		t.Fatalf("unknown server version must not fail Prepare: %v", err)
	}
	if info.ServerCompatibility != update.Unknown || info.ServerVersion != "" {
		t.Fatalf("server compatibility=%v version=%q", info.ServerCompatibility, info.ServerVersion)
	}
}

// The startup probe receives the full client version, not the release tag
// reserved for --install-server.
func TestPrepareProbesWithClientVersionNotReleaseTag(t *testing.T) {
	var probed string
	stubVersionProbeRoute(t, func(_ context.Context, client *gossh.Client, clientVersion string) (update.ServerStatus, error) {
		if client == nil {
			t.Error("probe must reuse the startup SSH connection")
		}
		probed = clientVersion
		return update.ServerStatus{ClientVersion: clientVersion, Compatibility: update.Compatible}, nil
	})
	engine := New()
	defer engine.Close()
	info, err := engine.Prepare(context.Background(), Config{Version: "latest", ClientVersion: "v1.3.0+202612071530"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if probed != "v1.3.0+202612071530" {
		t.Fatalf("probe received %q", probed)
	}
	if info.ServerCompatibility != update.Compatible {
		t.Fatalf("server compatibility=%v", info.ServerCompatibility)
	}
}
