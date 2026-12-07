package client

import (
	"context"
	"errors"
	"net"
	"reflect"
	"testing"

	"github.com/miekg/dns"
)

func TestDNSGuardRestoreUsesPlatformSnapshotExactlyOnce(t *testing.T) {
	oldAppend, oldSnapshot := appendDNS, snapshotDNS
	t.Cleanup(func() { appendDNS, snapshotDNS = oldAppend, oldSnapshot })
	want := errors.New("restore failed")
	var order []string
	snapshotDNS = func(context.Context, dns.ClientConfig, *net.Interface) (func() error, error) {
		order = append(order, "snapshot")
		return func() error {
			order = append(order, "restore")
			return want
		}, nil
	}
	appendDNS = func(context.Context, dns.ClientConfig, *net.Interface) error {
		order = append(order, "append")
		return nil
	}
	guard, err := newDNSGuard(context.Background(), []string{"1.1.1.1"}, &net.Interface{Name: "test0"})
	if err != nil {
		t.Fatal(err)
	}
	firstRestore := guard.Restore()
	secondRestore := guard.Restore()
	if !errors.Is(firstRestore, want) || !errors.Is(secondRestore, want) {
		t.Fatalf("Restore results = %v, %v; want stable %v", firstRestore, secondRestore, want)
	}
	if wantOrder := []string{"snapshot", "append", "restore"}; !reflect.DeepEqual(order, wantOrder) {
		t.Fatalf("DNS lifecycle calls = %v, want %v", order, wantOrder)
	}
}

func TestDNSGuardSnapshotFailureAbortsStartupWithoutAppend(t *testing.T) {
	oldAppend, oldSnapshot := appendDNS, snapshotDNS
	t.Cleanup(func() { appendDNS, snapshotDNS = oldAppend, oldSnapshot })
	want := errors.New("snapshot failed")
	snapshotDNS = func(context.Context, dns.ClientConfig, *net.Interface) (func() error, error) {
		return nil, want
	}
	appends := 0
	appendDNS = func(context.Context, dns.ClientConfig, *net.Interface) error {
		appends++
		return nil
	}
	guard, err := newDNSGuard(context.Background(), []string{"1.1.1.1"}, &net.Interface{Name: "test0"})
	if guard != nil || !errors.Is(err, want) {
		t.Fatalf("newDNSGuard = %v, %v; want nil, snapshot error", guard, err)
	}
	if appends != 0 {
		t.Fatalf("Append called %d times after snapshot failure", appends)
	}
}

func TestDNSGuardAppendFailureDoesNotRestore(t *testing.T) {
	oldAppend, oldSnapshot := appendDNS, snapshotDNS
	t.Cleanup(func() { appendDNS, snapshotDNS = oldAppend, oldSnapshot })
	want := errors.New("append failed")
	restores := 0
	snapshotDNS = func(context.Context, dns.ClientConfig, *net.Interface) (func() error, error) {
		return func() error { restores++; return nil }, nil
	}
	appendDNS = func(context.Context, dns.ClientConfig, *net.Interface) error { return want }
	guard, err := newDNSGuard(context.Background(), []string{"1.1.1.1"}, &net.Interface{Name: "test0"})
	if guard != nil || !errors.Is(err, want) {
		t.Fatalf("newDNSGuard = %v, %v; want nil, append error", guard, err)
	}
	if restores != 0 {
		t.Fatalf("Restore called %d times after failed Append", restores)
	}
}
