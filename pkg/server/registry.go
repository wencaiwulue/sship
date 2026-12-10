package server

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime/debug"
	"sort"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/peer"
)

var errDuplicateClient = errors.New("duplicate_client")

// Lease timings. Variables so tests can shorten them.
var (
	leaseTTL = 5 * time.Minute
	// probeTimeout bounds the wait for an existing client's answer to a
	// liveness probe before its registration is treated as stale.
	probeTimeout = 3 * time.Second
	// leaseExpiryDelay and registryNow are seams for the expiry timer.
	leaseExpiryDelay = time.Until
	registryNow      = time.Now
)

// RegisterResponse is the control protocol response produced by registration.
type RegisterResponse = peer.RegisterResponse

type peerRecord struct {
	sessionID   string
	clientID    string
	displayName string
	address     string
	session     *yamux.Session
}

type peerRegistration struct {
	version          int
	sessionID        string
	clientID         string
	displayName      string
	preferredAddress string
	share            bool
	session          *yamux.Session
	control          net.Conn
}

// leaseState is the time-bounded part of a registration. It is used only
// after the client sent lease_hello; older clients keep a registration that
// is bound to the SSH session alone, as before.
type leaseState struct {
	supported bool
	expiresAt time.Time
}

type registryEntry struct {
	record  peerRecord
	control net.Conn
	writer  *snapshotWriter
	lease   leaseState
}

// pendingProbe is a registration waiting for an existing client's answer to a
// liveness probe. Its reply is sent when the probe is answered or times out.
type pendingProbe struct {
	command registryCommand
	entry   *registryEntry
	probeID uint64
}

type registryCommandKind uint8

const (
	registryRegister registryCommandKind = iota
	registrySubscribe
	registryUnregister
	registryWatcherUnregister
	registryWriterUnregister
	registryLookup
	registryCurrentSnapshot
	registryControlMessage
)

type registryCommand struct {
	kind         registryCommandKind
	registration peerRegistration
	sessionID    string
	address      string
	entry        *registryEntry
	cause        error
	message      peer.LeaseMessage
	reply        chan registryReply
}

type registryReply struct {
	response RegisterResponse
	record   peerRecord
	snapshot PeerSnapshot
	ok       bool
	err      error
}

type registryState struct {
	byAddress map[string]*registryEntry
	bySession map[string]*registryEntry
	byClient  map[string]*registryEntry
	watchers  sync.WaitGroup

	// Watcher-driven cleanup has no public caller to receive its errors. Keep
	// them for the synchronous Close result instead of discarding them.
	backgroundErr error
	fatalErr      error
	revision      uint64

	watcherFatal chan error
	pendingProbe *pendingProbe
	probeTimer   *time.Timer
	expiryTimer  *time.Timer
	nextProbeID  uint64
}

// PeerRegistry serializes registration state in its event loop. Register takes
// ownership of the registration stream on every outcome: failed registrations
// close it, and successful registrations keep it until revocation or Close.
type PeerRegistry struct {
	ctx      context.Context
	cancel   context.CancelFunc
	pool     *addressPool
	commands chan registryCommand
	done     chan struct{}

	closeOnce sync.Once
	mu        sync.RWMutex
	closed    bool
	result    error

	// startWatcher must not launch run before returning false or panicking.
	// The event loop owns WaitGroup admission and rolls it back on either path.
	startWatcher func(run func()) bool

	// Revocation notifications are data, not callbacks executed by the event
	// loop. The queue survives Close so the server can drain every event.
	revocationMu    sync.Mutex
	revocations     []string
	revocationReady chan struct{}
}

func newPeerRegistry(parent context.Context, pool *addressPool) *PeerRegistry {
	ctx, cancel := context.WithCancel(parent)
	registry := &PeerRegistry{
		ctx:      ctx,
		cancel:   cancel,
		pool:     pool,
		commands: make(chan registryCommand),
		done:     make(chan struct{}),
		startWatcher: func(run func()) bool {
			go run()
			return true
		},
		revocationReady: make(chan struct{}, 1),
	}
	go registry.run()
	return registry
}

