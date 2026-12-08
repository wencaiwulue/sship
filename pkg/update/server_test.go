package update

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	gossh "golang.org/x/crypto/ssh"
)

func stubVersionProbe(t *testing.T, probe func(context.Context, *gossh.Client) (string, error)) {
	t.Helper()
	old := remoteVersionProbe
	remoteVersionProbe = probe
	t.Cleanup(func() { remoteVersionProbe = old })
}

// A status that was never classified must read as unknown, not compatible.
func TestCompatibilityZeroValueIsUnknown(t *testing.T) {
	if (ServerStatus{}).Compatibility != Unknown || Compatibility(0) != Unknown {
		t.Fatalf("zero value = %v, want unknown", (ServerStatus{}).Compatibility)
	}
}

// A client without a formal version cannot be compared, so the server is not
// contacted at all.
func TestCheckServerVersionRejectsInvalidClientVersionWithoutProbing(t *testing.T) {
	for _, clientVersion := range []string{"", "latest"} {
		t.Run(clientVersion, func(t *testing.T) {
			probed := false
			stubVersionProbe(t, func(context.Context, *gossh.Client) (string, error) {
				probed = true
				return "Version: v1.3.1\n", nil
			})
			status, err := CheckServerVersion(context.Background(), nil, clientVersion)
			if err == nil {
				t.Fatal("invalid client version must be an error")
			}
			if probed {
				t.Fatal("invalid client version must not run the remote probe")
			}
			if status != (ServerStatus{ClientVersion: clientVersion}) {
				t.Fatalf("status=%#v, want unknown with no server version", status)
			}
		})
	}
}

func TestCheckServerVersionClassifiesCompatibility(t *testing.T) {
	stubVersionProbe(t, func(context.Context, *gossh.Client) (string, error) { return "Version: v1.2.3\n", nil })
	status, err := CheckServerVersion(context.Background(), nil, "v1.3.0")
	if err != nil {
		t.Fatal(err)
	}
	if status.Compatibility != Incompatible {
		t.Fatalf("got %v", status.Compatibility)
	}
	if status.ClientVersion != "v1.3.0" || status.ServerVersion != "v1.2.3" {
		t.Fatalf("status=%#v", status)
	}
}

// Compatibility compares only X.Y: a different patch or build timestamp is
// still compatible, and the server reports its full build version.
func TestCheckServerVersionCompatibleWithinMajorMinor(t *testing.T) {
	stubVersionProbe(t, func(context.Context, *gossh.Client) (string, error) {
		return "SSHVPN: CLI\n    Version: v1.3.1+202612071530\n", nil
	})
	status, err := CheckServerVersion(context.Background(), nil, "v1.3.0+202611011200")
	if err != nil {
		t.Fatal(err)
	}
	if status.Compatibility != Compatible || status.ServerVersion != "v1.3.1+202612071530" {
		t.Fatalf("status=%#v", status)
	}
}

func TestCheckServerVersionUnknownDoesNotFailConnection(t *testing.T) {
	stubVersionProbe(t, func(context.Context, *gossh.Client) (string, error) { return "", errors.New("query failed") })
	status, err := CheckServerVersion(context.Background(), nil, "v1.3.0")
	if err == nil || status.Compatibility != Unknown {
		t.Fatalf("status=%#v err=%v", status, err)
	}
	if status.ServerVersion != "" {
		t.Fatalf("failed probe must not report a server version: %q", status.ServerVersion)
	}
}

// Unparsable output, a client without a formal version (dev builds report
// "latest") and an unparsable server build are all unknown, never compatible.
func TestCheckServerVersionUnknownOnUnparsableVersions(t *testing.T) {
	cases := []struct{ name, output, clientVersion string }{
		{"no version line", "sship: command not found", "v1.3.0"},
		{"server dev build", "    Version: latest\n", "v1.3.0"},
		{"client dev build", "Version: v1.3.0", "latest"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stubVersionProbe(t, func(context.Context, *gossh.Client) (string, error) { return c.output, nil })
			status, err := CheckServerVersion(context.Background(), nil, c.clientVersion)
			if err == nil || status.Compatibility != Unknown {
				t.Fatalf("status=%#v err=%v", status, err)
			}
		})
	}
}

// hangingChannel is a session channel whose remote end never answers. Closing
// it closes the request stream, which is how the real mux ends a session.
type hangingChannel struct {
	reqs   chan *gossh.Request
	closed chan struct{}
	once   sync.Once
}

// Read blocks until Close so the session's stdout and stderr copiers stop
// exactly when the real mux would end them.
func (c *hangingChannel) Read([]byte) (int, error)    { <-c.closed; return 0, io.EOF }
func (c *hangingChannel) Write(b []byte) (int, error) { return len(b), nil }
func (c *hangingChannel) Close() error {
	c.once.Do(func() { close(c.closed); close(c.reqs) })
	return nil
}
func (c *hangingChannel) CloseWrite() error     { return nil }
func (c *hangingChannel) Stderr() io.ReadWriter { return c }
func (c *hangingChannel) SendRequest(string, bool, []byte) (bool, error) {
	return true, nil
}

// hangingConn accepts a session and then never replies to the command.
type hangingConn struct{ channel *hangingChannel }

func (c *hangingConn) User() string          { return "test" }
func (c *hangingConn) SessionID() []byte     { return nil }
func (c *hangingConn) ClientVersion() []byte { return nil }
func (c *hangingConn) ServerVersion() []byte { return nil }
func (c *hangingConn) RemoteAddr() net.Addr  { return &net.TCPAddr{} }
func (c *hangingConn) LocalAddr() net.Addr   { return &net.TCPAddr{} }
func (c *hangingConn) SendRequest(string, bool, []byte) (bool, []byte, error) {
	return false, nil, nil
}
func (c *hangingConn) OpenChannel(string, []byte) (gossh.Channel, <-chan *gossh.Request, error) {
	return c.channel, c.channel.reqs, nil
}
func (c *hangingConn) Close() error { return nil }
func (c *hangingConn) Wait() error  { return nil }

// The real probe must give up when the server never answers instead of
// holding startup in prepare.
func TestRemoteVersionProbeReturnsWhenServerNeverAnswers(t *testing.T) {
	channel := &hangingChannel{reqs: make(chan *gossh.Request), closed: make(chan struct{})}
	client := &gossh.Client{Conn: &hangingConn{channel: channel}}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		_, err := remoteVersionProbe(ctx, client)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("unanswered version command must fail")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("version probe did not return after its deadline")
	}
	select {
	case <-channel.closed:
	default:
		t.Fatal("timed out version probe must close its session")
	}
}
