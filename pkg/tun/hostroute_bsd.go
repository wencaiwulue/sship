//go:build freebsd || openbsd

package tun

import "net/netip"

func addPeerHostRoute(deviceName string, host netip.Prefix) (bool, error) {
	name, args := unixPeerHostRouteCommand("add", deviceName, host)
	return runAddPeerHostRouteCommand(name, args...)
}

func deletePeerHostRoute(deviceName string, host netip.Prefix) error {
	name, args := unixPeerHostRouteCommand("delete", deviceName, host)
	if err := runHostRouteCommand(name, args...); err != nil && !missingPeerHostRouteError(err) {
		return err
	}
	return nil
}
