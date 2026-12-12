package client

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"

	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/engine"
	"github.com/wencaiwulue/sship/pkg/ssh"
)

// dialError builds the error a session returns when it cannot reach the
// server, the way pkg/ssh and the engine wrap it.
func dialError(message string) error {
	return fmt.Errorf("ssh dial: dial SSH sshd:22: %w: %w", errors.New(message), ssh.ErrSSHConnect)
}

// The reconnect exceptions must be failures that count as permanent
// elsewhere; otherwise the list says nothing.
func TestTransientOnReconnectArePermanentMarkers(t *testing.T) {
	for _, marker := range transientOnReconnect {
		if !slices.Contains(permanentConnectMarkers, marker) {
			t.Fatalf("%q is not a permanent marker", marker)
		}
	}
}

func TestRetriableConnectFailure(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		// Transient: nothing the user can fix by editing anything.
		{"dns server failing", dialError("dial tcp: lookup sshd on 127.0.0.11:53: server misbehaving"), true},
		{"dial timeout", dialError("dial tcp 203.0.113.10:22: i/o timeout"), true},
		// The address resolved before: a failed lookup now means the network
		// or its name service is down, not that the address is wrong.
		{"no such host during a reconnect", dialError("dial tcp: lookup ssh.example.com: no such host"), true},
		{"network unreachable", dialError("dial tcp 203.0.113.10:22: connect: network is unreachable"), true},
		{"handshake interrupted", fmt.Errorf("ssh dial: %w", ssh.ErrSSHConnect), true},
		// Permanent: the same list Android uses.
		{"connection refused", dialError("dial tcp 203.0.113.10:22: connect: connection refused"), false},
		{"host key changed", dialError("ssh: handshake failed: host key changed for sshd:22"), false},
		{"password rejected", dialError("ssh: handshake failed: unable to authenticate, attempted methods [none password], no supported methods remain"), false},
		{"key rejected", fmt.Errorf("ssh dial: %w: %w", errors.New("ssh: handshake failed: publickey"), ssh.ErrSSHConnect), false},
		{"invalid mode", fmt.Errorf("ssh dial: %w: %w", errors.New(`invalid mode "bogus"`), ssh.ErrSSHConnect), false},
		{"key file missing", fmt.Errorf("ssh dial: %w: %w", errors.New("cannot read SSH key file"), ssh.ErrSSHConnect), false},
		{"tun unavailable", errors.New("create tun device: operation not permitted"), false},
		{"install failed", errors.New("install server: download release: 404"), false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := retriableConnectFailure(c.err); got != c.want {
				t.Fatalf("retriableConnectFailure(%v) = %v, want %v", c.err, got, c.want)
			}
		})
	}
}

// quotedLiterals returns every string literal inside text.
func quotedLiterals(text string) []string {
	matches := regexp.MustCompile(`"([^"\n]*)"`).FindAllStringSubmatch(text, -1)
	literals := make([]string, 0, len(matches))
	for _, match := range matches {
		literals = append(literals, match[1])
	}
	sort.Strings(literals)
	return literals
}

// The CLI and Android must classify the same failures as permanent. Android
// keeps its own list because its unit tests cannot call Go; this test reads
// both sources and fails when a marker is added or removed on one side only.
func TestPermanentConnectMarkersMatchAndroid(t *testing.T) {
	source, err := os.ReadFile(androidServiceSource)
	if err != nil {
		t.Fatalf("read the Android service: %v", err)
	}
	kotlin := string(source)

	permanent := regexp.MustCompile(`(?s)permanentMarkers = listOf\((.*?)\)`).FindStringSubmatch(kotlin)
	if permanent == nil {
		t.Fatal("permanentMarkers list not found in the Android service")
	}
	want := quotedLiterals(permanent[1])
	if got := sortedMarkers(permanentConnectMarkers); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("CLI permanent markers %v differ from Android %v", got, want)
	}

	auth := regexp.MustCompile(`(?s)fun isAuthFailure\(msg: String\): Boolean =(.*?)\n\n`).FindStringSubmatch(kotlin)
	if auth == nil {
		t.Fatal("isAuthFailure not found in the Android service")
	}
	wantAuth := quotedLiterals(auth[1])
	gotAuth := sortedMarkers(connectAuthMarkers, connectHandshakeAuthMarkers, []string{connectHandshakeMarker})
	if fmt.Sprint(gotAuth) != fmt.Sprint(wantAuth) {
		t.Fatalf("CLI authentication markers %v differ from Android %v", gotAuth, wantAuth)
	}
}

// sortedMarkers returns a sorted copy of the given markers, in the shape
// quotedLiterals returns for the Kotlin source.
func sortedMarkers(markers ...[]string) []string {
	all := slices.Concat(markers...)
	slices.Sort(all)
	return all
}

