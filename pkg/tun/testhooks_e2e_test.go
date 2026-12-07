//go:build e2e

package tun

import (
	"errors"
	"strings"
	"testing"
)

func TestE2ERouteFailuresAreOneShotAndOtherwisePassThrough(t *testing.T) {
	oldRun := runHostRouteCommand
	t.Cleanup(func() { runHostRouteCommand = oldRun })
	t.Setenv("SSHIP_E2E_ROUTE_FAIL_ADD", "198.18.0.2")
	t.Setenv("SSHIP_E2E_ROUTE_FAIL_DELETE", "198.18.0.2")
	var calls []string
	runHostRouteCommand = func(name string, args ...string) error {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return nil
	}
	installE2ERouteHooks()

	for _, test := range []struct {
		operation string
		wantError string
	}{
		{operation: "add", wantError: "e2e: injected route add failure for 198.18.0.2"},
		{operation: "add"},
		{operation: "del", wantError: "e2e: injected route delete failure for 198.18.0.2"},
		{operation: "del"},
	} {
		err := runHostRouteCommand("ip", "route", test.operation, "198.18.0.2/32", "dev", "utun0")
		if test.wantError == "" && err != nil {
			t.Fatalf("%s retry/passthrough error = %v", test.operation, err)
		}
		if test.wantError != "" && (err == nil || err.Error() != test.wantError) {
			t.Fatalf("%s fault error = %v, want %q", test.operation, err, test.wantError)
		}
	}
	if len(calls) != 2 {
		t.Fatalf("underlying route calls = %v, want only successful retries", calls)
	}
}

func TestE2EWorkerPanicUsesRouteWorkerCallStack(t *testing.T) {
	oldRun := runHostRouteCommand
	t.Cleanup(func() { runHostRouteCommand = oldRun })
	t.Setenv("SSHIP_E2E_WORKER_PANIC", "198.18.0.3")
	runHostRouteCommand = func(string, ...string) error {
		return errors.New("panic target unexpectedly reached real command")
	}
	installE2ERouteHooks()
	defer func() {
		value := recover()
		if value == nil || !strings.Contains(value.(string), "198.18.0.3") {
			t.Fatalf("panic = %v, want affected address", value)
		}
	}()
	_ = runHostRouteCommand("ip", "route", "add", "198.18.0.3/32", "dev", "utun0")
}
