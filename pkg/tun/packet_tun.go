package tun

import (
	"io"
	"net"
	"os"
	"sync"
	"time"
)

// packetTUNBuffer bounds the packets waiting on either side of the device.
const packetTUNBuffer = 64

// PacketTUN is an in-memory TUN device. The engine reads and writes raw IP
// packets through Conn, and every Read or Write there moves exactly one
// packet. Inject feeds one packet from the "device" into the engine; Next
// returns one packet the engine sent to the "device". It stands in for a
// kernel TUN device where none exists, as in the iOS simulator.
type PacketTUN struct {
	conn *packetConn
}

func NewPacketTUN() *PacketTUN {
	return &PacketTUN{conn: &packetConn{
		toEngine: make(chan []byte, packetTUNBuffer),
		toDevice: make(chan []byte, packetTUNBuffer),
		closed:   make(chan struct{}),
	}}
}

// Conn returns the engine side of the device.
func (t *PacketTUN) Conn() net.Conn { return t.conn }

// Inject hands one raw IP packet to the engine. It waits while the engine is
// not reading.
func (t *PacketTUN) Inject(packet []byte) error {
	stored := append([]byte(nil), packet...)
	select {
	case t.conn.toEngine <- stored:
		return t.conn.closedErr()
	case <-t.conn.closed:
		return net.ErrClosed
	}
}

// Next waits up to timeout for one packet the engine sent to the device.
func (t *PacketTUN) Next(timeout time.Duration) ([]byte, error) {
	select {
	case packet := <-t.conn.toDevice:
		if err := t.conn.closedErr(); err != nil {
			return nil, err
		}
		return packet, nil
	case <-t.conn.closed:
		return nil, net.ErrClosed
	case <-time.After(timeout):
		if err := t.conn.closedErr(); err != nil {
			return nil, err
		}
		return nil, os.ErrDeadlineExceeded
	}
}

// Close ends the device: reads and writes return net.ErrClosed at once.
func (t *PacketTUN) Close() error {
	t.conn.close()
	return nil
}

type packetConn struct {
	toEngine      chan []byte
	toDevice      chan []byte
	closed        chan struct{}
	once          sync.Once
	readDeadline  chan struct{}
	writeDeadline chan struct{}
	mu            sync.Mutex
}

func (c *packetConn) Read(b []byte) (int, error) {
	c.mu.Lock()
	deadline := c.readDeadline
	c.mu.Unlock()
	select {
	case packet := <-c.toEngine:
		if err := c.closedErr(); err != nil {
			return 0, err
		}
		if len(b) < len(packet) {
			return 0, io.ErrShortBuffer
		}
		return copy(b, packet), nil
	case <-c.closed:
		return 0, net.ErrClosed
	case <-deadline:
		if err := c.closedErr(); err != nil {
			return 0, err
		}
		return 0, os.ErrDeadlineExceeded
	}
}

func (c *packetConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	deadline := c.writeDeadline
	c.mu.Unlock()
	stored := append([]byte(nil), b...)
	select {
	case c.toDevice <- stored:
		if err := c.closedErr(); err != nil {
			return 0, err
		}
		return len(b), nil
	case <-c.closed:
		return 0, net.ErrClosed
	case <-deadline:
		if err := c.closedErr(); err != nil {
			return 0, err
		}
		return 0, os.ErrDeadlineExceeded
	}
}

// closedErr reports net.ErrClosed once the device is closed, else nil. Callers
// check it after a transfer or a deadline wins the select: closed may become
// ready at the same time, and select picks among ready cases at random, so
// without the check a closed device could still move a packet or report a
// timeout instead of net.ErrClosed.
func (c *packetConn) closedErr() error {
	select {
	case <-c.closed:
		return net.ErrClosed
	default:
		return nil
	}
}

func (c *packetConn) Close() error {
	c.close()
	return nil
}

func (c *packetConn) close() {
	c.once.Do(func() { close(c.closed) })
}

func (c *packetConn) LocalAddr() net.Addr  { return packetAddr{} }
func (c *packetConn) RemoteAddr() net.Addr { return packetAddr{} }

func (c *packetConn) SetDeadline(t time.Time) error {
	if err := c.SetReadDeadline(t); err != nil {
		return err
	}
	return c.SetWriteDeadline(t)
}

func (c *packetConn) SetReadDeadline(t time.Time) error {
	return c.setDeadline(&c.readDeadline, t)
}

func (c *packetConn) SetWriteDeadline(t time.Time) error {
	return c.setDeadline(&c.writeDeadline, t)
}

// setDeadline replaces the deadline channel. A timer from an earlier deadline
// closes only its own channel, so it cannot end a later read or write.
func (c *packetConn) setDeadline(slot *chan struct{}, t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if *slot != nil {
		*slot = nil
	}
	if t.IsZero() {
		return nil
	}
	timer := time.NewTimer(time.Until(t))
	expired := make(chan struct{})
	*slot = expired
	go func() {
		<-timer.C
		close(expired)
	}()
	return nil
}

type packetAddr struct{}

func (packetAddr) Network() string { return "tun" }
func (packetAddr) String() string  { return "packet-tun" }
