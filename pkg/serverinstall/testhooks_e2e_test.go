//go:build e2e

package serverinstall

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	gossh "golang.org/x/crypto/ssh"
)

func preserveE2EReleaseConfig(t *testing.T) {
	t.Helper()
	oldBase, oldLatest, oldConfigError := releaseBaseURL, latestTag, releaseConfigError
	oldProbe, oldRun := probeDial, remoteRun
	t.Cleanup(func() {
		releaseBaseURL, latestTag, releaseConfigError = oldBase, oldLatest, oldConfigError
		probeDial, remoteRun = oldProbe, oldRun
	})
}

func TestE2EReleaseRejectsIncompleteConfiguration(t *testing.T) {
	preserveE2EReleaseConfig(t)
	for _, config := range []struct{ base, tag string }{{base: "http://client:18090"}, {tag: "v1.2.3"}} {
		if err := configureE2ERelease(config.base, config.tag); err == nil {
			t.Fatal("incomplete e2e release configuration unexpectedly succeeded")
		}
		probeCalled := false
		probeDial = func(context.Context, *gossh.Client, string) (net.Conn, error) {
			probeCalled = true
			return nil, errors.New("must not probe with incomplete config")
		}
		if err := Ensure(context.Background(), &gossh.Client{}, 56788, "v1.2.3"); err == nil || !strings.Contains(err.Error(), "incomplete e2e release configuration") {
			t.Fatalf("Ensure error = %v, want fail-closed hook configuration", err)
		}
		if probeCalled {
			t.Fatal("Ensure performed network operations with incomplete hook config")
		}
	}
}

func TestE2EReleaseLatestUsesLocalFixtureTag(t *testing.T) {
	preserveE2EReleaseConfig(t)
	if err := configureE2ERelease("http://client:18090/", "v0.0.0-e2e"); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"", "latest"} {
		t.Run(version, func(t *testing.T) {
			probes := 0
			oldProbe, oldRun := probeDial, remoteRun
			t.Cleanup(func() { probeDial, remoteRun = oldProbe, oldRun })
			probeDial = func(context.Context, *gossh.Client, string) (net.Conn, error) {
				probes++
				if probes == 1 {
					return nil, errors.New("refused")
				}
				left, right := net.Pipe()
				t.Cleanup(func() { _ = right.Close() })
				return left, nil
			}
			var install string
			remoteRun = func(_ *gossh.Client, command string, _ map[string]string) ([]byte, []byte, error) {
				if strings.Contains(command, "uname") {
					return []byte("Linux\naarch64\n"), nil, nil
				}
				install = command
				return nil, nil, nil
			}
			if err := Ensure(context.Background(), &gossh.Client{}, 56788, version); err != nil {
				t.Fatal(err)
			}
			want := "http://client:18090/v0.0.0-e2e/sship_v0.0.0-e2e_linux_arm64.zip"
			if !strings.Contains(install, want) || strings.Contains(install, "github.com") {
				t.Fatalf("install URL = %q, want only local %q", install, want)
			}
		})
	}
}
