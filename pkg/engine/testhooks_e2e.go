//go:build e2e

package engine

import (
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/hashicorp/yamux"
	log "github.com/sirupsen/logrus"
)

type e2eDataTracker struct {
	mu      sync.Mutex
	streams map[*e2eDataStream]struct{}
}

type e2eDataStream struct {
	net.Conn
	tracker *e2eDataTracker
	once    sync.Once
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

func (s *e2eDataStream) Close() error {
	var err error
	s.once.Do(func() {
		s.tracker.mu.Lock()
		delete(s.tracker.streams, s)
		remaining := len(s.tracker.streams)
		s.tracker.mu.Unlock()
		log.Debugf("e2e: closed data stream %p; active=%d", s, remaining)
		err = s.Conn.Close()
	})
	return err
}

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
	log.Warn("e2e: interrupted one active data stream")
	_ = selected.Close()
}

func init() {
	if os.Getenv("SSHIP_E2E_CLOSE_DATA") != "1" {
		return
	}
	tracker := &e2eDataTracker{streams: make(map[*e2eDataStream]struct{})}
	wrapDataStream = tracker.wrap
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGUSR1)
	go func() {
		<-signals
		signal.Stop(signals)
		tracker.interruptOne()
	}()
}
