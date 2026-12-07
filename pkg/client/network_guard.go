package client

import (
	"context"
	"net"
	"sync"

	"github.com/miekg/dns"

	pkgdns "github.com/wencaiwulue/sship/pkg/dns"
	"github.com/wencaiwulue/sship/pkg/engine"
)

type dnsGuard struct {
	restore func() error
	once    sync.Once
	err     error
}

var (
	appendDNS = pkgdns.Append
	// snapshotDNS is implemented by the platform files. Non-Android Linux reads
	// raw resolver bytes; Darwin, Windows and Android retain their platform Remove.
	snapshotDNS = snapshotDNSPlatform
)

func newDNSGuard(ctx context.Context, servers []string, device *net.Interface) (*dnsGuard, error) {
	config := dns.ClientConfig{Servers: append([]string(nil), servers...)}
	restore, err := snapshotDNS(ctx, config, device)
	if err != nil {
		return nil, err
	}
	if err := appendDNS(ctx, config, device); err != nil {
		return nil, err
	}
	return &dnsGuard{restore: restore}, nil
}

func (g *dnsGuard) Restore() error {
	g.once.Do(func() { g.err = g.restore() })
	return g.err
}

var _ engine.NetworkGuard = (*dnsGuard)(nil)
