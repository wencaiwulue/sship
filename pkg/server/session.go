package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hashicorp/yamux"
	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/netstack"
	"github.com/wencaiwulue/sship/pkg/peer"
)

const registrationResponseTimeout = 10 * time.Second

type peerRelayStart struct {
	relay *peerRelay
}

type peerRelayFinished struct {
	id uint64
}

type peerRevocationRequest struct {
	sessionID string
	result    chan error
}

// PeerSession owns one accepted transport, its yamux session, control
// registration, ordinary flow workers, and relays initiated by that client.
type PeerSession struct {
	id          string
	conn        net.Conn
	session     *yamux.Session
	registry    *PeerRegistry
	setupErr    error
	actor       *lifecycle.Actor
	accepted    chan net.Conn
	acceptEnd   chan error
	controlSeen atomic.Bool
	starts      chan peerRelayStart
	finished    chan peerRelayFinished
	revoke      chan peerRevocationRequest
}

// newPeerSession takes ownership of conn immediately, including when yamux
// construction fails. The returned actor has fully stopped when Done closes.
func newPeerSession(ctx context.Context, id string, conn net.Conn, registry *PeerRegistry) *PeerSession {
	yamuxSession, err := netstack.ServeTunnel(conn)
	session := &PeerSession{
		id: id, conn: conn, session: yamuxSession, registry: registry, setupErr: err,
		accepted: make(chan net.Conn), acceptEnd: make(chan error, 1),
		starts: make(chan peerRelayStart), finished: make(chan peerRelayFinished),
		revoke: make(chan peerRevocationRequest),
	}
	session.actor = lifecycle.Start(ctx, "peer-session-"+id, session.run)
	return session
}

func (s *PeerSession) run(ctx context.Context, actor *lifecycle.Actor) (err error) {
	if s.setupErr != nil {
		return errors.Join(s.setupErr, s.conn.Close())
	}
	relays := make(map[uint64]*peerRelay)
	var nextRelay uint64
	defer func() {
		err = errors.Join(err, s.session.Close())
		if unregisterErr := s.registry.Unregister(s.id); unregisterErr != nil && !errors.Is(unregisterErr, net.ErrClosed) {
			err = errors.Join(err, unregisterErr)
		}
		for id, relay := range relays {
			err = errors.Join(err, relay.Close())
			delete(relays, id)
		}
	}()

	if !actor.Go("peer-accept", s.accept) {
		return net.ErrClosed
	}
	for {
		// Administrative cancellation wins if stream/session failure became
		// ready at the same time as Close.
		if ctx.Err() != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case acceptErr := <-s.acceptEnd:
			if ctx.Err() != nil {
				return nil
			}
			return acceptErr
		case stream := <-s.accepted:
			if !actor.Go("peer-stream", func(ctx context.Context) { s.handleStream(ctx, stream) }) {
				_ = stream.Close()
			}
		case start := <-s.starts:
			// Lookup and admission are separate events. Revalidate at admission so
			// a revocation processed while the flow worker was starting Open cannot
			// leave an untracked relay alive after its target lease disappeared.
			current, ok := s.registry.Lookup(start.relay.target.address)
			if !ok || current.sessionID != start.relay.target.sessionID || current.session != start.relay.target.session || current.session.IsClosed() {
				_ = start.relay.Close()
				continue
			}
			nextRelay++
			relayID := nextRelay
			relays[relayID] = start.relay
			if !actor.Go("peer-relay-watch", func(context.Context) {
				<-start.relay.Done()
				if relayErr := start.relay.Wait(); relayErr != nil {
					var panicErr *lifecycle.PanicError
					if errors.As(relayErr, &panicErr) {
						panic(relayErr)
					}
				}
				select {
				case s.finished <- peerRelayFinished{id: relayID}:
				case <-ctx.Done():
				}
			}) {
				delete(relays, relayID)
				_ = start.relay.Close()
			}
		case finished := <-s.finished:
			delete(relays, finished.id)
		case request := <-s.revoke:
			var revokeErr error
			for id, relay := range relays {
				if !relay.matches(request.sessionID) {
					continue
				}
				revokeErr = errors.Join(revokeErr, relay.Close())
				delete(relays, id)
			}
			request.result <- revokeErr
		}
	}
}

func (s *PeerSession) accept(ctx context.Context) {
	var acceptErr error
	defer func() {
		select {
		case s.acceptEnd <- acceptErr:
		default:
		}
	}()
	for {
		stream, err := s.session.AcceptStreamWithContext(ctx)
		if err != nil {
			acceptErr = err
			return
		}
		select {
		case s.accepted <- stream:
		case <-ctx.Done():
			_ = stream.Close()
			return
		}
	}
}

func (s *PeerSession) handleStream(ctx context.Context, stream net.Conn) {
	var protocol [1]byte
	if _, err := io.ReadFull(stream, protocol[:]); err != nil {
		_ = stream.Close()
		return
	}
	switch protocol[0] {
	case peer.ProtoControl:
		if !s.controlSeen.CompareAndSwap(false, true) {
			s.rejectControl(stream, errors.New("invalid_request: registration control stream already exists"))
			return
		}
		s.register(stream)
	case netstack.ProtoTCP, netstack.ProtoUDP:
		s.dispatchFlow(ctx, stream, protocol[0])
	default:
		_ = stream.Close()
	}
}