// Register validates and atomically publishes a peer and its address lease.
func (r *PeerRegistry) Register(registration peerRegistration) (RegisterResponse, error) {
	command := registryCommand{
		kind:         registryRegister,
		registration: registration,
		reply:        make(chan registryReply, 1),
	}
	reply, transferred := r.execute(command)
	if !transferred && registration.control != nil {
		reply.err = errors.Join(reply.err, closeRegistryControl(registration.control))
	}
	return reply.response, reply.err
}

// Subscribe takes ownership of control on every outcome, publishes no address,
// and queues the current snapshot before returning.
func (r *PeerRegistry) Subscribe(sessionID, clientID, displayName string, control net.Conn) error {
	registration := peerRegistration{
		version: peer.ControlProtocolVersion, sessionID: sessionID, clientID: clientID,
		displayName: displayName, control: control,
	}
	command := registryCommand{
		kind: registrySubscribe, registration: registration, reply: make(chan registryReply, 1),
	}
	reply, transferred := r.execute(command)
	if !transferred && control != nil {
		reply.err = errors.Join(reply.err, closeRegistryControl(control))
	}
	return reply.err
}

// CurrentSnapshot returns a sorted copy of the currently shared peer set.
func (r *PeerRegistry) CurrentSnapshot() PeerSnapshot {
	command := registryCommand{kind: registryCurrentSnapshot, reply: make(chan registryReply, 1)}
	reply, _ := r.execute(command)
	if reply.err != nil {
		return Snapshot(nil, 0)
	}
	return reply.snapshot
}

// Unregister revokes the current record for sessionID. Unknown IDs are no-ops.
func (r *PeerRegistry) Unregister(sessionID string) error {
	command := registryCommand{
		kind:      registryUnregister,
		sessionID: sessionID,
		reply:     make(chan registryReply, 1),
	}
	reply, _ := r.execute(command)
	return reply.err
}

// Lookup returns a copy of the record currently leasing address.
func (r *PeerRegistry) Lookup(address string) (peerRecord, bool) {
	command := registryCommand{
		kind:    registryLookup,
		address: address,
		reply:   make(chan registryReply, 1),
	}
	reply, _ := r.execute(command)
	return reply.record, reply.ok && reply.err == nil
}

