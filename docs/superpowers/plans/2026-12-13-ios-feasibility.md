# iOS Feasibility Validation Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Show whether the existing Go engine compiles for iOS and runs inside an iOS process, and measure its memory use there.

**Architecture:** A small in-memory TUN device lets the unchanged engine run without a kernel TUN. A self-check function in `pkg/mobile` starts the engine with that device, sends UDP packets through the tunnel to an echo server and reports packets, time and Go memory. A minimal Swift app calls the self-check in the iOS simulator, adds the process memory and writes the result to a file; a macOS CI workflow builds the framework and the app, runs it and saves the result.

**Tech Stack:** Go 1.26, gomobile (a `go tool` dependency), x/crypto/ssh, gVisor, Swift and SwiftUI, XcodeGen, GitHub Actions on macOS.

## Global Constraints

- 引擎、SSH 和流量转发的行为不得修改；新增代码只能放在本计划列出的新位置。
- 真正的 iOS 隧道（苹果的数据包接口、通过苹果的接口建立 SSH 连接）不在本计划范围内。
- 本机没有 Xcode，不能编译或运行 iOS 代码；iOS 的编译和运行只在 CI 的 macOS 机器上完成。
- 本机无法执行的检查必须标记为未验证，不能声称通过。
- 通过标准：库和应用都编译通过；自检发出的数据包全部经隧道返回；自检结束时进程常驻内存低于 35 MB。
- 结果文件必须包含真实测得的数据，不得填入估计值。
- 遵守 `AGENTS.md`：每个资源有唯一所有者，所有 goroutine 归 supervisor 所有并在关闭时 join。
- 子代理不得推送、合并或创建发布。

---

### Task 1: In-memory TUN device

**Files:**
- Create: `pkg/tun/packet_tun.go`
- Test: `pkg/tun/packet_tun_test.go` (create)

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces (used by Task 3):
  - `func NewPacketTUN() *PacketTUN`
  - `func (t *PacketTUN) Conn() net.Conn`
  - `func (t *PacketTUN) Inject(packet []byte) error`
  - `func (t *PacketTUN) Next(timeout time.Duration) ([]byte, error)`
  - `func (t *PacketTUN) Close() error`

- [ ] **Step 1: Write the failing tests**

Create `pkg/tun/packet_tun_test.go`:

```go
package tun

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"testing"
	"time"
)

func TestPacketTUNKeepsPacketBoundaries(t *testing.T) {
	device := NewPacketTUN()
	defer device.Close()
	conn := device.Conn()

	first := []byte{1, 1, 1}
	second := []byte{2, 2}
	if err := device.Inject(first); err != nil {
		t.Fatal(err)
	}
	if err := device.Inject(second); err != nil {
		t.Fatal(err)
	}

	buffer := make([]byte, 1500)
	for _, want := range [][]byte{first, second} {
		n, err := conn.Read(buffer)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(buffer[:n], want) {
			.Fatalf("read %v, want %v", buffer[:n], want)
		}
	}

	if _, err := conn.Write([]byte{9, 9}); err != nil {
		t.Fatal(err)
	}
	packet, err := device.Next(time.Second)
	if err != nil || !bytes.Equal(packet, []byte{9, 9}) {
		t.Fatalf("Next = %v, %v", packet, err)
	}
}

func TestPacketTUNReadDeadlineAndClose(t *testing.T) {
	device := NewPacketTUN()
	conn := device.Conn()

	if err := conn.SetReadDeadline(time.Now().Add(20 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1500)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("Read = %v, want a deadline error", err)
	}

	if err := device.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(make([]byte, 1500)); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Read after Close = %v, want net.ErrClosed", err)
	}
	if _, err := conn.Write([]byte{1}); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Write after Close = %v, want net.ErrClosed", err)
	}
	if _, err := device.Next(time.Second); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Next after Close = %v, want net.ErrClosed", err)
	}
	if err := device.Inject([]byte{1}); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("Inject after Close = %v, want net.ErrClosed", err)
	}
}

func TestPacketTUNRejectsOversizedRead(t *testing.T) {
	device := NewPacketTUN()
	defer device.Close()
	if err := device.Inject(make([]byte, 100)); err != nil {
		t.Fatal(err)
	}
	if _, err := device.Conn().Read(make([]byte, 10)); !errors.Is(err, io.ErrShortBuffer) {
		t.Fatalf("Read = %v, want io.ErrShortBuffer", err)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./pkg/tun -run 'TestPacketTUN' -count=1`
Expected: FAIL to build (`undefined: NewPacketTUN`).

- [ ] **Step 3: Implement the device**

Create `pkg/tun/packet_tun.go`:

```go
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
		return nil
	case <-t.conn.closed:
		return net.ErrClosed
	}
}

// Next waits up to timeout for one packet the engine sent to the device.
func (t *PacketTUN) Next(timeout time.Duration) ([]byte, error) {
	select {
	case packet := <-t.conn.toDevice:
		return packet, nil
	case <-t.conn.closed:
		return nil, net.ErrClosed
	case <-time.After(timeout):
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
		if len(b) < len(packet) {
			return 0, io.ErrShortBuffer
		}
		return copy(b, packet), nil
	case <-c.closed:
		return 0, net.ErrClosed
	case <-deadline:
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
		return len(b), nil
	case <-c.closed:
		return 0, net.ErrClosed
	case <-deadline:
		return 0, os.ErrDeadlineExceeded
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
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l pkg/tun; go vet ./pkg/tun && go test -race ./pkg/tun -count=5`
Expected: `gofmt -l` prints nothing (if it lists a file, run `gofmt -w` on it and re-run); vet is silent; PASS.

Run: `GOOS=ios GOARCH=arm64 CGO_ENABLED=0 go build ./pkg/tun`
Expected: no output. This is the only iOS check possible on this machine.

- [ ] **Step 5: Commit**

```bash
git add pkg/tun/packet_tun.go pkg/tun/packet_tun_test.go
git commit -m "feat(tun): add an in-memory packet TUN device"
```

---
### Task 2: SSH test server

A small SSH server for tests and CI. It accepts one password, runs shell commands and opens TCP channels to local addresses. It gives the self-check a known SSH endpoint without a real host.

