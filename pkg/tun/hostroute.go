package tun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

const (
	hostRouteStderrLimit      = 4096
	hostRouteCommandTimeout   = 10 * time.Second
	hostRouteCommandWaitDelay = time.Second
)

type cappedHostRouteWriter struct {
	buffer bytes.Buffer
}

func (w *cappedHostRouteWriter) Write(p []byte) (int, error) {
	originalLength := len(p)
	if remaining := hostRouteStderrLimit - w.buffer.Len(); remaining > 0 {
		if len(p) > remaining {
			p = p[:remaining]
		}
		_, _ = w.buffer.Write(p)
	}
	return originalLength, nil
}

func (w *cappedHostRouteWriter) String() string {
	return w.buffer.String()
}

var runHostRouteCommand = func(name string, args ...string) error {
	return runHostRouteCommandWithTimeouts(hostRouteCommandTimeout, hostRouteCommandWaitDelay, name, args...)
}

func runAddPeerHostRouteCommand(name string, args ...string) (bool, error) {
	err := runHostRouteCommand(name, args...)
	if existingPeerHostRouteError(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func runHostRouteCommandWithTimeouts(timeout, waitDelay time.Duration, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var stderr cappedHostRouteWriter
	command := exec.CommandContext(ctx, name, args...)
	command.Stderr = &stderr
	command.WaitDelay = waitDelay
	if err := command.Run(); err != nil {
		if message := strings.TrimSpace(stderr.String()); message != "" {
			return fmt.Errorf("%s: %w", message, err)
		}
		return err
	}
	return nil
}

// AddPeerHostRoute installs an exact IPv4 host route on deviceName. It returns
// installed=false without error when a foreign route already exists; callers
// must not adopt or later delete that route.
func AddPeerHostRoute(deviceName string, address net.IP) (installed bool, err error) {
	host, err := validatedPeerHostRoute(deviceName, address)
	if err != nil {
		return false, wrapPeerHostRouteError("add", deviceName, address, err)
	}
	installed, err = addPeerHostRoute(deviceName, host)
	if err != nil {
		return false, wrapPeerHostRouteError("add", deviceName, address, err)
	}
	return installed, nil
}

// DeletePeerHostRoute removes an exact IPv4 host route from deviceName.
// Deleting a route that is already absent is successful.
func DeletePeerHostRoute(deviceName string, address net.IP) error {
	host, err := validatedPeerHostRoute(deviceName, address)
	if err != nil {
		return wrapPeerHostRouteError("delete", deviceName, address, err)
	}
	if err := deletePeerHostRoute(deviceName, host); err != nil {
		return wrapPeerHostRouteError("delete", deviceName, address, err)
	}
	return nil
}

func validatedPeerHostRoute(deviceName string, address net.IP) (netip.Prefix, error) {
	if strings.TrimSpace(deviceName) == "" {
		return netip.Prefix{}, errors.New("device name is empty")
	}
	ipv4 := address.To4()
	if ipv4 == nil {
		return netip.Prefix{}, errors.New("address is not IPv4")
	}
	var octets [4]byte
	copy(octets[:], ipv4)
	return netip.PrefixFrom(netip.AddrFrom4(octets), 32), nil
}

func wrapPeerHostRouteError(operation, deviceName string, address net.IP, err error) error {
	return fmt.Errorf("%s peer host route %s on device %q: %w", operation, address.String(), deviceName, err)
}

func linuxPeerHostRouteCommand(operation, deviceName string, host netip.Prefix) (string, []string) {
	return "ip", []string{"route", operation, host.String(), "dev", deviceName}
}

func unixPeerHostRouteCommand(operation, deviceName string, host netip.Prefix) (string, []string) {
	return "route", []string{"-n", operation, "-host", host.Addr().String(), "-interface", deviceName}
}

func existingPeerHostRouteError(err error) bool {
	if errors.Is(err, syscall.EEXIST) {
		return true
	}
	return peerHostRouteErrorText(err, "file exists", "already exists")
}

func missingPeerHostRouteError(err error) bool {
	var execErr *exec.Error
	var pathErr *os.PathError
	if errors.As(err, &execErr) || errors.As(err, &pathErr) {
		return false
	}
	if errors.Is(err, syscall.ESRCH) || errors.Is(err, syscall.ENOENT) {
		return true
	}
	return peerHostRouteErrorText(err, "no such process", "not in table", "no such file or directory")
}

func peerHostRouteErrorText(err error, fragments ...string) bool {
	if err == nil {
		return false
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ProcessState == nil || exitErr.ExitCode() <= 0 {
		return false
	}
	message := strings.ToLower(err.Error())
	for _, fragment := range fragments {
		if strings.Contains(message, fragment) {
			return true
		}
	}
	return false
}