func (s *PeerSession) dispatchFlow(ctx context.Context, stream net.Conn, proto byte) {
	id, err := netstack.ReadProxyInfoBody(stream, proto)
	if err != nil {
		_ = stream.Close()
		log.Debugf("read peer flow header: %v", err)
		return
	}
	if !s.registry.pool.network.Contains(net.IP(id.LocalAddress.AsSlice())) {
		defer stream.Close()
		netstack.HandleFlow(stream, proto, id)
		return
	}

	// A pool destination is never allowed to fall back to server egress.
	target, ok := s.registry.Lookup(id.LocalAddress.String())
	if !ok || target.session == nil || target.session.IsClosed() {
		_ = stream.Close()
		return
	}
	relay := newPeerRelayForProtocol(ctx, stream, proto, id, target, s.id)
	select {
	case s.starts <- peerRelayStart{relay: relay}:
	case <-ctx.Done():
		_ = relay.Close()
	}
}

// registrationControl delays Registry's failure-path Close just long enough to
// put the structured registration error on the same stream. Once registration
// finishes, Registry resumes sole ownership of the control stream.
type registrationControl struct {
	net.Conn
	mu             sync.Mutex
	registering    bool
	closeRequested bool
	ready          chan struct{}
	abort          chan struct{}
	abortOnce      sync.Once
}

// Write holds snapshot frames until the registration response has been written
// directly to the underlying stream. Close aborts a pending snapshot without
// closing the response stream before registrationDone.
func (c *registrationControl) Write(p []byte) (int, error) {
	c.mu.Lock()
	registering := c.registering
	c.mu.Unlock()
	if registering {
		select {
		case <-c.ready:
		case <-c.abort:
			return 0, net.ErrClosed
		}
	}
	select {
	case <-c.abort:
		return 0, net.ErrClosed
	default:
	}
	return c.Conn.Write(p)
}

func (c *registrationControl) Close() error {
	c.mu.Lock()
	if c.registering {
		c.closeRequested = true
		c.abortOnce.Do(func() { close(c.abort) })
		c.mu.Unlock()
		return nil
	}
	c.mu.Unlock()
	return c.Conn.Close()
}

func (c *registrationControl) registrationDone() error {
	c.mu.Lock()
	c.registering = false
	close(c.ready)
	closeRequested := c.closeRequested
	c.mu.Unlock()
	if closeRequested {
		return c.Conn.Close()
	}
	return nil
}

func (s *PeerSession) register(stream net.Conn) {
	var request peer.RegisterRequest
	_ = stream.SetReadDeadline(time.Now().Add(registrationResponseTimeout))
	if err := peer.ReadControlMessage(stream, &request); err != nil {
		s.rejectControl(stream, fmt.Errorf("invalid_request: %w", err))
		return
	}
	_ = stream.SetReadDeadline(time.Time{})

	control := &registrationControl{
		Conn: stream, registering: true, ready: make(chan struct{}), abort: make(chan struct{}),
	}
	registration := peerRegistration{
		version: request.Version, sessionID: s.id, clientID: request.ClientID, displayName: request.DisplayName,
		preferredAddress: request.PreferredAddress, share: request.Share, session: s.session, control: control,
	}
	var response RegisterResponse
	var registerErr error
	if !request.Share && request.Validate() == nil {
		registerErr = s.registry.Subscribe(s.id, request.ClientID, request.DisplayName, control)
		response = RegisterResponse{Version: peer.ControlProtocolVersion, PeerAddressPool: s.registry.pool.CIDR()}
	} else {
		response, registerErr = s.registry.Register(registration)
	}
	if registerErr != nil {
		response = registrationError(registerErr)
	}
	_ = stream.SetWriteDeadline(time.Now().Add(registrationResponseTimeout))
	writeErr := peer.WriteControlMessage(stream, response)
	_ = stream.SetWriteDeadline(time.Time{})
	closeErr := control.registrationDone()
	if writeErr != nil {
		_ = s.registry.Unregister(s.id)
	}
	if err := errors.Join(registerErr, writeErr, closeErr); err != nil {
		log.Debugf("peer registration for %s ended: %v", s.id, err)
	}
}

func registrationError(err error) RegisterResponse {
	code := "invalid_request"
	switch {
	case errors.Is(err, errDuplicateClient):
		code = "duplicate_client"
	case errors.Is(err, errAddressConflict):
		code = "address_conflict"
	case errors.Is(err, errAddressOutOfPool):
		code = "address_out_of_pool"
	case errors.Is(err, errPoolExhausted):
		code = "pool_exhausted"
	}
	return RegisterResponse{
		Version: peer.ControlProtocolVersion,
		Error:   &peer.PeerError{Code: code, Message: err.Error()},
	}
}

func (s *PeerSession) rejectControl(stream net.Conn, err error) {
	_ = stream.SetWriteDeadline(time.Now().Add(registrationResponseTimeout))
	writeErr := peer.WriteControlMessage(stream, registrationError(err))
	_ = stream.Close()
	if writeErr != nil {
		log.Debugf("write registration rejection: %v", writeErr)
	}
}

func (s *PeerSession) closeRelaysFor(sessionID string) error {
	request := peerRevocationRequest{sessionID: sessionID, result: make(chan error, 1)}
	select {
	case s.revoke <- request:
	case <-s.actor.Done():
		return nil
	}
	select {
	case err := <-request.result:
		return err
	case <-s.actor.Done():
		return nil
	}
}

// Close stops admission, closes the yamux transport and all owned relays,
// unregisters the record, and joins every accept/registration/flow worker.
func (s *PeerSession) Close() error {
	s.actor.Cancel()
	if s.session != nil {
		_ = s.session.Close()
	} else if s.conn != nil {
		_ = s.conn.Close()
	}
	return s.actor.Wait()
}

func (s *PeerSession) Done() <-chan struct{} { return s.actor.Done() }
func (s *PeerSession) Wait() error           { return s.actor.Wait() }
