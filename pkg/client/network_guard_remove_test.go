//go:build !linux || android

package client

import (
	"context"
	"errors"
	"net"
	"reflect"
	"testing"

	"github.com/miekg/dns"
)

func TestPlatformDNSGuardRetainsRemoveBehavior(t *testing.T) {
	oldAppend, oldRemove := appendDNS, removeDNS
	t.Cleanup(func() { appendDNS, removeDNS = oldAppend, oldRemove })
	want := errors.New("platform remove failed")
	var order []string
	appendDNS = func(context.Context, dns.ClientConfig, *net.Interface) error {
		order = append(order, "append")
		return nil
	}
	removeDNS = func(_ context.Context, config dns.ClientConfig, device *net.Interface) error {
		order = append(order, "remove")
		if !reflect.DeepEqual(config.Servers, []string{"1.1.1.1"}) || device.Name != "test0" {
			t.Fatalf("Remove config/device = %+v/%v", config, device)
		}
		return want
	}
	guard, err := newDNSGuard(context.Background(), []string{"1.1.1.1"}, &net.Interface{Name: "test0"})
	if err != nil {
		t.Fatal(err)
	}
	if err := guard.Restore(); !errors.Is(err, want) {
		t.Fatalf("Restore = %v, want platform Remove error", err)
	}
	if wantOrder := []string{"append", "remove"}; !reflect.DeepEqual(order, wantOrder) {
		t.Fatalf("platform DNS calls = %v, want %v", order, wantOrder)
	}
}
