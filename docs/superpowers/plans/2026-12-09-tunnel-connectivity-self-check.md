# Tunnel Connectivity Self-Check Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Detect a VPN session that is connected but cannot resolve names through the server, reconnect once, and otherwise show a clear status.

**Architecture:** A supervised worker in the Go engine sends one DNS query for `example.com` through the tunnel to the server's resolver every 60 seconds and reports state changes through a callback; it never closes the session. The CLI client and the Android service own the policy: the first failure of an outage reconnects once, later failures warn until resolution works again.

**Tech Stack:** Go 1.26, hashicorp/yamux, gVisor `stack.TransportEndpointID`, miekg/dns, gomobile, Android Kotlin/Compose, Bash Docker e2e scenarios.

## Global Constraints

- 连接进入运行状态 30 秒后做第一次探测，之后每 60 秒一次；每次探测最多等待 5 秒；连续失败 3 次判定为不通。
- 自检只做域名解析：通过隧道向服务器 `resolv.conf` 中的第一个 DNS 服务器的 53 端口发送一个查询 `example.com` A 记录的 UDP 请求。手机不联系任何第三方的连通性检测地址。
- 通过的标准：收到请求编号一致、QR 位为响应、返回码为成功的 DNS 回复。超时或其他任何结果都算失败。每次探测只发一个请求，不重试。
- 引擎只在状态变化时通知：连续失败达到 3 次通知一次“不通”；之后探测成功通知一次“已恢复”。引擎不会因为自检结果断开连接。
- 补充（计划编写后确认的变更，以设计文档为准）：引擎在每次连接的第一次探测成功后还会额外通知一次“正常”，这样由重连修复的断网即使没有人报告恢复也会结束。
- 第一次判定不通时自动重连一次；同一次断网期间不再自动重连。自检恢复后清除提示并允许下一次再次自动重连。
- Android 提示文字：“Connected to the server, but name resolution through the tunnel fails”。命令行在持续不通时每 5 分钟重复一次警告。
- 不修改服务器，不需要升级服务器。
- 遵守 `AGENTS.md`：每个资源有唯一所有者，所有 goroutine 归 supervisor 所有并在关闭时 join，回调不能同步调用引擎的 `Close` 或 `Stop`。
- 本机没有 Android 工具链；Android 的构建和单元测试以 CI 为准，未执行的检查必须标记为未验证。

---

### Task 1: DNS probe through the tunnel

**Files:**
- Create: `pkg/engine/connectivity.go`
- Test: `pkg/engine/connectivity_test.go` (create)

**Interfaces:**
- Consumes: `netstack.WriteProxyInfo(w io.Writer, proto byte, id stack.TransportEndpointID) error`, `netstack.ReadProxyInfo(r io.Reader) (proto byte, id stack.TransportEndpointID, err error)`, `netstack.WriteDatagram(w io.Writer, data []byte) error`, `netstack.ReadDatagram(r io.Reader) ([]byte, error)`, `netstack.ProtoUDP` from `pkg/netstack`.
- Produces (used by Task 2):
  - variables `connectivityInitialDelay`, `connectivityInterval`, `connectivityTimeout` (type `time.Duration`), and `connectivityFailures` (type `int`)
  - `const connectivityProbeName = "example.com."`
  - `func probeDNS(ctx context.Context, session *yamux.Session, resolver string) bool`

- [ ] **Step 1: Write the failing probe tests**

Create `pkg/engine/connectivity_test.go`:

