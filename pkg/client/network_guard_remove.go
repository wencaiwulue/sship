//go:build !linux || android

package client

import (
	"context"
	"net"

	"github.com/miekg/dns"

	pkgdns "github.com/wencaiwulue/sship/pkg/dns"
)

var removeDNS = pkgdns.Remove

// snapshotDNSPlatform does not read resolv.conf on Darwin, Windows or Android.
// Restore keeps the existing platform-specific Remove behavior.
func snapshotDNSPlatform(_ context.Context, config dns.ClientConfig, device *net.Interface) (func() error, error) {
	return func() error { return removeDNS(context.Background(), config, device) }, nil
}
