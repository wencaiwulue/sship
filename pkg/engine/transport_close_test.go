package engine

import (
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	gossh "golang.org/x/crypto/ssh"
)

// wideWindowConfig matches the tunnel settings (netstack.DialTunnel) but
// allows a stream window larger than the loopback socket buffers.
func wideWindowConfig() *yamux.Config {
	cfg := yamux.DefaultConfig()
	cfg.StreamCloseTimeout = 0
	cfg.MaxStreamWindowSize = 32 << 20
	// The warm-up writes 2 MiB into 16 KiB socket buffers and relies on the
	// peer draining them. On a loaded runner that draining can pause for
	// longer than yamux's default 10 s, which fails the warm-up with
	// "connection write timeout" before the test reaches what it measures.
	// The timeout does not take part in the measurement: once the connection
	// is frozen the write is stuck in the socket, and Close releases it.
	cfg.ConnectionWriteTimeout = 60 * time.Second
	return cfg
}

// blackHoleConn stands in for an SSH peer that has silently gone away: once
// frozen, nothing more is read from the connection, so writes on the other
// side block until the connection is closed.
type blackHoleConn struct {
	net.Conn
	frozen atomic.Bool
	done   chan struct{}
	resume chan struct{}
	once   sync.Once
}

func (c *blackHoleConn) Read(p []byte) (int, error) {
	if c.frozen.Load() {
		select {
		case <-c.done:
			return 0, net.ErrClosed
		case <-c.resume:
			// Thawed: the peer is allowed to observe the closed connection.
		}
	}
	return c.Conn.Read(p)
}

// thaw lets a frozen peer read again, as a real one always can.
func (c *blackHoleConn) thaw() {
	select {
	case <-c.resume:
	default:
		close(c.resume)
	}
}

func (c *blackHoleConn) Close() error {
	c.once.Do(func() { close(c.done) })
	return c.Conn.Close()
}

// socketBuffer bounds the kernel buffers on both ends of the test connection.
const socketBuffer = 16 << 10

// observedConn counts writes that have started and not returned, so a test
// can tell when the connection has stopped accepting data.
type observedConn struct {
	net.Conn
	inflight atomic.Int32
}

func (c *observedConn) Write(p []byte) (int, error) {
	c.inflight.Add(1)
	defer c.inflight.Add(-1)
	return c.Conn.Write(p)
}

