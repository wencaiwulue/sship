//go:build windows

package tun

import (
	"errors"
	"net"
	"net/netip"
	"testing"

	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
)

func TestAddPeerHostRouteReportsWindowsOwnership(t *testing.T) {
	oldLookup, oldAdd := windowsPeerRouteLUID, addWindowsPeerRoute
	t.Cleanup(func() {
		windowsPeerRouteLUID, addWindowsPeerRoute = oldLookup, oldAdd
	})
	windowsPeerRouteLUID = func(string) (winipcfg.LUID, error) { return 0, nil }

	addErr := errors.New("add route failed")
	for _, tt := range []struct {
		name          string
		addErr        error
		wantInstalled bool
		wantErr       error
	}{
		{name: "installed", wantInstalled: true},
		{name: "pre-existing external route", addErr: windows.ERROR_OBJECT_ALREADY_EXISTS},
		{name: "failure", addErr: addErr, wantErr: addErr},
	} {
		t.Run(tt.name, func(t *testing.T) {
			addWindowsPeerRoute = func(_ winipcfg.LUID, destination netip.Prefix, nextHop netip.Addr, metric uint32) error {
				if destination.String() != "198.18.0.2/32" || nextHop != netip.IPv4Unspecified() || metric != 0 {
					t.Fatalf("AddRoute destination=%v nextHop=%v metric=%d", destination, nextHop, metric)
				}
				return tt.addErr
			}
			installed, err := AddPeerHostRoute("tun0", net.ParseIP("198.18.0.2"))
			if installed != tt.wantInstalled || !errors.Is(err, tt.wantErr) {
				t.Fatalf("AddPeerHostRoute = (%v, %v), want (%v, %v)", installed, err, tt.wantInstalled, tt.wantErr)
			}
		})
	}
}
