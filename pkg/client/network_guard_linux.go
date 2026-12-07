//go:build linux && !android

package client

import (
	"context"
	"net"

	"github.com/miekg/dns"

	pkgdns "github.com/wencaiwulue/sship/pkg/dns"
)

var (
	readDNSBytes    = pkgdns.ReadResolvConf
	restoreDNSBytes = pkgdns.RestoreResolvConf
)

// snapshotDNSPlatform retains the exact original file, including comments,
// unknown directives and layout. The returned owner restores it atomically.
func snapshotDNSPlatform(_ context.Context, _ dns.ClientConfig, _ *net.Interface) (func() error, error) {
	original, err := readDNSBytes()
	if err != nil {
		return nil, err
	}
	return func() error { return restoreDNSBytes(original) }, nil
}
