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

var (
	errAddressConflict  = errors.New("address_conflict")
	errAddressOutOfPool = errors.New("address_out_of_pool")
	errPoolExhausted    = errors.New("pool_exhausted")
)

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

func (p *addressPool) Allocate(preferred string) (string, error) {
	if preferred != "" {
		return p.allocatePreferred(preferred)
	}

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

func (p *addressPool) allocatePreferred(preferred string) (string, error) {
	parsed, err := netip.ParseAddr(preferred)
	if err != nil || !parsed.Is4() {
		return "", fmt.Errorf("%w: preferred address %q is not IPv4", errAddressOutOfPool, preferred)
	}
	raw := parsed.As4()
	value := binary.BigEndian.Uint32(raw[:])
	if !p.network.Contains(net.IP(raw[:])) || !p.usable(value) {
		return "", fmt.Errorf("%w: preferred address %q is not an allocatable host in %s", errAddressOutOfPool, preferred, p.CIDR())
	}

	address := parsed.String()
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.active[address]; ok {
		return "", fmt.Errorf("%w: preferred address %s is already allocated", errAddressConflict, address)
	}
	p.active[address] = struct{}{}
	return address, nil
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