```go
package engine

import (
	"context"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/miekg/dns"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/wencaiwulue/sship/pkg/netstack"
)

// probeServer is the server side of a tunnel: it reads the probe's stream
// header and query, and answers with the message respond returns. A nil
// respond never answers, like a resolver that is down.
type probeServer struct {
	session *yamux.Session
	targets chan string
	queries chan string
}

func newProbeServer(t *testing.T, respond func(*dns.Msg) *dns.Msg) *probeServer {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	cfg := yamux.DefaultConfig()
	cfg.EnableKeepAlive = false
	cfg.StreamCloseTimeout = 0
	serverSession, err := yamux.Server(serverConn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	clientSession, err := yamux.Client(clientConn, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = clientSession.Close()
		_ = serverSession.Close()
		_ = clientConn.Close()
		_ = serverConn.Close()
	})
	fixture := &probeServer{
		session: clientSession,
		targets: make(chan string, 4),
		queries: make(chan string, 4),
	}
	go func() {
		for {
			stream, err := serverSession.Accept()
			if err != nil {
				return
			}
			go func() {
				defer stream.Close()
				proto, id, err := netstack.ReadProxyInfo(stream)
				if err != nil || proto != netstack.ProtoUDP {
					return
				}
				payload, err := netstack.ReadDatagram(stream)
				if err != nil {
					return
				}
				var request dns.Msg
				if request.Unpack(payload) != nil || len(request.Question) != 1 {
					return
				}
				fixture.targets <- netstack.Target(id)
				fixture.queries <- request.Question[0].Name
				if respond == nil {
					_, _ = io.Copy(io.Discard, stream)
					return
				}
				answer, err := respond(&request).Pack()
				if err != nil {
					return
				}
				_ = netstack.WriteDatagram(stream, answer)
				_, _ = io.Copy(io.Discard, stream)
			}()
		}
	}()
	return fixture
}

func TestProbeDNSThroughTunnel(t *testing.T) {
	oldTimeout := connectivityTimeout
	connectivityTimeout = 2 * time.Second
	t.Cleanup(func() { connectivityTimeout = oldTimeout })
	cases := []struct {
		name    string
		respond func(*dns.Msg) *dns.Msg
		want    bool
	}{
		{"successful answer", func(q *dns.Msg) *dns.Msg { return new(dns.Msg).SetReply(q) }, true},
		{"error rcode", func(q *dns.Msg) *dns.Msg {
			reply := new(dns.Msg).SetReply(q)
			reply.Rcode = dns.RcodeServerFailure
			return reply
		}, false},
		// A resolver that echoes the query back is not an answer.
		{"echoed query", func(q *dns.Msg) *dns.Msg { return q }, false},
		{"mismatched id", func(q *dns.Msg) *dns.Msg {
			reply := new(dns.Msg).SetReply(q)
			reply.Id++
			return reply
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			server := newProbeServer(t, c.respond)
			ctx, cancel := context.WithTimeout(context.Background(), connectivityTimeout)
			defer cancel()
			if got := probeDNS(ctx, server.session, "127.0.0.11"); got != c.want {
				t.Fatalf("probeDNS = %v, want %v", got, c.want)
			}
			select {
			case target := <-server.targets:
				if target != "127.0.0.11:53" {
					t.Fatalf("probe targeted %q, want the resolver on port 53", target)
				}
			default:
				t.Fatal("the probe did not open a stream to the resolver")
			}
			select {
			case name := <-server.queries:
				if name != connectivityProbeName {
					t.Fatalf("probe queried %q, want %q", name, connectivityProbeName)
				}
			default:
				t.Fatal("the probe sent no DNS query")
			}
		})
	}
}

func TestProbeDNSTimesOutWithoutAnswer(t *testing.T) {
	oldTimeout := connectivityTimeout
	connectivityTimeout = 100 * time.Millisecond
	t.Cleanup(func() { connectivityTimeout = oldTimeout })
	server := newProbeServer(t, nil)
	start := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), connectivityTimeout)
	defer cancel()
	if probeDNS(ctx, server.session, "127.0.0.11") {
		t.Fatal("a probe without an answer reported success")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("probe waited %v, want the %v timeout", elapsed, connectivityTimeout)
	}
}

// The runner reports a change only, after exactly connectivityFailures
// consecutive failures, and reports recovery on the first later success.
func TestRunConnectivityCheckReportsStateChanges(t *testing.T) {
	oldDelay, oldInterval, oldTimeout, oldFailures := connectivityInitialDelay, connectivityInterval, connectivityTimeout, connectivityFailures
	connectivityInitialDelay, connectivityInterval, connectivityTimeout, connectivityFailures = 5*time.Millisecond, 5*time.Millisecond, time.Second, 3
	t.Cleanup(func() {
		connectivityInitialDelay, connectivityInterval, connectivityTimeout, connectivityFailures = oldDelay, oldInterval, oldTimeout, oldFailures
	})
	results := []bool{true, false, false, true, false, false, false, false, true, true}
	var mu sync.Mutex
	var reports []bool
	probe := func(context.Context, *yamux.Session, string) bool {
		mu.Lock()
		defer mu.Unlock()
		if len(results) == 0 {
			return true
		}
		next := results[0]
		results = results[1:]
		return next
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runConnectivityCheck(ctx, nil, "127.0.0.11", func(healthy bool) {
			mu.Lock()
			reports = append(reports, healthy)
			mu.Unlock()
		}, probe)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		mu.Lock()
		count := len(reports)
		mu.Unlock()
		if count == 2 || time.Now().After(deadline) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(reports) != 2 || reports[0] || !reports[1] {
		t.Fatalf("reports = %v, want one unhealthy then one healthy report", reports)
	}
}

func TestRunConnectivityCheckStopsWithCancel(t *testing.T) {
	oldDelay := connectivityInitialDelay
	connectivityInitialDelay = time.Hour
	t.Cleanup(func() { connectivityInitialDelay = oldDelay })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		runConnectivityCheck(ctx, nil, "127.0.0.11", func(bool) {}, func(context.Context, *yamux.Session, string) bool { return true })
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("the connectivity check did not stop when its context was cancelled")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./pkg/engine -run 'TestProbeDNS|TestRunConnectivityCheck' -count=1`
Expected: FAIL to build (`undefined: connectivityTimeout`, `undefined: probeDNS`, `undefined: runConnectivityCheck`).

- [ ] **Step 3: Implement the probe and the runner**

Create `pkg/engine/connectivity.go`:

