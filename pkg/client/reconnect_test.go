package client

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"testing"

	"github.com/wencaiwulue/sship/pkg/ssh"
)

// dialError builds the error a session returns when it cannot reach the
// server, the way pkg/ssh and the engine wrap it.
func dialError(message string) error {
	return fmt.Errorf("ssh dial: dial SSH sshd:22: %w: %w", errors.New(message), ssh.ErrSSHConnect)
}

func TestRetriableConnectFailure(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		// Transient: nothing the user can fix by editing anything.
		{"dns server failing", dialError("dial tcp: lookup sshd on 127.0.0.11:53: server misbehaving"), true},
		{"dial timeout", dialError("dial tcp 203.0.113.10:22: i/o timeout"), true},
		{"network unreachable", dialError("dial tcp 203.0.113.10:22: connect: network is unreachable"), true},
		{"handshake interrupted", fmt.Errorf("ssh dial: %w", ssh.ErrSSHConnect), true},
		// Permanent: the same list Android uses.
		{"connection refused", dialError("dial tcp 203.0.113.10:22: connect: connection refused"), false},
		{"no such host", dialError("dial tcp: lookup ssh.example.com: no such host"), false},
		{"host key changed", dialError("ssh: handshake failed: host key changed for sshd:22"), false},
		{"password rejected", dialError("ssh: handshake failed: unable to authenticate, attempted methods [none password], no supported methods remain"), false},
		{"key rejected", fmt.Errorf("ssh dial: %w: %w", errors.New("ssh: handshake failed: publickey"), ssh.ErrSSHConnect), false},
		{"invalid mode", errors.New(`invalid mode "bogus"`), false},
		{"key file missing", errors.New("cannot read SSH key file"), false},
		{"tun unavailable", errors.New("create tun device: operation not permitted"), false},
		{"install failed", errors.New("install server: download release: 404"), false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := retriableConnectFailure(c.err); got != c.want {
				t.Fatalf("retriableConnectFailure(%v) = %v, want %v", c.err, got, c.want)
			}
		})
	}
}

// quotedLiterals returns every string literal inside text.
func quotedLiterals(text string) []string {
	matches := regexp.MustCompile(`"([^"\n]*)"`).FindAllStringSubmatch(text, -1)
	literals := make([]string, 0, len(matches))
	for _, match := range matches {
		literals = append(literals, match[1])
	}
	sort.Strings(literals)
	return literals
}

// The CLI and Android must classify the same failures as permanent. Android
// keeps its own list because its unit tests cannot call Go; this test reads
// both sources and fails when a marker is added or removed on one side only.
func TestPermanentConnectMarkersMatchAndroid(t *testing.T) {
	source, err := os.ReadFile(androidServiceSource)
	if err != nil {
		t.Fatalf("read the Android service: %v", err)
	}
	kotlin := string(source)

	permanent := regexp.MustCompile(`(?s)permanentMarkers = listOf\((.*?)\)`).FindStringSubmatch(kotlin)
	if permanent == nil {
		t.Fatal("permanentMarkers list not found in the Android service")
	}
	want := quotedLiterals(permanent[1])
	if got := sortedMarkers(permanentConnectMarkers); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("CLI permanent markers %v differ from Android %v", got, want)
	}

	auth := regexp.MustCompile(`(?s)fun isAuthFailure\(msg: String\): Boolean =(.*?)\n\n`).FindStringSubmatch(kotlin)
	if auth == nil {
		t.Fatal("isAuthFailure not found in the Android service")
	}
	wantAuth := quotedLiterals(auth[1])
	gotAuth := sortedMarkers(connectAuthMarkers, connectHandshakeAuthMarkers, []string{connectHandshakeMarker})
	if fmt.Sprint(gotAuth) != fmt.Sprint(wantAuth) {
		t.Fatalf("CLI authentication markers %v differ from Android %v", gotAuth, wantAuth)
	}
}

// sortedMarkers returns a sorted copy of the given markers, in the shape
// quotedLiterals returns for the Kotlin source.
func sortedMarkers(markers ...[]string) []string {
	all := slices.Concat(markers...)
	slices.Sort(all)
	return all
}