// NextRevocation returns each revoked session ID exactly once. It is safe for
// a consumer to call any registry method, including Close, while handling an
// event. Once Close has completed and the queue is drained it returns
// net.ErrClosed.
func (r *PeerRegistry) NextRevocation(ctx context.Context) (string, error) {
	for {
		if sessionID, ok := r.popRevocation(); ok {
			return sessionID, nil
		}
		select {
		case <-r.revocationReady:
			continue
		case <-r.done:
			if sessionID, ok := r.popRevocation(); ok {
				return sessionID, nil
			}
			return "", net.ErrClosed
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

func (r *PeerRegistry) queueRevocation(sessionID string) {
	r.revocationMu.Lock()
	r.revocations = append(r.revocations, sessionID)
	r.revocationMu.Unlock()
	select {
	case r.revocationReady <- struct{}{}:
	default:
	}
}

func (r *PeerRegistry) popRevocation() (string, bool) {
	r.revocationMu.Lock()
	defer r.revocationMu.Unlock()
	if len(r.revocations) == 0 {
		return "", false
	}
	sessionID := r.revocations[0]
	r.revocations[0] = ""
	r.revocations = r.revocations[1:]
	return sessionID, true
}

// Close rejects new commands, revokes every registration, joins all control
// watchers, and returns the same joined cleanup result to every caller.
func (r *PeerRegistry) Close() error {
	r.closeOnce.Do(func() {
		r.mu.Lock()
		r.closed = true
		r.cancel()
		r.mu.Unlock()
	})
	<-r.done
	return r.result
}

// execute reports whether ownership of a command was transferred to the event
// loop. The command channel is deliberately never closed.
func (r *PeerRegistry) execute(command registryCommand) (registryReply, bool) {
	r.mu.RLock()
	if r.closed {
		r.mu.RUnlock()
		return registryReply{err: net.ErrClosed}, false
	}
	select {
	case r.commands <- command:
		r.mu.RUnlock()
	case <-r.ctx.Done():
		r.mu.RUnlock()
		return registryReply{err: r.terminalError()}, false
	case <-r.done:
		r.mu.RUnlock()
		return registryReply{err: r.terminalError()}, false
	}

	select {
	case reply := <-command.reply:
		return reply, true
	case <-r.done:
		return registryReply{err: r.terminalError()}, true
	}
}

func (r *PeerRegistry) terminalError() error {
	select {
	case <-r.done:
		if r.result != nil {
			return r.result
		}
	default:
	}
	return net.ErrClosed
}

func (r *PeerRegistry) run() {
	err := r.serve()
	r.result = err
	close(r.done)
}

func (r *PeerRegistry) serve() (err error) {
	state := &registryState{
		byAddress: make(map[string]*registryEntry),
		bySession: make(map[string]*registryEntry),
		byClient:  make(map[string]*registryEntry),
	}
	watcherFatal := make(chan error, 1)
	state.watcherFatal = watcherFatal
	defer func() {
		state.stopTimers()
		if value := recover(); value != nil {
			err = errors.Join(err, newRegistryPanic("peer-registry", value))
		}
		r.cancel()
		for _, entry := range state.bySession {
			err = errors.Join(err, r.unregister(state, entry))
		}
		state.watchers.Wait()
		err = errors.Join(err, state.backgroundErr)
	}()

	for {
		// Administrative cancellation wins when a child failure became ready
		// while the event loop was finishing another command.
		if r.ctx.Err() != nil {
			return nil
		}
		// A probe resolved by the probe timer or by an unregister path registers
		// its client outside the command cases below; a panic captured there is
		// the terminal cause, not the next command's result.
		if state.fatalErr != nil {
			return state.fatalErr
		}
		select {
		case <-r.ctx.Done():
			return nil
		case watcherErr := <-watcherFatal:
			if r.ctx.Err() != nil {
				return nil
			}
			return watcherErr
		case <-probeWait(state):
			r.resolveProbe(state, false)
		case <-expiryWait(state):
			r.releaseExpired(state)
			r.armExpiry(state)
		case command := <-r.commands:
			switch command.kind {
			case registryRegister:
				if r.beginProbe(state, command) {
					// The reply is sent by resolveProbe.
					continue
				}
				response, registerErr := r.register(state, command.registration, watcherFatal)
				command.reply <- registryReply{response: response, err: registerErr}
				if state.fatalErr != nil {
					return registerErr
				}
			case registrySubscribe:
				subscribeErr := r.subscribe(state, command.registration, watcherFatal)
				command.reply <- registryReply{err: subscribeErr}
				if state.fatalErr != nil {
					return subscribeErr
				}
			case registryUnregister:
				entry := state.bySession[command.sessionID]
				command.reply <- registryReply{err: r.unregister(state, entry)}
			case registryWatcherUnregister:
				state.backgroundErr = errors.Join(state.backgroundErr, r.unregister(state, command.entry))
			case registryWriterUnregister:
				if state.bySession[command.entry.record.sessionID] == command.entry {
					var writerErr error
					if command.cause != nil {
						writerErr = fmt.Errorf("snapshot writer for session %q: %w", command.entry.record.sessionID, command.cause)
					}
					state.backgroundErr = errors.Join(state.backgroundErr, writerErr, r.unregister(state, command.entry))
				}
			case registryLookup:
				entry, ok := state.byAddress[command.address]
				var record peerRecord
				if ok {
					record = entry.record
				}
				command.reply <- registryReply{record: record, ok: ok}
			case registryCurrentSnapshot:
				command.reply <- registryReply{snapshot: currentRegistrySnapshot(state)}
			case registryControlMessage:
				r.handleControlMessage(state, command.entry, command.message)
				if state.fatalErr != nil {
					return state.fatalErr
				}
			}
		}
	}
}

func (r *PeerRegistry) register(state *registryState, registration peerRegistration, watcherFatal chan<- error) (response RegisterResponse, err error) {
	var (
		address          string
		entry            *registryEntry
		watcherAdmitted  bool
		watcherStarted   bool
		registrationDone bool
	)
	defer func() {
		recovered := recover()
		if registrationDone && recovered == nil {
			return
		}
		// A panic can happen after allocation or between index writes. Remove
		// only this attempt's entries and release the lease before closing.
		if entry != nil {
			if state.byAddress[address] == entry {
				delete(state.byAddress, address)
			}
			if state.bySession[registration.sessionID] == entry {
				delete(state.bySession, registration.sessionID)
			}
			if state.byClient[registration.clientID] == entry {
				delete(state.byClient, registration.clientID)
			}
		}
		if address != "" {
			r.pool.Release(address)
		}
		if watcherAdmitted && !watcherStarted {
			state.watchers.Done()
		}
		if entry != nil && entry.writer != nil {
			err = errors.Join(err, entry.writer.Close())
		} else if registration.control != nil {
			err = errors.Join(err, closeRegistryControl(registration.control))
		}
		if recovered != nil {
			state.fatalErr = newRegistryPanic("peer-registry-register", recovered)
			err = errors.Join(err, state.fatalErr)
		}
	}()

	if err := validateRegistrationRequest(registration); err != nil {
		return RegisterResponse{}, err
	}
	if _, exists := state.byClient[registration.clientID]; exists {
		return RegisterResponse{}, fmt.Errorf("%w: client_id %q is already registered", errDuplicateClient, registration.clientID)
	}
	if _, exists := state.bySession[registration.sessionID]; exists {
		return RegisterResponse{}, fmt.Errorf("invalid_request: session_id %q is already registered", registration.sessionID)
	}
	if !registration.share {
		registrationDone = true
		return RegisterResponse{
			Version:         peer.ControlProtocolVersion,
			PeerAddressPool: r.pool.CIDR(),
		}, nil
	}

	address, err = r.pool.Allocate(registration.preferredAddress)
	if err != nil {
		return RegisterResponse{}, err
	}
	entry = &registryEntry{
		record: peerRecord{
			sessionID:   registration.sessionID,
			clientID:    registration.clientID,
			displayName: registration.displayName,
			address:     address,
			session:     registration.session,
		},
		control: registration.control,
	}
	response = RegisterResponse{
		Version:         peer.ControlProtocolVersion,
		VirtualAddress:  address,
		PeerAddressPool: r.pool.CIDR(),
	}
	state.byAddress[address] = entry
	state.bySession[registration.sessionID] = entry
	state.byClient[registration.clientID] = entry

	state.watchers.Add(1)
	watcherAdmitted = true
	watcherStarted = r.startWatcher(func() {
		r.watchControl(entry, &state.watchers, watcherFatal)
	})
	if !watcherStarted {
		return RegisterResponse{}, errors.New("registry control watcher startup failed")
	}
	entry.writer = newSnapshotWriter(r.ctx, registration.control, registration.clientID)
	if err := r.superviseSnapshotWriter(state, entry, watcherFatal); err != nil {
		return RegisterResponse{}, err
	}
	state.revision++
	snapshot := currentRegistrySnapshot(state)
	entry.writer.Offer(snapshot)
	broadcastRegistrySnapshot(state, snapshot, entry)
	registrationDone = true
	return response, nil
}

// validateRegistrationRequest checks a registration before any state is
// touched. The event loop uses it to decide whether a duplicate needs a
// probe; register reports the same error for an invalid request.
func validateRegistrationRequest(registration peerRegistration) error {
	request := peer.RegisterRequest{
		Version:          registration.version,
		ClientID:         registration.clientID,
		DisplayName:      registration.displayName,
		PreferredAddress: registration.preferredAddress,
		Share:            registration.share,
	}
	if validateErr := request.Validate(); validateErr != nil {
		return fmt.Errorf("invalid_request: %w", validateErr)
	}
	if registration.sessionID == "" {
		return errors.New("invalid_request: session_id must not be empty")
	}
	if registration.control == nil {
		return errors.New("invalid_request: registration control stream is nil")
	}
	return nil
}

func (r *PeerRegistry) subscribe(state *registryState, registration peerRegistration, watcherFatal chan<- error) (err error) {
	var (
		entry            *registryEntry
		watcherAdmitted  bool
		watcherStarted   bool
		registrationDone bool
	)
	defer func() {
		recovered := recover()
		if registrationDone && recovered == nil {
			return
		}
		if entry != nil {
			if state.bySession[registration.sessionID] == entry {
				delete(state.bySession, registration.sessionID)
			}
			if state.byClient[registration.clientID] == entry {
				delete(state.byClient, registration.clientID)
			}
		}
		if watcherAdmitted && !watcherStarted {
			state.watchers.Done()
		}
		if entry != nil && entry.writer != nil {
			err = errors.Join(err, entry.writer.Close())
		} else if registration.control != nil {
			err = errors.Join(err, closeRegistryControl(registration.control))
		}
		if recovered != nil {
			state.fatalErr = newRegistryPanic("peer-registry-subscribe", recovered)
			err = errors.Join(err, state.fatalErr)
		}
	}()

	request := peer.RegisterRequest{
		Version: peer.ControlProtocolVersion, ClientID: registration.clientID,
		DisplayName: registration.displayName,
	}
	if validateErr := request.Validate(); validateErr != nil {
		return fmt.Errorf("invalid_request: %w", validateErr)
	}
	if registration.sessionID == "" {
		return errors.New("invalid_request: session_id must not be empty")
	}
	if registration.control == nil {
		return errors.New("invalid_request: subscription control stream is nil")
	}
	if _, exists := state.byClient[registration.clientID]; exists {
		return fmt.Errorf("%w: client_id %q is already registered", errDuplicateClient, registration.clientID)
	}
	if _, exists := state.bySession[registration.sessionID]; exists {
		return fmt.Errorf("invalid_request: session_id %q is already registered", registration.sessionID)
	}

	entry = &registryEntry{
		record: peerRecord{
			sessionID: registration.sessionID, clientID: registration.clientID,
			displayName: registration.displayName,
		},
		control: registration.control,
	}
	state.bySession[registration.sessionID] = entry
	state.byClient[registration.clientID] = entry
	state.watchers.Add(1)
	watcherAdmitted = true
	watcherStarted = r.startWatcher(func() {
		r.watchControl(entry, &state.watchers, watcherFatal)
	})
	if !watcherStarted {
		return errors.New("registry control watcher startup failed")
	}
	entry.writer = newSnapshotWriter(r.ctx, registration.control, registration.clientID)
	if err := r.superviseSnapshotWriter(state, entry, watcherFatal); err != nil {
		return err
	}
	entry.writer.Offer(currentRegistrySnapshot(state))
	registrationDone = true
	return nil
}

func currentRegistrySnapshot(state *registryState) PeerSnapshot {
	addresses := make([]string, 0, len(state.byAddress))
	for address := range state.byAddress {
		addresses = append(addresses, address)
	}
	sort.Strings(addresses)
	return Snapshot(addresses, state.revision)
}

func broadcastRegistrySnapshot(state *registryState, snapshot PeerSnapshot, exclude *registryEntry) {
	for _, entry := range state.bySession {
		if entry != exclude && entry.writer != nil {
			entry.writer.Offer(snapshot)
		}
	}
}

func (r *PeerRegistry) superviseSnapshotWriter(state *registryState, entry *registryEntry, fatal chan<- error) (err error) {
	state.watchers.Add(1)
	started := false
	defer func() {
		if !started {
			state.watchers.Done()
		}
	}()
	started = r.startWatcher(func() {
		r.watchSnapshotWriter(entry, &state.watchers, fatal)
	})
	if !started {
		return errors.New("registry snapshot writer watcher startup failed")
	}
	return nil
}

func (r *PeerRegistry) watchSnapshotWriter(entry *registryEntry, watchers *sync.WaitGroup, fatal chan<- error) {
	defer watchers.Done()
	defer func() {
		if value := recover(); value != nil {
			select {
			case fatal <- newRegistryPanic("registry-snapshot-writer-watcher", value):
			case <-r.ctx.Done():
			}
		}
	}()

	<-entry.writer.actor.Done()
	if r.ctx.Err() != nil {
		return
	}
	// A writer that ended without an error still means its control stream is
	// gone, for example because the session is shutting down. The entry is
	// revoked either way; a pending lease probe is resolved without waiting
	// for its timeout. The command is a no-op when the entry was already
	// unregistered, which is the case when Close ended the writer.
	err := entry.writer.actor.Wait()
	select {
	case r.commands <- registryCommand{kind: registryWriterUnregister, entry: entry, cause: err}:
	case <-r.ctx.Done():
	}
}

// watchControl reads the client side of a control stream until it closes.
// Data without a recognised type is discarded, as it was before lease
// messages existed: only a client that sent lease_hello sends any. Typed
// messages are handed to the event loop, which owns the registration state.
func (r *PeerRegistry) watchControl(entry *registryEntry, watchers *sync.WaitGroup, fatal chan<- error) {
	defer watchers.Done()
	defer func() {
		if value := recover(); value != nil {
			select {
			case fatal <- newRegistryPanic("registry-control-watcher", value):
			case <-r.ctx.Done():
			}
		}
	}()

	for {
		payload, err := peer.ReadControlFrame(entry.control)
		if err != nil {
			break
		}
		var message peer.LeaseMessage
		if peer.DecodeControlMessage(payload, &message) != nil || message.Type == "" {
			continue
		}
		select {
		case r.commands <- registryCommand{kind: registryControlMessage, entry: entry, message: message}:
		case <-r.ctx.Done():
			return
		}
	}
	select {
	case r.commands <- registryCommand{kind: registryWatcherUnregister, entry: entry}:
	case <-r.ctx.Done():
	}
}

// probeWait exposes the pending probe's timeout. A nil channel blocks forever,
// so a registry without a pending probe never selects that case.
func probeWait(state *registryState) <-chan time.Time {
	if state.probeTimer == nil {
		return nil
	}
	return state.probeTimer.C
}

// expiryWait exposes the next lease expiry check.
func expiryWait(state *registryState) <-chan time.Time {
	if state.expiryTimer == nil {
		return nil
	}
	return state.expiryTimer.C
}

func (state *registryState) stopTimers() {
	if state.probeTimer != nil {
		state.probeTimer.Stop()
	}
	if state.expiryTimer != nil {
		state.expiryTimer.Stop()
	}
}

// handleControlMessage applies one typed message read from a registration's
// control stream. Messages for an entry that is no longer current are ignored.
func (r *PeerRegistry) handleControlMessage(state *registryState, entry *registryEntry, message peer.LeaseMessage) {
	if state.bySession[entry.record.sessionID] != entry {
		return
	}
	switch message.Type {
	case peer.LeaseProbeAck:
		if pending := state.pendingProbe; pending != nil && pending.entry == entry && pending.probeID == message.ProbeID {
			r.resolveProbe(state, true)
		}
	case peer.LeaseHello:
		if entry.record.address == "" || entry.lease.supported {
			return
		}
		entry.lease = leaseState{supported: true, expiresAt: registryNow().Add(leaseTTL)}
		entry.writer.OfferMessage(peer.LeaseMessage{Type: peer.LeaseAck, LeaseTTLSeconds: int(leaseTTL / time.Second)})
		r.armExpiry(state)
	case peer.LeaseRenew:
		if !entry.lease.supported {
			return
		}
		entry.lease.expiresAt = registryNow().Add(leaseTTL)
		entry.writer.OfferMessage(peer.LeaseMessage{Type: peer.LeaseRenewAck, RenewID: message.RenewID, LeaseTTLSeconds: int(leaseTTL / time.Second)})
		r.armExpiry(state)
	}
}

// releaseExpired unregisters every lease-capable record whose renewal
// deadline has passed. Records without lease_hello are bound to the session
// and never expire.
func (r *PeerRegistry) releaseExpired(state *registryState) {
	now := registryNow()
	for _, entry := range state.bySession {
		if entry.lease.supported && !now.Before(entry.lease.expiresAt) {
			state.backgroundErr = errors.Join(state.backgroundErr, r.unregister(state, entry))
		}
	}
}

// armExpiry schedules the next expiry check at the earliest renewal deadline.
func (r *PeerRegistry) armExpiry(state *registryState) {
	if state.expiryTimer != nil {
		state.expiryTimer.Stop()
		state.expiryTimer = nil
	}
	var next *time.Time
	for _, entry := range state.bySession {
		if !entry.lease.supported {
			continue
		}
		if next == nil || entry.lease.expiresAt.Before(*next) {
			at := entry.lease.expiresAt
			next = &at
		}
	}
	if next == nil {
		return
	}
	state.expiryTimer = time.NewTimer(leaseExpiryDelay(*next))
}

// beginProbe starts a liveness probe when a registration's client ID already
// has a lease-capable record. It reports whether the registration is now
// waiting; resolveProbe sends its reply. The event loop keeps serving other
// commands meanwhile.
func (r *PeerRegistry) beginProbe(state *registryState, command registryCommand) bool {
	entry := state.byClient[command.registration.clientID]
	if entry == nil || !entry.lease.supported || state.pendingProbe != nil {
		return false
	}
	if err := validateRegistrationRequest(command.registration); err != nil {
		return false
	}
	state.nextProbeID++
	state.pendingProbe = &pendingProbe{command: command, entry: entry, probeID: state.nextProbeID}
	state.probeTimer = time.NewTimer(probeTimeout)
	// Through the entry's writer, so the probe is serialized with its
	// snapshots. A failed write ends that writer, which unregisters the
	// entry and resolves the probe.
	entry.writer.OfferMessage(peer.LeaseMessage{Type: peer.LeaseProbe, ProbeID: state.nextProbeID})
	return true
}

// resolveProbe finishes a registration that waited for a liveness probe.
// An answered probe keeps the existing registration and rejects the new one.
func (r *PeerRegistry) resolveProbe(state *registryState, alive bool) {
	pending := state.pendingProbe
	if pending == nil {
		return
	}
	state.pendingProbe = nil
	if state.probeTimer != nil {
		state.probeTimer.Stop()
		state.probeTimer = nil
	}
	registration := pending.command.registration
	if r.ctx.Err() != nil {
		pending.command.reply <- registryReply{err: net.ErrClosed}
		return
	}
	if alive && state.byClient[registration.clientID] == pending.entry {
		pending.command.reply <- registryReply{
			err: errors.Join(
				fmt.Errorf("%w: client_id %q is already registered", errDuplicateClient, registration.clientID),
				closeRegistryControl(registration.control),
			),
		}
		return
	}
	// The probe was not answered, or the old record disappeared meanwhile.
	if state.bySession[pending.entry.record.sessionID] == pending.entry {
		state.backgroundErr = errors.Join(state.backgroundErr, r.unregister(state, pending.entry))
	}
	response, registerErr := r.register(state, registration, state.watcherFatal)
	pending.command.reply <- registryReply{response: response, err: registerErr}
}

// unregister removes only the exact published entry, so a late watcher event
// cannot revoke a replacement that reused the same session or client ID.
func (r *PeerRegistry) unregister(state *registryState, entry *registryEntry) error {
	if entry == nil || state.bySession[entry.record.sessionID] != entry {
		return nil
	}
	delete(state.bySession, entry.record.sessionID)
	delete(state.byClient, entry.record.clientID)
	if entry.record.address != "" {
		delete(state.byAddress, entry.record.address)
		state.revision++
		broadcastRegistrySnapshot(state, currentRegistrySnapshot(state), entry)
	}
	var closeErr error
	if entry.writer != nil {
		closeErr = entry.writer.Close()
	} else {
		closeErr = closeRegistryControl(entry.control)
	}
	if entry.record.address != "" {
		r.pool.Release(entry.record.address)
	}
	r.queueRevocation(entry.record.sessionID)
	if state.pendingProbe != nil && state.pendingProbe.entry == entry {
		r.resolveProbe(state, false)
	}
	r.armExpiry(state)
	return closeErr
}

func closeRegistryControl(control net.Conn) error {
	// yamux Stream.Close is only a local write half-close. Expire its local
	// read deadline first so the watcher cannot wait for a remote FIN, without
	// closing the yamux session or interrupting unrelated VPN streams.
	deadlineErr := setRegistryReadDeadline(control)
	closeErr := closeRegistryStream(control)
	return errors.Join(deadlineErr, closeErr)
}

func setRegistryReadDeadline(control net.Conn) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = newRegistryPanic("registry-control-deadline", value)
		}
	}()
	return control.SetReadDeadline(time.Now())
}

func closeRegistryStream(control net.Conn) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = newRegistryPanic("registry-control-close", value)
		}
	}()
	return control.Close()
}

func newRegistryPanic(worker string, value any) error {
	return &lifecycle.PanicError{Worker: worker, Value: value, Stack: debug.Stack()}
}
