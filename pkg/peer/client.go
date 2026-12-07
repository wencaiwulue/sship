package peer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime/debug"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/netstack"
)

var registrationTimeout = 10 * time.Second

// ErrPeerSubscription marks an unexpected EOF or malformed snapshot after a
// successful registration. Engine terminates with this cause so the caller's
// normal reconnect path establishes a fresh session and full subscription.
var ErrPeerSubscription = errors.New("peer snapshot subscription interrupted")

// openOutcomePublicationHook is nil in production. Tests use it to coordinate
// the linearization point between Open returning and its outcome publication.
var openOutcomePublicationHook func()

// controlStreamHook is nil in ordinary builds. The e2e-tagged implementation
// attaches a signal-triggered fault watcher to the existing peer actor.
var controlStreamHook func(*lifecycle.Actor, net.Conn) error

// registerRequestHook is nil in production. The e2e build uses it to force
// deterministic client identity and preferred-address registration attempts.
var registerRequestHook func(*RegisterRequest)

// Options configures the peer snapshot subscription and optional localhost
// reverse flows. A nonempty RouteDevice creates a Client-owned route manager.
type Options struct {
	Enabled          bool
	ClientID         string
	DisplayName      string
	PreferredAddress string
	RouteDevice      string
	OnUpdate         func(Status)
}

// Status reports the single terminal result of a registration attempt.
type Status struct {
	Address string
	Pool    string
	Err     error
}

// Client supervises one registration, its snapshot reader, optional reverse
// Accept, and all reverse flows. The Engine owns session. Client closes it only
// to interrupt an actually pending Open when registration is canceled or times
// out. Client exclusively owns its PeerRouteManager, when configured.
type Client struct {
	session *yamux.Session
	options Options
	actor   *lifecycle.Actor
	routes  *PeerRouteManager

	registrationResult chan registrationResult
	acceptDone         chan struct{}
	snapshotDone       chan error

	mu        sync.Mutex
	closing   bool
	streams   map[net.Conn]struct{}
	closeOnce sync.Once
	closeErr  error
}

// NewClient starts a peer client without taking ordinary ownership of session.
// The caller closes session, except for the documented pending-Open recovery.
func NewClient(ctx context.Context, session *yamux.Session, options Options) *Client {
	return newClient(ctx, session, options)
}

func newClient(ctx context.Context, session *yamux.Session, options Options) *Client {
	client := &Client{
		session: session, options: options,
		registrationResult: make(chan registrationResult, 1), acceptDone: make(chan struct{}),
		snapshotDone: make(chan error, 1), streams: make(map[net.Conn]struct{}),
	}
	if options.RouteDevice != "" {
		client.routes = newPeerRouteManager(options.RouteDevice)
	}
	client.actor = lifecycle.Start(ctx, "peer-client", client.run)
	return client
}

func (c *Client) run(ctx context.Context, actor *lifecycle.Actor) error {
	defer func() { _ = c.closeStreams() }()
	if c.session == nil {
		c.update(Status{Err: errors.New("nil peer yamux session")})
		return nil
	}
	if !actor.Go("peer-registration", func(ctx context.Context) { c.register(ctx, actor) }) {
		return net.ErrClosed
	}
	registrationResults := c.registrationResult
	var snapshotDone <-chan error
	for {
		// Administrative cancellation wins over a concurrently ready result.
		if ctx.Err() != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-c.session.CloseChan():
			return nil
		case result := <-registrationResults:
			registrationResults = nil
			if !result.registered {
				// A failed registration must not expose localhost reverse flows.
				return nil
			}
			if !actor.Go("peer-snapshot-reader", func(workerCtx context.Context) {
				c.snapshotDone <- c.readSnapshots(workerCtx, result.control)
			}) {
				return net.ErrClosed
			}
			snapshotDone = c.snapshotDone
			if c.options.Enabled {
				if !actor.Go("peer-accept", func(ctx context.Context) { c.accept(ctx, actor) }) {
					return net.ErrClosed
				}
			}
		case err := <-snapshotDone:
			if ctx.Err() != nil {
				return nil
			}
			return err
		case <-c.acceptDone:
			return nil
		}
	}
}

type registrationResult struct {
	registered bool
	control    net.Conn
}

type registrationOpenResult struct {
	control net.Conn
	err     error
}