// recordReconnectWaits replaces reconnectWait with a stub that only records
// each wait, so a test never sleeps.
func recordReconnectWaits(t *testing.T) *[]time.Duration {
	t.Helper()
	oldWait := reconnectWait
	waits := &[]time.Duration{}
	reconnectWait = func(ctx context.Context, d time.Duration) error {
		*waits = append(*waits, d)
		return ctx.Err()
	}
	t.Cleanup(func() { reconnectWait = oldWait })
	return waits
}

// shortenReconnectDelays makes the retry loop fast and records every wait.
func shortenReconnectDelays(t *testing.T) *[]time.Duration {
	t.Helper()
	oldBase, oldMax := reconnectBaseDelay, reconnectMaxDelay
	reconnectBaseDelay, reconnectMaxDelay = time.Millisecond, 4*time.Millisecond
	t.Cleanup(func() { reconnectBaseDelay, reconnectMaxDelay = oldBase, oldMax })
	return recordReconnectWaits(t)
}

// captureLogs routes the global logger into a hook for one test.
func captureLogs(t *testing.T) *logtest.Hook {
	t.Helper()
	logger := log.StandardLogger()
	originalHooks := make(log.LevelHooks, len(logger.Hooks))
	for level, hooks := range logger.Hooks {
		originalHooks[level] = append([]log.Hook(nil), hooks...)
	}
	hook := logtest.NewGlobal()
	t.Cleanup(func() { logger.ReplaceHooks(originalHooks) })
	return hook
}

// loggedLines returns the messages the hook caught that contain text.
func loggedLines(hook *logtest.Hook, text string) []string {
	var lines []string
	for _, entry := range hook.AllEntries() {
		if strings.Contains(entry.Message, text) {
			lines = append(lines, entry.Message)
		}
	}
	return lines
}

// sessionScript returns a session function that returns the scripted results
// in order and counts the sessions. The last result repeats.
func sessionScript(results ...error) (func(context.Context, *config.ClientConfig, *connectivityState) error, *int) {
	sessions := 0
	return func(_ context.Context, _ *config.ClientConfig, _ *connectivityState) error {
		result := results[len(results)-1]
		if sessions < len(results) {
			result = results[sessions]
		}
		sessions++
		return result
	}, &sessions
}

func installSessionScript(t *testing.T, results ...error) *int {
	t.Helper()
	oldRun := runClientSession
	run, sessions := sessionScript(results...)
	runClientSession = run
	t.Cleanup(func() { runClientSession = oldRun })
	return sessions
}

// The waits before successive reconnect attempts double up to the maximum.
func TestConnectRetriesTransientFailuresUntilConnected(t *testing.T) {
	waits := shortenReconnectDelays(t)
	transient := dialError("dial tcp: lookup sshd on 127.0.0.11:53: server misbehaving")
	sessions := installSessionScript(t, engine.ErrTunnelClosed, transient, transient, transient, transient, transient, transient, nil)

	if err := Connect(context.Background(), &config.ClientConfig{}); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if *sessions != 8 {
		t.Fatalf("sessions = %d, want 8", *sessions)
	}
	want := []time.Duration{time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond, 4 * time.Millisecond, 4 * time.Millisecond, 4 * time.Millisecond, 4 * time.Millisecond}
	if fmt.Sprint(*waits) != fmt.Sprint(want) {
		t.Fatalf("waits = %v, want %v", *waits, want)
	}
}

// The waits are the production ones: they double from the base delay up to
// the maximum and then stay there.
func TestConnectWaitsUseTheProductionDelays(t *testing.T) {
	waits := recordReconnectWaits(t)
	transient := dialError("dial tcp 203.0.113.10:22: i/o timeout")
	sessions := installSessionScript(t, engine.ErrTunnelClosed, transient, transient, transient, transient, transient, transient, nil)

	if err := Connect(context.Background(), &config.ClientConfig{}); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if *sessions != 8 {
		t.Fatalf("sessions = %d, want 8", *sessions)
	}
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 16 * time.Second, 16 * time.Second}
	if fmt.Sprint(*waits) != fmt.Sprint(want) {
		t.Fatalf("waits = %v, want %v", *waits, want)
	}
}

// A transient failure is retried only after a session ran: the first
// connection returns it as it is.
func TestConnectDoesNotRetryTransientFirstConnectionFailure(t *testing.T) {
	transient := dialError("dial tcp 203.0.113.10:22: i/o timeout")
	sessions := installSessionScript(t, transient, nil)

	err := Connect(context.Background(), &config.ClientConfig{})
	if !errors.Is(err, transient) {
		t.Fatalf("Connect = %v, want the transient error", err)
	}
	if *sessions != 1 {
		t.Fatalf("sessions = %d, want 1: the first connection must not be retried", *sessions)
	}
}

