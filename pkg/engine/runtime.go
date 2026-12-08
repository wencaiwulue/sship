package engine

import (
	"net"

	"github.com/wencaiwulue/sship/pkg/peer"
	"github.com/wencaiwulue/sship/pkg/update"
)

// Info contains the network information learned while preparing an engine.
// ServerCompatibility is Unknown (the zero value) whenever the server version
// could not be determined; a compatibility result never blocks an ordinary
// session.
type Info struct {
	DNSServers          []string
	RemoteIPv6          bool
	ServerVersion       string
	ServerCompatibility update.Compatibility
}

// NetworkGuard restores platform network changes when a runtime stops.
type NetworkGuard interface {
	Restore() error
}

// Runtime contains the resources and callbacks needed to run an engine.
type Runtime struct {
	TUN         net.Conn
	Network     NetworkGuard
	OnDNSAnswer func([]byte)
	Peer        *peer.Options
}
