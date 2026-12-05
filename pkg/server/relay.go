package server

import (
	"context"
	"errors"
	"net"
	"runtime/debug"
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/netstack"
)

var reverseOperationTimeout = 5 * time.Second

type peerRelayOperations struct {
	open func() (net.Conn, error)
	pipe func(net.Conn, net.Conn) error
}

type peerRelay struct {
	actor       *lifecycle.Actor
	initiator   net.Conn
	initiatorID string
	proto       byte
	id          stack.TransportEndpointID
	target      peerRecord
	operations  peerRelayOperations
}

// newPeerRelay starts a TCP relay and takes ownership of initiator.
func newPeerRelay(ctx context.Context, initiator net.Conn, id stack.TransportEndpointID, target peerRecord) *peerRelay {
	return newPeerRelayForProtocol(ctx, initiator, netstack.ProtoTCP, id, target, "")
}

func newPeerRelayForProtocol(ctx context.Context, initiator net.Conn, proto byte, id stack.TransportEndpointID, target peerRecord, initiatorID string) *peerRelay {
	return newPeerRelayWithOperations(ctx, initiator, proto, id, target, initiatorID, peerRelayOperations{})
}

func newPeerRelayWithOperations(ctx context.Context, initiator net.Conn, proto byte, id stack.TransportEndpointID, target peerRecord, initiatorID string, operations peerRelayOperations) *peerRelay {
	if operations.open == nil {
		operations.open = target.session.Open
	}
	if operations.pipe == nil {
		operations.pipe = netstack.Pipe
	}
	relay := &peerRelay{initiator: initiator, initiatorID: initiatorID, proto: proto, id: id, target: target, operations: operations}
	relay.actor = lifecycle.Start(ctx, "peer-relay", relay.run)
	return relay
}

type reverseOpenResult struct {
	conn net.Conn
	err  error
}

func (r *peerRelay) run(ctx context.Context, actor *lifecycle.Actor) (err error) {
	defer func() { err = errors.Join(err, closeRelayStream(r.initiator)) }()
	if r.target.session == nil {
		return nil
	}

	// This context deliberately outlives administrative relay cancellation. It
	// bounds an already-started yamux Open even when the initiator goes away;
	// only operation timeout closes the target's whole session.
	opCtx, opCancel := context.WithTimeout(context.Background(), reverseOperationTimeout)
	callbackDone := make(chan struct{})
	stopCallback := context.AfterFunc(opCtx, func() {
		defer close(callbackDone)
		if closeErr := r.target.session.Close(); closeErr != nil {
			log.Debugf("close target %s after reverse timeout: %v", r.target.sessionID, closeErr)
		}
	})
	var stopOnce sync.Once
	stopTimeout := func() {
		stopOnce.Do(func() {
			if !stopCallback() {
				<-callbackDone
			}
			opCancel()
		})
	}
	defer stopTimeout()

	opened := make(chan reverseOpenResult, 1)
	if !actor.Go("reverse-open", func(context.Context) {
		result := reverseOpenResult{}
		defer func() {
			if value := recover(); value != nil {
				result.err = errors.Join(result.err, &lifecycle.PanicError{Worker: "reverse-open", Value: value, Stack: debug.Stack()})
			}
			// Exactly one buffered result is delivered on normal return and panic.
			opened <- result
		}()
		result.conn, result.err = r.operations.open()
		if result.err == nil {
			deadline, _ := opCtx.Deadline()
			if deadlineErr := result.conn.SetWriteDeadline(deadline); deadlineErr != nil {
				result.err = deadlineErr
			} else {
				targetID := r.id
				targetID.LocalAddress = tcpip.AddrFromSlice(net.ParseIP("127.0.0.1").To4())
				result.err = netstack.WriteProxyInfo(result.conn, r.proto, targetID)
			}
			if clearErr := result.conn.SetWriteDeadline(time.Time{}); result.err == nil {
				result.err = clearErr
			}
		}
	}) {
		return net.ErrClosed
	}

	var reverse net.Conn
	select {
	case result := <-opened:
		if result.err != nil {
			closeErr := closeRelayStream(result.conn)
			var panicErr *lifecycle.PanicError
			if errors.As(result.err, &panicErr) {
				return errors.Join(result.err, closeErr)
			}
			log.Debugf("reverse Open to %s failed: %v", r.target.sessionID, result.err)
			return nil
		}
		reverse = result.conn
	case <-opCtx.Done():
		// Closing the target session in AfterFunc unblocks yamux Open and also
		// makes its PeerSession revoke the now-unusable registration.
		result := <-opened
		closeErr := closeRelayStream(result.conn)
		var panicErr *lifecycle.PanicError
		if errors.As(result.err, &panicErr) {
			return errors.Join(result.err, closeErr)
		}
		log.Debugf("reverse Open to %s timed out", r.target.sessionID)
		return nil
	case <-ctx.Done():
		// Do not revoke an otherwise healthy target merely because the
		// initiator closed while Open was still in progress. The independent
		// operation timeout remains armed until the worker has exited.
		var result reverseOpenResult
		select {
		case result = <-opened:
		case <-opCtx.Done():
			result = <-opened
		}
		closeErr := closeRelayStream(result.conn)
		var panicErr *lifecycle.PanicError
		if errors.As(result.err, &panicErr) {
			return errors.Join(result.err, closeErr)
		}
		return nil
	}
	defer func() { err = errors.Join(err, closeRelayStream(reverse)) }()
	stopTimeout()

	copied := make(chan error, 1)
	if !actor.Go("reverse-copy", func(context.Context) {
		var copyErr error
		defer func() {
			if value := recover(); value != nil {
				copyErr = errors.Join(copyErr, &lifecycle.PanicError{Worker: "reverse-copy", Value: value, Stack: debug.Stack()})
			}
			// Exactly one buffered result is delivered on normal return and panic.
			copied <- copyErr
		}()
		copyErr = r.operations.pipe(r.initiator, reverse)
	}) {
		return net.ErrClosed
	}

	var copyErr error
	select {
	case copyErr = <-copied:
	case <-ctx.Done():
		// Closing both streams interrupts both copiers; Pipe joins them before
		// this result is delivered, so receiving copied is a full worker join.
		err = errors.Join(err, closeRelayStream(r.initiator), closeRelayStream(reverse))
		copyErr = <-copied
	}
	if copyErr != nil {
		var panicErr *lifecycle.PanicError
		if errors.As(copyErr, &panicErr) {
			return errors.Join(err, copyErr)
		}
		if ctx.Err() == nil {
			log.Debugf("peer relay %s -> %s ended: %v", r.initiatorID, r.target.sessionID, copyErr)
		}
	}
	return err
}

func closeRelayStream(stream net.Conn) error {
	if stream == nil {
		return nil
	}
	_ = stream.SetDeadline(time.Now())
	return stream.Close()
}

func (r *peerRelay) matches(sessionID string) bool {
	return r.initiatorID == sessionID || r.target.sessionID == sessionID
}

// Close synchronously stops Open/copy work and closes the owned initiator and
// reverse stream. It is safe to call repeatedly and concurrently.
func (r *peerRelay) Close() error {
	r.actor.Cancel()
	return r.actor.Wait()
}

func (r *peerRelay) Done() <-chan struct{} { return r.actor.Done() }
func (r *peerRelay) Wait() error           { return r.actor.Wait() }