**Files:**
- Create: `internal/sshsim/sshsim.go`
- Test: `internal/sshsim/sshsim_test.go` (create)
- Create: `cmd/sshsim/main.go`

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces (used by Task 3 and Task 5):
  - `func Serve(ctx context.Context, listener net.Listener, password string) error` in package `sshsim` (`github.com/wencaiwulue/sship/internal/sshsim`). It owns `listener`: it closes it and every open connection when `ctx` ends, joins all its goroutines, and then returns `nil`.
  - Command `./cmd/sshsim` with flags `-listen` (default `127.0.0.1:2222`) and `-password` (no default; the command exits with an error when it is empty).

- [ ] **Step 1: Write the failing tests**

Create `internal/sshsim/sshsim_test.go`:

```go
package sshsim

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	gossh "golang.org/x/crypto/ssh"
)

const testPassword = "sshsim-test-password"

// startTestServer runs Serve on a fresh loopback port and returns its address.
func startTestServer(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- Serve(ctx, listener, testPassword) }()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("Serve = %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("Serve did not return after its context ended")
		}
	})
	return listener.Addr().String()
}

func dialTestServer(t *testing.T, password string) *gossh.Client {
	t.Helper()
	client, err := gossh.Dial("tcp", startTestServer(t), &gossh.ClientConfig{
		User:            "tester",
		Auth:            []gossh.AuthMethod{gossh.Password(password)},
		HostKeyCallback: gossh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

func TestServeRunsCommand(t *testing.T) {
	client := dialTestServer(t, testPassword)

	session, err := client.NewSession()
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	output, err := session.Output("echo ok")
	if err != nil {
		t.Fatalf("Output: %v", err)
	}
	if string(output) != "ok\n" {
		t.Fatalf("output = %q", output)
	}
}

func TestServeOpensDirectChannel(t *testing.T) {
	client := dialTestServer(t, testPassword)

	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			conn, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); io.Copy(conn, conn) }()
		}
	}()

	channel, err := client.Dial("tcp", echo.Addr().String())
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	defer channel.Close()
	if _, err := channel.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 4)
	if err := channel.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(channel, reply); err != nil {
		t.Fatalf("reading the echo: %v", err)
	}
	if string(reply) != "ping" {
		t.Fatalf("reply = %q", reply)
	}
}

func TestServeRejectsWrongPassword(t *testing.T) {
	_, err := gossh.Dial("tcp", startTestServer(t), &gossh.ClientConfig{
		User:            "tester",
		Auth:            []gossh.AuthMethod{gossh.Password("wrong")},
		HostKeyCallback: gossh.InsecureIgnoreHostKey(),
		Timeout:         5 * time.Second,
	})
	if err == nil {
		t.Fatal("Dial with a wrong password succeeded")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/sshsim -count=1`
Expected: FAIL to build (`undefined: Serve`).

- [ ] **Step 3: Implement the server**

Create `internal/sshsim/sshsim.go`:

```go
// Package sshsim is a small SSH server for tests and CI. It accepts a single
// password, runs shell commands and forwards TCP connections to local
// addresses. It has no host key policy and no user database, so it must only
// listen on loopback.
package sshsim

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"sync"

	gossh "golang.org/x/crypto/ssh"
)

// Serve accepts connections on listener until ctx ends.
func Serve(ctx context.Context, listener net.Listener, password string) error {
	if password == "" {
		listener.Close()
		return errors.New("sshsim: password must not be empty")
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		listener.Close()
		return fmt.Errorf("sshsim: generate host key: %w", err)
	}
	signer, err := gossh.NewSignerFromKey(key)
	if err != nil {
		listener.Close()
		return fmt.Errorf("sshsim: host key signer: %w", err)
	}
	config := &gossh.ServerConfig{
		PasswordCallback: func(meta *gossh.ConnMetadata, attempt []byte) (*gossh.Permissions, error) {
			if meta.User() != "" && subtle.ConstantTimeCompare(attempt, []byte(password)) == 1 {
				return nil, nil
			}
			return nil, fmt.Errorf("sshsim: password rejected for %q", meta.User())
		},
	}
	config.AddHostKey(signer)

	s := &server{ctx: ctx, config: config, conns: map[net.Conn]struct{}{}}
	go func() {
		<-ctx.Done()
		listener.Close()
		s.closeAll()
	}()

	var acceptErr error
	for {
		conn, err := listener.Accept()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			acceptErr = fmt.Errorf("sshsim: accept: %w", err)
			break
		}
		s.wg.Add(1)
		go func() { defer s.wg.Done(); s.handle(conn) }()
	}
	listener.Close()
	s.closeAll()
	s.wg.Wait()
	return acceptErr
}

// server owns the accepted connections and their goroutines.
type server struct {
	ctx    context.Context
	config *gossh.ServerConfig

	mu    sync.Mutex
	conns map[net.Conn]struct{}
	wg    sync.WaitGroup
}

// closeAll closes every accepted connection, including ones still in the SSH
// handshake; handlers then return and the wait group is released.
func (s *server) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for conn := range s.conns {
		conn.Close()
	}
}

func (s *server) track(conn net.Conn) func() {
	s.mu.Lock()
	s.conns[conn] = struct{}{}
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.conns, conn)
		s.mu.Unlock()
		conn.Close()
	}
}

func (s *server) handle(raw net.Conn) {
	untrack := s.track(raw)
	defer untrack()
	conn, _, requests, err := gossh.NewServerConn(raw, s.config)
	if err != nil {
		return
	}

	go gossh.DiscardRequests(requests)
	for {
		channel, channelRequests, err := conn.Accept()
		if err != nil {
			return
		}
		switch channel.ChannelType() {
		case "session":
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				runSession(s.ctx, channel, channelRequests)
			}()
		case "direct-tcpip":
			s.wg.Add(1)
			go func() {
				defer s.wg.Done()
				forwardTCP(s.ctx, channel, channelRequests)
			}()
		default:
			channel.Reject(gossh.UnknownChannelType, "sshsim: unsupported channel type")
			gossh.DiscardRequests(channelRequests)
		}
	}
}

// runSession runs the command of the first exec request and reports its exit
// status. Every other request is refused.
func runSession(ctx context.Context, channel gossh.Channel, requests <-chan *gossh.Request) {
	defer channel.Close()
	request, ok := <-requests
	if !ok {
		return
	}
	if request.Type != "exec" {
		request.Reply(false, nil)
		gossh.DiscardRequests(requests)
		return
	}
	var payload struct{ Command string }
	if err := gossh.Unmarshal(request.Payload, &payload); err != nil {
		request.Reply(false, nil)
		return
	}
	request.Reply(true, nil)
	go gossh.DiscardRequests(requests)

	command := exec.CommandContext(ctx, "/bin/sh", "-c", payload.Command)
	command.Stdout = channel
	command.Stderr = channel.Stderr()
	err := command.Run()
	status := uint32(0)
	if exit, ok := err.(*exec.ExitError); ok {
		status = uint32(exit.ExitCode())
	} else if err != nil {
		status = 255
	}
	channel.SendRequest("exit-status", false, gossh.Marshal(struct{ Status uint32 }{status}))
}

// forwardTCP connects a direct-tcpip channel to its target on this machine
// and copies data in both directions until one side closes.
func forwardTCP(ctx context.Context, channel gossh.Channel, requests <-chan *gossh.Request) {
	defer channel.Close()
	go gossh.DiscardRequests(requests)

	var payload struct {
		Addr string
		Port uint32
	}
	if err := gossh.Unmarshal(channel.ExtraData(), &payload); err != nil {
		return
	}
	target, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(payload.Addr, fmt.Sprint(payload.Port)))
	if err != nil {
		return
	}
	defer target.Close()

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		io.Copy(channel, target)
		channel.CloseWrite()
	}()
	io.Copy(target, channel)
	target.Close()
	wg.Wait()
}
```

