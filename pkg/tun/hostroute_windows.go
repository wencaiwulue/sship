//go:build windows

package tun

import (
	"errors"
	"net"
	"net/netip"

	"golang.org/x/sys/windows"
	"golang.zx2c4.com/wireguard/windows/tunnel/winipcfg"
)

var deleteWindowsPeerRoute = func(luid winipcfg.LUID, destination netip.Prefix, nextHop netip.Addr) error {
	return luid.DeleteRoute(destination, nextHop)
}

func addPeerHostRoute(deviceName string, host netip.Prefix) error {
	luid, err := windowsPeerRouteLUID(deviceName)
	if err != nil {
		return err
	}
	if err := luid.AddRoute(host, netip.IPv4Unspecified(), 0); err != nil && !errors.Is(err, windows.ERROR_OBJECT_ALREADY_EXISTS) {
		return err
	}
	return nil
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

func windowsPeerRouteLUID(deviceName string) (winipcfg.LUID, error) {
	iface, err := net.InterfaceByName(deviceName)
	if err != nil {
		return 0, err
	}
	return winipcfg.LUIDFromIndex(uint32(iface.Index))
}
