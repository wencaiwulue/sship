package peer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"

	"github.com/hashicorp/yamux"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/wencaiwulue/sship/internal/lifecycle"
	"github.com/wencaiwulue/sship/pkg/netstack"
)

var registrationTimeout = 10 * time.Second

// Options configures automatic peer registration and localhost reverse flows.
type Options struct {
	Enabled          bool
	ClientID         string
	DisplayName      string
	PreferredAddress string
	OnUpdate         func(Status)
}

// Status reports the single terminal result of a registration attempt.
type Status struct {
	Address string
	Pool    string
	Err     error
}

// Client supervises one registration, reverse Accept, and all reverse flows.
// It never owns or closes session; the Engine retains that ownership.
type Client struct {
	session *yamux.Session
	options Options
	actor   *lifecycle.Actor

	registrationResult chan bool
	acceptDone         chan struct{}

	mu      sync.Mutex
	closing bool
	streams map[net.Conn]struct{}
}

// NewClient starts a peer client without taking ownership of session. Close
// terminates only the client's streams and workers; the caller closes session.
func NewClient(ctx context.Context, session *yamux.Session, options Options) *Client {
	return newClient(ctx, session, options)
}

func newClient(ctx context.Context, session *yamux.Session, options Options) *Client {
	client := &Client{
		session: session, options: options,
		registrationResult: make(chan bool, 1), acceptDone: make(chan struct{}),
		streams: make(map[net.Conn]struct{}),
	}
	client.actor = lifecycle.Start(ctx, "peer-client", client.run)
	return client
}

func (c *Client) run(ctx context.Context, actor *lifecycle.Actor) error {
	defer func() { _ = c.closeStreams() }()
	if !c.options.Enabled {
		return nil
	}
	if c.session == nil {
		c.update(Status{Err: errors.New("nil peer yamux session")})
		return nil
	}
	if !actor.Go("peer-registration", c.register) {
		return net.ErrClosed
	}
	registrationResult := c.registrationResult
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
		case registered := <-registrationResult:
			registrationResult = nil
			if !registered {
				// A failed registration must not expose localhost reverse flows.
				return nil
			}
			if !actor.Go("peer-accept", func(ctx context.Context) { c.accept(ctx, actor) }) {
				return net.ErrClosed
			}
		case <-c.acceptDone:
			return nil
		}
	}
}

func (c *Client) register(ctx context.Context) {
	status := Status{}
	registered := false
	defer func() {
		c.update(status)
		c.registrationResult <- registered
	}()

	request := RegisterRequest{
		Version: ControlProtocolVersion, ClientID: c.options.ClientID,
		DisplayName: c.options.DisplayName, PreferredAddress: c.options.PreferredAddress,
	}
	if err := request.Validate(); err != nil {
		status.Err = err
		return
	}
	control, err := c.session.Open()
	if err != nil {
		status.Err = fmt.Errorf("open registration control stream: %w", err)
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

	if err := control.SetDeadline(time.Now().Add(registrationTimeout)); err != nil {
		status.Err = err
		return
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
	c.mu.Lock()
	c.closing = true
	streams := make([]net.Conn, 0, len(c.streams))
	for stream := range c.streams {
		streams = append(streams, stream)
		delete(c.streams, stream)
	}
	c.mu.Unlock()

	var result error
	for _, stream := range streams {
		result = errors.Join(result, closeClientStream(stream))
	}
	return result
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

// Close synchronously closes owned streams and joins registration, Accept and
// reverse workers. It is idempotent and safe for concurrent callers.
func (c *Client) Close() error {
	if c == nil {
		return nil
	}
	c.actor.Cancel()
	closeErr := c.closeStreams()
	return errors.Join(c.actor.Wait(), closeErr)
}

var _ io.Closer = (*Client)(nil)