```go
package engine

import (
	"context"
	"net/netip"
	"time"

	"github.com/hashicorp/yamux"
	"github.com/miekg/dns"
	"gvisor.dev/gvisor/pkg/tcpip/stack"

	"github.com/wencaiwulue/sship/pkg/netstack"
)

// Connectivity check timings. Variables so tests and the e2e build can
// shorten them.
var (
	// connectivityInitialDelay keeps the first probe away from session start-up.
	connectivityInitialDelay = 30 * time.Second
	// connectivityInterval is the wait between two probes.
	connectivityInterval = 60 * time.Second
	// connectivityTimeout bounds one probe's wait for the DNS answer.
	connectivityTimeout = 5 * time.Second
	// connectivityFailures is how many consecutive failed probes make the
	// tunnel count as not working.
	connectivityFailures = 3
)

// connectivityProbeName is the one name the check resolves. It is reserved
// for documentation and always exists; the check only asks the server's
// resolver for it and contacts nothing else.
const connectivityProbeName = "example.com."

// probeSource is the client address the probe writes into the stream header.
// The server uses only the target address for ordinary egress.
var probeSource = netip.MustParseAddr("223.253.0.1")

// connectivityProbe is the test seam for one probe.
type connectivityProbe func(ctx context.Context, session *yamux.Session, resolver string) bool

// runConnectivityCheck probes until ctx is done and reports state changes
// through notify: false once after connectivityFailures consecutive failures,
// true once when a later probe succeeds. It never touches the session.
func runConnectivityCheck(ctx context.Context, session *yamux.Session, resolver string, notify func(bool), probe connectivityProbe) {
	healthy := true
	failures := 0
	timer := time.NewTimer(connectivityInitialDelay)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		probeCtx, cancel := context.WithTimeout(ctx, connectivityTimeout)
		ok := probe(probeCtx, session, resolver)
		cancel()
		if ok {
			failures = 0
			if !healthy {
				healthy = true
				notify(true)
			}
		} else {
			failures++
			if healthy && failures >= connectivityFailures {
				healthy = false
				notify(false)
			}
		}
		timer.Reset(connectivityInterval)
	}
}

// probeDNS sends one DNS query for connectivityProbeName to the server's
// resolver through the tunnel, on the same path as the applications' own
// name resolution. It reports whether a successful answer came back before
// ctx ends. One query, no retry: the next probe is the retry.
func probeDNS(ctx context.Context, session *yamux.Session, resolver string) bool {
	resolverAddr, err := netip.ParseAddr(resolver)
	if err != nil || session == nil {
		return false
	}
	query := new(dns.Msg)
	query.SetQuestion(connectivityProbeName, dns.TypeA)
	query.Id = dns.Id()
	payload, err := query.Pack()
	if err != nil {
		return false
	}
	stream, err := session.Open()
	if err != nil {
		return false
	}
	defer stream.Close()
	id := stack.TransportEndpointID{
		LocalAddress: resolverAddr, LocalPort: 53,
		RemoteAddress: probeSource,
	}
	if err := netstack.WriteProxyInfo(stream, netstack.ProtoUDP, id); err != nil {
		return false
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = stream.SetDeadline(deadline)
	}
	if err := netstack.WriteDatagram(stream, payload); err != nil {
		return false
	}
	answer, err := netstack.ReadDatagram(stream)
	if err != nil {
		return false
	}
	var reply dns.Msg
	if err := reply.Unpack(answer); err != nil {
		return false
	}
	return reply.Response && reply.Id == query.Id && reply.Rcode == dns.RcodeSuccess
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l pkg/engine; go vet ./pkg/engine && go test ./pkg/engine -run 'TestProbeDNS|TestRunConnectivityCheck' -count=5`
Expected: PASS.

Run: `go test -race ./pkg/engine -run 'TestProbeDNS|TestRunConnectivityCheck' -count=3`
Expected: PASS with no race report.

- [ ] **Step 5: Commit**

```bash
git add pkg/engine/connectivity.go pkg/engine/connectivity_test.go
git commit -m "feat(engine): probe name resolution through the tunnel"
```

---

### Task 2: Start the probe from the engine and report state changes

**Files:**
- Modify: `pkg/engine/engine.go` (the `Config` struct, `Prepare`, the `Engine` struct and the `Running` transition in `run`)
- Modify: `pkg/engine/testhooks_e2e.go` (add an `init` function)
- Test: `pkg/engine/connectivity_test.go`

**Interfaces:**
- Consumes: `runConnectivityCheck`, `probeDNS`, the timing variables from Task 1.
- Produces (used by Tasks 3 and 4): `engine.Config.OnConnectivity func(healthy bool)`. A nil callback starts no probe. The callback runs on the probe worker's goroutine.

- [ ] **Step 1: Write the failing test**

Append to `pkg/engine/connectivity_test.go`:

```go
// A nil callback means no probe: the runner must not be started.
func TestConnectivityRunnerRequiresCallback(t *testing.T) {
	oldDelay := connectivityInitialDelay
	connectivityInitialDelay = time.Hour
	t.Cleanup(func() { connectivityInitialDelay = oldDelay })
	// shouldStartConnectivityCheck is the predicate the event loop uses.
	if shouldStartConnectivityCheck(nil, nil) || shouldStartConnectivityCheck(nil, []string{"1.1.1.1"}) {
		t.Fatal("a nil callback must not start the connectivity check")
	}
	if !shouldStartConnectivityCheck(func(bool) {}, []string{"1.1.1.1"}) {
		t.Fatal("a callback with a resolver must start the connectivity check")
	}
	if shouldStartConnectivityCheck(func(bool) {}, nil) {
		t.Fatal("without a resolver address there is nothing to probe")
	}
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./pkg/engine -run TestConnectivityRunnerRequiresCallback -count=1`
Expected: FAIL to build (`undefined: shouldStartConnectivityCheck`).

- [ ] **Step 3: Add the callback to the engine**

In `pkg/engine/engine.go`, add to the `Config` struct:

```go
	// OnConnectivity reports, only on a change, whether name resolution
	// through the tunnel works: false after three consecutive failed probes,
	// true when a later probe succeeds. A nil callback starts no probe. The
	// engine never ends the session because of it. The callback runs on the
	// probe worker's goroutine: it must return promptly and must not call
	// Close or Stop on this engine synchronously.
	OnConnectivity func(healthy bool)
```

Add a field to the `Engine` struct:

```go
	// connectivity is Config.OnConnectivity; nil disables the probe.
	connectivity func(healthy bool)
```

In `Prepare`, directly before the prepare command is sent to the event loop (the `e.prepares.Send(...)` call), store the callback on the engine, because the event loop only keeps the prepared transport, not the `Config`:

```go
	e.connectivity = cfg.OnConnectivity
```

The write happens before the command is handed to the event loop goroutine, so the loop reads it safely when the session reaches `Running`.

Add to `pkg/engine/connectivity.go`:

```go
// shouldStartConnectivityCheck reports whether the event loop starts the
// probe: it needs someone to report to and a resolver to ask.
func shouldStartConnectivityCheck(notify func(bool), dnsServers []string) bool {
	return notify != nil && len(dnsServers) > 0
}

// startConnectivityCheck starts the probe as a supervised worker of the
// engine's actor. It ends when the actor's context is cancelled and is joined
// by the actor before Done closes.
func startConnectivityCheck(actor *lifecycle.Actor, session *yamux.Session, resolver string, notify func(bool)) {
	actor.Go("connectivity-check", func(ctx context.Context) {
		runConnectivityCheck(ctx, session, resolver, notify, probeDNS)
	})
}
```

