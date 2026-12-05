package server

import (
	"context"
	"errors"
	"fmt"
	"net"

	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/config"
)

type serverAcceptResult struct {
	conn net.Conn
	err  error
}

type serverSessionFinished struct {
	id  string
	err error
}

type configuredServer struct {
	listener       net.Listener
	registry       *PeerRegistry
	actor          *lifecycle.Actor
	accepted       chan serverAcceptResult
	revocations    chan string
	revocationDone chan struct{}
	finished       chan serverSessionFinished
	sessions       map[string]*PeerSession
	nextSession    uint64
	backgroundErr  error
}

// Serve listens on cfg.ListenAddr and serves one supervised yamux PeerSession
// per accepted connection. It returns only after all listeners, sessions,
// relays, registry watchers, and server workers have stopped.
func Serve(ctx context.Context, cfg *config.ServerConfig) error {
	if cfg == nil {
		return errors.New("server config must not be nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	poolCIDR := cfg.PeerAddressPool
	if poolCIDR == "" {
		poolCIDR = config.DefaultServerConfig().PeerAddressPool
	}
	pool, err := newAddressPool(poolCIDR)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		return err
	}
	registry := newPeerRegistry(ctx, pool)
	server := &configuredServer{
		listener: listener, registry: registry,
		accepted: make(chan serverAcceptResult), revocations: make(chan string),
		revocationDone: make(chan struct{}), finished: make(chan serverSessionFinished),
		sessions: make(map[string]*PeerSession),
	}
	server.actor = lifecycle.Start(ctx, "server", server.run)
	log.Infof("sship server listening on %s", listener.Addr())
	return server.actor.Wait()
}

func (s *configuredServer) run(ctx context.Context, actor *lifecycle.Actor) (err error) {
	defer func() { err = errors.Join(err, s.shutdown()) }()
	if !actor.Go("server-accept", s.accept) {
		return net.ErrClosed
	}
	if !actor.Go("registry-revocations", s.consumeRevocations) {
		close(s.revocationDone)
		return net.ErrClosed
	}

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.registry.done:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if registryErr := s.registry.terminalError(); registryErr != nil {
				return registryErr
			}
			return net.ErrClosed
		case result := <-s.accepted:
			if result.err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				return result.err
			}
			s.nextSession++
			id := fmt.Sprintf("session-%d", s.nextSession)
			session := newPeerSession(ctx, id, result.conn, s.registry)
			s.sessions[id] = session
			if !actor.Go("peer-session-watch", func(context.Context) {
				<-session.Done()
				sessionErr := session.Wait()
				var panicErr *lifecycle.PanicError
				if errors.As(sessionErr, &panicErr) {
					panic(sessionErr)
				}
				select {
				case s.finished <- serverSessionFinished{id: id, err: sessionErr}:
				case <-ctx.Done():
				}
			}) {
				delete(s.sessions, id)
				_ = session.Close()
			}
		case finished := <-s.finished:
			delete(s.sessions, finished.id)
			if finished.err != nil {
				log.Debugf("peer session %s ended: %v", finished.id, finished.err)
			}
		case sessionID := <-s.revocations:
			s.closeRevokedRelays(sessionID)
		}
	}
}

func (s *configuredServer) accept(ctx context.Context) {
	for {
		conn, err := s.listener.Accept()
		result := serverAcceptResult{conn: conn, err: err}
		select {
		case s.accepted <- result:
		case <-ctx.Done():
			if conn != nil {
				_ = conn.Close()
			}
			return
		}
		if err != nil {
			return
		}
	}
}

// consumeRevocations deliberately uses a context tied to Registry.Close, not
// the server's canceled context. Close first publishes all remaining revokes;
// this worker forwards every one before revocationDone closes.
func (s *configuredServer) consumeRevocations(context.Context) {
	defer close(s.revocationDone)
	for {
		sessionID, err := s.registry.NextRevocation(context.Background())
		if err != nil {
			return
		}
		s.revocations <- sessionID
	}
}

func (s *configuredServer) closeRevokedRelays(sessionID string) {
	for _, session := range s.sessions {
		if err := session.closeRelaysFor(sessionID); err != nil {
			s.backgroundErr = errors.Join(s.backgroundErr, err)
		}
	}
}

func (s *configuredServer) shutdown() error {
	var result error
	if err := s.listener.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		result = errors.Join(result, err)
	}

	// Registry.Close queues a revocation for every remaining registration.
	// Drain all of them before tearing down the relay-owning PeerSessions.
	result = errors.Join(result, s.registry.Close())
	for {
		select {
		case sessionID := <-s.revocations:
			s.closeRevokedRelays(sessionID)
		case <-s.revocationDone:
			for id, session := range s.sessions {
				result = errors.Join(result, session.Close())
				delete(s.sessions, id)
			}
			return errors.Join(result, s.backgroundErr)
		}
	}
}
