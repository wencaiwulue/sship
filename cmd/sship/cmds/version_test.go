package cmds

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	gossh "golang.org/x/crypto/ssh"

	"github.com/wencaiwulue/sship/pkg/ssh"
	"github.com/wencaiwulue/sship/pkg/update"
)

// closedConn lets a dialed client be closed without an SSH server.
type closedConn struct{}

func (c *closedConn) User() string          { return "test" }
func (c *closedConn) SessionID() []byte     { return nil }
func (c *closedConn) ClientVersion() []byte { return nil }
func (c *closedConn) ServerVersion() []byte { return nil }
func (c *closedConn) RemoteAddr() net.Addr  { return &net.TCPAddr{} }
func (c *closedConn) LocalAddr() net.Addr   { return &net.TCPAddr{} }
func (c *closedConn) SendRequest(string, bool, []byte) (bool, []byte, error) {
	return false, nil, nil
}
func (c *closedConn) OpenChannel(string, []byte) (gossh.Channel, <-chan *gossh.Request, error) {
	return nil, nil, errors.New("no channels")
}
func (c *closedConn) Close() error { return nil }
func (c *closedConn) Wait() error  { return nil }

// versionCheckSpy records what `version --check` dialled and probed.
type versionCheckSpy struct {
	dialed, checked     bool
	probedVersion, addr string
}

// stubVersionCheckRoute replaces the two network seams of `version --check`.
func stubVersionCheckRoute(t *testing.T, dialErr error, status update.ServerStatus, probeErr error) *versionCheckSpy {
	t.Helper()
	spy := &versionCheckSpy{}
	oldDial, oldProbe, oldFull, oldVersion := versionDialSSH, versionProbe, FullVersion, Version
	t.Cleanup(func() {
		versionDialSSH, versionProbe, FullVersion, Version = oldDial, oldProbe, oldFull, oldVersion
	})
	Version = "v1.3.0"
	versionDialSSH = func(_ context.Context, conf *ssh.SshConfig, _ <-chan struct{}) (*gossh.Client, error) {
		spy.dialed = true
		spy.addr = conf.Addr
		return &gossh.Client{Conn: &closedConn{}}, dialErr
	}
	versionProbe = func(_ context.Context, _ *gossh.Client, clientVersion string) (update.ServerStatus, error) {
		spy.checked = true
		spy.probedVersion = clientVersion
		return status, probeErr
	}
	FullVersion = "v1.3.0+202612071530"
	return spy
}

func runVersion(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	cmd := CmdVersion()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	err := cmd.ExecuteContext(context.Background())
	return out.String(), err
}

func TestVersionPrintsFullVersionWithoutNetwork(t *testing.T) {
	spy := stubVersionCheckRoute(t, nil, update.ServerStatus{}, nil)
	out, err := runVersion(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Version: v1.3.0+202612071530", "Release: v1.3.0"} {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q:\n%s", want, out)
		}
	}
	if spy.dialed {
		t.Fatal("plain version must not open an SSH connection")
	}
}

func TestVersionCheckClassifiesAndUsesFullVersion(t *testing.T) {
	cases := []struct {
		name     string
		status   update.ServerStatus
		probeErr error
		wantErr  error
		wantOut  string
	}{
		{"compatible", update.ServerStatus{ClientVersion: "v1.3.0+202612071530", ServerVersion: "v1.3.1+202612081200", Compatibility: update.Compatible}, nil, nil, "Compatible"},
		{"incompatible", update.ServerStatus{ClientVersion: "v1.3.0+202612071530", ServerVersion: "v1.2.3", Compatibility: update.Incompatible}, nil, ErrIncompatible, "Incompatible: major/minor versions differ (1.3 vs 1.2)"},
		{"unknown output", update.ServerStatus{ClientVersion: "v1.3.0+202612071530", Compatibility: update.Unknown}, nil, ErrUnknown, "Unknown"},
		{"query failed", update.ServerStatus{ClientVersion: "v1.3.0+202612071530", Compatibility: update.Unknown}, errors.New("exit status 127"), ErrUnknown, "Unknown: exit status 127"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spy := stubVersionCheckRoute(t, nil, c.status, c.probeErr)
			out, err := runVersion(t, "--check", "--ssh-addr", "10.0.0.1:22", "--ssh-username", "u")
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("error = %v, want %v", err, c.wantErr)
			}
			if c.name == "incompatible" && errors.Is(err, ErrUnknown) {
				t.Fatal("known incompatibility must not be reported as unknown")
			}
			if !strings.Contains(out, "Client: v1.3.0+202612071530") || !strings.Contains(out, c.wantOut) {
				t.Fatalf("output = %q, want Client line and %q", out, c.wantOut)
			}
			if !spy.checked || spy.probedVersion != "v1.3.0+202612071530" || spy.addr != "10.0.0.1:22" {
				t.Fatalf("probe ran=%v with version %q at address %q", spy.checked, spy.probedVersion, spy.addr)
			}
		})
	}
}

