package server

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync"

	"github.com/wencaiwulue/sship/pkg/config"
)

var errPoolExhausted = errors.New("pool_exhausted")

type addressPool struct {
	network *net.IPNet

	mu        sync.Mutex
	first     uint32
	last      uint32
	next      uint32
	hostCount uint32
	active    map[string]struct{}
}

func newAddressPool(cidr string) (*addressPool, error) {
	network, err := config.ParsePeerAddressPool(cidr)
	if err != nil {
		return nil, err
	}

	base := binary.BigEndian.Uint32(network.IP)
	mask := binary.BigEndian.Uint32(network.Mask)
	broadcast := base | ^mask
	pool := &addressPool{
		network: network,
		active:  make(map[string]struct{}),
	}
	// The network, reserved gateway (.1), and broadcast addresses are not leases.
	if broadcast-base > 2 {
		pool.first = base + 2
		pool.last = broadcast - 1
		pool.next = pool.first
		pool.hostCount = pool.last - pool.first + 1
	}
	return pool, nil
}

func (p *addressPool) CIDR() string {
	return p.network.String()
}

// Allocate returns preferred when it is an unused address of this pool, and
// otherwise the next free address. A preferred address that is malformed,
// outside the pool, or already allocated to another peer is not an error: the
// caller receives a different address and keeps using it.
func (p *addressPool) Allocate(preferred string) (string, error) {
	if address, ok := p.takePreferred(preferred); ok {
		return address, nil
	}
	return p.allocateAny()
}

// takePreferred marks preferred as allocated when it is an unused host
// address of this pool.
func (p *addressPool) takePreferred(preferred string) (string, bool) {
	if preferred == "" {
		return "", false
	}
	parsed, err := netip.ParseAddr(preferred)
	if err != nil || !parsed.Is4() {
		return "", false
	}
	raw := parsed.As4()
	if !p.usable(binary.BigEndian.Uint32(raw[:])) {
		return "", false
	}
	address := parsed.String()
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.active[address]; ok {
		return "", false
	}
	p.active[address] = struct{}{}
	return address, true
}

func (p *addressPool) allocateAny() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	// Advancing the cursor before checking the map visits every host exactly once,
	// including when the scan wraps at the end of the pool.
	for scanned := uint32(0); scanned < p.hostCount; scanned++ {
		candidate := p.next
		if candidate == p.last {
			p.next = p.first
		} else {
			p.next = candidate + 1
		}
		address := ipv4String(candidate)
		if _, ok := p.active[address]; ok {
			continue
		}
		p.active[address] = struct{}{}
		return address, nil
	}
	return "", fmt.Errorf("%w: no available addresses in %s", errPoolExhausted, p.CIDR())
}

func (p *addressPool) usable(value uint32) bool {
	return p.hostCount > 0 && value >= p.first && value <= p.last
}

func (p *addressPool) Release(address string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.active, address)
}

func ipv4String(value uint32) string {
	var raw [4]byte
	binary.BigEndian.PutUint32(raw[:], value)
	return netip.AddrFrom4(raw).String()
}
