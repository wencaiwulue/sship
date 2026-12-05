package server

import (
	"errors"
	"fmt"
	"sync"
	"testing"
)

func TestAddressPoolValidation(t *testing.T) {
	pool, err := newAddressPool("10.42.0.0/30")
	if err != nil {
		t.Fatalf("newAddressPool(valid) error = %v", err)
	}
	if got := pool.CIDR(); got != "10.42.0.0/30" {
		t.Fatalf("CIDR() = %q, want %q", got, "10.42.0.0/30")
	}

	for _, cidr := range []string{
		"",
		"not-a-cidr",
		"198.18.0.0/33",
		"2001:db8::/64",
		"::ffff:198.18.0.0/120",
	} {
		t.Run(cidr, func(t *testing.T) {
			if _, err := newAddressPool(cidr); err == nil {
				t.Fatalf("newAddressPool(%q) succeeded, want error", cidr)
			}
		})
	}
}

func TestAddressPoolAllocatesSequentialHosts(t *testing.T) {
	pool, err := newAddressPool("198.18.0.0/29")
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"198.18.0.2", "198.18.0.3", "198.18.0.4"} {
		got, err := pool.Allocate("")
		if err != nil || got != want {
			t.Fatalf("allocation %d = %q, %v; want %q", i, got, err, want)
		}
	}
}

func TestAddressPoolRestoresPreferredLease(t *testing.T) {
	pool, err := newAddressPool("198.18.0.0/16")
	if err != nil {
		t.Fatal(err)
	}
	first, err := pool.Allocate("")
	if err != nil || first != "198.18.0.2" {
		t.Fatalf("Allocate = %q, %v", first, err)
	}
	pool.Release(first)
	restored, err := pool.Allocate(first)
	if err != nil || restored != first {
		t.Fatalf("preferred Allocate = %q, %v; want %q", restored, err, first)
	}
}

func TestAddressPoolRejectsPreferredConflict(t *testing.T) {
	pool, err := newAddressPool("198.18.0.0/30")
	if err != nil {
		t.Fatal(err)
	}
	address, err := pool.Allocate("")
	if err != nil {
		t.Fatal(err)
	}
	got, err := pool.Allocate(address)
	if got != "" {
		t.Errorf("conflicting Allocate address = %q, want empty", got)
	}
	if !errors.Is(err, errAddressConflict) {
		t.Fatalf("conflicting Allocate error = %v, want address_conflict", err)
	}
}

func TestAddressPoolRejectsOutOfPoolPreferred(t *testing.T) {
	for _, preferred := range []string{
		"not-an-ip",
		"2001:db8::2",
		"::ffff:198.18.0.2",
		"198.19.0.2",
		"198.18.0.0", // Network address.
		"198.18.0.1", // Reserved gateway address.
		"198.18.0.3", // Broadcast address for the /30 pool.
	} {
		t.Run(preferred, func(t *testing.T) {
			pool, err := newAddressPool("198.18.0.0/30")
			if err != nil {
				t.Fatal(err)
			}
			got, err := pool.Allocate(preferred)
			if got != "" {
				t.Errorf("Allocate address = %q, want empty", got)
			}
			if !errors.Is(err, errAddressOutOfPool) {
				t.Fatalf("Allocate error = %v, want address_out_of_pool", err)
			}
		})
	}
}

func TestAddressPoolExhaustionAndReleaseReuse(t *testing.T) {
	pool, err := newAddressPool("198.18.0.0/30")
	if err != nil {
		t.Fatal(err)
	}
	first, err := pool.Allocate("")
	if err != nil || first != "198.18.0.2" {
		t.Fatalf("first Allocate = %q, %v", first, err)
	}
	if got, err := pool.Allocate(""); got != "" || !errors.Is(err, errPoolExhausted) {
		t.Fatalf("exhausted Allocate = %q, %v; want pool_exhausted", got, err)
	}

	pool.Release(first)
	pool.Release(first) // Releasing an inactive lease is a no-op.
	pool.Release("198.18.0.99")
	reused, err := pool.Allocate("")
	if err != nil || reused != first {
		t.Fatalf("Allocate after Release = %q, %v; want %q", reused, err, first)
	}
}

func TestAddressPoolWithoutUsableHosts(t *testing.T) {
	for _, cidr := range []string{"198.18.0.0/31", "198.18.0.2/32"} {
		t.Run(cidr, func(t *testing.T) {
			pool, err := newAddressPool(cidr)
			if err != nil {
				t.Fatalf("newAddressPool(%q) error = %v", cidr, err)
			}
			if got, err := pool.Allocate(""); got != "" || !errors.Is(err, errPoolExhausted) {
				t.Fatalf("Allocate = %q, %v; want pool_exhausted", got, err)
			}
		})
	}
}

func TestAddressPoolConcurrentAllocationIsAtomic(t *testing.T) {
	pool, err := newAddressPool("10.0.0.0/24")
	if err != nil {
		t.Fatal(err)
	}

	const allocations = 128
	start := make(chan struct{})
	results := make(chan string, allocations)
	errs := make(chan error, allocations)
	var wg sync.WaitGroup
	for i := 0; i < allocations; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			address, err := pool.Allocate("")
			if err != nil {
				errs <- err
				return
			}
			results <- address
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)

	for err := range errs {
		t.Errorf("concurrent Allocate error = %v", err)
	}
	seen := make(map[string]struct{}, allocations)
	for address := range results {
		if _, ok := seen[address]; ok {
			t.Errorf("duplicate concurrent allocation %q", address)
		}
		seen[address] = struct{}{}
	}
	if len(seen) != allocations {
		t.Errorf("unique allocations = %d, want %d", len(seen), allocations)
	}
}

func TestAddressPoolConcurrentPreferredConflict(t *testing.T) {
	pool, err := newAddressPool("10.0.0.0/30")
	if err != nil {
		t.Fatal(err)
	}

	const contenders = 32
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, contenders)
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			address, err := pool.Allocate("10.0.0.2")
			if err == nil {
				if address != "10.0.0.2" {
					errs <- fmt.Errorf("contender %d address = %q", id, address)
				}
				return
			}
			if !errors.Is(err, errAddressConflict) {
				errs <- fmt.Errorf("contender %d error = %v", id, err)
			}
		}(i)
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if got := len(pool.active); got != 1 {
		t.Errorf("active addresses = %d, want exactly one successful allocation", got)
	}
}