func (c *Client) register(ctx context.Context, actor *lifecycle.Actor) {
	status := Status{}
	registered := false
	var control net.Conn
	defer func() {
		c.update(status)
		c.registrationResult <- registrationResult{registered: registered, control: control}
	}()

	request := RegisterRequest{
		Version: ControlProtocolVersion, ClientID: c.options.ClientID,
		DisplayName: c.options.DisplayName, PreferredAddress: c.options.PreferredAddress,
		Share: c.options.Enabled,
	}
	if registerRequestHook != nil {
		registerRequestHook(&request)
	}
	if err := request.Validate(); err != nil {
		status.Err = err
		return
	}
	opCtx, opCancel := context.WithTimeout(ctx, registrationTimeout)
	defer opCancel()
	opened := make(chan registrationOpenResult, 1)
	if !actor.Go("peer-registration-open", func(context.Context) {
		result := registrationOpenResult{}
		defer func() {
			if value := recover(); value != nil {
				result.err = errors.Join(result.err, &lifecycle.PanicError{
					Worker: "peer-registration-open", Value: value, Stack: debug.Stack(),
				})
			}
			// Exactly one buffered outcome is delivered on return or panic.
			if hook := openOutcomePublicationHook; hook != nil {
				hook()
			}
			opened <- result
		}()
		result.control, result.err = c.session.Open()
	}) {
		status.Err = net.ErrClosed
		return
	}

	var openResult registrationOpenResult
	select {
	case openResult = <-opened:
	case <-opCtx.Done():
		// Buffered outcome publication is the Open-completion linearization point:
		// before publication the operation is still in flight and Close may close
		// the session; once published, Close must close only the returned control
		// stream and preserve the session, even if cancellation wins this select.
		select {
		case openResult = <-opened:
			// Open completed concurrently with cancellation; it is not stuck and
			// the Engine-owned session must remain usable for ordinary Close.
		default:
			// yamux has no context-aware Open. The approved exceptional recovery
			// for an actually pending Open is to close the session, unblock the
			// tracked operation, and let the normal reconnect path recover.
			sessionCloseErr := c.session.Close()
			openResult = <-opened
			status.Err = errors.Join(
				registrationStatusError(opCtx.Err()), sessionCloseErr,
				openResult.err, closeClientStream(openResult.control),
			)
			return
		}
	}
	if openResult.err != nil {
		status.Err = errors.Join(
			fmt.Errorf("open registration control stream: %w", openResult.err),
			closeClientStream(openResult.control),
		)
		return
	}
	control = openResult.control
	if control == nil {
		status.Err = errors.New("registration Open returned a nil stream")
		return
	}
	if !c.addStream(control) {
		status.Err = net.ErrClosed
		return
	}
	keepControl := false
	defer func() {
		if !keepControl {
			c.removeStream(control)
			_ = closeClientStream(control)
		}
	}()
	if err := opCtx.Err(); err != nil {
		status.Err = registrationStatusError(err)
		return
	}
	if deadline, ok := opCtx.Deadline(); ok {
		if err := control.SetDeadline(deadline); err != nil {
			status.Err = err
			return
		}
	}
	if _, err := control.Write([]byte{ProtoControl}); err != nil {
		status.Err = registrationStatusError(err)
		return
	}
	if err := WriteControlMessage(control, request); err != nil {
		status.Err = registrationStatusError(err)
		return
	}
	var response RegisterResponse
	if err := ReadControlMessage(control, &response); err != nil {
		status.Err = registrationStatusError(err)
		return
	}
	if response.Version != ControlProtocolVersion {
		status.Err = fmt.Errorf("unsupported control response version %d", response.Version)
		return
	}
	if response.Error != nil {
		status.Err = response.Error
		return
	}
	if err := control.SetDeadline(time.Time{}); err != nil {
		status.Err = err
		return
	}
	status.Address = response.VirtualAddress
	status.Pool = response.PeerAddressPool
	if c.options.Enabled {
		c.routes.SetOwnAddress(response.VirtualAddress)
	}
	if controlStreamHook != nil {
		if err := controlStreamHook(actor, control); err != nil {
			status.Err = fmt.Errorf("install e2e control fault watcher: %w", err)
			return
		}
	}
	keepControl = true
	registered = true
}

func registrationStatusError(err error) error {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &PeerError{Code: "registration_timeout", Message: "registration response timed out"}
	}
	return err
}

func (c *Client) update(status Status) {
	if c.options.OnUpdate != nil {
		c.options.OnUpdate(status)
	}
}