Add `"github.com/wencaiwulue/sship/internal/lifecycle"` to the imports of `connectivity.go`.

In `run`, in the `case outcome := <-started:` branch, directly before `outcome.command.result <- nil` (the point where the session becomes `Running`), add:

```go
			if shouldStartConnectivityCheck(e.connectivity, state.prepared.info.DNSServers) {
				startConnectivityCheck(actor, state.prepared.transport.session, state.prepared.info.DNSServers[0], e.connectivity)
			}
```

The event loop is confined to one goroutine, and the worker is registered with that loop's `actor`, so it is cancelled and joined with every other engine worker.

- [ ] **Step 4: Let the e2e build shorten the timings**

In `pkg/engine/testhooks_e2e.go` (build tag `e2e`), add:

```go
func init() {
	// SSHIP_E2E_CONNECTIVITY_INTERVAL_MS shortens the connectivity check so a
	// scenario can reach three failed probes in about a second.
	if ms := os.Getenv("SSHIP_E2E_CONNECTIVITY_INTERVAL_MS"); ms != "" {
		if d, err := time.ParseDuration(ms + "ms"); err == nil && d > 0 {
			connectivityInitialDelay, connectivityInterval, connectivityTimeout = d, d, d
		}
	}
}
```

Add `"time"` to that file's imports if it is not there yet. `os` is already imported.

- [ ] **Step 5: Run the tests**

Run: `gofmt -l pkg/engine; go vet ./pkg/engine && go test ./pkg/engine -count=1`
Expected: PASS, including all pre-existing engine tests. A test that starts the engine without `OnConnectivity` must behave exactly as before.

Run: `go vet -tags=e2e ./pkg/engine && go test -tags=e2e ./pkg/engine -run 'TestConnectivity|TestProbeDNS' -count=1`
Expected: PASS (the e2e build compiles and the hook file is valid).

- [ ] **Step 6: Commit**

```bash
git add pkg/engine/engine.go pkg/engine/connectivity.go pkg/engine/connectivity_test.go pkg/engine/testhooks_e2e.go
git commit -m "feat(engine): report tunnel connectivity changes to the session owner"
```

---

### Task 3: CLI policy: reconnect once, then warn

**Files:**
- Create: `pkg/client/connectivity.go`
- Modify: `pkg/client/client.go` (`runClientSession`, `Connect`, `connectSession`)
- Test: `pkg/client/connectivity_test.go` (create), `pkg/client/client_peer_test.go` (three call sites of the test seam)

**Interfaces:**
- Consumes: `engine.Config.OnConnectivity` from Task 2.
- Produces:
  - `type connectivityState struct { reconnected bool }` with method `report(healthy bool) connectivityAction`
  - constants `connectivityIgnore`, `connectivityReconnect`, `connectivityWarn`, `connectivityRecovered`
  - `var errConnectivityReconnect error`, `var connectivityWarnInterval = 5 * time.Minute`
  - `runClientSession` changes to `func(context.Context, *config.ClientConfig, *connectivityState) error`

- [ ] **Step 1: Write the failing policy tests**

Create `pkg/client/connectivity_test.go`:

```go
package client

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wencaiwulue/sship/pkg/config"
	"github.com/wencaiwulue/sship/pkg/engine"
)

func TestConnectivityStatePolicy(t *testing.T) {
	var state connectivityState
	// A healthy report in the normal state changes nothing.
	if got := state.report(true); got != connectivityIgnore {
		t.Fatalf("healthy report in the normal state = %v, want ignore", got)
	}
	// The first failure of an outage reconnects.
	if got := state.report(false); got != connectivityReconnect {
		t.Fatalf("first unhealthy report = %v, want reconnect", got)
	}
	if !state.reconnected {
		t.Fatal("the reconnect was not remembered")
	}
	// Later failures only warn.
	for i := 0; i < 3; i++ {
		if got := state.report(false); got != connectivityWarn {
			t.Fatalf("later unhealthy report = %v, want warn", got)
		}
	}
	// Recovery is reported once and re-arms the automatic reconnect.
	if got := state.report(true); got != connectivityRecovered {
		t.Fatalf("healthy report after an outage = %v, want recovered", got)
	}
	if state.reconnected {
		t.Fatal("recovery did not re-arm the automatic reconnect")
	}
	if got := state.report(true); got != connectivityIgnore {
		t.Fatalf("healthy report after recovery = %v, want ignore", got)
	}
}

// A session that ends because of the connectivity check gets a fresh session,
// and the next session knows that this outage already reconnected.
func TestConnectReconnectsOnceForConnectivity(t *testing.T) {
	oldRun, oldDelay := runClientSession, peerSubscriptionReconnectDelay
	peerSubscriptionReconnectDelay = time.Millisecond
	t.Cleanup(func() { runClientSession, peerSubscriptionReconnectDelay = oldRun, oldDelay })

	sessions := 0
	var last *connectivityState
	runClientSession = func(_ context.Context, _ *config.ClientConfig, state *connectivityState) error {
		sessions++
		last = state
		if sessions == 1 {
			state.reconnected = true
			return errors.Join(errConnectivityReconnect, engine.ErrTunnelClosed)
		}
		return nil
	}
	if err := Connect(context.Background(), &config.ClientConfig{}); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if sessions != 2 {
		t.Fatalf("sessions = %d, want 2", sessions)
	}
	if last == nil || !last.reconnected {
		t.Fatal("the reconnect was not remembered across sessions")
	}
}

func TestConnectReturnsOtherErrors(t *testing.T) {
	oldRun := runClientSession
	t.Cleanup(func() { runClientSession = oldRun })

	terminal := errors.New("authentication failed")
	runClientSession = func(context.Context, *config.ClientConfig, *connectivityState) error { return terminal }
	if err := Connect(context.Background(), &config.ClientConfig{}); !errors.Is(err, terminal) {
		t.Fatalf("Connect = %v, want the terminal error", err)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./pkg/client -run 'TestConnectivityStatePolicy|TestConnectReconnectsOnce|TestConnectReturnsOtherErrors' -count=1`
