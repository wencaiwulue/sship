package client

import (
	"context"
	"errors"
	"net"
	"testing"

	"github.com/miekg/dns"

	pkgdns "github.com/wencaiwulue/sship/pkg/dns"
)

func TestDNSGuardRestoresExactPreClientResolver(t *testing.T) {
	oldAppend, oldRead, oldWrite := appendDNS, readDNS, writeDNS
	t.Cleanup(func() { appendDNS, readDNS, writeDNS = oldAppend, oldRead, oldWrite })
	original := &pkgdns.ResolvConf{
		Servers: []string{"127.0.0.11"}, Search: []string{"docker.local"}, Options: []string{"ndots:0"},
	}
	readDNS = func() (*pkgdns.ResolvConf, error) { return original, nil }
	appends, writes := 0, 0
	appendDNS = func(context.Context, dns.ClientConfig, *net.Interface) error { appends++; return nil }
	writeDNS = func(restored *pkgdns.ResolvConf) error {
		writes++
		if restored != original {
			t.Fatalf("Restore got resolver %p, want original snapshot %p", restored, original)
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
	if err := guard.Restore(); err != nil {
		t.Fatal(err)
	}
	if appends != 1 || writes != 1 {
		t.Fatalf("Append/Write calls = %d/%d, want 1/1", appends, writes)
	}
}

func TestDNSGuardRestoreIsIdempotent(t *testing.T) {
	oldAppend, oldRead, oldWrite := appendDNS, readDNS, writeDNS
	t.Cleanup(func() { appendDNS, readDNS, writeDNS = oldAppend, oldRead, oldWrite })
	want := errors.New("restore failed")
	appends, writes := 0, 0
	readDNS = func() (*pkgdns.ResolvConf, error) { return &pkgdns.ResolvConf{}, nil }
	appendDNS = func(context.Context, dns.ClientConfig, *net.Interface) error {
		appends++
		return nil
	}
	writeDNS = func(*pkgdns.ResolvConf) error {
		writes++
		return want
	}
	guard, err := newDNSGuard(context.Background(), []string{"1.1.1.1"}, &net.Interface{Name: "test0"})
	if err != nil {
		t.Fatal(err)
	}
	firstRestore := guard.Restore()
	secondRestore := guard.Restore()
	if !errors.Is(firstRestore, want) || !errors.Is(secondRestore, want) {
		t.Fatalf("Restore results = %v, %v; want %v", firstRestore, secondRestore, want)
	}
	if appends != 1 || writes != 1 {
		t.Fatalf("Append/Write calls = %d/%d, want 1/1", appends, writes)
	}
}

func TestDNSGuardAppendFailureDoesNotRestore(t *testing.T) {
	oldAppend, oldRead, oldWrite := appendDNS, readDNS, writeDNS
	t.Cleanup(func() { appendDNS, readDNS, writeDNS = oldAppend, oldRead, oldWrite })
	want := errors.New("append failed")
	writes := 0
	readDNS = func() (*pkgdns.ResolvConf, error) { return &pkgdns.ResolvConf{}, nil }
	appendDNS = func(context.Context, dns.ClientConfig, *net.Interface) error { return want }
	writeDNS = func(*pkgdns.ResolvConf) error {
		writes++
		return nil
	}
	guard, err := newDNSGuard(context.Background(), []string{"1.1.1.1"}, &net.Interface{Name: "test0"})
	if guard != nil || !errors.Is(err, want) {
		t.Fatalf("newDNSGuard = %v, %v; want nil, append error", guard, err)
	}
	if writes != 0 {
		t.Fatalf("Write called %d times after failed Append", writes)
	}
}
