package main

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoopbackListenAddr(t *testing.T) {
	accepted := []string{"127.0.0.1:2222", "localhost:2222", "[::1]:2222"}
	for _, address := range accepted {
		if err := loopbackListenAddr(address); err != nil {
			t.Errorf("loopbackListenAddr(%q) = %v, want nil", address, err)
		}
	}
	refused := []string{"0.0.0.0:2222", ":2222", "192.0.2.1:2222"}
	for _, address := range refused {
		err := loopbackListenAddr(address)
		if err == nil {
			t.Errorf("loopbackListenAddr(%q) = nil, want an error", address)
			continue
		}
		if !strings.Contains(err.Error(), address) {
			t.Errorf("loopbackListenAddr(%q) = %q, want the error to contain the address", address, err)
		}
	}
}

func TestMainRefusesPublicListenAddress(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "sshsim")
	if out, err := exec.Command("go", "build", "-o", binary, "github.com/wencaiwulue/sship/cmd/sshsim").CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	// The timeout only guards the test: were the check missing, the server
	// would listen and wait for a signal instead of exiting.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, binary, "-listen", "0.0.0.0:2222", "-password", "x").CombinedOutput()

	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 2 {
		t.Fatalf("sshsim exited with %v, want exit code 2\n%s", err, out)
	}
	if want := "sshsim: -listen must be a loopback address (127.0.0.1:port or [::1]:port), got 0.0.0.0:2222"; !strings.Contains(string(out), want) {
		t.Fatalf("sshsim printed %q, want it to contain %q", out, want)
	}
}
