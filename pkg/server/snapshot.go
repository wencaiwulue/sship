package server

import (
	"context"
	"errors"
	"net"
	"sync"
	"time"

	"github.com/hashicorp/yamux"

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

// snapshotWriterControlHook is nil in production. The e2e build can wrap one
// client's control writer with synchronous, writer-context-supervised faults.
var snapshotWriterControlHook func(context.Context, string, net.Conn) net.Conn

type snapshotWriter struct {
	actor   *lifecycle.Actor
	mu      sync.Mutex
	pending *PeerSnapshot
	// pendingMessages queues lease messages, written before the pending
	// snapshot. A queue, not one slot: a probe offered behind a renew_ack
	// must not be dropped, or the server would take over a live client.
	pendingMessages []peer.LeaseMessage
	closed          bool
	wake            chan struct{}
	control         net.Conn

	closeOnce sync.Once
	closeErr  error
}

// newSnapshotWriter takes ownership of control. Close closes control and joins
// the writer actor, including when the actor has already failed. The optional
// client ID is used only by the nil-by-default e2e fault hook.
func newSnapshotWriter(ctx context.Context, control net.Conn, clientIDs ...string) *snapshotWriter {
	clientID := ""
	if len(clientIDs) > 0 {
		clientID = clientIDs[0]
	}
	writer := &snapshotWriter{wake: make(chan struct{}, 1), control: control}
	writer.actor = lifecycle.Start(ctx, "snapshot-writer", writer.run)
	if snapshotWriterControlHook != nil {
		// No snapshot can be offered before construction returns. Wrap with the
		// writer actor context so Close, not only registry shutdown, interrupts delay.
		writer.control = snapshotWriterControlHook(writer.actor.Context(), clientID, control)
	}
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
	w.wakeWriter()
	return true
}

// OfferMessage appends one lease message to the queue, to be written in offer
// order before the next snapshot. Lease messages and snapshots share the
// writer so that frames on the control stream never interleave.
func (w *snapshotWriter) OfferMessage(message peer.LeaseMessage) bool {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return false
	}
	w.pendingMessages = append(w.pendingMessages, message)
	w.mu.Unlock()
	w.wakeWriter()
	return true
}

func (w *snapshotWriter) wakeWriter() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// takeMessage removes and returns the oldest queued lease message, or nil when
// none is queued.
func (w *snapshotWriter) takeMessage() *peer.LeaseMessage {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || len(w.pendingMessages) == 0 {
		return nil
	}
	current := w.pendingMessages[0]
	w.pendingMessages[0] = peer.LeaseMessage{}
	w.pendingMessages = w.pendingMessages[1:]
	return &current
}

func (w *snapshotWriter) run(ctx context.Context, _ *lifecycle.Actor) error {
	for {
		if ctx.Err() != nil {
			return nil
		}
		if message := w.takeMessage(); message != nil {
			stop, err := w.writeControl(ctx, *message)
			if stop || err != nil {
				return err
			}
			continue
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
			stop, err := w.writeControl(ctx, chunk)
			if stop || err != nil {
				return err
			}
		}
	}
}

// writeControl writes one frame to the control stream. stop reports that the
// writer must end: it was cancelled, or the failure only says that the
// control stream or its session is already closed. Ending is clean in both
// cases and returns a nil error. A closed stream is the normal end of a
// registration whose session is shutting down, not a writer failure: the
// registry still revokes the registration when the writer ends. Any other
// write failure is returned and ends the writer with that error.
func (w *snapshotWriter) writeControl(ctx context.Context, message any) (stop bool, err error) {
	err = peer.WriteControlMessage(w.control, message)
	if err == nil {
		return false, nil
	}
	if ctx.Err() != nil || isClosedWrite(err) {
		return true, nil
	}
	return false, err
}

// isClosedWrite reports a write failure caused only by the control stream or
// its session already being closed.
func isClosedWrite(err error) bool {
	return errors.Is(err, net.ErrClosed) ||
		errors.Is(err, yamux.ErrStreamClosed) ||
		errors.Is(err, yamux.ErrSessionShutdown)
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
		w.pendingMessages = nil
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
