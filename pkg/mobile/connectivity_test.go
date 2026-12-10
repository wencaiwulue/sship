package mobile

import "testing"

type connectivityListener struct {
	healthy []bool
}

func (l *connectivityListener) OnConnected()                {}
func (l *connectivityListener) OnDisconnected(string)       {}
func (l *connectivityListener) OnPeerUpdate(string, string) {}
func (l *connectivityListener) OnConnectivity(healthy bool) {
	l.healthy = append(l.healthy, healthy)
}

// The engine's probe reports through the listener that Start received.
func TestConnectivityReportsReachTheListener(t *testing.T) {
	e := NewEngine()
	t.Cleanup(func() { _ = e.Stop() })
	listener := &connectivityListener{}
	e.setListener(listener)

	e.notifyConnectivity(false)
	e.notifyConnectivity(true)

	if len(listener.healthy) != 2 || listener.healthy[0] || !listener.healthy[1] {
		t.Fatalf("listener reports = %v, want false then true", listener.healthy)
	}
}

// Before Start there is no listener: a report is dropped, not a panic.
func TestConnectivityReportWithoutListenerIsDropped(t *testing.T) {
	e := NewEngine()
	t.Cleanup(func() { _ = e.Stop() })
	e.notifyConnectivity(false)
}
