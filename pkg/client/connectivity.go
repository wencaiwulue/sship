package client

import (
	"errors"
	"time"
)

// errConnectivityReconnect ends a session whose tunnel is up but cannot
// resolve names through the server. Connect starts a fresh session for it,
// as it does for an interrupted tunnel.
var errConnectivityReconnect = errors.New("tunnel connectivity check failed")

// connectivityWarnInterval is how often the CLI repeats its warning while
// name resolution stays broken after the one automatic reconnect.
var connectivityWarnInterval = 5 * time.Minute

// connectivityState remembers, across the sessions of one Connect call,
// whether the current outage already caused a reconnect. A later healthy
// report re-arms the automatic reconnect.
type connectivityState struct {
	reconnected bool
}

// connectivityAction is what the CLI does after the engine reports a change.
type connectivityAction int

const (
	connectivityIgnore connectivityAction = iota
	connectivityReconnect
	connectivityWarn
	connectivityRecovered
)

// report applies one engine report and returns the action to take.
func (s *connectivityState) report(healthy bool) connectivityAction {
	switch {
	case healthy && !s.reconnected:
		return connectivityIgnore
	case healthy:
		s.reconnected = false
		return connectivityRecovered
	case !s.reconnected:
		s.reconnected = true
		return connectivityReconnect
	default:
		return connectivityWarn
	}
}