Expected: FAIL to build (`undefined: connectivityState`, `undefined: errConnectivityReconnect`, and `runClientSession` has two parameters).

- [ ] **Step 3: Implement the policy**

Create `pkg/client/connectivity.go`:

```go
package client

import (
	"errors"
	"time"
)

// errConnectivityReconnect ends a session whose tunnel is up but cannot
// resolve names through the server. Connect starts a fresh session for it,
// as it does for an interrupted tunnel.
var errConnectivityReconnect = errors.New("tunnel connectivity check failed")

// connectivityWarnInterval is how often the CLI repeats its warning while
// name resolution stays broken after the one automatic reconnect.
var connectivityWarnInterval = 5 * time.Minute

// connectivityState remembers, across the sessions of one Connect call,
// whether the current outage already caused a reconnect. A later healthy
// report re-arms the automatic reconnect.
type connectivityState struct {
	reconnected bool
}

// connectivityAction is what the CLI does after the engine reports a change.
type connectivityAction int

const (
	connectivityIgnore connectivityAction = iota
	connectivityReconnect
	connectivityWarn
	connectivityRecovered
)

// report applies one engine report and returns the action to take.
func (s *connectivityState) report(healthy bool) connectivityAction {
	switch {
	case healthy && !s.reconnected:
		return connectivityIgnore
	case healthy:
		s.reconnected = false
		return connectivityRecovered
	case !s.reconnected:
		s.reconnected = true
		return connectivityReconnect
	default:
		return connectivityWarn
	}
}
```

In `pkg/client/client.go`, make these changes.

The seam and its assignment:

```go
var (
	runClientSession               = connectSession
	peerSubscriptionReconnectDelay = time.Second
)
```

becomes

```go
var (
	runClientSession               = connectSession
	peerSubscriptionReconnectDelay = time.Second
)
```

unchanged in shape, but `connectSession` gains a third parameter (below), so the seam's type follows it automatically.

In `Connect`, create the state before the loop and pass it to every session:

```go
func Connect(ctx context.Context, cfg *config.ClientConfig) error {
	connectivity := &connectivityState{}
	for {
		err := runClientSession(ctx, cfg, connectivity)
		peerInterrupted := errors.Is(err, peer.ErrPeerSubscription)
		connectivityFailed := errors.Is(err, errConnectivityReconnect)
		if !peerInterrupted && !connectivityFailed && !errors.Is(err, engine.ErrTunnelClosed) {
			return err
		}
		if peerInterrupted {
			log.Warnf("peer subscription interrupted; reconnecting: %v", err)
		} else if !connectivityFailed {
			// The connectivity path already logged why it reconnects.
			log.Warnf("session interrupted; reconnecting: %v", err)
		}
```

The rest of `Connect` (the timer and the `ctx.Done()` select) is unchanged.

Change the signature of `connectSession`:

```go
func connectSession(ctx context.Context, cfg *config.ClientConfig, connectivity *connectivityState) (result error) {
```

Directly after the `engineConfig := engine.Config{...}` literal in `connectSession`, add:

```go
	// The engine reports connectivity changes from its probe worker. The
	// session loop below acts on them; a report is never waited for.
	connectivityReports := make(chan bool, 1)
	engineConfig.OnConnectivity = func(healthy bool) {
		select {
		case connectivityReports <- healthy:
		default:
		}
	}
```

Replace the final wait in `connectSession`, which is currently:

```go
	log.Infof("sship is up, press ctrl-c to stop")
	select {
	case <-ctx.Done():
		return errors.Join(ctx.Err(), e.Close())
	case <-e.Done():
		return e.Wait()
	}
}
```

with:

```go
	log.Infof("sship is up, press ctrl-c to stop")
	// The warning is repeated by this loop: the engine reports an outage once.
	var warn *time.Ticker
	var warnTicks <-chan time.Time
	defer func() {
		if warn != nil {
			warn.Stop()
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return errors.Join(ctx.Err(), e.Close())
		case <-e.Done():
			return e.Wait()
		case healthy := <-connectivityReports:
			switch connectivity.report(healthy) {
			case connectivityReconnect:
				log.Warnf("tunnel connectivity check failed; reconnecting")
				return errors.Join(errConnectivityReconnect, e.Close())
			case connectivityWarn:
				log.Warnf("connected to the server, but name resolution through the tunnel fails")
				if warn == nil {
					warn = time.NewTicker(connectivityWarnInterval)
					warnTicks = warn.C
				} else {
					warn.Reset(connectivityWarnInterval)
				}
			case connectivityRecovered:
				log.Infof("tunnel connectivity recovered")
				if warn != nil {
					warn.Stop()
					warn, warnTicks = nil, nil
				}
			}
		case <-warnTicks:
			log.Warnf("connected to the server, but name resolution through the tunnel fails")
		}
	}
}
```

Read the function before editing: if the deferred cleanup after a returned error also closes the engine in the existing `e.Done()` path, keep `e.Close()` in the reconnect return as written above; it must be closed exactly once.

Update the three tests in `pkg/client/client_peer_test.go` that replace `runClientSession`: each fake gains the third parameter `*connectivityState` and ignores it.

- [ ] **Step 4: Run the tests**

Run: `gofmt -l pkg/client; go vet ./pkg/client && go test ./pkg/client -count=1`
Expected: PASS, including the pre-existing peer tests.

- [ ] **Step 5: Commit**

