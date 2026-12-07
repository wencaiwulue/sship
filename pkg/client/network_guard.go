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
	original *pkgdns.ResolvConf
	once     sync.Once
	err      error
}

var (
	appendDNS = pkgdns.Append
	readDNS   = func() (*pkgdns.ResolvConf, error) {
		content, err := pkgdns.ReadResolvConf()
		if err != nil {
			return nil, err
		}
		return pkgdns.ParseResolvConf(content)
	}
	writeDNS = pkgdns.WriteResolvConf
)

func newDNSGuard(ctx context.Context, servers []string, device *net.Interface) (*dnsGuard, error) {
	original, err := readDNS()
	if err != nil {
		return nil, err
	}
	config := dns.ClientConfig{Servers: append([]string(nil), servers...)}
	if err := appendDNS(ctx, config, device); err != nil {
		return nil, err
	}
	return &dnsGuard{original: original}, nil
}

func (g *dnsGuard) Restore() error {
	g.once.Do(func() {
		// Append/Remove cannot reconstruct a filtered loopback resolver from the
		// post-start file. Restore the exact pre-client snapshot instead.
		g.err = writeDNS(g.original)
	})
	return g.err
}

var _ engine.NetworkGuard = (*dnsGuard)(nil)