// A tunnel write that is stuck on a dead connection holds the SSH channel's
// write lock. Closing the yamux session first needs that lock to send the
// channel close, so Stop would never return and Android's Disconnect would
// wait on it forever. The SSH connection must be torn down first, which also
// releases the stuck writer.
func TestTransportCloseReturnsWhileAChannelWriteIsStuck(t *testing.T) {
	_, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := gossh.NewSignerFromKey(privateKey)
	if err != nil {
		t.Fatal(err)
	}
	serverConfig := &gossh.ServerConfig{NoClientAuth: true}
	serverConfig.AddHostKey(signer)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	hole := &blackHoleConn{done: make(chan struct{}), resume: make(chan struct{})}
	serverDone := make(chan struct{})
	go func() {
		defer close(serverDone)
		raw, err := listener.Accept()
		if err != nil {
			return
		}
		hole.Conn = raw
		t.Cleanup(func() { _ = hole.Close() })
		if tcp, ok := raw.(*net.TCPConn); ok {
			_ = tcp.SetReadBuffer(socketBuffer)
		}
		serverConn, channels, requests, err := gossh.NewServerConn(hole, serverConfig)
		if err != nil {
			return
		}
		defer serverConn.Close()
		go gossh.DiscardRequests(requests)
		for newChannel := range channels {
			channel, _, err := newChannel.Accept()
			if err != nil {
				return
			}
			// A real yamux server on the other end: window updates keep
			// flowing until the connection is frozen, so the data write
			// below reaches the SSH channel instead of stalling on the
			// stream window, which holds no SSH lock.
			serverSession, err := yamux.Server(channelConn{channel}, wideWindowConfig())
			if err != nil {
				return
			}
			go func() {
				for {
					stream, err := serverSession.Accept()
					if err != nil {
						return
					}
					go func() { _, _ = io.Copy(io.Discard, stream) }()
				}
			}()
		}
	}()

	rawClient, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("dial test server: %v", err)
	}
	t.Cleanup(func() { _ = rawClient.Close() })
	// Small socket buffers make an unacknowledged write block after a few
	// kilobytes rather than after megabytes of kernel buffer.
	if tcp, ok := rawClient.(*net.TCPConn); ok {
		_ = tcp.SetWriteBuffer(socketBuffer)
	}
	clientConn := &observedConn{Conn: rawClient}
	cc, clientChannels, clientRequests, err := gossh.NewClientConn(
		clientConn, "127.0.0.1:1", &gossh.ClientConfig{HostKeyCallback: gossh.InsecureIgnoreHostKey()},
	)
	if err != nil {
		t.Fatalf("client handshake: %v", err)
	}
	client := gossh.NewClient(cc, clientChannels, clientRequests)
	go gossh.DiscardRequests(clientRequests)

	tunnelConn, err := client.Dial("tcp", "127.0.0.1:1")
	if err != nil {
		t.Fatalf("open tunnel channel: %v", err)
	}
	session, err := yamux.Client(tunnelConn, wideWindowConfig())
	if err != nil {
		t.Fatalf("open tunnel: %v", err)
	}
	// The stream is opened while the peer still reads; only the data below
	// must land on a peer that stopped acknowledging.
	stream, err := session.Open()
	if err != nil {
		t.Fatalf("open stream: %v", err)
	}
	transport := &transportActor{sshClient: client, session: session}

	// Grow the stream window well past what the socket buffers can hold, so
	// the later write stalls in the SSH channel write rather than on yamux
	// flow control, which holds no SSH lock.
	if _, err := stream.Write(make([]byte, 2<<20)); err != nil {
		t.Fatalf("warm-up write: %v", err)
	}
	hole.frozen.Store(true)
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		for {
			if _, err := stream.Write(make([]byte, 32<<10)); err != nil {
				return
			}
		}
	}()
	// A write that stays in flight across two samples cannot progress: the
	// peer reads nothing, so nothing can drain the socket buffers.
	stuckDeadline := time.Now().Add(10 * time.Second)
	for !writeStuck(clientConn) {
		if time.Now().After(stuckDeadline) {
			t.Fatal("tunnel writes kept completing although the peer stopped reading")
		}
		time.Sleep(20 * time.Millisecond)
	}

	closed := make(chan error, 1)
	go func() { closed <- transport.Close() }()
	select {
	case err := <-closed:
		if err != nil && !isClosedError(err) {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Close blocked behind a tunnel write stuck on a dead connection")
	}

	// Tearing the connection down also releases the stuck writer.
	select {
	case <-writeDone:
	case <-time.After(3 * time.Second):
		t.Fatal("stuck tunnel write was not released by Close")
	}
	// The closed connection is what the server sees once it reads again.
	hole.thaw()
	select {
	case <-serverDone:
	case <-time.After(3 * time.Second):
		t.Fatal("server connection did not end")
	}
}

// channelConn adapts an accepted SSH channel to net.Conn, as the client's
// Client.Dial does for the tunnel channel.
type channelConn struct{ gossh.Channel }

func (channelConn) LocalAddr() net.Addr              { return dummyAddr{} }
func (channelConn) RemoteAddr() net.Addr             { return dummyAddr{} }
func (channelConn) SetDeadline(time.Time) error      { return nil }
func (channelConn) SetReadDeadline(time.Time) error  { return nil }
func (channelConn) SetWriteDeadline(time.Time) error { return nil }

type dummyAddr struct{}

func (dummyAddr) Network() string { return "tcp" }
func (dummyAddr) String() string  { return "channel" }

func writeStuck(conn *observedConn) bool {
	if conn.inflight.Load() == 0 {
		return false
	}
	time.Sleep(300 * time.Millisecond)
	return conn.inflight.Load() > 0
}

func isClosedError(err error) bool {
	return err == nil || err == net.ErrClosed || err == io.EOF
}
