package engine

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/hashicorp/yamux"
	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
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

// captureLogs routes the global logger into a hook for one test at debug
// level, so a reason that is only logged at debug is still visible.
func captureLogs(t *testing.T) *logtest.Hook {
	t.Helper()
	logger := log.StandardLogger()
	originalLevel := logger.GetLevel()
	originalHooks := make(log.LevelHooks, len(logger.Hooks))
	for level, hooks := range logger.Hooks {
		originalHooks[level] = append([]log.Hook(nil), hooks...)
	}
	logger.SetLevel(log.DebugLevel)
	hook := logtest.NewGlobal()
	t.Cleanup(func() {
		logger.ReplaceHooks(originalHooks)
		logger.SetLevel(originalLevel)
	})
	return hook
}

// A build without a formal client version cannot be compared with any
// server, so startup skips the server version query instead of warning.
func TestPrepareSkipsVersionProbeForInformalClientVersion(t *testing.T) {
	for _, clientVersion := range []string{"", "latest", "dev"} {
		t.Run(clientVersion, func(t *testing.T) {
			hook := captureLogs(t)
			probed := false
			stubVersionProbeRoute(t, func(context.Context, *gossh.Client, string) (update.ServerStatus, error) {
				probed = true
				return update.ServerStatus{}, errors.New("query failed")
			})
			engine := New()
			defer engine.Close()
			info, err := engine.Prepare(context.Background(), Config{ClientVersion: clientVersion}, nil)
			if err != nil {
				t.Fatalf("an informal client version must not fail Prepare: %v", err)
			}
			if probed {
				t.Fatal("an informal client version must not query the server version")
			}
			if info.ServerCompatibility != update.Unknown || info.ServerVersion != "" {
				t.Fatalf("server compatibility=%v version=%q, want unknown and empty", info.ServerCompatibility, info.ServerVersion)
			}
			var skipLogged bool
			for _, entry := range hook.AllEntries() {
				// logrus levels count down: a warning or worse is <= WarnLevel.
				if entry.Level <= log.WarnLevel {
					t.Errorf("unexpected %s log: %s", entry.Level, entry.Message)
				}
				if entry.Level == log.DebugLevel && strings.Contains(entry.Message, "skipping the server version check") {
					skipLogged = true
				}
			}
			if !skipLogged {
				t.Error("the skipped server version check must be logged at debug level")
			}
		})
	}
}
