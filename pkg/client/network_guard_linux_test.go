//go:build linux && !android

package client

import (
	"bytes"
	"context"
	"net"
	"testing"

	"github.com/miekg/dns"
)

func TestLinuxDNSGuardRestoresExactOriginalBytes(t *testing.T) {
	oldAppend, oldRead, oldRestore := appendDNS, readDNSBytes, restoreDNSBytes
	t.Cleanup(func() { appendDNS, readDNSBytes, restoreDNSBytes = oldAppend, oldRead, oldRestore })
	original := []byte("# generated; keep layout\n\nnameserver 127.0.0.11 # Docker DNS\ndomain example.test\nsortlist 192.0.2.0/255.255.255.0\nunknown-directive keep-me\noptions  ndots:0\n")
	readDNSBytes = func() ([]byte, error) { return append([]byte(nil), original...), nil }
	appendDNS = func(context.Context, dns.ClientConfig, *net.Interface) error { return nil }
	restores := 0
	restoreDNSBytes = func(restored []byte) error {
		restores++
		if !bytes.Equal(restored, original) {
			t.Fatalf("restored bytes differ:\n%q\nwant:\n%q", restored, original)
		}
		return nil
	}
	guard, err := newDNSGuard(context.Background(), []string{"172.28.1.53"}, &net.Interface{Name: "test0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Restore(); err != nil {
		t.Fatal(err)
	}
	if restores != 1 {
		t.Fatalf("raw restores = %d, want 1", restores)
	}
}
