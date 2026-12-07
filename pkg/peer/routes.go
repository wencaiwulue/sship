package peer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"runtime/debug"
	"sort"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/tun"
)

var (
	addPeerHostRoute    = tun.AddPeerHostRoute
	deletePeerHostRoute = tun.DeletePeerHostRoute
	newPeerRouteTimer   = func(delay time.Duration) peerRouteTimer {
		return &systemPeerRouteTimer{timer: time.NewTimer(delay)}
	}
	// peerRouteReconcileHook observes the desired set after each reconcile attempt.
	// It is nil in production and used by the e2e-tagged lifecycle barrier.
	peerRouteReconcileHook func([]string, error)
)

// ErrPeerHostRouteExists reports that a desired address is occupied by a
// foreign route. The route remains unsynced and is never adopted or deleted.
var ErrPeerHostRouteExists = errors.New("peer host route already exists")

var peerRouteRetryDelays = [...]time.Duration{
	time.Second,
	2 * time.Second,
	4 * time.Second,
	8 * time.Second,
	16 * time.Second,
	30 * time.Second,
}

type peerRouteTimer interface {
	channel() <-chan time.Time
	stop() bool
}

type systemPeerRouteTimer struct {
	timer *time.Timer
}

func (t *systemPeerRouteTimer) channel() <-chan time.Time { return t.timer.C }

func (t *systemPeerRouteTimer) stop() bool {
	stopped := t.timer.Stop()
	if !stopped {
		select {
		case <-t.timer.C:
		default:
		}
	}
	return stopped
}

type peerRouteCommandKind uint8

const (
	peerRouteSetOwnAddress peerRouteCommandKind = iota
	peerRouteReconcile
	peerRouteClose
)

type peerRouteCommand struct {
	kind      peerRouteCommandKind
	address   string
	addresses []string
	result    chan error
}

// PeerRouteManager owns exactly the host routes it successfully installs.
// Its actor serializes snapshots, retries and cleanup for one TUN device.
type PeerRouteManager struct {
	device   string
	commands chan peerRouteCommand
	actor    *lifecycle.Actor

	closeOnce sync.Once
	closeErr  error
}

func newPeerRouteManager(device string) *PeerRouteManager {
	manager := &PeerRouteManager{device: device, commands: make(chan peerRouteCommand)}
	manager.actor = lifecycle.Start(context.Background(), "peer-route-manager", manager.run)
	return manager
}

// SetOwnAddress sets the registered address excluded from every snapshot. It
// does not install a route and becomes a no-op after Close.
func (m *PeerRouteManager) SetOwnAddress(address string) {
	if m == nil {
		return
	}
	select {
	case m.commands <- peerRouteCommand{kind: peerRouteSetOwnAddress, address: address}:
	case <-m.actor.Done():
	}
}

// Reconcile validates and applies a complete snapshot. New routes are added
// before removed routes are deleted; only successful additions become owned.
func (m *PeerRouteManager) Reconcile(addresses []string) error {
	if m == nil {
		return net.ErrClosed
	}
	command := peerRouteCommand{
		kind: peerRouteReconcile, addresses: append([]string(nil), addresses...), result: make(chan error, 1),
	}
	select {
	case m.commands <- command:
		return m.awaitCommand(command.result)
	case <-m.actor.Done():
		return m.terminalError()
	}
}

// Close synchronously cancels retries and deletes every route still owned by
// the manager. It is idempotent, safe for concurrent callers, and returns the
// same joined cleanup error to every caller.
func (m *PeerRouteManager) Close() error {
	if m == nil {
		return nil
	}
	m.closeOnce.Do(func() {
		command := peerRouteCommand{kind: peerRouteClose, result: make(chan error, 1)}
		select {
		case m.commands <- command:
			m.closeErr = m.awaitCommand(command.result)
		case <-m.actor.Done():
			m.closeErr = m.terminalError()
		}
		m.closeErr = errors.Join(m.closeErr, m.actor.Wait())
	})
	return m.closeErr
}

func (m *PeerRouteManager) awaitCommand(result <-chan error) error {
	select {
	case err := <-result:
		return err
	case <-m.actor.Done():
		// A normal close publishes its result immediately before actor exit. Prefer
		// that result if both channels became ready in the same scheduling window.
		select {
		case err := <-result:
			return err
		default:
			return m.terminalError()
		}
	}
}

func (m *PeerRouteManager) terminalError() error {
	if err := m.actor.Wait(); err != nil {
		return err
	}
	return net.ErrClosed
}