```bash
git add pkg/client/connectivity.go pkg/client/connectivity_test.go pkg/client/client.go pkg/client/client_peer_test.go
git commit -m "feat(client): reconnect once when name resolution through the tunnel fails"
```

---

### Task 4: Android: reconnect once, then show a warning

**Files:**
- Modify: `pkg/mobile/mobile.go` (`EventListener`, `Engine`, `Prepare`, `Start`)
- Test: `pkg/mobile/connectivity_test.go` (create)
- Modify: `android/app/src/main/java/dev/sship/app/VpnController.kt` (`VpnState.Connected`)
- Modify: `android/app/src/main/java/dev/sship/app/SshipVpnService.kt`
- Modify: `android/app/src/main/java/dev/sship/app/ui/ConnectScreen.kt` (the warnings in the connected card)
- Test: `android/app/src/test/java/dev/sship/app/SshipVpnServiceTest.kt`

**Interfaces:**
- Consumes: `engine.Config.OnConnectivity` from Task 2.
- Produces: `EventListener.OnConnectivity(healthy bool)` in the gomobile binding; `VpnState.Connected.connectivityWarning: String?`.

- [ ] **Step 1: Write the failing Go test**

Create `pkg/mobile/connectivity_test.go`:

```go
package mobile

import "testing"

type connectivityListener struct {
	healthy []bool
}

func (l *connectivityListener) OnConnected()                 {}
func (l *connectivityListener) OnDisconnected(string)        {}
func (l *connectivityListener) OnPeerUpdate(string, string)  {}
func (l *connectivityListener) OnConnectivity(healthy bool) {
	l.healthy = append(l.healthy, healthy)
}

// The engine's probe reports through the listener that Start received.
func TestConnectivityReportsReachTheListener(t *testing.T) {
	e := NewEngine()
	t.Cleanup(func() { _ = e.Stop() })
	listener := &connectivityListener{}
	e.setListener(listener)

	e.notifyConnectivity(false)
	e.notifyConnectivity(true)

	if len(listener.healthy) != 2 || listener.healthy[0] || !listener.healthy[1] {
		t.Fatalf("listener reports = %v, want false then true", listener.healthy)
	}
}

// Before Start there is no listener: a report is dropped, not a panic.
func TestConnectivityReportWithoutListenerIsDropped(t *testing.T) {
	e := NewEngine()
	t.Cleanup(func() { _ = e.Stop() })
	e.notifyConnectivity(false)
}
```

- [ ] **Step 2: Run the test to verify it fails**

Run: `go test ./pkg/mobile -run 'TestConnectivity' -count=1`
Expected: FAIL to build (`undefined: setListener`, `undefined: notifyConnectivity`).

- [ ] **Step 3: Forward the engine's reports to the listener**

In `pkg/mobile/mobile.go`, add to the `EventListener` interface:

```go
	// OnConnectivity reports, only on a change, whether name resolution
	// through the tunnel works. false means the tunnel is up but names
	// cannot be resolved through the server; a later true means it works
	// again. Invoked from a Go goroutine; the Kotlin side hops to its own
	// dispatcher.
	OnConnectivity(healthy bool)
```

Add to the `Engine` struct:

```go
	listenerMu       sync.RWMutex
	listener         EventListener
```

In `Prepare`, add to the `engine.Config{...}` literal (after `ClientVersion: cfg.AppVersion,`):

```go
		// The probe reports on its own goroutine. The listener is known only
		// at Start, so the report is forwarded to whatever is installed then.
		OnConnectivity: e.notifyConnectivity,
```

Add to the same file:

```go
// setListener installs the listener that receives lifecycle and connectivity
// callbacks. Start calls it before the core engine runs.
func (e *Engine) setListener(listener EventListener) {
	e.listenerMu.Lock()
	e.listener = listener
	e.listenerMu.Unlock()
}

// notifyConnectivity forwards one engine report to the installed listener.
// It is called from the engine's probe goroutine and never blocks.
func (e *Engine) notifyConnectivity(healthy bool) {
	e.listenerMu.RLock()
	defer e.listenerMu.RUnlock()
	if e.listener != nil {
		e.listener.OnConnectivity(healthy)
	}
}
```

In `Start`, directly before `if err := e.eng.Start(runtime); err != nil {`, add `e.setListener(l)`.

- [ ] **Step 4: Run the Go tests**

Run: `gofmt -l pkg/mobile; go vet ./pkg/mobile && go test -race ./pkg/mobile -count=1`
Expected: PASS. The gomobile binding is regenerated by the Android build; a new interface method changes the generated Java interface, so every Kotlin implementation of `EventListener` must gain the method in Step 6.

- [ ] **Step 5: Write the failing Kotlin tests**

Add to `android/app/src/test/java/dev/sship/app/SshipVpnServiceTest.kt`, below the test `an expired lease offers reset`:

```kotlin
    @Test
    fun `the first connectivity failure reconnects and later failures only warn`() {
        assertEquals(ConnectivityAction.IGNORE, connectivityAction(reconnected = false, healthy = true))
        assertEquals(ConnectivityAction.RECONNECT, connectivityAction(reconnected = false, healthy = false))
        assertEquals(ConnectivityAction.WARN, connectivityAction(reconnected = true, healthy = false))
        assertEquals(ConnectivityAction.RECOVERED, connectivityAction(reconnected = true, healthy = true))
    }

    @Test
    fun `connectivity warning is shown on the connected state only`() {
        val connected = VpnState.Connected(profileName = "work", since = 1L)
        val warned = applyConnectivityWarning(connected, CONNECTIVITY_WARNING)
        assertEquals(CONNECTIVITY_WARNING, warned.connectivityWarning)
        assertEquals(null, applyConnectivityWarning(warned, null).connectivityWarning)
        val disconnected: VpnState = VpnState.Disconnected
        assertSame(disconnected, applyConnectivityWarning(disconnected, CONNECTIVITY_WARNING))
    }
```

