//go:build freebsd || openbsd

package tun

import "net/netip"

func addPeerHostRoute(deviceName string, host netip.Prefix) error {
	name, args := unixPeerHostRouteCommand("add", deviceName, host)
	if err := runHostRouteCommand(name, args...); err != nil && !existingPeerHostRouteError(err) {
		return err
	}
	return nil
}

func deletePeerHostRoute(deviceName string, host netip.Prefix) error {
	name, args := unixPeerHostRouteCommand("delete", deviceName, host)
	if err := runHostRouteCommand(name, args...); err != nil && !missingPeerHostRouteError(err) {
		return err
	}
	return nil
}
