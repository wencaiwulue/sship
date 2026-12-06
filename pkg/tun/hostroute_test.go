package tun

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPeerHostRouteRejectsInvalidArguments(t *testing.T) {
	old := runHostRouteCommand
	t.Cleanup(func() { runHostRouteCommand = old })
	commandCalls := 0
	runHostRouteCommand = func(string, ...string) error {
		commandCalls++
		return nil
	}

	tests := []struct {
		name    string
		device  string
		address net.IP
	}{
		{name: "empty device", device: "", address: net.ParseIP("198.18.0.2")},
		{name: "nil address", device: "tun0", address: nil},
		{name: "IPv6 address", device: "tun0", address: net.ParseIP("2001:db8::2")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, operation := range []struct {
				name string
				call func(string, net.IP) error
			}{
				{name: "add", call: func(device string, address net.IP) error {
					_, err := AddPeerHostRoute(device, address)
					return err
				}},
				{name: "delete", call: DeletePeerHostRoute},
			} {
				t.Run(operation.name, func(t *testing.T) {
					err := operation.call(tt.device, tt.address)
					if err == nil {
						t.Fatal("expected validation error")
					}
					for _, context := range []string{operation.name + " peer host route", tt.device, tt.address.String()} {
						if !strings.Contains(err.Error(), context) {
							t.Errorf("error %q does not contain %q", err, context)
						}
					}
				})
			}
		})
	}
	if commandCalls != 0 {
		t.Fatalf("validation ran %d commands", commandCalls)
	}
}

func TestPeerHostRouteCommandBuilders(t *testing.T) {
	host := netip.PrefixFrom(netip.MustParseAddr("198.18.0.2"), 32)
	tests := []struct {
		name      string
		build     func(string, string, netip.Prefix) (string, []string)
		operation string
		want      []string
	}{
		{
			name:      "Linux add",
			build:     linuxPeerHostRouteCommand,
			operation: "add",
			want:      []string{"ip", "route", "add", "198.18.0.2/32", "dev", "tun0"},
		},
		{
			name:      "Linux delete",
			build:     linuxPeerHostRouteCommand,
			operation: "del",
			want:      []string{"ip", "route", "del", "198.18.0.2/32", "dev", "tun0"},
		},
		{
			name:      "Darwin and BSD add",
			build:     unixPeerHostRouteCommand,
			operation: "add",
			want:      []string{"route", "-n", "add", "-host", "198.18.0.2", "-interface", "tun0"},
		},
		{
			name:      "Darwin and BSD delete",
			build:     unixPeerHostRouteCommand,
			operation: "delete",
			want:      []string{"route", "-n", "delete", "-host", "198.18.0.2", "-interface", "tun0"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			name, args := tt.build(tt.operation, "tun0", host)
			got := append([]string{name}, args...)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("command = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAddPeerHostRouteUsesExactHost(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses winipcfg rather than a command")
	}
	want := currentPeerHostRouteCommand(t, "add")
	got := capturePeerHostRouteCommand(t, nil)
	installed, err := AddPeerHostRoute("tun0", net.ParseIP("198.18.0.2"))
	if err != nil {
		t.Fatal(err)
	}
	if !installed {
		t.Fatal("successful add did not report ownership")
	}
	if !slices.Equal(*got, want) {
		t.Fatalf("command = %v, want %v", *got, want)
	}
}

func TestDeletePeerHostRouteUsesExactHost(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses winipcfg rather than a command")
	}
	want := currentPeerHostRouteCommand(t, "delete")
	got := capturePeerHostRouteCommand(t, nil)
	if err := DeletePeerHostRoute("tun0", net.ParseIP("198.18.0.2")); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(*got, want) {
		t.Fatalf("command = %v, want %v", *got, want)
	}
}

func TestAddPeerHostRouteReportsExistingRouteNotInstalled(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has a dedicated winipcfg regression")
	}
	existingText := "route: writing to routing socket: File exists"
	if runtime.GOOS == "linux" {
		existingText = "RTNETLINK answers: File exists"
	}
	for _, commandErr := range []error{
		syscall.EEXIST,
		peerHostRouteExitError(t, existingText),
	} {
		capturePeerHostRouteCommand(t, commandErr)
		installed, err := AddPeerHostRoute("tun0", net.ParseIP("198.18.0.2"))
		if err != nil {
			t.Fatalf("existing route error %v was not classified: %v", commandErr, err)
		}
		if installed {
			t.Fatalf("existing route error %v was adopted as installed", commandErr)
		}
	}
}

func TestDeletePeerHostRouteIgnoresMissingRoute(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses winipcfg rather than a command")
	}
	missingText := "route: writing to routing socket: not in table"
	if runtime.GOOS == "linux" {
		missingText = "RTNETLINK answers: No such process"
	}
	for _, commandErr := range []error{
		syscall.ESRCH,
		peerHostRouteExitError(t, missingText),
	} {
		capturePeerHostRouteCommand(t, commandErr)
		if err := DeletePeerHostRoute("tun0", net.ParseIP("198.18.0.2")); err != nil {
			t.Fatalf("missing route error %v was not ignored: %v", commandErr, err)
		}
	}
}

func TestAddPeerHostRouteRejectsBareExistingRouteText(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses winipcfg rather than a command")
	}
	commandErr := errors.New("route: writing to routing socket: File exists")
	capturePeerHostRouteCommand(t, commandErr)
	installed, err := AddPeerHostRoute("tun0", net.ParseIP("198.18.0.2"))
	if installed || !errors.Is(err, commandErr) {
		t.Fatalf("bare existing-route text: installed=%v err=%v, want false and preserved error", installed, err)
	}
}

