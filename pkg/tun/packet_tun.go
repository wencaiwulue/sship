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
	readDeadline  packetDeadline
	writeDeadline packetDeadline
	mu            sync.Mutex
}

// packetDeadline is the deadline of one direction of the device: the timer
// that ends a blocked Read or Write, and the moment it passes. The moment is
// kept because the timer fires once; a later call under the same deadline
// must still return os.ErrDeadlineExceeded, as it does on a net.Conn.
type packetDeadline struct {
	timer *time.Timer
	at    time.Time
}

// set replaces the deadline under the conn mutex. The timer of an earlier
// deadline is stopped first, and a stopped timer can no longer fire, so it
// cannot end a later read or write. A zero time clears the deadline.
func (d *packetDeadline) set(t time.Time) {
	d.stop()
	d.at = time.Time{}
	if t.IsZero() {
		return
	}
	d.at = t
	d.timer = time.NewTimer(time.Until(t))
}

// stop stops the timer under the conn mutex, leaving the deadline cleared.
func (d *packetDeadline) stop() {
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
}

// channel returns the timer's channel, or nil (which blocks forever) when no
// deadline is set, and reports whether the deadline has already passed.
func (d *packetDeadline) channel() (<-chan time.Time, bool) {
	if d.timer == nil {
		return nil, false
	}
	return d.timer.C, !d.at.After(time.Now())
}

// deadlineErr returns the error for a deadline that has passed, and nil while
// it has not. Callers check it before waiting, so that a deadline keeps
// expiring calls until it is replaced or cleared. A closed device reports
// net.ErrClosed first.
func (c *packetConn) deadlineErr(expired bool) error {
	if !expired {
		return nil
	}
	if err := c.closedErr(); err != nil {
		return err
	}
	return os.ErrDeadlineExceeded
}

func (c *packetConn) Read(b []byte) (int, error) {
	c.mu.Lock()
	deadline, expired := c.readDeadline.channel()
	c.mu.Unlock()
	if err := c.deadlineErr(expired); err != nil {
		return 0, err
	}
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
	deadline, expired := c.writeDeadline.channel()
	c.mu.Unlock()
	if err := c.deadlineErr(expired); err != nil {
		return 0, err
	}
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
	c.once.Do(func() {
		c.mu.Lock()
		c.readDeadline.stop()
		c.writeDeadline.stop()
		c.mu.Unlock()
		close(c.closed)
	})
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
	c.mu.Lock()
	defer c.mu.Unlock()
	c.readDeadline.set(t)
	return nil
}

func (c *packetConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.writeDeadline.set(t)
	return nil
}

type packetAddr struct{}

func (packetAddr) Network() string { return "tun" }
func (packetAddr) String() string  { return "packet-tun" }