func TestVersionCheckDialFailureIsUnknown(t *testing.T) {
	spy := stubVersionCheckRoute(t, errors.New("connection refused"), update.ServerStatus{}, nil)
	_, err := runVersion(t, "--check", "--ssh-addr", "10.0.0.1:1", "--ssh-username", "u")
	if !errors.Is(err, ErrUnknown) {
		t.Fatalf("dial failure must exit as unknown, got %v", err)
	}
	if !spy.dialed || spy.checked {
		t.Fatalf("dialed=%v probed=%v; a failed dial must not run the probe", spy.dialed, spy.checked)
	}
}

func TestVersionCheckRequiresSSHTarget(t *testing.T) {
	spy := stubVersionCheckRoute(t, nil, update.ServerStatus{}, nil)
	_, err := runVersion(t, "--check")
	// Exit 1 is reserved for a known incompatibility; a missing target is unknown.
	if !errors.Is(err, ErrUnknown) || errors.Is(err, ErrIncompatible) {
		t.Fatalf("missing SSH target must exit as unknown, got %v", err)
	}
	if spy.dialed || spy.checked {
		t.Fatalf("dialed=%v probed=%v; a missing SSH target must not contact the server", spy.dialed, spy.checked)
	}
}

// --check is a query only: it has no installer or TUN option to turn on.
func TestVersionCheckHasNoInstallFlag(t *testing.T) {
	cmd := CmdVersion()
	if cmd.Flags().Lookup("install-server") != nil {
		t.Fatal("version --check must not expose --install-server")
	}
	if cmd.Flags().Lookup("check") == nil || cmd.Flags().Lookup("ssh-addr") == nil {
		t.Fatal("version --check needs the check and SSH flags")
	}
}

// Until a build injects FullVersion, the release tag is what gets printed and
// compared.
func TestVersionFallsBackToReleaseVersion(t *testing.T) {
	spy := stubVersionCheckRoute(t, nil, update.ServerStatus{Compatibility: update.Compatible}, nil)
	FullVersion = ""
	versionProbe = func(_ context.Context, _ *gossh.Client, clientVersion string) (update.ServerStatus, error) {
		spy.checked, spy.probedVersion = true, clientVersion
		return update.ServerStatus{ClientVersion: clientVersion, Compatibility: update.Compatible}, nil
	}
	out, err := runVersion(t, "--check", "--ssh-addr", "10.0.0.1:22", "--ssh-username", "u")
	if err != nil {
		t.Fatal(err)
	}
	if spy.probedVersion != "v1.3.0" || !strings.Contains(out, "Client: v1.3.0\n") {
		t.Fatalf("probe used %q, output %q", spy.probedVersion, out)
	}
}

// The client command reports the same version to the startup probe.
func TestFullClientVersionFallsBackToReleaseTag(t *testing.T) {
	oldFull, oldVersion := FullVersion, Version
	t.Cleanup(func() { FullVersion, Version = oldFull, oldVersion })
	Version = "v1.3.0"
	FullVersion = "v1.3.0+202612071530"
	if got := fullClientVersion(); got != "v1.3.0+202612071530" {
		t.Fatalf("fullClientVersion() = %q", got)
	}
	FullVersion = ""
	if got := fullClientVersion(); got != "v1.3.0" {
		t.Fatalf("fallback fullClientVersion() = %q", got)
	}
}

// A client without a formal version cannot be compared, so --check must say
// so before it opens a connection: no dial, no remote command.
func TestVersionCheckRejectsInvalidClientVersionWithoutDialing(t *testing.T) {
	cases := []struct{ name, full, release string }{
		{"empty", "", ""},
		{"dev build latest", "latest", "latest"},
		{"malformed", "not-a-version", "v1.3.0"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			spy := stubVersionCheckRoute(t, nil, update.ServerStatus{Compatibility: update.Compatible}, nil)
			FullVersion, Version = c.full, c.release
			out, err := runVersion(t, "--check", "--ssh-addr", "10.0.0.1:22", "--ssh-username", "u")
			if !errors.Is(err, ErrUnknown) || errors.Is(err, ErrIncompatible) {
				t.Fatalf("invalid client version must exit as unknown, got %v", err)
			}
			if spy.dialed || spy.checked {
				t.Fatalf("dialed=%v probed=%v; an invalid client version must not contact the server", spy.dialed, spy.checked)
			}
			if !strings.Contains(out, "Client: "+c.full+"\n") || !strings.Contains(out, "Unknown:") {
				t.Fatalf("output = %q, want the client version %q and an unknown status", out, c.full)
			}
		})
	}
}
