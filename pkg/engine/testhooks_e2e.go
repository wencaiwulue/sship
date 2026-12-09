//go:build e2e

package engine

import (
	"context"
	"errors"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/hashicorp/yamux"
	log "github.com/sirupsen/logrus"

	"github.com/wencaiwulue/sship/internal/lifecycle"
)

type e2eDataTracker struct {
	mu      sync.Mutex
	streams map[*e2eDataStream]struct{}
}

type e2eDataStream struct {
	net.Conn
	tracker  *e2eDataTracker
	mu       sync.Mutex
	closed   bool
	closeErr error
}

func (s *e2eDataStream) CloseWrite() error {
	if conn, ok := s.Conn.(interface{ CloseWrite() error }); ok {
		return conn.CloseWrite()
	}
	if _, ok := s.Conn.(*yamux.Stream); ok {
		// yamux Close is its half-close primitive: the peer receives FIN while
		// this side may continue draining the response. Preserve the concrete
		// behavior that the wrapper otherwise hides from netstack.closeWrite.
		return s.Close()
	}
	return net.ErrClosed
}

func (s *e2eDataStream) close(fault bool) error {
	s.mu.Lock()
	if s.closed {
		err := s.closeErr
		s.mu.Unlock()
		return err
	}
	s.closed = true
	err := s.Conn.Close()
	s.closeErr = err
	s.mu.Unlock()

	s.tracker.mu.Lock()
	delete(s.tracker.streams, s)
	remaining := len(s.tracker.streams)
	s.tracker.mu.Unlock()
	log.Debugf("e2e: closed data stream %p; active=%d", s, remaining)
	if fault && err == nil {
		log.Warn("e2e: interrupted one active data stream")
	}
	return err
}

func (s *e2eDataStream) Close() error { return s.close(false) }

func (t *e2eDataTracker) wrap(stream net.Conn) net.Conn {
	wrapped := &e2eDataStream{Conn: stream, tracker: t}
	t.mu.Lock()
	t.streams[wrapped] = struct{}{}
	active := len(t.streams)
	t.mu.Unlock()
	log.Debugf("e2e: tracking data stream %p; active=%d", wrapped, active)
	return wrapped
}

func (t *e2eDataTracker) interruptOne() {
	t.mu.Lock()
	var selected *e2eDataStream
	for stream := range t.streams {
		selected = stream
		break
	}
	t.mu.Unlock()
	log.Debugf("e2e: selected data stream %p for interruption", selected)
	if selected == nil {
		log.Error("e2e: data interruption requested with no active data stream")
		return
	}
	if err := selected.close(true); err != nil {
		log.Errorf("e2e: data stream fault close failed: %v", err)
	}
}

func (t *e2eDataTracker) watch(actor *lifecycle.Actor) bool {
	signalCtx, stop := signal.NotifyContext(actor.Context(), syscall.SIGUSR1)
	if !actor.Go("e2e-data-fault-signal", func(ctx context.Context) {
		defer stop()
		select {
		case <-ctx.Done():
			return
		case <-signalCtx.Done():
			// Administrative Close wins a signal/cancellation race and must not
			// manufacture a data fault during teardown.
			if ctx.Err() == nil {
				t.interruptOne()
			}
		}
	}) {
		stop()
		return false
	}
	return true
}

// installE2EStartFailure wraps the existing stack constructor and deliberately
// returns its acquired runtime with an error. Engine.shutdown therefore owns
// and rolls back the real stack, TUN, DNS guard, SSH client and yamux session.
func installE2EStartFailure() {
	original := newStackRuntime
	newStackRuntime = func(ctx context.Context, tun net.Conn, mtu uint32) (*stackRuntime, error) {
		runtime, err := original(ctx, tun, mtu)
		if err == nil {
			log.Warn("e2e: injected start failure after stack/TUN acquisition")
			err = errors.New("e2e: injected start failure")
		}
		return runtime, err
	}
}

func init() {
	// SSHIP_E2E_CONNECTIVITY_INTERVAL_MS shortens the connectivity check so a
	// scenario can reach three failed probes in about a second.
	if ms := os.Getenv("SSHIP_E2E_CONNECTIVITY_INTERVAL_MS"); ms != "" {
		if d, err := time.ParseDuration(ms + "ms"); err == nil && d > 0 {
			connectivityInitialDelay, connectivityInterval, connectivityTimeout = d, d, d
		}
	}
	if os.Getenv("SSHIP_E2E_START_FAILURE") == "1" {
		installE2EStartFailure()
	}
	if os.Getenv("SSHIP_E2E_CLOSE_DATA") != "1" {
		return
	}
	tracker := &e2eDataTracker{streams: make(map[*e2eDataStream]struct{})}
	wrapDataStream = tracker.wrap
	startE2EDataFaultWatcher = tracker.watch
}
