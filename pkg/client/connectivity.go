package client

import (
	"errors"
	"time"

	log "github.com/sirupsen/logrus"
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

// connectivityWarning is the warning the CLI writes while an outage goes on:
// once when it is confirmed after the reconnect, then on every tick. One
// constant, so the repeated line cannot drift from the first.
const connectivityWarning = "connected to the server, but name resolution through the tunnel fails"

// connectivityLogLine is one line the session loop writes for a report. The
// zero value writes nothing.
type connectivityLogLine struct {
	level log.Level
	text  string
}

// write logs the line at its level.
func (l connectivityLogLine) write() {
	if l.text != "" {
		log.StandardLogger().Logf(l.level, "%s", l.text)
	}
}

// sessionConnectivity is the connectivity part of one session's event loop.
// It turns the engine's reports into the line to log and the decision to end
// the session for a reconnect, and it owns the ticker that repeats the
// warning while an outage goes on. It never touches the engine: the loop
// ends the session.
type sessionConnectivity struct {
	// state is shared by the sessions of one Connect call, so the reconnect
	// is remembered across sessions.
	state *connectivityState
	warn  *time.Ticker
	// ticks is the loop's copy of warn.C, nil while no ticker runs.
	ticks <-chan time.Time
}

func newSessionConnectivity(state *connectivityState) *sessionConnectivity {
	return &sessionConnectivity{state: state}
}

// report applies one engine report. It returns the line to log and whether
// the session must end so Connect starts a fresh one.
func (c *sessionConnectivity) report(healthy bool) (connectivityLogLine, bool) {
	switch c.state.report(healthy) {
	case connectivityReconnect:
		return connectivityLogLine{log.WarnLevel, "tunnel connectivity check failed; reconnecting"}, true
	case connectivityWarn:
		// The engine repeats itself only after a recovery, which stops the
		// ticker, so it is always created here.
		if c.warn == nil {
			c.warn = time.NewTicker(connectivityWarnInterval)
			c.ticks = c.warn.C
		}
		return connectivityLogLine{log.WarnLevel, connectivityWarning}, false
	case connectivityRecovered:
		c.stop()
		return connectivityLogLine{log.InfoLevel, "tunnel connectivity recovered"}, false
	default:
		return connectivityLogLine{}, false
	}
}

// tick is the line for one repeat of the warning.
func (c *sessionConnectivity) tick() connectivityLogLine {
	return connectivityLogLine{log.WarnLevel, connectivityWarning}
}

// stop ends the repeated warning. The loop calls it when the session ends;
// report calls it on a recovery.
func (c *sessionConnectivity) stop() {
	if c.warn != nil {
		c.warn.Stop()
		c.warn, c.ticks = nil, nil
	}
}