func TestDeletePeerHostRouteRejectsBareMissingRouteText(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses winipcfg rather than a command")
	}
	commandErr := errors.New("route: writing to routing socket: not in table")
	capturePeerHostRouteCommand(t, commandErr)
	if err := DeletePeerHostRoute("tun0", net.ParseIP("198.18.0.2")); !errors.Is(err, commandErr) {
		t.Fatalf("bare missing-route text was not preserved: %v", err)
	}
}

func TestDeletePeerHostRouteDoesNotIgnoreCommandLaunchErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses winipcfg rather than a command")
	}
	for _, commandErr := range []error{
		&exec.Error{Name: "ip", Err: exec.ErrNotFound},
		&os.PathError{Op: "fork/exec", Path: "/sbin/ip", Err: syscall.ENOENT},
	} {
		capturePeerHostRouteCommand(t, commandErr)
		err := DeletePeerHostRoute("tun0", net.ParseIP("198.18.0.2"))
		if !errors.Is(err, commandErr) {
			t.Fatalf("command launch error %v was not preserved: %v", commandErr, err)
		}
	}
}

func TestPeerHostRouteWrapsCommandErrors(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows uses winipcfg rather than a command")
	}
	commandErr := errors.New("permission denied")
	for _, operation := range []struct {
		name string
		call func(string, net.IP) error
	}{
		{name: "add", call: func(device string, address net.IP) error {
			installed, err := AddPeerHostRoute(device, address)
			if installed {
				t.Error("failed add reported installed")
			}
			return err
		}},
		{name: "delete", call: DeletePeerHostRoute},
	} {
		t.Run(operation.name, func(t *testing.T) {
			capturePeerHostRouteCommand(t, commandErr)
			err := operation.call("tun0", net.ParseIP("198.18.0.2"))
			if !errors.Is(err, commandErr) {
				t.Fatalf("error %v does not wrap command error", err)
			}
			for _, context := range []string{operation.name + " peer host route", "tun0", "198.18.0.2"} {
				if !strings.Contains(err.Error(), context) {
					t.Errorf("error %q does not contain %q", err, context)
				}
			}
		})
	}
}

func TestPeerHostRouteCommandReturnsWhenHelperHangs(t *testing.T) {
	if hostRouteCommandTimeout != 10*time.Second {
		t.Fatalf("default timeout = %v, want 10s", hostRouteCommandTimeout)
	}
	if hostRouteCommandWaitDelay != time.Second {
		t.Fatalf("default WaitDelay = %v, want 1s", hostRouteCommandWaitDelay)
	}
	start := time.Now()
	err := runHostRouteCommandWithTimeouts(
		100*time.Millisecond,
		50*time.Millisecond,
		os.Args[0],
		"-test.run=^TestPeerHostRouteHelperProcess$",
		"--",
		"hang",
	)
	elapsed := time.Since(start)
	if elapsed > 2*time.Second {
		t.Fatalf("hung helper returned after %v, want bounded return", elapsed)
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ProcessState == nil {
		t.Fatalf("hung helper error = %v, want terminated process state", err)
	}
}

func TestPeerHostRouteCommandCapsStderr(t *testing.T) {
	err := runHostRouteCommand(os.Args[0], "-test.run=^TestPeerHostRouteHelperProcess$", "--", "noise")
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() == 0 {
		t.Fatalf("helper error = %v, want failing *exec.ExitError", err)
	}
	if len(err.Error()) < 4096 {
		t.Fatalf("diagnostic length = %d, want captured stderr", len(err.Error()))
	}
	if max := 4096 + len(": exit status 1"); len(err.Error()) > max {
		t.Fatalf("diagnostic length = %d, want at most %d", len(err.Error()), max)
	}
}

func TestPeerHostRouteHelperProcess(t *testing.T) {
	if len(os.Args) == 0 {
		return
	}
	switch os.Args[len(os.Args)-1] {
	case "noise":
		_, _ = fmt.Fprint(os.Stderr, strings.Repeat("x", 8192))
		os.Exit(1)
	case "hang":
		child := exec.Command(os.Args[0], "-test.run=^TestPeerHostRouteHelperProcess$", "--", "hold-open")
		child.Stdout = os.Stdout
		child.Stderr = os.Stderr
		if err := child.Start(); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, err)
			os.Exit(2)
		}
		time.Sleep(time.Minute)
	case "hold-open":
		time.Sleep(3 * time.Second)
	}
}

func capturePeerHostRouteCommand(t *testing.T, commandErr error) *[]string {
	t.Helper()
	old := runHostRouteCommand
	t.Cleanup(func() { runHostRouteCommand = old })
	var got []string
	runHostRouteCommand = func(name string, args ...string) error {
		got = append([]string{name}, args...)
		return commandErr
	}
	return &got
}

func currentPeerHostRouteCommand(t *testing.T, operation string) []string {
	t.Helper()
	switch runtime.GOOS {
	case "linux":
		if operation == "delete" {
			operation = "del"
		}
		return []string{"ip", "route", operation, "198.18.0.2/32", "dev", "tun0"}
	case "darwin", "freebsd", "openbsd":
		return []string{"route", "-n", operation, "-host", "198.18.0.2", "-interface", "tun0"}
	default:
		t.Skipf("no command-based host-route implementation for %s", runtime.GOOS)
		return nil
	}
}

func peerHostRouteExitError(t *testing.T, text string) error {
	t.Helper()
	err := exec.Command("sh", "-c", "exit 1").Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("command error = %T, want *exec.ExitError", err)
	}
	return fmt.Errorf("%s: %w", text, err)
}