`assertEquals` and `assertSame` come from `org.junit.Assert`; add the import if the file lacks it.

The Kotlin tests cannot be run locally. Leave them for the Android workflow.

- [ ] **Step 6: Implement the Android policy**

In `android/app/src/main/java/dev/sship/app/VpnController.kt`, add to `VpnState.Connected` after `compatibilityWarning`:

```kotlin
        // Shown while the tunnel is up but names cannot be resolved through
        // the server, after the one automatic reconnect. Cleared on recovery.
        val connectivityWarning: String? = null,
```

In `android/app/src/main/java/dev/sship/app/SshipVpnService.kt`, add below `compatibilityWarning`:

```kotlin
/**
 * Shown when the tunnel is up but name resolution through the server fails.
 */
internal const val CONNECTIVITY_WARNING =
    "Connected to the server, but name resolution through the tunnel fails"

/** What the service does with one connectivity report from the engine. */
internal enum class ConnectivityAction { IGNORE, RECONNECT, WARN, RECOVERED }

/**
 * The first failure of an outage reconnects once, like a dropped tunnel.
 * Later failures keep the session and show a warning. A recovery clears the
 * warning and re-arms the automatic reconnect.
 */
internal fun connectivityAction(reconnected: Boolean, healthy: Boolean): ConnectivityAction = when {
    healthy && !reconnected -> ConnectivityAction.IGNORE
    healthy -> ConnectivityAction.RECOVERED
    !reconnected -> ConnectivityAction.RECONNECT
    else -> ConnectivityAction.WARN
}

/** Shows or clears the connectivity warning on a connected state. */
internal fun applyConnectivityWarning(state: VpnState, warning: String?): VpnState {
    val connected = state as? VpnState.Connected ?: return state
    return connected.copy(connectivityWarning = warning)
}
```

Add a field to the service, below `peerError`:

```kotlin
    // True once the current outage caused an automatic reconnect. Reset by a
    // recovery and by a user-initiated connect, so each outage reconnects once.
    private var connectivityReconnected = false
```

In `listenerFor`, add to the listener object:

```kotlin
        override fun onConnectivity(healthy: Boolean) {
            scope.launch { handleConnectivity(owner, p, generation, healthy) }
        }
```

Add this function below `handleDisconnect`:

```kotlin
    /**
     * The engine reported that name resolution through the tunnel stopped or
     * resumed working. The first failure of an outage reconnects once through
     * the same path as a dropped tunnel. Later failures keep the session and
     * show a warning, so the user sees that the connection is not usable.
     */
    private suspend fun handleConnectivity(
        owner: Engine,
        reportedProfile: Profile,
        generation: Long,
        healthy: Boolean,
    ) {
        var reconnectProfile: Profile? = null
        transitionMutex.withLock {
            if (engine !== owner || !isCurrentCycle(reportedProfile, generation)) return@withLock
            when (connectivityAction(connectivityReconnected, healthy)) {
                ConnectivityAction.IGNORE -> Unit
                ConnectivityAction.RECONNECT -> {
                    connectivityReconnected = true
                    // Same handoff as a tunnel drop: this coroutine becomes the
                    // connect job, so a later command can cancel it.
                    connectJob = currentCoroutineContext()[Job]
                    val current = profile ?: return@withLock
                    teardown()
                    if (isCurrentCycle(current, generation)) reconnectProfile = current
                }
                ConnectivityAction.WARN -> {
                    Mobile.addLog("app: $CONNECTIVITY_WARNING")
                    VpnController.update(applyConnectivityWarning(VpnController.state.value, CONNECTIVITY_WARNING))
                }
                ConnectivityAction.RECOVERED -> {
                    connectivityReconnected = false
                    Mobile.addLog("app: tunnel connectivity recovered")
                    VpnController.update(applyConnectivityWarning(VpnController.state.value, null))
                }
            }
        }
        // Not under the transition lock: a later command must be able to
        // cancel this job and supersede its generation.
        reconnectProfile?.let { connectWithRetry(it, generation, resumed = true) }
    }
```

Reset the flag wherever a user command starts a new connect cycle. In `replaceConnectCycle`, `disconnect`, `failConnect` and `resetPeerLease`, inside the `transitionMutex.withLock` block directly after `val generation = ++connectGeneration`, add:

```kotlin
            connectivityReconnected = false
```

In `android/app/src/main/java/dev/sship/app/ui/ConnectScreen.kt`, directly after the `it.compatibilityWarning?.let { warning -> ... }` block inside `connected?.let {`, add:

```kotlin
            it.connectivityWarning?.let { warning ->
                Spacer(Modifier.height(8.dp))
                Text(
                    warning,
                    color = MaterialTheme.colorScheme.error,
                    style = MaterialTheme.typography.bodyMedium,
                )
            }
```

- [ ] **Step 7: Run the Go gates and note what CI must cover**

Run: `gofmt -l pkg cmd; go vet ./... && go test ./... -count=1`
Expected: PASS.

Do not claim the Kotlin change as verified. The Android workflow of the pull request compiles it and runs the unit tests; record in the task report that it is unverified locally.

- [ ] **Step 8: Commit**

```bash
git add pkg/mobile/mobile.go pkg/mobile/connectivity_test.go android/app/src/main/java/dev/sship/app/VpnController.kt android/app/src/main/java/dev/sship/app/SshipVpnService.kt android/app/src/main/java/dev/sship/app/ui/ConnectScreen.kt android/app/src/test/java/dev/sship/app/SshipVpnServiceTest.kt
git commit -m "feat(android): reconnect once and warn when name resolution through the tunnel fails"
```

---

### Task 5: Docker e2e scenario and documentation

