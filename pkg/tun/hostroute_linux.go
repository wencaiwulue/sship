//go:build linux

package tun

import "net/netip"

func addPeerHostRoute(deviceName string, host netip.Prefix) (bool, error) {
	name, args := linuxPeerHostRouteCommand("add", deviceName, host)
	return runAddPeerHostRouteCommand(name, args...)
}

func deletePeerHostRoute(deviceName string, host netip.Prefix) error {
	name, args := linuxPeerHostRouteCommand("del", deviceName, host)
	if err := runHostRouteCommand(name, args...); err != nil && !missingPeerHostRouteError(err) {
		return err
	}
	return nil
}