Create `cmd/sshsim/main.go`:

```go
// Command sshsim runs an SSH test server for tests and CI.
package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/wencaiwulue/sship/internal/sshsim"
)

func main() {
	listen := flag.String("listen", "127.0.0.1:2222", "listen address")
	password := flag.String("password", "", "accepted password")
	flag.Parse()
	if *password == "" {
		fmt.Fprintln(os.Stderr, "sshsim: -password must not be empty")
		os.Exit(2)
	}
	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, "sshsim:", err)
		os.Exit(1)
	}
	fmt.Println("sshsim: listening on", listener.Addr())
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := sshsim.Serve(ctx, listener, *password); err != nil {
		fmt.Fprintln(os.Stderr, "sshsim:", err)
		os.Exit(1)
	}
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -w internal/sshsim cmd/sshsim && go vet ./internal/sshsim ./cmd/sshsim && go test -race ./internal/sshsim -count=5`
Expected: vet is silent; PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/sshsim/sshsim.go internal/sshsim/sshsim_test.go cmd/sshsim/main.go
git commit -m "feat(sshsim): add an SSH test server"
```

---

### Task 3: Engine self-check

A function in `pkg/mobile` that starts the unchanged engine with the in-memory device, sends UDP packets through the tunnel to an echo server and reports what came back.

**Files:**
- Create: `pkg/mobile/selfcheck.go`
- Test: `pkg/mobile/selfcheck_test.go` (create)

**Interfaces:**
- Consumes: `tun.NewPacketTUN()`, `(*tun.PacketTUN).Conn()`, `Inject`, `Next`, `Close` from Task 1; `sshsim.Serve(ctx, listener, password)` from Task 2.
- Produces (used by Task 4): gomobile-safe types only.
  - `type SelfCheckInput struct` with fields `Addr, User, Password string; Port int32; EchoAddress string; Packets, Payload int32`
  - `type SelfCheckResult struct` with fields `Step, Error string; Sent, Received, Bytes, ElapsedMs int64; Throughput float64; GoSysBytes, GoHeapBytes uint64; Goroutines int32`
  - `func RunSelfCheck(in *SelfCheckInput) *SelfCheckResult`. `Step` names the last step reached: `start`, `prepare`, `start-engine`, `traffic` or `done`. `Error` is empty on success.

Background the implementer needs:
- `engine.New()` creates an engine; `Prepare(ctx, engine.Config, protector)` connects over SSH; `Start(engine.Runtime{TUN: conn})` starts the data plane; `Close()` stops it and joins its goroutines; `Done()` closes when the engine has stopped for any reason.
- `Start` takes ownership of the TUN conn even when it fails, so the self-check never closes the conn itself; it closes the `PacketTUN`.
- Packets go in as raw IPv4 packets with correct checksums. The tunnel address is 223.253.0.1. `pkg/engine/engine_test.go:680` (`testUDPPacket`) shows how to build one with gVisor's `header` package.
- The echo address is resolved by the server, which runs on the same machine as the echo listener, so `127.0.0.1:<port>` works.

- [ ] **Step 1: Write the failing tests**

Create `pkg/mobile/selfcheck_test.go`:

```go
package mobile

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/wencaiwulue/sship/internal/sshsim"
	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/server"
)

const selfCheckPassword = "selfcheck-test-password"

// startSelfCheckFixture runs the SSH test server, an sship server and a UDP
// echo listener on loopback, and returns what RunSelfCheck needs to reach them.
func startSelfCheckFixture(t *testing.T) *SelfCheckInput {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	echo, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { echo.Close() })
	go func() {
		buffer := make([]byte, 65535)
		for {
			n, from, err := echo.ReadFrom(buffer)
			if err != nil {
				return
			}
			echo.WriteTo(buffer[:n], from)
		}
	}()

	sshListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go sshsim.Serve(ctx, sshListener, selfCheckPassword)

	port := reservePort(t)
	go server.Serve(ctx, &config.ServerConfig{
		ListenAddr:      fmt.Sprintf("127.0.0.1:%d", port),
		PeerAddressPool: "198.19.0.0/16",
	})
	waitForServer(t, port)

	return &SelfCheckInput{
		Addr:        sshListener.Addr().String(),
		User:        "tester",
		Password:    selfCheckPassword,
		Port:        port,
		EchoAddress: echo.LocalAddr().String(),
		Packets:     200,
		Payload:     256,
	}
}

// reservePort returns a loopback port number that was free a moment ago.
func reservePort(t *testing.T) int32 {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	listener.Close()
	return int32(port)
}