func (c *Client) readSnapshots(ctx context.Context, control net.Conn) (result error) {
	defer func() {
		// Any malformed chunk or interrupted subscription revokes all routes
		// derived from the now-untrusted snapshot stream. Ordinary route errors
		// stay nonfatal; a route actor panic becomes the peer terminal cause.
		if c.routes == nil {
			return
		}
		if err := c.routes.Reconcile(nil); err != nil {
			var panicErr *lifecycle.PanicError
			if errors.As(err, &panicErr) {
				if !errors.As(result, &panicErr) {
					result = errors.Join(result, err)
				}
			} else if result != nil {
				result = errors.Join(result, err)
			}
		}
	}()

	var previous *PeerSnapshot
	for {
		var chunk PeerSnapshot
		if err := ReadControlMessage(control, &chunk); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("%w: %w", ErrPeerSubscription, err)
		}
		if err := ValidateSnapshotChunk(previous, chunk); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return fmt.Errorf("%w: %w", ErrPeerSubscription, err)
		}
		if previous == nil {
			copy := chunk
			copy.Addresses = append([]string(nil), chunk.Addresses...)
			previous = &copy
		} else {
			previous.Addresses = append(previous.Addresses, chunk.Addresses...)
			previous.Complete = chunk.Complete
		}
		if !chunk.Complete {
			continue
		}
		if c.routes != nil {
			// The route manager retains its own copy; do not expose the accumulator
			// that the next snapshot will reuse. Ordinary add/delete errors are
			// logged by the manager and retried without interrupting the VPN.
			if err := c.routes.Reconcile(append([]string(nil), previous.Addresses...)); err != nil {
				var panicErr *lifecycle.PanicError
				if errors.As(err, &panicErr) {
					return err
				}
			}
		}
		previous = nil
	}
}

func (c *Client) accept(ctx context.Context, actor *lifecycle.Actor) {
	defer close(c.acceptDone)
	for {
		stream, err := c.session.AcceptStreamWithContext(ctx)
		if err != nil {
			return
		}
		if !c.addStream(stream) {
			return
		}
		if !actor.Go("peer-reverse-flow", func(context.Context) {
			defer c.removeStream(stream)
			netstack.HandleStreamWithPolicy(stream, allowReverseTarget)
		}) {
			c.removeStream(stream)
			_ = closeClientStream(stream)
			return
		}
	}
}

func allowReverseTarget(proto byte, id stack.TransportEndpointID) error {
	if proto != netstack.ProtoTCP && proto != netstack.ProtoUDP {
		return fmt.Errorf("unsupported reverse protocol %d", proto)
	}
	if id.LocalPort == 0 || id.LocalAddress.Len() != 4 || !net.IP(id.LocalAddress.AsSlice()).Equal(net.IPv4(127, 0, 0, 1)) {
		return errors.New("reverse target must be 127.0.0.1 with a valid port")
	}
	return nil
}

func (c *Client) addStream(stream net.Conn) bool {
	c.mu.Lock()
	if c.closing {
		c.mu.Unlock()
		_ = closeClientStream(stream)
		return false
	}
	c.streams[stream] = struct{}{}
	c.mu.Unlock()
	return true
}

func (c *Client) removeStream(stream net.Conn) {
	c.mu.Lock()
	delete(c.streams, stream)
	c.mu.Unlock()
}

func (c *Client) closeStreams() error {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closing = true
		streams := make([]net.Conn, 0, len(c.streams))
		for stream := range c.streams {
			streams = append(streams, stream)
			delete(c.streams, stream)
		}
		c.mu.Unlock()

		for _, stream := range streams {
			c.closeErr = errors.Join(c.closeErr, closeClientStream(stream))
		}
	})
	return c.closeErr
}

func closeClientStream(stream net.Conn) error {
	if stream == nil {
		return nil
	}
	_ = stream.SetDeadline(time.Now())
	if err := stream.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		return err
	}
	return nil
}

// Done closes after registration, snapshot reading, reverse Accept and all
// owned workers stop.
func (c *Client) Done() <-chan struct{} { return c.actor.Done() }

// Wait returns the stable terminal peer-client result after Done closes.
func (c *Client) Wait() error { return c.actor.Wait() }

// Close synchronously closes owned streams, joins registration, snapshot,
// Accept and reverse workers, then closes the route manager. It is idempotent
// and safe for concurrent callers. If Open is still pending, Close also closes
// session to release that operation; otherwise session remains open and usable
// by its owner.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	c.actor.Cancel()
	closeErr := c.closeStreams()
	actorErr := c.actor.Wait()
	return errors.Join(actorErr, closeErr, c.routes.Close())
}

var _ io.Closer = (*Client)(nil)