// Each failed reconnect attempt logs exactly one line: the retry with its
// wait and reason. A failed attempt is not an interrupted session, so only
// the session that ran logs why it ended.
func TestConnectLogsOneLinePerFailedReconnectAttempt(t *testing.T) {
	hook := captureLogs(t)
	waits := shortenReconnectDelays(t)
	transient := dialError("dial tcp 203.0.113.10:22: i/o timeout")
	sessions := installSessionScript(t, engine.ErrTunnelClosed, transient, transient, nil)

	if err := Connect(context.Background(), &config.ClientConfig{}); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if *sessions != 4 || len(*waits) != 3 {
		t.Fatalf("sessions = %d and waits = %v, want 4 sessions and 3 waits", *sessions, *waits)
	}
	// Each line names the wait that follows the failed attempt.
	retries := loggedLines(hook, "reconnect attempt failed; retrying in")
	if len(retries) != len(*waits)-1 {
		t.Fatalf("retry lines = %q, want one per failed attempt, before the waits %v", retries, (*waits)[1:])
	}
	for i, line := range retries {
		want := fmt.Sprintf("reconnect attempt failed; retrying in %s: %v", (*waits)[i+1], transient)
		if line != want {
			t.Fatalf("retry line = %q, want %q", line, want)
		}
	}
	if lines := loggedLines(hook, "session interrupted"); len(lines) != 1 {
		t.Fatalf("session interrupted logged %d times (%q), want 1", len(lines), lines)
	}
}

// Ctrl-C during a reconnect attempt ends Connect with the cancel and does
// not announce a retry that will not happen.
func TestConnectCancelDuringReconnectAttempt(t *testing.T) {
	hook := captureLogs(t)
	shortenReconnectDelays(t)
	transient := dialError("dial tcp 203.0.113.10:22: i/o timeout")
	sessions := installSessionScript(t, engine.ErrTunnelClosed, transient, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	script := runClientSession
	runClientSession = func(c context.Context, cfg *config.ClientConfig, state *connectivityState) error {
		err := script(c, cfg, state)
		if *sessions == 2 {
			// The user cancels while the failed attempt ends.
			cancel()
		}
		return err
	}
	t.Cleanup(func() { runClientSession = script })

	if err := Connect(ctx, &config.ClientConfig{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Connect = %v, want context.Canceled", err)
	}
	if *sessions != 2 {
		t.Fatalf("sessions = %d, want 2: no attempt may start after the cancel", *sessions)
	}
	if lines := loggedLines(hook, "reconnect attempt failed; retrying in"); len(lines) != 0 {
		t.Fatalf("a retry was announced after the cancel: %q", lines)
	}
}

// An error that cannot heal ends the loop at once with that error.
func TestConnectStopsOnPermanentReconnectFailure(t *testing.T) {
	shortenReconnectDelays(t)
	permanent := dialError("dial tcp 203.0.113.10:22: connect: connection refused")
	sessions := installSessionScript(t, engine.ErrTunnelClosed, permanent, nil)

	err := Connect(context.Background(), &config.ClientConfig{})
	if !errors.Is(err, permanent) {
		t.Fatalf("Connect = %v, want the permanent error", err)
	}
	if *sessions != 2 {
		t.Fatalf("sessions = %d, want 2: the permanent failure must not be retried", *sessions)
	}
}

// A name lookup that fails while the network is still down after sleep is
// retried like any other transient failure: the address worked a moment ago.
func TestConnectRetriesUnknownHostOnReconnect(t *testing.T) {
	shortenReconnectDelays(t)
	lookup := dialError("dial tcp: lookup ssh.example.com: no such host")
	sessions := installSessionScript(t, engine.ErrTunnelClosed, lookup, lookup, nil)

	if err := Connect(context.Background(), &config.ClientConfig{}); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if *sessions != 4 {
		t.Fatalf("sessions = %d, want 4: the failed lookups must be retried", *sessions)
	}
}

// A session that ran and was interrupted again is a new outage: the waits
// start over from the base delay.
func TestConnectRestartsDelaysAfterARunningSession(t *testing.T) {
	waits := shortenReconnectDelays(t)
	transient := dialError("dial tcp 203.0.113.10:22: i/o timeout")
	installSessionScript(t, engine.ErrTunnelClosed, transient, transient, engine.ErrTunnelClosed, transient, nil)

	if err := Connect(context.Background(), &config.ClientConfig{}); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	want := []time.Duration{time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond, time.Millisecond, 2 * time.Millisecond}
	if fmt.Sprint(*waits) != fmt.Sprint(want) {
		t.Fatalf("waits = %v, want %v", *waits, want)
	}
}

// Ctrl-C during a wait ends Connect without another attempt.
func TestConnectCancelDuringReconnectWait(t *testing.T) {
	shortenReconnectDelays(t)
	transient := dialError("dial tcp 203.0.113.10:22: i/o timeout")
	sessions := installSessionScript(t, engine.ErrTunnelClosed, transient, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reconnectWait = func(context.Context, time.Duration) error {
		cancel()
		return ctx.Err()
	}

	if err := Connect(ctx, &config.ClientConfig{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Connect = %v, want context.Canceled", err)
	}
	if *sessions != 1 {
		t.Fatalf("sessions = %d, want 1: no session may start after the cancel", *sessions)
	}
}
