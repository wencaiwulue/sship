package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime/debug"
	"sync"

	"github.com/hashicorp/yamux"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/peer"
)

var errDuplicateClient = errors.New("duplicate_client")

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
	sessionID        string
	clientID         string
	displayName      string
	preferredAddress string
	session          *yamux.Session
	control          net.Conn
}

type registryEntry struct {
	record  peerRecord
	control net.Conn
}

type registryCommandKind uint8

const (
	registryRegister registryCommandKind = iota
	registryUnregister
	registryWatcherUnregister
	registryLookup
)

type registryCommand struct {
	kind         registryCommandKind
	registration peerRegistration
	sessionID    string
	address      string
	entry        *registryEntry
	reply        chan registryReply
}

type registryReply struct {
	response RegisterResponse
	record   peerRecord
	ok       bool
	err      error
}

type registryState struct {
	byAddress map[string]*registryEntry
	bySession map[string]*registryEntry
	byClient  map[string]*registryEntry
	watchers  sync.WaitGroup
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

	onRevoke func(sessionID string)
}

func newPeerRegistry(parent context.Context, pool *addressPool) *PeerRegistry {
	ctx, cancel := context.WithCancel(parent)
	registry := &PeerRegistry{
		ctx:      ctx,
		cancel:   cancel,
		pool:     pool,
		commands: make(chan registryCommand),
		done:     make(chan struct{}),
		onRevoke: func(string) {},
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
	defer func() {
		if value := recover(); value != nil {
			err = errors.Join(err, newRegistryPanic("peer-registry", value))
		}
		r.cancel()
		for _, entry := range state.bySession {
			cleanupErr, _ := r.unregister(state, entry)
			err = errors.Join(err, cleanupErr)
		}
		state.watchers.Wait()
	}()

	for {
		select {
		case <-r.ctx.Done():
			return nil
		case err := <-watcherFatal:
			return err
		case command := <-r.commands:
			switch command.kind {
			case registryRegister:
				response, registerErr := r.register(state, command.registration, watcherFatal)
				command.reply <- registryReply{response: response, err: registerErr}
			case registryUnregister:
				entry := state.bySession[command.sessionID]
				unregisterErr, fatal := r.unregister(state, entry)
				command.reply <- registryReply{err: unregisterErr}
				if fatal {
					return unregisterErr
				}
			case registryWatcherUnregister:
				unregisterErr, fatal := r.unregister(state, command.entry)
				if fatal {
					return unregisterErr
				}
			case registryLookup:
				entry, ok := state.byAddress[command.address]
				var record peerRecord
				if ok {
					record = entry.record
				}
				command.reply <- registryReply{record: record, ok: ok}
			}
		}
	}
}

func (r *PeerRegistry) register(state *registryState, registration peerRegistration, watcherFatal chan<- error) (response RegisterResponse, err error) {
	published := false
	defer func() {
		if !published && registration.control != nil {
			err = errors.Join(err, closeRegistryControl(registration.control))
		}
	}()

	request := peer.RegisterRequest{
		Version:          peer.ControlProtocolVersion,
		ClientID:         registration.clientID,
		DisplayName:      registration.displayName,
		PreferredAddress: registration.preferredAddress,
	}
	if validateErr := request.Validate(); validateErr != nil {
		return RegisterResponse{}, fmt.Errorf("invalid_request: %w", validateErr)
	}
	if registration.sessionID == "" {
		return RegisterResponse{}, errors.New("invalid_request: session_id must not be empty")
	}
	if registration.control == nil {
		return RegisterResponse{}, errors.New("invalid_request: registration control stream is nil")
	}
	if _, exists := state.byClient[registration.clientID]; exists {
		return RegisterResponse{}, fmt.Errorf("%w: client_id %q is already registered", errDuplicateClient, registration.clientID)
	}
	if _, exists := state.bySession[registration.sessionID]; exists {
		return RegisterResponse{}, fmt.Errorf("invalid_request: session_id %q is already registered", registration.sessionID)
	}

	address, err := r.pool.Allocate(registration.preferredAddress)
	if err != nil {
		return RegisterResponse{}, err
	}
	entry := &registryEntry{
		record: peerRecord{
			sessionID:   registration.sessionID,
			clientID:    registration.clientID,
			displayName: registration.displayName,
			address:     address,
			session:     registration.session,
		},
		control: registration.control,
	}
	state.byAddress[address] = entry
	state.bySession[registration.sessionID] = entry
	state.byClient[registration.clientID] = entry
	state.watchers.Add(1)
	go r.watchControl(entry, &state.watchers, watcherFatal)
	published = true
	return RegisterResponse{
		Version:         peer.ControlProtocolVersion,
		VirtualAddress:  address,
		PeerAddressPool: r.pool.CIDR(),
	}, nil
}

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

	_, _ = io.Copy(io.Discard, entry.control)
	select {
	case r.commands <- registryCommand{kind: registryWatcherUnregister, entry: entry}:
	case <-r.ctx.Done():
	}
}

// unregister removes only the exact published entry, so a late watcher event
// cannot revoke a replacement that reused the same session or client ID.
func (r *PeerRegistry) unregister(state *registryState, entry *registryEntry) (error, bool) {
	if entry == nil || state.bySession[entry.record.sessionID] != entry {
		return nil, false
	}
	delete(state.bySession, entry.record.sessionID)
	delete(state.byClient, entry.record.clientID)
	delete(state.byAddress, entry.record.address)
	closeErr := closeRegistryControl(entry.control)
	r.pool.Release(entry.record.address)
	revokeErr := r.invokeOnRevoke(entry.record.sessionID)
	return errors.Join(closeErr, revokeErr), revokeErr != nil
}

func (r *PeerRegistry) invokeOnRevoke(sessionID string) (err error) {
	defer func() {
		if value := recover(); value != nil {
			err = newRegistryPanic("registry-on-revoke", value)
		}
	}()
	r.onRevoke(sessionID)
	return nil
}

func closeRegistryControl(control net.Conn) (err error) {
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