func (m *PeerRouteManager) run(ctx context.Context, _ *lifecycle.Actor) error {
	owned := make(map[netip.Addr]struct{})
	normalExit := false
	defer func() {
		if !normalExit {
			if err := m.deleteOwnedPeerRoutesSafely(owned); err != nil {
				log.Warnf("peer route cleanup after abnormal exit: %v", err)
			}
		}
	}()
	var desired map[netip.Addr]struct{}
	var ownAddress netip.Addr
	var ownAddressValid bool
	var retryTimer peerRouteTimer
	var retryChannel <-chan time.Time
	retryAttempt := 0

	stopRetry := func() {
		if retryTimer != nil {
			retryTimer.stop()
			retryTimer = nil
			retryChannel = nil
		}
	}
	scheduleRetry := func() {
		retryTimer = newPeerRouteTimer(peerRouteRetryDelay(retryAttempt))
		retryChannel = retryTimer.channel()
		if retryAttempt < len(peerRouteRetryDelays) {
			retryAttempt++
		}
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case command := <-m.commands:
			switch command.kind {
			case peerRouteSetOwnAddress:
				ownAddressValid = false
				if parsed, err := netip.ParseAddr(command.address); err == nil && parsed.Is4() {
					ownAddress = parsed
					ownAddressValid = true
				}
			case peerRouteReconcile:
				next, err := validatePeerRouteSnapshot(command.addresses, ownAddress, ownAddressValid)
				if err != nil {
					command.result <- err
					continue
				}
				stopRetry()
				retryAttempt = 0
				desired = next
				err = m.applyPeerRoutes(owned, desired)
				if peerRouteReconcileHook != nil {
					sorted := sortedPeerRouteAddresses(desired)
					observed := make([]string, 0, len(sorted))
					for _, address := range sorted {
						observed = append(observed, address.String())
					}
					peerRouteReconcileHook(observed, err)
				}
				if err != nil {
					scheduleRetry()
				}
				command.result <- err
			case peerRouteClose:
				stopRetry()
				command.result <- m.deleteOwnedPeerRoutes(owned)
				normalExit = true
				return nil
			}
		case <-retryChannel:
			retryTimer = nil
			retryChannel = nil
			if err := m.applyPeerRoutes(owned, desired); err != nil {
				scheduleRetry()
			}
		}
	}
}

func validatePeerRouteSnapshot(addresses []string, ownAddress netip.Addr, ownAddressValid bool) (map[netip.Addr]struct{}, error) {
	desired := make(map[netip.Addr]struct{}, len(addresses))
	for _, address := range addresses {
		parsed, err := netip.ParseAddr(address)
		if err != nil || !parsed.Is4() {
			return nil, fmt.Errorf("invalid peer route address %q", address)
		}
		if _, exists := desired[parsed]; exists {
			return nil, fmt.Errorf("duplicate peer route address %q", address)
		}
		desired[parsed] = struct{}{}
	}
	if ownAddressValid {
		delete(desired, ownAddress)
	}
	return desired, nil
}

func (m *PeerRouteManager) applyPeerRoutes(owned, desired map[netip.Addr]struct{}) error {
	var errs []error
	for _, address := range sortedPeerRouteAddresses(desired) {
		if _, exists := owned[address]; exists {
			continue
		}
		installed, err := addPeerHostRoute(m.device, net.IP(address.AsSlice()))
		if err != nil {
			errs = append(errs, fmt.Errorf("add peer route %s: %w", address, err))
			continue
		}
		if !installed {
			errs = append(errs, fmt.Errorf("add peer route %s: %w", address, ErrPeerHostRouteExists))
			continue
		}
		owned[address] = struct{}{}
	}
	for _, address := range sortedPeerRouteAddresses(owned) {
		if _, wanted := desired[address]; wanted {
			continue
		}
		if err := deletePeerHostRoute(m.device, net.IP(address.AsSlice())); err != nil {
			errs = append(errs, fmt.Errorf("delete peer route %s: %w", address, err))
			continue
		}
		delete(owned, address)
	}
	err := errors.Join(errs...)
	if err != nil {
		log.Warnf("peer route reconciliation degraded: %v", err)
	}
	return err
}

func (m *PeerRouteManager) deleteOwnedPeerRoutes(owned map[netip.Addr]struct{}) error {
	var errs []error
	for _, address := range sortedPeerRouteAddresses(owned) {
		if err := deletePeerHostRoute(m.device, net.IP(address.AsSlice())); err != nil {
			errs = append(errs, fmt.Errorf("delete peer route %s during close: %w", address, err))
			continue
		}
		delete(owned, address)
	}
	return errors.Join(errs...)
}

func (m *PeerRouteManager) deleteOwnedPeerRoutesSafely(owned map[netip.Addr]struct{}) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = &lifecycle.PanicError{
				Worker: "peer-route-manager-cleanup", Value: value, Stack: debug.Stack(),
			}
		}
	}()
	return m.deleteOwnedPeerRoutes(owned)
}

func sortedPeerRouteAddresses(set map[netip.Addr]struct{}) []netip.Addr {
	addresses := make([]netip.Addr, 0, len(set))
	for address := range set {
		addresses = append(addresses, address)
	}
	sort.Slice(addresses, func(i, j int) bool { return addresses[i].Less(addresses[j]) })
	return addresses
}

func peerRouteRetryDelay(attempt int) time.Duration {
	if attempt >= len(peerRouteRetryDelays) {
		return peerRouteRetryDelays[len(peerRouteRetryDelays)-1]
	}
	return peerRouteRetryDelays[attempt]
}
