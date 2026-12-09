package client

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/engine"
)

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
