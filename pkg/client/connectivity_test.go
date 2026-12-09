package client

import (
	"context"
	"errors"
	"testing"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/engine"
)

// shortenConnectivityWarnInterval makes the repeated warning tick within a
// few milliseconds, so a test can watch it.
func shortenConnectivityWarnInterval(t *testing.T) {
	t.Helper()
	oldInterval := connectivityWarnInterval
	connectivityWarnInterval = 2 * time.Millisecond
	t.Cleanup(func() { connectivityWarnInterval = oldInterval })
}

// reconnectedMonitor is the session-loop state of the session that follows the
// automatic reconnect: the outage already reconnected, so its state is armed.
func reconnectedMonitor(t *testing.T) *sessionConnectivity {
	t.Helper()
	state := &connectivityState{}
	first := newSessionConnectivity(state)
	if _, reconnect := first.report(false); !reconnect {
		t.Fatal("the first failure of an outage did not ask for a reconnect")
	}
	return newSessionConnectivity(state)
}

// The first failure of an outage ends the session so Connect reconnects.
func TestSessionConnectivityFirstFailureReconnects(t *testing.T) {
	monitor := newSessionConnectivity(&connectivityState{})
	line, reconnect := monitor.report(false)
	if !reconnect {
		t.Fatal("the first failure did not end the session for a reconnect")
	}
	if line.text != "tunnel connectivity check failed; reconnecting" || line.level != log.WarnLevel {
		t.Fatalf("first failure logs %q at %v, want the reconnect warning", line.text, line.level)
	}
	if monitor.ticks != nil {
		t.Fatal("the session ends for the reconnect; it must not start the repeated warning")
	}
}

// After the automatic reconnect, later failures keep the session, warn once
// and then repeat the warning on every tick.
func TestSessionConnectivityLaterFailuresRepeatWarning(t *testing.T) {
	shortenConnectivityWarnInterval(t)
	monitor := reconnectedMonitor(t)
	defer monitor.stop()
	line, reconnect := monitor.report(false)
	if reconnect {
		t.Fatal("a later failure reconnected a second time for one outage")
	}
	if line.text != connectivityWarning || line.level != log.WarnLevel {
		t.Fatalf("later failure logs %q at %v, want the warning", line.text, line.level)
	}
	if monitor.ticks == nil {
		t.Fatal("the later failure did not start the repeated warning")
	}
	ticker := monitor.warn
	line, reconnect = monitor.report(false)
	if reconnect || monitor.ticks == nil {
		t.Fatal("a further failure stopped the repeated warning")
	}
	if monitor.warn != ticker {
		t.Fatal("a further failure created a second ticker instead of keeping the first")
	}
	// The loop repeats the warning on each tick.
	for i := 0; i < 2; i++ {
		select {
		case <-monitor.ticks:
			if line := monitor.tick(); line.text != connectivityWarning || line.level != log.WarnLevel {
				t.Fatalf("tick logs %q at %v, want the warning", line.text, line.level)
			}
		case <-time.After(time.Second):
			t.Fatal("the warning was not repeated on the tick")
		}
	}
}

// A recovery stops the repetition and is reported once at info level.
func TestSessionConnectivityRecoveryStopsWarning(t *testing.T) {
	shortenConnectivityWarnInterval(t)
	monitor := reconnectedMonitor(t)
	defer monitor.stop()
	if _, reconnect := monitor.report(false); reconnect {
		t.Fatal("a later failure reconnected a second time for one outage")
	}
	ticks := monitor.ticks
	line, reconnect := monitor.report(true)
	if reconnect {
		t.Fatal("a recovery ended the session")
	}
	if line.text != "tunnel connectivity recovered" || line.level != log.InfoLevel {
		t.Fatalf("recovery logs %q at %v, want the recovery notice", line.text, line.level)
	}
	if monitor.ticks != nil || monitor.warn != nil {
		t.Fatal("the recovery left the repeated warning running")
	}
	// The ticker itself is stopped: apart from a tick queued before the
	// recovery, the old channel delivers nothing.
	select {
	case <-ticks:
	default:
	}
	select {
	case <-ticks:
		t.Fatal("the warning ticker kept running after the recovery")
	case <-time.After(50 * connectivityWarnInterval):
	}
	// The next healthy report changes nothing.
	if line, reconnect := monitor.report(true); reconnect || line.text != "" {
		t.Fatalf("a healthy report after the recovery logs %q, want nothing", line.text)
	}
}

func TestConnectivityStatePolicy(t *testing.T) {
	var state connectivityState
	// A healthy report in the normal state changes nothing.
	if got := state.report(true); got != connectivityIgnore {
		t.Fatalf("healthy report in the normal state = %v, want ignore", got)
	}
	// The first failure of an outage reconnects.
	if got := state.report(false); got != connectivityReconnect {
		t.Fatalf("first unhealthy report = %v, want reconnect", got)
	}
	if !state.reconnected {
		t.Fatal("the reconnect was not remembered")
	}
	// Later failures only warn.
	for i := 0; i < 3; i++ {
		if got := state.report(false); got != connectivityWarn {
			t.Fatalf("later unhealthy report = %v, want warn", got)
		}
	}
	// Recovery is reported once and re-arms the automatic reconnect.
	if got := state.report(true); got != connectivityRecovered {
		t.Fatalf("healthy report after an outage = %v, want recovered", got)
	}
	if state.reconnected {
		t.Fatal("recovery did not re-arm the automatic reconnect")
	}
	if got := state.report(true); got != connectivityIgnore {
		t.Fatalf("healthy report after recovery = %v, want ignore", got)
	}
}

// A session that ends because of the connectivity check gets a fresh session,
// and the next session knows that this outage already reconnected.
func TestConnectReconnectsOnceForConnectivity(t *testing.T) {
	oldRun, oldDelay := runClientSession, peerSubscriptionReconnectDelay
	peerSubscriptionReconnectDelay = time.Millisecond
	t.Cleanup(func() { runClientSession, peerSubscriptionReconnectDelay = oldRun, oldDelay })

	sessions := 0
	var last *connectivityState
	runClientSession = func(_ context.Context, _ *config.ClientConfig, state *connectivityState) error {
		sessions++
		last = state
		if sessions == 1 {
			state.reconnected = true
			return errors.Join(errConnectivityReconnect, engine.ErrTunnelClosed)
		}
		return nil
	}
	if err := Connect(context.Background(), &config.ClientConfig{}); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if sessions != 2 {
		t.Fatalf("sessions = %d, want 2", sessions)
	}
	if last == nil || !last.reconnected {
		t.Fatal("the reconnect was not remembered across sessions")
	}
}

func TestConnectReturnsOtherErrors(t *testing.T) {
	oldRun := runClientSession
	t.Cleanup(func() { runClientSession = oldRun })

	terminal := errors.New("authentication failed")
	runClientSession = func(context.Context, *config.ClientConfig, *connectivityState) error { return terminal }
	if err := Connect(context.Background(), &config.ClientConfig{}); !errors.Is(err, terminal) {
		t.Fatalf("Connect = %v, want the terminal error", err)
	}
}