**Files:**
- Modify: `e2e/lib/network.sh` (the environment names `start_client` passes through)
- Modify: `e2e/scenarios/failure-reconnect.sh` (`SCENARIOS` and a new scenario)
- Modify: `README.md`, `README_ZH.md`

**Interfaces:**
- Consumes: `SSHIP_E2E_CONNECTIVITY_INTERVAL_MS` from Task 2; the log lines and behaviour of Tasks 3 and 4.

- [ ] **Step 1: Pass the timing variable into the client container**

In `e2e/lib/network.sh`, in `start_client`, add `SSHIP_E2E_CONNECTIVITY_INTERVAL_MS` to the `for name in SSHIP_E2E_CLOSE_CONTROL ... SSHIP_E2E_PREFERRED_ADDRESS; do` list so the scenario's value reaches the client.

- [ ] **Step 2: Add the scenario**

In `e2e/scenarios/failure-reconnect.sh`, add `"connectivity_check"` to the `SCENARIOS=(...)` array on line 7, and add this function below `scenario_permanent_no_retry`:

```bash
# Name resolution through the server fails while the SSH tunnel stays up.
# The client reconnects once, then warns; it recovers when resolution works.
scenario_connectivity_check() {
    compose_up sshd client || return $?
    # The server's resolver becomes a local forwarder to Docker's own DNS, so
    # the scenario can switch name resolution off and on without touching
    # the tunnel.
    compose exec -T sshd sh -c 'printf "nameserver 127.0.0.1\n" > /etc/resolv.conf' || return $?
    local forwarder='echo $$ > /tmp/e2e-dns-forwarder.pid; exec socat UDP4-RECVFROM:53,fork,bind=127.0.0.1 UDP4-SENDTO:127.0.0.11:53'
    compose exec -T -d sshd sh -c "$forwarder" || return $?
    SSHIP_E2E_CONNECTIVITY_INTERVAL_MS=300
    export SSHIP_E2E_CONNECTIVITY_INTERVAL_MS
    start_client client ipv4 --extra-cidr 172.28.2.0/24
    unset SSHIP_E2E_CONNECTIVITY_INTERVAL_MS
    local pid count
    pid=$(client_pid client) || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?

    # The resolver goes away; the tunnel does not.
    compose exec -T sshd sh -c 'kill "$(cat /tmp/e2e-dns-forwarder.pid)" 2>/dev/null; rm -f /tmp/e2e-dns-forwarder.pid' || return $?
    wait_log_count client 'tunnel connectivity check failed; reconnecting' 1 120 || return $?
    wait_log_count client 'name resolution through the tunnel fails' 1 120 || return $?
    # The outage continues: the client stays connected and warns, and never
    # reconnects a second time for it.
    sleep 3
    count=$(compose exec -T client grep -c 'tunnel connectivity check failed; reconnecting' /tmp/sship.log) || return $?
    [ "$count" = 1 ] || { printf 'client reconnected %s times for one outage, want 1\n' "$count" >&2; return 1; }
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' 10 || return $?
    assert_client_pid client "$pid" || return $?

    # Name resolution works again: the warning is cleared.
    compose exec -T -d sshd sh -c "$forwarder" || return $?
    wait_log_count client 'tunnel connectivity recovered' 1 120 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' 20 || return $?
    stop_client client || return $?
    printf 'connectivity_check: one reconnect for a broken resolver, warning until recovery\n'
}
```

`TARGET_HTTP` is the literal address `172.28.2.100` in this scenario file, so these requests need no name resolution and keep working while the resolver is down.

- [ ] **Step 3: Run the scenario groups**

Run: `make build-e2e && python3 e2e/lib/timeout.py 900 ./e2e/run-scenarios.sh failure-reconnect`
Expected: every scenario PASS, including `connectivity_check`.

If a scenario fails with `Pool overlaps with other one on this address space`, remove containers and networks whose names start with `sship-` from an interrupted run and run the group again; say so in the report. If Docker cannot run, record the exact command and the reason instead of claiming a pass.

Run: `python3 e2e/lib/timeout.py 900 ./e2e/run-scenarios.sh protocol-network`
Expected: PASS (it shares `start_client`).

- [ ] **Step 4: Document the behaviour**

In `README.md`, in the section that describes reconnect behaviour, add:

```markdown
### Connectivity self-check

While connected, the client resolves `example.com` through the server every
60 seconds. It contacts only the server's own DNS resolver, over the tunnel,
and nothing else. When three checks in a row fail, the client reconnects once.
If name resolution still fails after that, the app shows “Connected to the
server, but name resolution through the tunnel fails” and the CLI logs the
same warning every five minutes. The warning clears by itself when resolution
works again. A tunnel that is closed or stuck is still detected by the tunnel
keepalive and reconnects as before.
```

In `README_ZH.md`, at the same place:

```markdown
### 连通性自检

连接期间，客户端每 60 秒通过服务器解析一次 `example.com`。它只通过隧道访问服务器自己的 DNS
服务器，不联系其他任何地址。连续 3 次失败时，客户端自动重连一次；重连后仍然无法解析，应用会显示
“已连接到服务器，但无法解析域名”，命令行则每 5 分钟在日志里输出一次同样的警告。解析恢复后提示
自动消失。隧道断开或卡住仍由隧道心跳检测，并按原有方式重连。
```

Find the section by searching for the existing text about reconnecting after an interrupted session (`session interrupted` in `README.md`, `重连` in `README_ZH.md`); place the new subsection after it.

- [ ] **Step 5: Run the full verification**

Run: `gofmt -l pkg cmd internal; go vet ./... && go test -race ./... -count=1`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add e2e/lib/network.sh e2e/scenarios/failure-reconnect.sh README.md README_ZH.md
git commit -m "test(e2e): cover the connectivity self-check; document it"
```
