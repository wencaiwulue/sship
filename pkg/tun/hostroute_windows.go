//go:build windows

package tun

import (
	"errors"
	"net"
	"net/netip"

	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
)

var addWindowsPeerRoute = func(luid winipcfg.LUID, destination netip.Prefix, nextHop netip.Addr, metric uint32) error {
	return luid.AddRoute(destination, nextHop, metric)
}

var deleteWindowsPeerRoute = func(luid winipcfg.LUID, destination netip.Prefix, nextHop netip.Addr) error {
	return luid.DeleteRoute(destination, nextHop)
}

func addPeerHostRoute(deviceName string, host netip.Prefix) (bool, error) {
	luid, err := windowsPeerRouteLUID(deviceName)
	if err != nil {
		return false, err
	}
	err = addWindowsPeerRoute(luid, host, netip.IPv4Unspecified(), 0)
	if errors.Is(err, windows.ERROR_OBJECT_ALREADY_EXISTS) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func deletePeerHostRoute(deviceName string, host netip.Prefix) error {
	luid, err := windowsPeerRouteLUID(deviceName)
	if err != nil {
		return err
	}
	err = deleteWindowsPeerRoute(luid, host, netip.IPv4Unspecified())
	if err != nil && !errors.Is(err, windows.ERROR_NOT_FOUND) && !errors.Is(err, windows.ERROR_FILE_NOT_FOUND) {
		return err
	}
	return nil
}

var windowsPeerRouteLUID = func(deviceName string) (winipcfg.LUID, error) {
	iface, err := net.InterfaceByName(deviceName)
	if err != nil {
		return 0, err
	}
	return winipcfg.LUIDFromIndex(uint32(iface.Index))
}
