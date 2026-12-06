package server

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/peer"
)

// PeerSnapshot is the control-protocol snapshot chunk emitted by a writer.
type PeerSnapshot = peer.PeerSnapshot

// Snapshot constructs a complete snapshot and takes ownership of neither the
// caller's slice nor its backing array.
func Snapshot(addresses []string, revision uint64) PeerSnapshot {
	return PeerSnapshot{
		Version: peer.ControlProtocolVersion, Revision: revision,
		Addresses: append([]string(nil), addresses...), Complete: true,
	}
}

type snapshotWriter struct {
	actor   *lifecycle.Actor
	mu      sync.Mutex
	pending *PeerSnapshot
	closed  bool
	wake    chan struct{}
	control net.Conn

	closeOnce sync.Once
	closeErr  error
}

// newSnapshotWriter takes ownership of control. Close closes control and joins
// the writer actor, including when the actor has already failed.
func newSnapshotWriter(ctx context.Context, control net.Conn) *snapshotWriter {
	writer := &snapshotWriter{wake: make(chan struct{}, 1), control: control}
	writer.actor = lifecycle.Start(ctx, "snapshot-writer", writer.run)
	return writer
}

// Offer replaces the single pending snapshot without waiting for network I/O.
func (w *snapshotWriter) Offer(snapshot PeerSnapshot) bool {
	snapshot.Addresses = append([]string(nil), snapshot.Addresses...)
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return false
	}
	w.pending = &snapshot
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
	return true
}

func (w *snapshotWriter) run(ctx context.Context, _ *lifecycle.Actor) error {
	for {
		if ctx.Err() != nil {
			return nil
		}
		current := w.takePending()
		if current == nil {
			select {
			case <-ctx.Done():
				return nil
			case <-w.wake:
				continue
			}
		}
		chunks, err := peer.SplitSnapshot(current.Revision, current.Addresses)
		if err != nil {
			return err
		}
		for _, chunk := range chunks {
			if ctx.Err() != nil {
				return nil
			}
			if err := peer.WriteControlMessage(w.control, chunk); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
		}
	}
}

func (w *snapshotWriter) takePending() *PeerSnapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	current := w.pending
	w.pending = nil
	return current
}

// Close rejects new snapshots, interrupts an active Read or Write with expired
// local deadlines, closes control, and waits for the writer to finish. It is
// synchronous, idempotent, and safe for concurrent callers.
func (w *snapshotWriter) Close() error {
	w.closeOnce.Do(func() {
		w.mu.Lock()
		w.closed = true
		w.pending = nil
		w.mu.Unlock()
		w.actor.Cancel()

		now := time.Now()
		readErr := w.control.SetReadDeadline(now)
		writeErr := w.control.SetWriteDeadline(now)
		closeErr := w.control.Close()
		w.closeErr = errors.Join(readErr, writeErr, closeErr, w.actor.Wait())
	})
	return w.closeErr
}