func waitForServer(t *testing.T, port int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if err == nil {
			conn.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the sship server did not start listening")
}

func TestRunSelfCheckPassesTrafficThroughTunnel(t *testing.T) {
	in := startSelfCheckFixture(t)

	result := RunSelfCheck(in)

	if result.Error != "" {
		t.Fatalf("step %s: %s", result.Step, result.Error)
	}
	if result.Step != "done" {
		t.Fatalf("step = %q, want done", result.Step)
	}
	if result.Sent != in.Packets || result.Received != in.Packets {
		t.Fatalf("sent %d, received %d, want %d", result.Sent, result.Received, in.Packets)
	}
	if want := int64(in.Packets) * int64(in.Payload); result.Bytes != want {
		t.Fatalf("bytes = %d, want %d", result.Bytes, want)
	}
	if result.Throughput <= 0 || result.GoSysBytes == 0 || result.GoHeapBytes == 0 || result.Goroutines <= 0 {
		t.Fatalf("missing measurements: %+v", result)
	}
}

func TestRunSelfCheckReportsWrongPassword(t *testing.T) {
	in := startSelfCheckFixture(t)
	in.Password = "wrong"

	result := RunSelfCheck(in)

	if result.Step != "prepare" || result.Error == "" {
		t.Fatalf("result = %+v, want a prepare error", result)
	}
	if result.Received != 0 {
		t.Fatalf("received %d after a failed login", result.Received)
	}
}

func TestRunSelfCheckReportsUnreachableServer(t *testing.T) {
	in := startSelfCheckFixture(t)
	in.Addr = fmt.Sprintf("127.0.0.1:%d", reservePort(t))

	result := RunSelfCheck(in)

	if result.Step != "prepare" || result.Error == "" {
		t.Fatalf("result = %+v, want a prepare error", result)
	}
	if result.Sent != 0 {
		t.Fatalf("sent %d packets to an unreachable server", result.Sent)
	}
}

func TestRunSelfCheckReportsUnreachableEcho(t *testing.T) {
	in := startSelfCheckFixture(t)
	in.EchoAddress = fmt.Sprintf("127.0.0.1:%d", reservePort(t))
	oldTimeout := selfCheckReplyTimeout
	selfCheckReplyTimeout = 300 * time.Millisecond
	t.Cleanup(func() { selfCheckReplyTimeout = oldTimeout })

	result := RunSelfCheck(in)

	if result.Step != "traffic" || result.Error == "" {
		t.Fatalf("result = %+v, want a traffic error", result)
	}
	if result.Sent != 1 || result.Received != 0 {
		t.Fatalf("sent %d, received %d, want 1 and 0", result.Sent, result.Received)
	}
}

func TestRunSelfCheckRejectsBadInput(t *testing.T) {
	for name, in := range map[string]*SelfCheckInput{
		"nil":        nil,
		"no packets": {Addr: "127.0.0.1:1", Password: "x", Packets: 0, Payload: 8},
		"bad echo":   {Addr: "127.0.0.1:1", Password: "x", EchoAddress: "localhost", Packets: 1, Payload: 8},
	} {
		result := RunSelfCheck(in)
		if result.Step != "start" || result.Error == "" {
			t.Errorf("%s: result = %+v, want a start error", name, result)
		}
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./pkg/mobile -run 'TestRunSelfCheck' -count=1`
Expected: FAIL to build (`undefined: SelfCheckInput`).

- [ ] **Step 3: Implement the self-check**

Create `pkg/mobile/selfcheck.go`:

```go
package mobile

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"time"

	"gvisor.dev/gvisor/pkg/tcpip"
	"gvisor.dev/gvisor/pkg/tcpip/header"
	"gvisor.dev/gvisor/pkg/tcpip/transport/udp"

	"github.com/wencaiwulue/sship/pkg/engine"
	"github.com/wencaiwulue/sship/pkg/ssh"
	"github.com/wencaiwulue/sship/pkg/tun"
)

// SelfCheckInput names the SSH server, the sship server port and the UDP echo
// address the self-check sends to, and how much data to send.
type SelfCheckInput struct {
	Addr        string
	User        string
	Password    string
	Port        int32
	EchoAddress string
	Packets     int32
	Payload     int32
}

// SelfCheckResult reports what a self-check did. Step is the last step it
// reached and Error is empty when every packet came back.
type SelfCheckResult struct {
	Step        string
	Error       string
	Sent        int64
	Received    int64
	Bytes       int64
	ElapsedMs   int64
	Throughput  float64
	GoSysBytes  uint64
	GoHeapBytes uint64
	Goroutines  int32
}

const (
	// selfCheckTunnelAddress is the tunnel address of every sship client.
	selfCheckTunnelAddress = "223.253.0.1"
	selfCheckSourcePort    = 40000
	// selfCheckMTU leaves room for the largest packet the self-check sends.
	selfCheckMTU = 1500
)

// selfCheckReplyTimeout bounds the wait for one echoed packet.
var selfCheckReplyTimeout = 10 * time.Second

// RunSelfCheck starts the engine with an in-memory TUN device, sends UDP
// packets to the echo server through the tunnel and checks that each one comes
// back unchanged. It always stops the engine before it returns.
func RunSelfCheck(in *SelfCheckInput) *SelfCheckResult {
	result := &SelfCheckResult{Step: "start"}
	if in == nil {
		result.Error = "no input"
		return result
	}
	packets, err := selfCheckPackets(in)
	if err != nil {
		result.Error = err.Error()
		return result
	}

	device := tun.NewPacketTUN()
	defer device.Close()
	eng := engine.New()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	result.Step = "prepare"
	_, err = eng.Prepare(ctx, engine.Config{
		SSH: ssh.SshConfig{
			Addr:                     in.Addr,
			User:                     in.User,
			Password:                 in.Password,
			InsecureSkipHostKeyCheck: true,
		},
		Port:          int(in.Port),
		MTU:           selfCheckMTU,
		ClientVersion: "selfcheck",
	}, nil)
	if err != nil {
		result.Error = err.Error()
		return result
	}

	result.Step = "start-engine"
	if err := eng.Start(engine.Runtime{TUN: device.Conn()}); err != nil {
		result.Error = err.Error()
		return result
	}

	// The engine owns the device conn from Start on. Closing the device when
	// the engine stops frees the self-check if the engine dies mid-run.
	engineStopped := make(chan struct{})
	go func() {
		defer close(engineStopped)
		<-eng.Done()
		device.Close()
	}()

	result.Step = "traffic"
	started := time.Now()
	for _, packet := range packets {
		if err := device.Inject(packet); err != nil {
			result.Error = fmt.Sprintf("sending packet %d: %v", result.Sent+1, err)
			break
		}
		result.Sent++
		reply, err := device.Next(selfCheckReplyTimeout)
		if err != nil {
			result.Error = fmt.Sprintf("waiting for reply %d: %v", result.Sent, err)
			break
		}
		if !bytes.Equal(reply, packet) {
			result.Error = fmt.Sprintf("reply %d differs from the packet sent (%d bytes, want %d)", result.Sent, len(reply), len(packet))
			break
		}
		result.Received++
		result.Bytes += int64(in.Payload)
	}
	result.ElapsedMs = time.Since(started).Milliseconds()
	if result.ElapsedMs > 0 {
		result.Throughput = float64(result.Bytes*8) / float64(result.ElapsedMs) / 1000
	}

	// Close reports the cancellation it used to stop the engine; that is the
	// normal result and not an error of the self-check.
	if err := eng.Close(); err != nil && !errors.Is(err, context.Canceled) && result.Error == "" {
		result.Error = "stopping the engine: " + err.Error()
	}
	<-engineStopped

	runtime.GC()
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	result.GoSysBytes = memory.Sys
	result.GoHeapBytes = memory.HeapAlloc
	result.Goroutines = int32(runtime.NumGoroutine())
	if result.Error == "" {
		result.Step = "done"
	}
	return result
}

// selfCheckPackets builds the IPv4/UDP packets the self-check sends. Packet i
// carries Payload bytes that all equal byte(i%251) + 1, so a reply can be
// compared with what was sent.
func selfCheckPackets(in *SelfCheckInput) ([][]byte, error) {
	if in.Packets <= 0 || in.Payload <= 0 {
		return nil, errors.New("packets and payload must be positive")
	}
	if in.Packets > 200000 || in.Payload > 1400 {
		return nil, errors.New("at most 200000 packets and a payload of at most 1400 bytes")
	}
	echoIP, echoPortText, err := net.SplitHostPort(in.EchoAddress)
	if err != nil {
		return nil, fmt.Errorf("echo address %q: %w", in.EchoAddress, err)
	}
	echoPort, err := strconv.ParseUint(echoPortText, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("echo port %q: %w", echoPortText, err)
	}
	ip := net.ParseIP(echoIP).To4()
	if ip == nil {
		return nil, fmt.Errorf("echo address %q is not IPv4", in.EchoAddress)
	}

	headerLength := header.IPv4MinimumSize + header.UDPMinimumSize
	source := tcpip.AddrFromSlice(net.ParseIP(selfCheckTunnelAddress).To4())
	destination := tcpip.AddrFromSlice(ip)
	packets := make([][]byte, in.Packets)
	for i := range packets {
		buffer := make([]byte, headerLength+int(in.Payload))
		for j := headerLength; j < len(buffer); j++ {
			buffer[j] = byte(i%251) + 1
		}
		ipHeader := header.IPv4(buffer)
		ipHeader.Encode(&header.IPv4Fields{
			TTL: 64, Protocol: uint8(udp.ProtocolNumber), TotalLength: uint16(len(buffer)), SrcAddr: source, DstAddr: destination,
		})
		ipHeader.SetChecksum(^ipHeader.CalculateChecksum())
		udpHeader := header.UDP(buffer[header.IPv4MinimumSize:])
		udpHeader.Encode(&header.UDPFields{SrcPort: selfCheckSourcePort, DstPort: uint16(echoPort), Length: uint16(header.UDPMinimumSize) + uint16(in.Payload)})
		checksum := header.PseudoHeaderChecksum(udp.ProtocolNumber, source, destination, uint16(header.UDPMinimumSize)+uint16(in.Payload))
		udpHeader.SetChecksum(^udpHeader.CalculateChecksum(checksum))
		packets[i] = buffer
	}
	return packets, nil
}
```

Add `"strconv"` to the import list, then run `gofmt -w pkg/mobile/selfcheck.go` so the long `Encode` call is laid out as gofmt wants it.

- [ ] **Step 4: Run the tests**

Run: `gofmt -l pkg/mobile; go vet ./pkg/mobile && go test -race ./pkg/mobile -run 'TestRunSelfCheck' -count=3`
Expected: `gofmt -l` prints nothing; vet is silent; PASS.

If the traffic test fails with `waiting for reply 1`, compare the injected packet with `testUDPPacket` in `pkg/engine/engine_test.go` before changing anything else: a wrong checksum or length is the usual cause.

- [ ] **Step 5: Run the mobile package tests and the iOS build check**

Run: `go test ./pkg/mobile -count=1 && GOOS=ios GOARCH=arm64 CGO_ENABLED=0 go build ./pkg/mobile`
Expected: PASS, then no output from the build.

- [ ] **Step 6: Commit**

```bash
git add pkg/mobile/selfcheck.go pkg/mobile/selfcheck_test.go
git commit -m "feat(mobile): add an engine self-check"
```

---

### Task 4: iOS test app

A one-screen Swift app that calls the self-check through the Go framework built by gomobile. It takes its parameters from the environment, measures the process memory before and after the self-check, shows the result on its only page, writes it to a file and exits. The Xcode project is generated from `ios/project.yml` so no project file is stored in git.

**Files:**
- Create: `ios/project.yml`
- Create: `ios/SshipCheck/App.swift`
- Modify: `Makefile` (add target `ios-framework` after the `android` target)
- Modify: `.gitignore` (add two entries under the Android section)

**Interfaces:**
- Consumes: `RunSelfCheck`, `SelfCheckInput` and `SelfCheckResult` from Task 3.
- Produces (used by Task 5): Makefile target `ios-framework` that writes `ios/Mobile.xcframework`; app bundle id `dev.sship.selfcheck`; environment variables `SSHIP_SSH_ADDR`, `SSHIP_SSH_USER`, `SSHIP_SSH_PASSWORD`, `SSHIP_SERVER_PORT`, `SSHIP_ECHO_ADDR`, `SSHIP_PACKETS`, `SSHIP_PAYLOAD`; result file `Documents/selfcheck.json` in the app's data directory.

Background the implementer needs:
- gomobile names the Objective-C types after the Go package `mobile`: `MobileSelfCheckInput`, `MobileSelfCheckResult` and the function `MobileRunSelfCheck`. Go field `EchoAddress` becomes property `echoAddress`, `ElapsedMs` becomes `elapsedMs`, `Throughput` becomes `throughput`. The exact names are listed in `Mobile.objc.h` inside the built framework.
- The framework is a Swift module named `Mobile`.
- A simulator app can reach services on the host through `127.0.0.1`.
- This machine has no Xcode. Nothing in this task can be compiled or run here; Task 5 does that in CI.

- [ ] **Step 1: Create the project definition**

Create `ios/project.yml`:

```yaml
name: SshipCheck
options:
  bundleIdPrefix: dev.sship
  deploymentTarget:
    iOS: "15.0"
targets:
  SshipCheck:
    type: application
    platform: iOS
    sources:
      - path: SshipCheck
    dependencies:
      - framework: Mobile.xcframework
        embed: true
    info:
      path: SshipCheck/Info.plist
      properties:
        CFBundleDisplayName: sship check
        UILaunchScreen: {}
        UISupportedInterfaceOrientations: [UIInterfaceOrientationPortrait]
```

- [ ] **Step 2: Write the app**

Create `ios/SshipCheck/App.swift`:

```swift
import SwiftUI
import Mobile

// SshipCheck runs the engine self-check once when it starts, writes the
// result to Documents/selfcheck.json, prints it and exits.
@main
struct SshipCheckApp: App {
    @UIApplicationDelegateAdaptor(AppDelegate.self) private var delegate
    private let model = SelfCheckModel.shared

    var body: some Scene {
        WindowGroup {
            ScrollView {
                Text(model.text)
                    .font(.system(size: 12, design: .monospaced))
                    .padding()
            }
        }
    }
}

// SelfCheckModel holds the text of the result for the only page of the app.
final class SelfCheckModel: ObservableObject {
    static let shared = SelfCheckModel()
    @Published var text = "sship self-check is running"
}

final class AppDelegate: NSObject, UIApplicationDelegate {
    func application(
        _ application: UIApplication,
        didFinishLaunchingWithOptions options: [UIApplication.LaunchOptionsKey: Any]? = nil
    ) -> Bool {
        DispatchQueue.global(qos: .userInitiated).async { self.runSelfCheck() }
        return true
    }

    private func runSelfCheck() {
        let environment = ProcessInfo.processInfo.environment
        var input = MobileSelfCheckInput()
        input.addr = environment["SSHIP_SSH_ADDR"] ?? ""
        input.user = environment["SSHIP_SSH_USER"] ?? ""
        input.password = environment["SSHIP_SSH_PASSWORD"] ?? ""
        input.port = Int32(environment["SSHIP_SERVER_PORT"] ?? "") ?? 0
        input.echoAddress = environment["SSHIP_ECHO_ADDR"] ?? ""
        input.packets = Int32(environment["SSHIP_PACKETS"] ?? "") ?? 2000
        input.payload = Int32(environment["SSHIP_PAYLOAD"] ?? "") ?? 1200

        let footprintBefore = processFootprintBytes()
        let result = MobileRunSelfCheck(input)
        let report = Report(
            step: result.step,
            error: result.error,
            sent: result.sent,
            received: result.received,
            bytes: result.bytes,
            elapsedMs: result.elapsedMs,
            throughputMbps: result.throughput,
            goSysBytes: result.goSysBytes,
            goHeapBytes: result.goHeapBytes,
            goroutines: result.goroutines,
            processFootprintBeforeBytes: footprintBefore,
            processFootprintBytes: processFootprintBytes()
        )

        do {
            let data = try JSONEncoder().encode(report)
            let documents = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask)[0]
            try data.write(to: documents.appendingPathComponent("selfcheck.json"), options: .atomic)
            let text = String(data: data, encoding: .utf8) ?? ""
            DispatchQueue.main.async { SelfCheckModel.shared.text = text }
            print(text)
        } catch {
            print("sship self-check: cannot write the result: \(error)")
            exit(1)
        }
        Thread.sleep(forTimeInterval: 5)
        exit(0)
    }

    // processFootprintBytes returns the physical memory the system charges to
    // this process.
    private func processFootprintBytes() -> UInt64 {
        var info = task_vm_info_data_t()
        var count = mach_msg_type_number_t(
            MemoryLayout<task_vm_info_data_t>.size / MemoryLayout<natural_t>.size)
        let status = withUnsafeMutablePointer(to: &info) { pointer in
            pointer.withMemoryRebound(to: integer_t.self, capacity: Int(count)) { rebound in
                task_info(mach_task_self_, task_flavor_t(TASK_VM_INFO), rebound, &count)
            }
        }
        return status == KERN_SUCCESS ? info.phys_footprint : 0
    }
}

// Report is the content of selfcheck.json.
struct Report: Codable {
    var step: String
    var error: String
    var sent: Int64
    var received: Int64
    var bytes: Int64
    var elapsedMs: Int64
    var throughputMbps: Double
    var goSysBytes: UInt64
    var goHeapBytes: UInt64
    var goroutines: Int32
    var processFootprintBeforeBytes: UInt64
    var processFootprintBytes: UInt64
}
```

- [ ] **Step 3: Add the Makefile target**

In `Makefile`, directly below the `android` target (before the `# ---------android app-----------` line), add:

```make
.PHONY: ios-framework
# Builds the Go library for iOS devices and the simulator. Needs Xcode.
ios-framework:
	go tool gomobile bind -target=ios,iossimulator -o ios/Mobile.xcframework ./pkg/mobile
```

Use a tab character at the start of the recipe line.

- [ ] **Step 4: Ignore build output**

In `.gitignore`, below the lines `android/app/build` and `android/app/libs`, add:

```gitignore
ios/Mobile.xcframework
ios/build
ios/SshipCheck/Info.plist
```

- [ ] **Step 5: Check what can be checked here**

Run: `make -n ios-framework && git status --short`
Expected: the `go tool gomobile bind` command line, then the four new or modified files as untracked or modified. `ios/Mobile.xcframework` does not appear.

Compiling the framework and the app is not possible on this machine (no Xcode). Mark both as not verified; Task 5 verifies them in CI.

- [ ] **Step 6: Commit**

```bash
git add ios/project.yml ios/SshipCheck/App.swift Makefile .gitignore
git commit -m "feat(ios): add the self-check test app"
```

---

### Task 5: CI workflow for the iOS self-check

A GitHub Actions workflow on a macOS runner builds the Go framework and the app, runs the self-check in the iOS simulator against local test servers, checks the result and saves it as an artifact. The whole iOS path is verified here, because this machine has no Xcode.

**Files:**
- Create: `.github/workflows/ios.yml`

**Interfaces:**
- Consumes: Makefile target `ios-framework`, `ios/project.yml`, app bundle id and result file from Task 4; `./cmd/sshsim` from Task 2; `./cmd/sship server` from the existing code.
- Produces (used by Task 6): workflow run named "iOS" with the job "Simulator self-check"; artifact `ios-self-check-result` containing `selfcheck.json`; a job summary with the same numbers.

Binding rules for this workflow:
- Every listener is on `127.0.0.1`. Never add a public listener.
- The only password is the fixed test value `ci-self-check`. No secrets are used or printed.
- The runner's network settings are not changed.

- [ ] **Step 1: Write the workflow**

Create `.github/workflows/ios.yml`:

```yaml
name: iOS

on:
  pull_request:
    paths:
      - "ios/**"
      - "pkg/mobile/selfcheck*.go"
      - "pkg/tun/packet_tun*.go"
      - "internal/sshsim/**"
      - "cmd/sshsim/**"
      - ".github/workflows/ios.yml"
  workflow_dispatch:

permissions:
  contents: read

concurrency:
  group: ios-${{ github.ref }}
  cancel-in-progress: true

jobs:
  self-check:
    name: Simulator self-check
    runs-on: macos-15
    timeout-minutes: 30
    env:
      SSH_PASSWORD: ci-self-check
      SSH_PORT: "2222"
      SERVER_PORT: "56788"
      ECHO_PORT: "18090"
      BUNDLE_ID: dev.sship.selfcheck
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version: '1.26'

      - name: Build the Go library for iOS devices and the simulator
        run: make ios-framework

      - name: Generate the Xcode project
        run: brew install xcodegen && cd ios && xcodegen generate

      - name: Build the app for the simulator
        run: |
          cd ios
          xcodebuild -project SshipCheck.xcodeproj -scheme SshipCheck -sdk iphonesimulator \
            -derivedDataPath build CODE_SIGNING_ALLOWED=NO CODE_SIGNING_REQUIRED=NO build

      - name: Build the test servers
        run: |
          mkdir -p build
          go build -o build/sshsim ./cmd/sshsim
          go build -o build/sship ./cmd/sship

      - name: Start the SSH test server, the sship server and a UDP echo
        run: |
          ./build/sshsim -listen 127.0.0.1:"$SSH_PORT" -password "$SSH_PASSWORD" > build/sshsim.log 2>&1 &
          ./build/sship server -listen-addr 127.0.0.1:"$SERVER_PORT" > build/sship-server.log 2>&1 &
          python3 - > build/echo.log 2>&1 <<'EOF' &
          import socket

          echo = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
          echo.bind(("127.0.0.1", 18090))
          while True:
              data, peer = echo.recvfrom(65535)
              echo.sendto(data, peer)
          EOF
          for attempt in $(seq 1 50); do
            nc -z 127.0.0.1 "$SSH_PORT" && nc -z 127.0.0.1 "$SERVER_PORT" && break
            sleep 0.2
          done
          nc -z 127.0.0.1 "$SSH_PORT"
          nc -z 127.0.0.1 "$SERVER_PORT"
          sleep 1

      - name: Boot a simulator and install the app
        run: |
          UDID=$(xcrun simctl list devices available -j | python3 -c '
          import json, sys
          devices = json.load(sys.stdin)["devices"]
          print(next(d["udid"] for runtime, items in devices.items() if "iOS" in runtime
                     for d in items if "iPhone" in d["name"]))')
          echo "UDID=$UDID" >> "$GITHUB_ENV"
          xcrun simctl boot "$UDID"
          xcrun simctl bootstatus "$UDID" -b
          xcrun simctl install "$UDID" ios/build/Build/Products/Debug-iphonesimulator/SshipCheck.app

      - name: Run the self-check in the simulator
        run: |
          env SIMCTL_CHILD_SSHIP_SSH_ADDR="127.0.0.1:$SSH_PORT" \
              SIMCTL_CHILD_SSHIP_SSH_USER=ci \
              SIMCTL_CHILD_SSHIP_SSH_PASSWORD="$SSH_PASSWORD" \
              SIMCTL_CHILD_SSHIP_SERVER_PORT="$SERVER_PORT" \
              SIMCTL_CHILD_SSHIP_ECHO_ADDR="127.0.0.1:$ECHO_PORT" \
              xcrun simctl launch "$UDID" "$BUNDLE_ID"
          DATA=$(xcrun simctl get_app_container "$UDID" "$BUNDLE_ID" data)
          for attempt in $(seq 1 180); do
            [ -f "$DATA/Documents/selfcheck.json" ] && break
            sleep 1
          done
          cp "$DATA/Documents/selfcheck.json" build/selfcheck.json

      - name: Check the result
        run: |
          python3 - <<'EOF'
          import json
          import os

          with open("build/selfcheck.json") as result_file:
              result = json.load(result_file)
          problems = []
          if result["error"]:
              problems.append("step %s: %s" % (result["step"], result["error"]))
          if result["sent"] == 0 or result["sent"] != result["received"]:
              problems.append("sent %d, received %d" % (result["sent"], result["received"]))
          if result["processFootprintBeforeBytes"] == 0 or result["processFootprintBytes"] == 0:
              problems.append("no process memory measurement")
          for key, value in sorted(result.items()):
              print("%s: %s" % (key, value))
          with open(os.environ["GITHUB_STEP_SUMMARY"], "a") as summary:
              for key, value in sorted(result.items()):
                  summary.write("%s: %s\n" % (key, value))
          if problems:
              raise SystemExit("; ".join(problems))
          EOF

      - name: Save the result
        uses: actions/upload-artifact@v4
        with:
          name: ios-self-check-result
          path: build/selfcheck.json

      - name: Show the server logs
        if: failure()
        run: tail -n 50 build/sshsim.log build/sship-server.log build/echo.log

      - name: Stop the simulator
        if: always()
        run: xcrun simctl shutdown "$UDID"
```

- [ ] **Step 2: Check what can be checked here**

Run: `ruby -ryaml -e 'YAML.load_file(".github/workflows/ios.yml"); puts "yaml ok"' && go build -o /tmp/sship-ios-plan-check ./cmd/sship && go build -o /tmp/sship-ios-plan-sshsim ./cmd/sshsim && rm -f /tmp/sship-ios-plan-check /tmp/sship-ios-plan-sshsim`
Expected: `yaml ok`, then no output from the two builds.

Running the workflow is not possible from here without pushing the branch. Mark it as not verified; Step 3 does it.

- [ ] **Step 3: Commit, then run the workflow**

```bash
git add .github/workflows/ios.yml
git commit -m "ci: add the iOS simulator self-check workflow"
```

Then stop and report. The controller pushes the branch and opens the pull request after the user approves the push, because an implementer may not push. When the pull request exists, the workflow runs on its own; if it fails, the controller downloads the job log and dispatches a fix. The workflow is green when the job "Simulator self-check" succeeds.

---

### Task 6: Record the measured result

Write the result document from the artifact of the green workflow run. It contains measured values only.

**Files:**
- Create: `docs/ios-feasibility-result.md`

**Interfaces:**
- Consumes: artifact `ios-self-check-result` (`selfcheck.json`) from Task 5; the design in `docs/superpowers/specs/2026-12-13-ios-feasibility-design.md`.
- Produces: the document that answers the feasibility question.

- [ ] **Step 1: Download the artifact**

The controller downloads the artifact of the green run into `.superpowers/ios-result/` and gives the path to the implementer. Run: `python3 -m json.tool .superpowers/ios-result/selfcheck.json`
Expected: the twelve keys of the report, with `error` empty.

- [ ] **Step 2: Write the document**

Create `docs/ios-feasibility-result.md` and fill every value from the downloaded `selfcheck.json`. Replace each angle-bracket placeholder with the measured number; none may remain.

```markdown
# iOS feasibility result

Measured on a GitHub Actions macOS runner (`macos-15`) in the iOS simulator, on <UTC date of the run>. The Go engine was unchanged; it ran inside the simulator app with an in-memory TUN device and sent UDP packets through an SSH tunnel to a local sship server and a local echo server.

## Result

| Measurement | Value |
|---|---|
| Go library compiled for iOS devices and the simulator | yes (CI job "Simulator self-check") |
| App compiled for the simulator | yes (same job) |
| Packets sent / received | <sent> / <received> |
| Payload per packet | 1200 bytes |
| Data through the tunnel | <bytes> bytes in <elapsedMs> ms |
| Throughput | <throughputMbps> Mbit/s |
| Go memory after the self-check (Sys / HeapAlloc) | <goSysBytes> / <goHeapBytes> bytes |
| Process memory before the self-check (phys_footprint) | <processFootprintBeforeBytes> bytes (<processFootprintBeforeBytes / 1048576, one decimal> MB) |
| Process memory after the self-check (phys_footprint) | <processFootprintBytes> bytes (<processFootprintBytes / 1048576, one decimal> MB) |
| Goroutines after the self-check | <goroutines> |

## Verdict

<Keep the one line that matches the process memory after the self-check: >
- Below 35 MB: feasible; a device test can start.
- 35 MB to 50 MB: at risk; memory use must come down before a device test.
- Above 50 MB: not feasible with the current design; it needs a redesign.

Running in the simulator does not mean sship works on iOS yet.

## What is verified and how

- The Go library and the app compile for iOS: the job "Simulator self-check" built both on a macOS runner.
- The engine runs in an iOS process and passes traffic: every packet of the self-check came back through the tunnel (run <run id or URL>).
- The memory and throughput numbers above come from that run's `selfcheck.json`.

## What is still missing for a device test

- Xcode on this Mac, a paid Apple Developer Program account and an iPhone.
- A real tunnel: this phase moved packets through an in-memory device, not Apple's tunnel interface.
- An SSH connection that goes through Apple's networking interface, so the tunnel does not carry its own connection.
- Memory and throughput measured on the iPhone; the numbers here are from the simulator.

## Limits of this measurement

- The simulator runs on a Mac, not on an iPhone. The memory of a real device is not measured.
- No real tunnel was used: packets crossed an in-memory device, not Apple's tunnel interface.
- The SSH connection went directly to a local test server. It did not cross a real network.
- The self-check sent and waited for one packet at a time, so the throughput is a round-trip rate and not the maximum of the tunnel.
```

Convert the byte values to MB with one decimal in the text and keep the raw bytes in parentheses.

- [ ] **Step 3: Check the document**

Run: `grep -n '<[a-zA-Z]' docs/ios-feasibility-result.md`
Expected: no output (no placeholder is left).

- [ ] **Step 4: Commit**

```bash
git add docs/ios-feasibility-result.md
git commit -m "docs: record the iOS feasibility result"
```

---

## Final verification

The controller runs these after all tasks:

```bash
gofmt -l . | grep -v '^\.claude/' ; go vet ./... && go test ./pkg/tun ./internal/sshsim ./pkg/mobile -count=1
GOOS=ios GOARCH=arm64 CGO_ENABLED=0 go build ./pkg/mobile ./pkg/tun ./internal/sshsim
```

Expected: no file listed by gofmt, vet silent, PASS, and no output from the iOS build.

The iOS framework build, the app build and the simulator run are verified only by the "iOS" workflow on the pull request. If that workflow did not run or failed, the final report says so; it does not call them verified.
