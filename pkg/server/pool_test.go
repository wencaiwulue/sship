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

func TestAddressPoolFallsBackWhenPreferredIsUnavailable(t *testing.T) {
	pool := newAddressPoolOrFail(t, "198.18.0.0/16")
	first, err := pool.Allocate("198.18.0.2")
	if err != nil || first != "198.18.0.2" {
		t.Fatalf("first Allocate = %q, %v; want the preferred address", first, err)
	}
	// Already allocated to another peer: the next free address is used.
	second, err := pool.Allocate("198.18.0.2")
	if err != nil || second != "198.18.0.3" {
		t.Fatalf("conflicting Allocate = %q, %v; want 198.18.0.3", second, err)
	}
	// Outside the pool: the next free address is used.
	third, err := pool.Allocate("203.0.113.9")
	if err != nil || third != "198.18.0.4" {
		t.Fatalf("out-of-pool Allocate = %q, %v; want 198.18.0.4", third, err)
	}
	// Not an IP address at all: still the next free address.
	fourth, err := pool.Allocate("not-an-address")
	if err != nil || fourth != "198.18.0.5" {
		t.Fatalf("invalid Allocate = %q, %v; want 198.18.0.5", fourth, err)
	}
	pool.Release("198.18.0.2")
	if again, err := pool.Allocate("198.18.0.2"); err != nil || again != "198.18.0.2" {
		t.Fatalf("released preferred Allocate = %q, %v; want 198.18.0.2", again, err)
	}
}

func TestAddressPoolFallbackReportsExhaustion(t *testing.T) {
	pool := newAddressPoolOrFail(t, "198.18.0.0/31") // no usable host addresses
	if address, err := pool.Allocate("203.0.113.9"); !errors.Is(err, errPoolExhausted) || address != "" {
		t.Fatalf("exhausted Allocate = %q, %v; want pool_exhausted", address, err)
	}
}

func newAddressPoolOrFail(t *testing.T, cidr string) *addressPool {
	t.Helper()
	pool, err := newAddressPool(cidr)
	if err != nil {
		t.Fatal(err)
	}
	return pool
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

func TestAddressPoolConcurrentPreferredFallback(t *testing.T) {
	pool, err := newAddressPool("10.0.0.0/24")
	if err != nil {
		t.Fatal(err)
	}

	// Every contender asks for the same preferred address: exactly one gets it and
	// the others each receive a different free address.
	const contenders = 32
	start := make(chan struct{})
	results := make(chan string, contenders)
	errs := make(chan error, contenders)
	var wg sync.WaitGroup
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			address, err := pool.Allocate("10.0.0.2")
			if err != nil {
				errs <- fmt.Errorf("contender %d error = %w", id, err)
				return
			}
			results <- address
		}(i)
	}
	close(start)
	wg.Wait()
	close(results)
	close(errs)

	for err := range errs {
		t.Error(err)
	}
	preferred := 0
	seen := make(map[string]struct{}, contenders)
	for address := range results {
		if _, ok := seen[address]; ok {
			t.Errorf("duplicate concurrent allocation %q", address)
		}
		seen[address] = struct{}{}
		if address == "10.0.0.2" {
			preferred++
		}
	}
	if preferred != 1 {
		t.Errorf("allocations of the preferred address = %d, want exactly one", preferred)
	}
	if len(seen) != contenders {
		t.Errorf("unique allocations = %d, want %d", len(seen), contenders)
	}
	if got := len(pool.active); got != contenders {
		t.Errorf("active addresses = %d, want %d", got, contenders)
	}
}
