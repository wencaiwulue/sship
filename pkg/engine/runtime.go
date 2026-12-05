package engine

import (
	"net"

	"github.com/wencaiwulue/sship/pkg/peer"
)

// Info contains the network information learned while preparing an engine.
type Info struct {
	DNSServers []string
	RemoteIPv6 bool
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
