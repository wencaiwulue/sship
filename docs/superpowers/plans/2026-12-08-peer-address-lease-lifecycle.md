# Peer Address Lease Lifecycle Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Give peer addresses (inter IPs) a DHCP-style lifecycle: probe a stale registration before taking it over, allocate another address when the requested one is unavailable, and renew a five-minute lease.

**Architecture:** The server's `PeerRegistry` keeps one record per client ID and owns lease state in its event loop. Lease support is negotiated after registration with a `lease_hello` message on the existing control stream, because control messages reject unknown fields and the registration request and response must stay readable by older software. The client answers server probes from its snapshot reader and renews from one supervised worker.

**Tech Stack:** Go 1.26, hashicorp/yamux, the repository's `internal/lifecycle` actor, Android Kotlin (one error-code check), Bash Docker e2e scenarios.

## Global Constraints

- 控制协议版本号保持为 1，注册请求和注册响应的格式都不变。
- 所有控制消息必须小于 `MaxControlMessage`（4096 字节），并继续使用拒绝未知字段的严格解码。
- 服务器只向发送过 `lease_hello` 的注册记录发送带 `type` 的消息。
- 租约有效期 5 分钟；客户端在有效期过半时续租，等待 10 秒，之后每 30 秒重试，直到有效期结束。
- 探测超时 3 秒。
- 客户端等待 `lease_ack` 5 秒；没有收到就认为服务器不支持，之后不再发送任何新消息。
- 首次连接获取地址失败时直接提示，客户端不自动重试。
- 续租到期仍然失败：提示 `lease_expired`，撤销 peer 路由，VPN 保持连接，不自动重连。
- 默认地址池为 `198.19.0.0/16`；配置文件中的 `peer-address-pool` 优先。不做迁移。
- 新版服务器不再返回 `address_conflict` 和 `address_out_of_pool`；请求的地址不可用时分配另一个空闲地址。
- 遵守 `AGENTS.md`：每个资源有唯一所有者，所有 goroutine 归 supervisor 所有并在关闭时 join，`Close` 同步且幂等，用 `errors.Join` 汇总清理错误。
- 本机没有 Android 工具链，磁盘空间不足，Docker 端到端测试也无法在本地运行。未执行的检查必须在报告中标记为未验证。

---

### Task 1: Lease control messages and the new default pool

**Files:**
- Modify: `pkg/peer/protocol.go:153-215` (the `WriteControlMessage` and `ReadControlMessage` functions)
- Modify: `pkg/config/server.go:19` (`defaultPeerAddressPool`)
- Test: `pkg/peer/lease_message_test.go` (create), `pkg/config/config_test.go`

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces (used by Tasks 3, 4 and 5):
  - `type peer.LeaseMessage struct { Type string; ProbeID uint64; RenewID uint64; LeaseTTLSeconds int }`
  - constants `peer.LeaseHello`, `peer.LeaseAck`, `peer.LeaseProbe`, `peer.LeaseProbeAck`, `peer.LeaseRenew`, `peer.LeaseRenewAck`
  - `peer.ReadControlFrame(r io.Reader) ([]byte, error)`
  - `peer.DecodeControlMessage(payload []byte, message any) error`
  - `peer.ReadLeaseOrSnapshot(r io.Reader, lease *LeaseMessage, snapshot *PeerSnapshot) (isLease bool, err error)`
  - `config.DefaultServerConfig().PeerAddressPool == "198.19.0.0/16"`

- [ ] **Step 1: Write the failing protocol tests**

Create `pkg/peer/lease_message_test.go`:

```go
package peer

import (
	"net"
	"testing"
)

func TestReadLeaseOrSnapshotSeparatesTypedMessages(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	go func() {
		_ = WriteControlMessage(server, LeaseMessage{Type: LeaseProbe, ProbeID: 7})
		_ = WriteControlMessage(server, PeerSnapshot{Version: ControlProtocolVersion, Revision: 3, Addresses: []string{"198.19.0.2"}, Complete: true})
		_ = WriteControlMessage(server, LeaseMessage{Type: LeaseRenewAck, RenewID: 12, LeaseTTLSeconds: 300})
	}()

	var lease LeaseMessage
	var snapshot PeerSnapshot
	if isLease, err := ReadLeaseOrSnapshot(client, &lease, &snapshot); err != nil || !isLease || lease.Type != LeaseProbe || lease.ProbeID != 7 {
		t.Fatalf("first message = isLease %v, %#v, %v; want probe 7", isLease, lease, err)
	}
	if isLease, err := ReadLeaseOrSnapshot(client, &lease, &snapshot); err != nil || isLease || snapshot.Revision != 3 || len(snapshot.Addresses) != 1 || snapshot.Addresses[0] != "198.19.0.2" {
		t.Fatalf("second message = isLease %v, %#v, %v; want snapshot revision 3", isLease, snapshot, err)
	}
	if isLease, err := ReadLeaseOrSnapshot(client, &lease, &snapshot); err != nil || !isLease || lease.Type != LeaseRenewAck || lease.RenewID != 12 || lease.LeaseTTLSeconds != 300 {
		t.Fatalf("third message = isLease %v, %#v, %v; want renew_ack 12", isLease, lease, err)
	}
}

func TestReadLeaseOrSnapshotRejectsUnknownFields(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	payload := []byte(`{"type":"probe","probe_id":1,"surprise":true}`)
	go func() {
		_, _ = server.Write(append([]byte{0, byte(len(payload))}, payload...))
	}()

	var lease LeaseMessage
	var snapshot PeerSnapshot
	if _, err := ReadLeaseOrSnapshot(client, &lease, &snapshot); err == nil {
		t.Fatal("a lease message with an unknown field was accepted")
	}
}

func TestReadControlMessageKeepsRejectingUnknownFields(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	go func() {
		_ = WriteControlMessage(server, map[string]any{"version": 1, "revision": 0, "addresses": []string{}, "complete": true, "extra": 1})
	}()

	var snapshot PeerSnapshot
	if err := ReadControlMessage(client, &snapshot); err == nil {
		t.Fatal("a snapshot with an unknown field was accepted")
	}
}
```

Append to `pkg/config/config_test.go`:

```go
func TestDefaultPeerAddressPoolIs198Dot19(t *testing.T) {
	if got := DefaultServerConfig().PeerAddressPool; got != "198.19.0.0/16" {
		t.Fatalf("default peer address pool = %q, want 198.19.0.0/16", got)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./pkg/peer ./pkg/config -run 'TestReadLeaseOrSnapshot|TestDefaultPeerAddressPool' -count=1`
Expected: FAIL to build (`undefined: LeaseMessage`, `undefined: ReadLeaseOrSnapshot`); the config test fails with `default peer address pool = "198.18.0.0/16"`.

- [ ] **Step 3: Add the lease message type and split the reader**

In `pkg/peer/protocol.go`, add directly below the `PeerSnapshot` struct:

```go
// LeaseMessage is a typed message exchanged on the registration control
// stream after a successful registration. Address snapshots carry no Type;
// every lease message does, which is how a reader tells the two kinds apart.
type LeaseMessage struct {
	Type            string `json:"type"`
	ProbeID         uint64 `json:"probe_id,omitempty"`
	RenewID         uint64 `json:"renew_id,omitempty"`
	LeaseTTLSeconds int    `json:"lease_ttl_seconds,omitempty"`
}

// Lease message types.
const (
	LeaseHello    = "lease_hello"
	LeaseAck      = "lease_ack"
	LeaseProbe    = "probe"
	LeaseProbeAck = "probe_ack"
	LeaseRenew    = "renew"
	LeaseRenewAck = "renew_ack"
)
```

Replace the whole `ReadControlMessage` function with:

```go
// ReadControlFrame reads one bounded length-prefixed control message payload
// without decoding it.
func ReadControlFrame(r io.Reader) ([]byte, error) {
	var length [2]byte
	if _, err := io.ReadFull(r, length[:]); err != nil {
		return nil, fmt.Errorf("read control message length: %w", err)
	}
	size := int(binary.BigEndian.Uint16(length[:]))
	if size == 0 {
		return nil, fmt.Errorf("control message must not be empty")
	}
	if size > MaxControlMessage {
		return nil, fmt.Errorf("control message length %d exceeds maximum %d", size, MaxControlMessage)
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, fmt.Errorf("read control message body: %w", err)
	}
	return payload, nil
}

// DecodeControlMessage strictly decodes one control message payload. Unknown
// fields and trailing JSON values are rejected.
func DecodeControlMessage(payload []byte, message any) error {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(message); err != nil {
		return fmt.Errorf("decode control message: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		if err == nil {
			return fmt.Errorf("decode control message: trailing JSON value")
		}
		return fmt.Errorf("decode control message trailing data: %w", err)
	}
	return nil
}

// ReadControlMessage reads one bounded length-prefixed JSON value. Unknown
// fields and trailing JSON values are rejected.
func ReadControlMessage(r io.Reader, message any) error {
	payload, err := ReadControlFrame(r)
	if err != nil {
		return err
	}
	return DecodeControlMessage(payload, message)
}

// ReadLeaseOrSnapshot reads one control message. A message with a "type"
// field is decoded as a lease message and reported with isLease true. Any
// other message is decoded strictly as an address snapshot.
func ReadLeaseOrSnapshot(r io.Reader, lease *LeaseMessage, snapshot *PeerSnapshot) (isLease bool, err error) {
	payload, err := ReadControlFrame(r)
	if err != nil {
		return false, err
	}
	var header struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(payload, &header) == nil && header.Type != "" {
		return true, DecodeControlMessage(payload, lease)
	}
	return false, DecodeControlMessage(payload, snapshot)
}
```

- [ ] **Step 4: Change the default pool**

In `pkg/config/server.go`, change the constant:

```go
const defaultPeerAddressPool = "198.19.0.0/16"
```

- [ ] **Step 5: Run the tests and fix tests that hard-code the old default**

Run: `gofmt -l pkg && go test ./pkg/peer ./pkg/config -count=1`
Expected: PASS.

Run: `go test ./... -count=1`
Expected: PASS, except any test that asserts the old default `198.18.0.0/16`. Find them with:

```bash
grep -rn '198\.18\.0\.0/16' --include='*_test.go' pkg cmd
```

Only tests that compare against `config.DefaultServerConfig()` or a server started without `peer-address-pool` need `198.19.0.0/16`. Tests that create a pool explicitly with `newAddressPool("198.18.0.0/16")` keep working and are left alone. Record every test changed in the task report.

- [ ] **Step 6: Commit**

```bash
git add pkg/peer/protocol.go pkg/peer/lease_message_test.go pkg/config/server.go pkg/config/config_test.go
git commit -m "feat(peer): add lease control messages and default the pool to 198.19.0.0/16"
```

---

### Task 2: Allocate another address when the preferred one is unavailable

**Files:**
- Modify: `pkg/server/pool.go:12-103` (the error variables and `Allocate`)
- Modify: `pkg/server/session.go:317-334` (`registrationError`)
- Test: `pkg/server/pool_test.go`, `pkg/server/registry_test.go`

**Interfaces:**
- Consumes: nothing from earlier tasks.
- Produces: `(*addressPool).Allocate(preferred string) (string, error)` now returns the preferred address when it is an unused address of the pool and otherwise the next free address. The only remaining allocation error is `errPoolExhausted` (`pool_exhausted`). `errAddressConflict` and `errAddressOutOfPool` no longer exist.

- [ ] **Step 1: Rewrite the pool tests for the new behaviour**

In `pkg/server/pool_test.go`, replace `TestAddressPoolRejectsPreferredConflict` and `TestAddressPoolRejectsOutOfPoolPreferred` with:

```go
func TestAddressPoolFallsBackWhenPreferredIsUnavailable(t *testing.T) {
	pool := newAddressPoolOrFail(t, "198.18.0.0/16")
	first, err := pool.Allocate("198.18.0.2")
	if err != nil || first != "198.18.0.2" {
		t.Fatalf("first Allocate = %q, %v; want the preferred address", first, err)
	}
	// Already allocated to another peer: the next free address is used.
	second, err := pool.Allocate("198.18.0.2")
	if err != nil || second != "198.18.0.3" {
		t.Fatalf("conflicting Allocate = %q, %v; want 198.18.0.3", second, err)
	}
	// Outside the pool: the next free address is used.
	third, err := pool.Allocate("203.0.113.9")
	if err != nil || third != "198.18.0.4" {
		t.Fatalf("out-of-pool Allocate = %q, %v; want 198.18.0.4", third, err)
	}
	// Not an IP address at all: still the next free address.
	fourth, err := pool.Allocate("not-an-address")
	if err != nil || fourth != "198.18.0.5" {
		t.Fatalf("invalid Allocate = %q, %v; want 198.18.0.5", fourth, err)
	}
	pool.Release("198.18.0.2")
	if again, err := pool.Allocate("198.18.0.2"); err != nil || again != "198.18.0.2" {
		t.Fatalf("released preferred Allocate = %q, %v; want 198.18.0.2", again, err)
	}
}

func TestAddressPoolFallbackReportsExhaustion(t *testing.T) {
	pool := newAddressPoolOrFail(t, "198.18.0.0/30") // no usable host addresses
	if address, err := pool.Allocate("203.0.113.9"); !errors.Is(err, errPoolExhausted) || address != "" {
		t.Fatalf("exhausted Allocate = %q, %v; want pool_exhausted", address, err)
	}
}

func newAddressPoolOrFail(t *testing.T, cidr string) *addressPool {
	t.Helper()
	pool, err := newAddressPool(cidr)
	if err != nil {
		t.Fatal(err)
	}
	return pool
}
```

`pool_test.go` already imports `errors`; if not, add it.

In `pkg/server/registry_test.go`, replace `TestRegistryPreferredConflictDoesNotDisturbLease` with:

```go
func TestRegistryPreferredConflictAllocatesAnotherAddress(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	first, firstPeer := net.Pipe()
	t.Cleanup(func() { _ = firstPeer.Close() })
	if _, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", first)); err != nil {
		t.Fatal(err)
	}
	second, secondPeer := net.Pipe()
	t.Cleanup(func() { _ = secondPeer.Close() })

	response, err := registry.Register(testRegistration("session-2", "client-2", "198.18.0.2", second))
	if err != nil || response.VirtualAddress != "198.18.0.3" {
		t.Fatalf("conflicting Register = %#v, %v; want address 198.18.0.3", response, err)
	}
	record, ok := registry.Lookup("198.18.0.2")
	if !ok || record.clientID != "client-1" {
		t.Fatalf("preferred conflict changed the original record: %#v, %v", record, ok)
	}
	record, ok = registry.Lookup("198.18.0.3")
	if !ok || record.clientID != "client-2" {
		t.Fatalf("fallback address was not published for client-2: %#v, %v", record, ok)
	}
	assertCurrentSnapshot(t, registry, 2, "198.18.0.2", "198.18.0.3")
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./pkg/server -run 'TestAddressPoolFallsBack|TestAddressPoolFallbackReports|TestRegistryPreferredConflict' -count=1`
Expected: FAIL. The conflict cases report `address_conflict` / `address_out_of_pool` instead of allocating.

- [ ] **Step 3: Implement the fallback**

In `pkg/server/pool.go`, replace the error variable block with:

```go
var errPoolExhausted = errors.New("pool_exhausted")
```

Replace `Allocate` and `allocatePreferred` with:

```go
// Allocate returns preferred when it is an unused address of this pool, and
// otherwise the next free address. A preferred address that is malformed,
// outside the pool, or already allocated to another peer is not an error: the
// caller receives a different address and keeps using it.
func (p *addressPool) Allocate(preferred string) (string, error) {
	if address, ok := p.takePreferred(preferred); ok {
		return address, nil
	}
	return p.allocateAny()
}

// takePreferred marks preferred as allocated when it is an unused host
// address of this pool.
func (p *addressPool) takePreferred(preferred string) (string, bool) {
	if preferred == "" {
		return "", false
	}
	parsed, err := netip.ParseAddr(preferred)
	if err != nil || !parsed.Is4() {
		return "", false
	}
	raw := parsed.As4()
	if !p.usable(binary.BigEndian.Uint32(raw[:])) {
		return "", false
	}
	address := parsed.String()
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.active[address]; ok {
		return "", false
	}
	p.active[address] = struct{}{}
	return address, true
}

func (p *addressPool) allocateAny() (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	// Advancing the cursor before checking the map visits every host exactly once,
	// including when the scan wraps at the end of the pool.
	for scanned := uint32(0); scanned < p.hostCount; scanned++ {
		candidate := p.next
		if candidate == p.last {
			p.next = p.first
		} else {
			p.next = candidate + 1
		}
		address := ipv4String(candidate)
		if _, ok := p.active[address]; ok {
			continue
		}
		p.active[address] = struct{}{}
		return address, nil
	}
	return "", fmt.Errorf("%w: no available addresses in %s", errPoolExhausted, p.CIDR())
}
```

- [ ] **Step 4: Remove the two error codes from the server's error mapping**

In `pkg/server/session.go`, delete these two cases from `registrationError`:

```go
	case errors.Is(err, errAddressConflict):
		code = "address_conflict"
	case errors.Is(err, errAddressOutOfPool):
		code = "address_out_of_pool"
```

Then find remaining references:

```bash
grep -rn 'errAddressConflict\|errAddressOutOfPool\|address_conflict\|address_out_of_pool' --include='*.go' pkg cmd
```

Expected after this task: only Kotlin-recognised strings in tests of the client side, if any. A Go test that still asserts `address_conflict` or `address_out_of_pool` from the server describes the old behaviour: rewrite it to expect a different address, and list it in the task report.

- [ ] **Step 5: Run the tests**

Run: `gofmt -l pkg/server; go test ./pkg/server -count=1`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add pkg/server/pool.go pkg/server/pool_test.go pkg/server/registry_test.go pkg/server/session.go
git commit -m "feat(server): allocate another address when the preferred one is unavailable"
```

---

### Task 3: Server lease state: hello, renewal and expiry

**Files:**
- Modify: `pkg/server/registry.go` (`registryEntry`, `registryCommand`, `registryState`, `serve`, `register`, `watchControl`, `unregister`)
- Modify: `pkg/server/snapshot.go` (`snapshotWriter`)
- Test: `pkg/server/lease_test.go` (create)

**Interfaces:**
- Consumes: `peer.LeaseMessage`, `peer.ReadControlFrame`, `peer.DecodeControlMessage` from Task 1.
- Produces (used by Task 4):
  - `type leaseState struct { supported bool; expiresAt time.Time }`, field `lease leaseState` on `registryEntry`
  - variables `leaseTTL time.Duration`, `leaseExpiryDelay func(time.Time) time.Duration`, `probeTimeout time.Duration`, `registryNow func() time.Time`
  - `func (w *snapshotWriter) OfferMessage(message peer.LeaseMessage) bool`
  - `func validateRegistrationRequest(registration peerRegistration) error`
  - `(*PeerRegistry).register`, `unregister`, `resolveProbe` all run in the event loop with `state.watcherFatal` available.

- [ ] **Step 1: Write the failing lease tests**

Create `pkg/server/lease_test.go`:

```go
package server

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/wencaiwulue/sship/pkg/peer"
)

func writeLease(t *testing.T, conn net.Conn, message peer.LeaseMessage) {
	t.Helper()
	if err := peer.WriteControlMessage(conn, message); err != nil {
		t.Fatal(err)
	}
}

// readLease reads the next typed message on a registration's client side,
// skipping the address snapshots that precede it.
func readLease(t *testing.T, conn net.Conn) peer.LeaseMessage {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(sessionTestTimeout)); err != nil {
		t.Fatal(err)
	}
	defer conn.SetReadDeadline(time.Time{})
	for {
		var lease peer.LeaseMessage
		var snapshot peer.PeerSnapshot
		isLease, err := peer.ReadLeaseOrSnapshot(conn, &lease, &snapshot)
		if err != nil {
			t.Fatal(err)
		}
		if isLease {
			return lease
		}
	}
}

func shortenLeaseTimings(t *testing.T) {
	t.Helper()
	oldTTL, oldDelay := leaseTTL, leaseExpiryDelay
	leaseTTL, leaseExpiryDelay = time.Minute, func(time.Time) time.Duration { return 20 * time.Millisecond }
	t.Cleanup(func() { leaseTTL, leaseExpiryDelay = oldTTL, oldDelay })
}

// advanceRegistryClock moves the registry's clock forward by d.
func advanceRegistryClock(t *testing.T, d time.Duration) {
	t.Helper()
	base := registryNow
	registryNow = func() time.Time { return base().Add(d) }
	t.Cleanup(func() { registryNow = base })
}

func waitReleased(t *testing.T, registry *PeerRegistry, address string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, ok := registry.Lookup(address); !ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("address %s was not released", address)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestRegistryLeaseHelloRenewAndExpiry(t *testing.T) {
	shortenLeaseTimings(t)
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	control := newRegistryTestControl(t)
	if _, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", control)); err != nil {
		t.Fatal(err)
	}
	_ = readOneCompleteSnapshot(t, control)

	// Without lease_hello the registration is bound to the session only and
	// never expires.
	advanceRegistryClock(t, 2*time.Minute)
	time.Sleep(60 * time.Millisecond)
	if _, ok := registry.Lookup("198.18.0.2"); !ok {
		t.Fatal("a registration without lease_hello expired")
	}

	writeLease(t, control.peer, peer.LeaseMessage{Type: peer.LeaseHello})
	ack := readLease(t, control.peer)
	if ack.Type != peer.LeaseAck || ack.LeaseTTLSeconds != 60 {
		t.Fatalf("hello reply = %#v, want lease_ack with 60 seconds", ack)
	}

	advanceRegistryClock(t, 30*time.Second)
	writeLease(t, control.peer, peer.LeaseMessage{Type: peer.LeaseRenew, RenewID: 4})
	renewed := readLease(t, control.peer)
	if renewed.Type != peer.LeaseRenewAck || renewed.RenewID != 4 || renewed.LeaseTTLSeconds != 60 {
		t.Fatalf("renew reply = %#v, want renew_ack for renew 4", renewed)
	}

	// Past the first deadline but before the renewed one: still registered.
	advanceRegistryClock(t, 40*time.Second)
	time.Sleep(60 * time.Millisecond)
	if _, ok := registry.Lookup("198.18.0.2"); !ok {
		t.Fatal("a renewed lease expired at its old deadline")
	}

	// Past the renewed deadline: released like a closed session.
	advanceRegistryClock(t, 30*time.Second)
	waitReleased(t, registry, "198.18.0.2")
	assertPeerClosed(t, control.peer)
}

func TestRegistryControlReaderDiscardsUntypedData(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	control := newRegistryTestControl(t)
	if _, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", control)); err != nil {
		t.Fatal(err)
	}
	_ = readOneCompleteSnapshot(t, control)

	// A frame without a type is not a lease message. It is discarded and the
	// registration stays, as it was when the server discarded everything.
	if _, err := control.peer.Write([]byte{0x00, 0x02, '{', '}'}); err != nil {
		t.Fatal(err)
	}
	writeLease(t, control.peer, peer.LeaseMessage{Type: peer.LeaseHello})
	if ack := readLease(t, control.peer); ack.Type != peer.LeaseAck {
		t.Fatalf("hello reply = %#v; the control reader stopped after untyped data", ack)
	}
	if _, ok := registry.Lookup("198.18.0.2"); !ok {
		t.Fatal("untyped data on the control stream removed the registration")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./pkg/server -run 'TestRegistryLeaseHelloRenewAndExpiry|TestRegistryControlReaderDiscardsUntypedData' -count=1`
Expected: FAIL to build (`undefined: leaseTTL`, `undefined: leaseExpiryDelay`, `undefined: registryNow`).

- [ ] **Step 3: Add lease state and timing seams**

In `pkg/server/registry.go`, add below `var errDuplicateClient`:

```go
// Lease timings. Variables so tests can shorten them.
var (
	leaseTTL = 5 * time.Minute
	// probeTimeout bounds the wait for an existing client's answer to a
	// liveness probe before its registration is treated as stale.
	probeTimeout = 3 * time.Second
	// leaseExpiryDelay and registryNow are seams for the expiry timer.
	leaseExpiryDelay = time.Until
	registryNow      = time.Now
)
```

Replace the `registryEntry` struct with:

```go
// leaseState is the time-bounded part of a registration. It is used only
// after the client sent lease_hello; older clients keep a registration that
// is bound to the SSH session alone, as before.
type leaseState struct {
	supported bool
	expiresAt time.Time
}

type registryEntry struct {
	record  peerRecord
	control net.Conn
	writer  *snapshotWriter
	lease   leaseState
}

// pendingProbe is a registration waiting for an existing client's answer to a
// liveness probe. Its reply is sent when the probe is answered or times out.
type pendingProbe struct {
	command registryCommand
	entry   *registryEntry
	probeID uint64
}
```

Add the command kind `registryControlMessage` at the end of the `registryCommandKind` const block, and add a `message peer.LeaseMessage` field to `registryCommand`.

Add these fields to `registryState`:

```go
	watcherFatal chan error
	pendingProbe *pendingProbe
	probeTimer   *time.Timer
	expiryTimer  *time.Timer
	nextProbeID  uint64
```

- [ ] **Step 4: Write lease messages through the snapshot writer**

In `pkg/server/snapshot.go`, add a field to `snapshotWriter`:

```go
	pendingMessage *peer.LeaseMessage
```

Replace `Offer` with `Offer` plus two helpers (keep the existing `Offer` body, but send the wake through `wakeWriter`):

```go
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

// OfferMessage queues one lease message, to be written before the next
// snapshot. Lease messages and snapshots share the writer so that frames on
// the control stream never interleave.
func (w *snapshotWriter) OfferMessage(message peer.LeaseMessage) bool {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return false
	}
	stored := message
	w.pendingMessage = &stored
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

func (w *snapshotWriter) takeMessage() *peer.LeaseMessage {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	current := w.pendingMessage
	w.pendingMessage = nil
	return current
}
```

In `run`, directly after the `if ctx.Err() != nil { return nil }` check at the top of the loop and before `current := w.takePending()`, insert:

```go
		if message := w.takeMessage(); message != nil {
			if err := peer.WriteControlMessage(w.control, *message); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				return err
			}
			continue
		}
```

- [ ] **Step 5: Read typed messages on the control stream**

Replace `watchControl` in `pkg/server/registry.go` with:

```go
// watchControl reads the client side of a control stream until it closes.
// Data without a recognised type is discarded, as it was before lease
// messages existed: only a client that sent lease_hello sends any. Typed
// messages are handed to the event loop, which owns the registration state.
func (r *PeerRegistry) watchControl(entry *registryEntry, watchers *sync.WaitGroup, fatal chan<- error) {
	defer watchers.Done()
	defer func() {
		if value := recover(); value != nil {
			select {
			case fatal <- newRegistryPanic("registry-control-watcher", value):
			case <-r.ctx.Done():
			}
		}
	}()

	for {
		payload, err := peer.ReadControlFrame(entry.control)
		if err != nil {
			break
		}
		var message peer.LeaseMessage
		if peer.DecodeControlMessage(payload, &message) != nil || message.Type == "" {
			continue
		}
		select {
		case r.commands <- registryCommand{kind: registryControlMessage, entry: entry, message: message}:
		case <-r.ctx.Done():
			return
		}
	}
	select {
	case r.commands <- registryCommand{kind: registryWatcherUnregister, entry: entry}:
	case <-r.ctx.Done():
	}
}
```

- [ ] **Step 6: Handle hello, renew and expiry in the event loop**

In `serve`, store the fatal channel on the state and stop the timers on exit. Directly after `watcherFatal := make(chan error, 1)` the state is created; add `state.watcherFatal = watcherFatal` after the `state := &registryState{...}` literal, and add `state.stopTimers()` as the first statement of the existing deferred cleanup.

Add two cases to the `select` in `serve`, directly above `case command := <-r.commands:`:

```go
		case <-probeWait(state):
			r.resolveProbe(state, false)
		case <-expiryWait(state):
			r.releaseExpired(state)
			r.armExpiry(state)
```

Add this case to the command `switch`:

```go
			case registryControlMessage:
				r.handleControlMessage(state, command.entry, command.message)
				if state.fatalErr != nil {
					return state.fatalErr
				}
```

Add these functions to `registry.go`:

```go
// probeWait exposes the pending probe's timeout. A nil channel blocks forever,
// so a registry without a pending probe never selects that case.
func probeWait(state *registryState) <-chan time.Time {
	if state.probeTimer == nil {
		return nil
	}
	return state.probeTimer.C
}

// expiryWait exposes the next lease expiry check.
func expiryWait(state *registryState) <-chan time.Time {
	if state.expiryTimer == nil {
		return nil
	}
	return state.expiryTimer.C
}

func (state *registryState) stopTimers() {
	if state.probeTimer != nil {
		state.probeTimer.Stop()
	}
	if state.expiryTimer != nil {
		state.expiryTimer.Stop()
	}
}

// handleControlMessage applies one typed message read from a registration's
// control stream. Messages for an entry that is no longer current are ignored.
func (r *PeerRegistry) handleControlMessage(state *registryState, entry *registryEntry, message peer.LeaseMessage) {
	if state.bySession[entry.record.sessionID] != entry {
		return
	}
	switch message.Type {
	case peer.LeaseProbeAck:
		if pending := state.pendingProbe; pending != nil && pending.entry == entry && pending.probeID == message.ProbeID {
			r.resolveProbe(state, true)
		}
	case peer.LeaseHello:
		if entry.record.address == "" || entry.lease.supported {
			return
		}
		entry.lease = leaseState{supported: true, expiresAt: registryNow().Add(leaseTTL)}
		entry.writer.OfferMessage(peer.LeaseMessage{Type: peer.LeaseAck, LeaseTTLSeconds: int(leaseTTL / time.Second)})
		r.armExpiry(state)
	case peer.LeaseRenew:
		if !entry.lease.supported {
			return
		}
		entry.lease.expiresAt = registryNow().Add(leaseTTL)
		entry.writer.OfferMessage(peer.LeaseMessage{Type: peer.LeaseRenewAck, RenewID: message.RenewID, LeaseTTLSeconds: int(leaseTTL / time.Second)})
		r.armExpiry(state)
	}
}

// releaseExpired unregisters every lease-capable record whose renewal
// deadline has passed. Records without lease_hello are bound to the session
// and never expire.
func (r *PeerRegistry) releaseExpired(state *registryState) {
	now := registryNow()
	for _, entry := range state.bySession {
		if entry.lease.supported && !now.Before(entry.lease.expiresAt) {
			state.backgroundErr = errors.Join(state.backgroundErr, r.unregister(state, entry))
		}
	}
}

// armExpiry schedules the next expiry check at the earliest renewal deadline.
func (r *PeerRegistry) armExpiry(state *registryState) {
	if state.expiryTimer != nil {
		state.expiryTimer.Stop()
		state.expiryTimer = nil
	}
	var next *time.Time
	for _, entry := range state.bySession {
		if !entry.lease.supported {
			continue
		}
		if next == nil || entry.lease.expiresAt.Before(*next) {
			at := entry.lease.expiresAt
			next = &at
		}
	}
	if next == nil {
		return
	}
	state.expiryTimer = time.NewTimer(leaseExpiryDelay(*next))
}
```

`resolveProbe` is added in Task 4. To keep this task compiling, add this temporary body now and replace it in Task 4 Step 3:

```go
func (r *PeerRegistry) resolveProbe(state *registryState, alive bool) {}
```

- [ ] **Step 7: Run the tests**

Run: `gofmt -l pkg/server; go vet ./pkg/server && go test ./pkg/server -count=1`
Expected: PASS, including the two pre-existing tests that close or block the control stream (`TestRegistrySlowSubscriberDoesNotBlockCommandsAndCloseJoinsWriter`, `TestRegistryWriterFailureRevokesWhileControlReadStaysOpen`). If one of them relied on the server discarding a half-written frame, fix the fixture so it writes whole frames; do not relax the test.

- [ ] **Step 8: Commit**

```bash
git add pkg/server/registry.go pkg/server/snapshot.go pkg/server/lease_test.go
git commit -m "feat(server): renew and expire peer address leases"
```

---

### Task 4: Probe a stale registration before taking it over

**Files:**
- Modify: `pkg/server/registry.go` (`serve` register case, `register`, `unregister`, `resolveProbe`)
- Test: `pkg/server/lease_test.go`

**Interfaces:**
- Consumes: `leaseState`, `probeTimeout`, `state.pendingProbe`, `probeWait`, `resolveProbe` stub from Task 3.
- Produces: a registration whose client ID already has a lease-capable record waits up to `probeTimeout` for that record's answer. An answer rejects the new registration with `duplicate_client`. No answer releases the old record and completes the new registration.

- [ ] **Step 1: Write the failing probe tests**

Append to `pkg/server/lease_test.go`:

```go
func shortenProbeTimeout(t *testing.T, d time.Duration) {
	t.Helper()
	old := probeTimeout
	probeTimeout = d
	t.Cleanup(func() { probeTimeout = old })
}

// registerWithLease registers a client and completes its lease_hello.
func registerWithLease(t *testing.T, registry *PeerRegistry, sessionID, clientID, address string) *registryTestControl {
	t.Helper()
	control := newRegistryTestControl(t)
	if _, err := registry.Register(testRegistration(sessionID, clientID, address, control)); err != nil {
		t.Fatal(err)
	}
	writeLease(t, control.peer, peer.LeaseMessage{Type: peer.LeaseHello})
	if ack := readLease(t, control.peer); ack.Type != peer.LeaseAck {
		t.Fatalf("hello reply = %#v, want lease_ack", ack)
	}
	return control
}

func TestRegistryTakesOverUnansweredLease(t *testing.T) {
	shortenProbeTimeout(t, 50*time.Millisecond)
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	stale := registerWithLease(t, registry, "session-1", "client-1", "198.18.0.2")

	// The old client never answers: it has reconnected over a new session.
	second := newRegistryTestControl(t)
	response, err := registry.Register(testRegistration("session-2", "client-1", "198.18.0.2", second))
	if err != nil || response.VirtualAddress != "198.18.0.2" {
		t.Fatalf("re-registration = %#v, %v; want the stale client's address", response, err)
	}
	probe := readLease(t, stale.peer)
	if probe.Type != peer.LeaseProbe {
		t.Fatalf("stale client received %#v, want a probe", probe)
	}
	assertPeerClosed(t, stale.peer)
	record, ok := registry.Lookup("198.18.0.2")
	if !ok || record.sessionID != "session-2" {
		t.Fatalf("address owner = %#v, %v; want session-2", record, ok)
	}
	writeLease(t, second.peer, peer.LeaseMessage{Type: peer.LeaseHello})
	if ack := readLease(t, second.peer); ack.Type != peer.LeaseAck {
		t.Fatalf("new client hello reply = %#v, want lease_ack", ack)
	}
}

func TestRegistryKeepsLeaseThatAnswersProbe(t *testing.T) {
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	live := registerWithLease(t, registry, "session-1", "client-1", "198.18.0.2")
	go func() {
		for {
			var lease peer.LeaseMessage
			var snapshot peer.PeerSnapshot
			isLease, err := peer.ReadLeaseOrSnapshot(live.peer, &lease, &snapshot)
			if err != nil || !isLease {
				return
			}
			if lease.Type == peer.LeaseProbe {
				_ = peer.WriteControlMessage(live.peer, peer.LeaseMessage{Type: peer.LeaseProbeAck, ProbeID: lease.ProbeID})
				return
			}
		}
	}()

	second := newRegistryTestControl(t)
	start := time.Now()
	response, err := registry.Register(testRegistration("session-2", "client-1", "198.18.0.3", second))
	if !errors.Is(err, errDuplicateClient) || response.VirtualAddress != "" {
		t.Fatalf("duplicate Register = %#v, %v; want duplicate_client", response, err)
	}
	if elapsed := time.Since(start); elapsed >= probeTimeout {
		t.Fatalf("answered probe took %v; the registration waited for the full timeout", elapsed)
	}
	assertPeerClosed(t, second.peer)
	record, ok := registry.Lookup("198.18.0.2")
	if !ok || record.sessionID != "session-1" {
		t.Fatalf("answering client lost its record: %#v, %v", record, ok)
	}
}

func TestRegistryDoesNotProbeRegistrationWithoutLease(t *testing.T) {
	shortenProbeTimeout(t, 2*time.Second)
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	first, firstPeer := net.Pipe()
	t.Cleanup(func() { _ = firstPeer.Close() })
	if _, err := registry.Register(testRegistration("session-1", "client-1", "198.18.0.2", first)); err != nil {
		t.Fatal(err)
	}
	second, secondPeer := net.Pipe()
	t.Cleanup(func() { _ = secondPeer.Close() })

	start := time.Now()
	if _, err := registry.Register(testRegistration("session-2", "client-1", "198.18.0.3", second)); !errors.Is(err, errDuplicateClient) {
		t.Fatalf("duplicate Register = %v; want duplicate_client", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("a registration without lease_hello waited %v for a probe", elapsed)
	}
	assertPeerClosed(t, secondPeer)
}

func TestRegistryServesCommandsWhileProbeIsPending(t *testing.T) {
	shortenProbeTimeout(t, 300*time.Millisecond)
	registry := newPeerRegistry(context.Background(), newTestPool(t))
	t.Cleanup(func() { _ = registry.Close() })
	stale := registerWithLease(t, registry, "session-1", "client-1", "198.18.0.2")

	type outcome struct {
		response RegisterResponse
		err      error
	}
	result := make(chan outcome, 1)
	go func() {
		response, err := registry.Register(testRegistration("session-2", "client-1", "198.18.0.2", newRegistryTestControl(t)))
		result <- outcome{response: response, err: err}
	}()
	if probe := readLease(t, stale.peer); probe.Type != peer.LeaseProbe {
		t.Fatalf("stale client received %#v, want a probe", probe)
	}

	// The event loop must keep serving while the registration waits.
	answered := make(chan PeerSnapshot, 1)
	go func() { answered <- registry.CurrentSnapshot() }()
	select {
	case <-answered:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("CurrentSnapshot blocked behind a pending probe")
	}

	got := <-result
	if got.err != nil || got.response.VirtualAddress != "198.18.0.2" {
		t.Fatalf("pending registration = %#v, %v; want the stale client's address", got.response, got.err)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./pkg/server -run 'TestRegistryTakesOver|TestRegistryKeepsLease|TestRegistryDoesNotProbe|TestRegistryServesCommandsWhileProbe' -count=1`
Expected: FAIL. The takeover test gets `duplicate_client`; the pending-probe test fails because no probe is sent.

- [ ] **Step 3: Start a probe before rejecting a duplicate registration**

Extract the request checks from `register`. Replace the beginning of `register` (from the `request := peer.RegisterRequest{...}` literal through the `if registration.control == nil { ... }` check, leaving the two `state.byClient` / `state.bySession` duplicate checks in place) with:

```go
	if err := validateRegistrationRequest(registration); err != nil {
		return RegisterResponse{}, err
	}
```

and add:

```go
// validateRegistrationRequest checks a registration before any state is
// touched. The event loop uses it to decide whether a duplicate needs a
// probe; register reports the same error for an invalid request.
func validateRegistrationRequest(registration peerRegistration) error {
	request := peer.RegisterRequest{
		Version:          registration.version,
		ClientID:         registration.clientID,
		DisplayName:      registration.displayName,
		PreferredAddress: registration.preferredAddress,
		Share:            registration.share,
	}
	if validateErr := request.Validate(); validateErr != nil {
		return fmt.Errorf("invalid_request: %w", validateErr)
	}
	if registration.sessionID == "" {
		return errors.New("invalid_request: session_id must not be empty")
	}
	if registration.control == nil {
		return errors.New("invalid_request: registration control stream is nil")
	}
	return nil
}
```

Replace the stub `resolveProbe` with the real functions:

```go
// beginProbe starts a liveness probe when a registration's client ID already
// has a lease-capable record. It reports whether the registration is now
// waiting; resolveProbe sends its reply. The event loop keeps serving other
// commands meanwhile.
func (r *PeerRegistry) beginProbe(state *registryState, command registryCommand) bool {
	entry := state.byClient[command.registration.clientID]
	if entry == nil || !entry.lease.supported || state.pendingProbe != nil {
		return false
	}
	if err := validateRegistrationRequest(command.registration); err != nil {
		return false
	}
	state.nextProbeID++
	state.pendingProbe = &pendingProbe{command: command, entry: entry, probeID: state.nextProbeID}
	if state.probeTimer != nil {
		state.probeTimer.Stop()
	}
	state.probeTimer = time.NewTimer(probeTimeout)
	// Through the entry's writer, so the probe is serialized with its
	// snapshots. A failed write ends that writer, which unregisters the
	// entry and resolves the probe.
	entry.writer.OfferMessage(peer.LeaseMessage{Type: peer.LeaseProbe, ProbeID: state.nextProbeID})
	return true
}

// resolveProbe finishes a registration that waited for a liveness probe.
// An answered probe keeps the existing registration and rejects the new one.
func (r *PeerRegistry) resolveProbe(state *registryState, alive bool) {
	pending := state.pendingProbe
	if pending == nil {
		return
	}
	state.pendingProbe = nil
	if state.probeTimer != nil {
		state.probeTimer.Stop()
		state.probeTimer = nil
	}
	registration := pending.command.registration
	if r.ctx.Err() != nil {
		pending.command.reply <- registryReply{err: net.ErrClosed}
		return
	}
	if alive && state.byClient[registration.clientID] == pending.entry {
		pending.command.reply <- registryReply{
			err: errors.Join(
				fmt.Errorf("%w: client_id %q is already registered", errDuplicateClient, registration.clientID),
				closeRegistryControl(registration.control),
			),
		}
		return
	}
	// The probe was not answered, or the old record disappeared meanwhile.
	if state.bySession[pending.entry.record.sessionID] == pending.entry {
		state.backgroundErr = errors.Join(state.backgroundErr, r.unregister(state, pending.entry))
	}
	response, registerErr := r.register(state, registration, state.watcherFatal)
	pending.command.reply <- registryReply{response: response, err: registerErr}
}
```

In `serve`, change the `registryRegister` case to:

```go
			case registryRegister:
				if r.beginProbe(state, command) {
					// The reply is sent by resolveProbe.
					continue
				}
				response, registerErr := r.register(state, command.registration, watcherFatal)
				command.reply <- registryReply{response: response, err: registerErr}
				if state.fatalErr != nil {
					return registerErr
				}
```

- [ ] **Step 4: Resolve a pending probe when the probed entry is unregistered**

A control stream that closes during a probe (`registryWatcherUnregister`) or a writer that fails unregisters the probed entry. The waiting registration must not wait for the full timeout. Add at the end of `unregister`, after `r.queueRevocation(entry.record.sessionID)`:

```go
	if state.pendingProbe != nil && state.pendingProbe.entry == entry {
		r.resolveProbe(state, false)
	}
```

- [ ] **Step 5: Run the tests and the race detector**

Run: `gofmt -l pkg/server; go vet ./pkg/server && go test ./pkg/server -count=1`
Expected: PASS.

Run: `go test -race ./pkg/server -run 'TestRegistry' -count=3`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add pkg/server/registry.go pkg/server/lease_test.go
git commit -m "feat(server): probe a stale peer registration before taking it over"
```

---

### Task 5: Client lease protocol and Android reset guidance

**Files:**
- Modify: `pkg/peer/client.go` (`Client` struct, `newClient`, `run`, `readSnapshots`)
- Modify: `android/app/src/main/java/dev/sship/app/SshipVpnService.kt:81-84` (`resettablePeerError`)
- Test: `pkg/peer/lease_test.go` (create), `android/app/src/test/java/dev/sship/app/SshipVpnServiceTest.kt`

**Interfaces:**
- Consumes: `peer.LeaseMessage` and the message constants, `peer.ReadLeaseOrSnapshot` from Task 1.
- Produces:
  - variables `leaseHelloTimeout`, `leaseRenewTimeout`, `leaseRenewRetry` (durations), `leaseDuration func(seconds int) time.Duration`, `leaseRenewDelay func(ttl time.Duration) time.Duration`
  - `Status.Err` with `*PeerError{Code: "lease_expired"}` when a lease expires; the client actor keeps running.

- [ ] **Step 1: Write the failing client tests**

Create `pkg/peer/lease_test.go`:

```go
package peer

import (
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/yamux"
)

// leaseServerFixture is a fake registration server that reads the control
// stream instead of discarding it, so tests can answer lease messages.
type leaseServerFixture struct {
	client        *Client
	clientSession *yamux.Session
	serverSession *yamux.Session
	stream        net.Conn // the control stream, server side
	messages      chan LeaseMessage
	statuses      chan Status
	serverErrors  chan error
	serverDone    chan struct{}
}

func newLeaseClientFixture(t *testing.T) *leaseServerFixture {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	newSession := func(conn net.Conn, server bool) *yamux.Session {
		cfg := yamux.DefaultConfig()
		cfg.EnableKeepAlive = false
		cfg.StreamCloseTimeout = 0
		cfg.ConnectionWriteTimeout = peerClientTestTimeout
		if server {
			session, err := yamux.Server(conn, cfg)
			if err != nil {
				t.Fatal(err)
			}
			return session
		}
		session, err := yamux.Client(conn, cfg)
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	fixture := &leaseServerFixture{
		clientSession: newSession(clientConn, false),
		serverSession: newSession(serverConn, true),
		messages:      make(chan LeaseMessage, 16),
		statuses:      make(chan Status, 4),
		serverErrors:  make(chan error, 1),
		serverDone:    make(chan struct{}),
	}
	fixture.client = newClient(context.Background(), fixture.clientSession, Options{
		Enabled: true, ClientID: "client-1",
		OnUpdate: func(status Status) { fixture.statuses <- status },
	})
	go func() {
		defer close(fixture.serverDone)
		stream, err := fixture.serverSession.Accept()
		if err != nil {
			fixture.serverErrors <- err
			return
		}
		var protocol [1]byte
		if _, err := io.ReadFull(stream, protocol[:]); err != nil || protocol[0] != ProtoControl {
			fixture.serverErrors <- errors.New("first stream is not a control stream")
			return
		}
		var request RegisterRequest
		if err := ReadControlMessage(stream, &request); err != nil {
			fixture.serverErrors <- err
			return
		}
		err = WriteControlMessage(stream, &RegisterResponse{
			Version: ControlProtocolVersion, VirtualAddress: "198.19.0.23", PeerAddressPool: "198.19.0.0/16",
		})
		if err != nil {
			fixture.serverErrors <- err
			return
		}
		fixture.stream = stream
		for {
			var lease LeaseMessage
			var snapshot PeerSnapshot
			isLease, err := ReadLeaseOrSnapshot(stream, &lease, &snapshot)
			if err != nil {
				return
			}
			if isLease {
				fixture.messages <- lease
			}
		}
	}()
	t.Cleanup(func() {
		_ = fixture.client.Close()
		_ = fixture.clientSession.Close()
		_ = fixture.serverSession.Close()
		_ = clientConn.Close()
		_ = serverConn.Close()
		select {
		case <-fixture.serverDone:
		case <-time.After(peerClientTestTimeout):
			t.Error("fake lease server did not exit")
		}
	})
	return fixture
}

func waitLeaseMessage(t *testing.T, fixture *leaseServerFixture) LeaseMessage {
	t.Helper()
	select {
	case message := <-fixture.messages:
		return message
	case err := <-fixture.serverErrors:
		t.Fatalf("fake lease server: %v", err)
	case <-time.After(peerClientTestTimeout):
		t.Fatal("timed out waiting for a lease message")
	}
	return LeaseMessage{}
}

func assertNoLeaseMessage(t *testing.T, fixture *leaseServerFixture) {
	t.Helper()
	select {
	case message := <-fixture.messages:
		t.Fatalf("unexpected lease message %#v", message)
	case err := <-fixture.serverErrors:
		t.Fatalf("fake lease server: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
}

func waitLeaseStatus(t *testing.T, fixture *leaseServerFixture) Status {
	t.Helper()
	select {
	case status := <-fixture.statuses:
		return status
	case err := <-fixture.serverErrors:
		t.Fatalf("fake lease server: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for a peer status")
	}
	return Status{}
}

func shortenClientLeaseTimings(t *testing.T) {
	t.Helper()
	oldHello, oldReply, oldRetry := leaseHelloTimeout, leaseRenewTimeout, leaseRenewRetry
	oldDuration, oldDelay := leaseDuration, leaseRenewDelay
	leaseHelloTimeout, leaseRenewTimeout, leaseRenewRetry = 100*time.Millisecond, 40*time.Millisecond, 20*time.Millisecond
	leaseDuration = func(int) time.Duration { return 120 * time.Millisecond }
	leaseRenewDelay = func(time.Duration) time.Duration { return 20 * time.Millisecond }
	t.Cleanup(func() {
		leaseHelloTimeout, leaseRenewTimeout, leaseRenewRetry = oldHello, oldReply, oldRetry
		leaseDuration, leaseRenewDelay = oldDuration, oldDelay
	})
}

func writeLease(t *testing.T, conn net.Conn, message LeaseMessage) {
	t.Helper()
	if err := WriteControlMessage(conn, message); err != nil {
		t.Fatal(err)
	}
}

func TestPeerClientAnswersServerProbe(t *testing.T) {
	fixture := newLeaseClientFixture(t)
	if hello := waitLeaseMessage(t, fixture); hello.Type != LeaseHello {
		t.Fatalf("first lease message = %#v, want lease_hello", hello)
	}
	writeLease(t, fixture.stream, LeaseMessage{Type: LeaseProbe, ProbeID: 7})
	ack := waitLeaseMessage(t, fixture)
	if ack.Type != LeaseProbeAck || ack.ProbeID != 7 {
		t.Fatalf("probe reply = %#v, want probe_ack 7", ack)
	}
}

func TestPeerClientRenewsLeaseAfterHello(t *testing.T) {
	shortenClientLeaseTimings(t)
	fixture := newLeaseClientFixture(t)
	if status := waitLeaseStatus(t, fixture); status.Err != nil || status.Address != "198.19.0.23" {
		t.Fatalf("registration status = %+v; want address 198.19.0.23", status)
	}
	if hello := waitLeaseMessage(t, fixture); hello.Type != LeaseHello {
		t.Fatalf("first lease message = %#v, want lease_hello", hello)
	}
	writeLease(t, fixture.stream, LeaseMessage{Type: LeaseAck, LeaseTTLSeconds: 60})

	first := waitLeaseMessage(t, fixture)
	if first.Type != LeaseRenew || first.RenewID != 1 {
		t.Fatalf("first renewal = %#v, want renew 1", first)
	}
	writeLease(t, fixture.stream, LeaseMessage{Type: LeaseRenewAck, RenewID: 1, LeaseTTLSeconds: 60})
	second := waitLeaseMessage(t, fixture)
	if second.Type != LeaseRenew || second.RenewID != 2 {
		t.Fatalf("second renewal = %#v, want renew 2 after a successful renewal", second)
	}
	select {
	case status := <-fixture.statuses:
		t.Fatalf("unexpected status update after a successful renewal: %+v", status)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestPeerClientReportsExpiredLeaseWithoutEndingSession(t *testing.T) {
	shortenClientLeaseTimings(t)
	fixture := newLeaseClientFixture(t)
	if status := waitLeaseStatus(t, fixture); status.Err != nil {
		t.Fatalf("registration status = %+v; want success", status)
	}
	if hello := waitLeaseMessage(t, fixture); hello.Type != LeaseHello {
		t.Fatalf("first lease message = %#v, want lease_hello", hello)
	}
	// The server confirms the lease and then never answers a renewal.
	writeLease(t, fixture.stream, LeaseMessage{Type: LeaseAck, LeaseTTLSeconds: 60})

	status := waitLeaseStatus(t, fixture)
	var peerErr *PeerError
	if !errors.As(status.Err, &peerErr) || peerErr.Code != "lease_expired" {
		t.Fatalf("status after unanswered renewals = %+v; want lease_expired", status)
	}
	// A lost lease disables the peer function only. The peer client and the
	// tunnel session stay up, so the VPN keeps working.
	select {
	case <-fixture.client.Done():
		t.Fatal("an expired lease ended the peer client")
	case <-time.After(100 * time.Millisecond):
	}
	select {
	case <-fixture.clientSession.CloseChan():
		t.Fatal("an expired lease closed the tunnel session")
	default:
	}
}

func TestPeerClientStaysQuietWithServerWithoutLeaseSupport(t *testing.T) {
	shortenClientLeaseTimings(t)
	fixture := newLeaseClientFixture(t)
	if status := waitLeaseStatus(t, fixture); status.Err != nil {
		t.Fatalf("registration status = %+v; want success", status)
	}
	if hello := waitLeaseMessage(t, fixture); hello.Type != LeaseHello {
		t.Fatalf("first lease message = %#v, want lease_hello", hello)
	}
	// No lease_ack: an older server. Nothing else is sent and nothing fails.
	assertNoLeaseMessage(t, fixture)
	select {
	case status := <-fixture.statuses:
		t.Fatalf("unexpected status update with an older server: %+v", status)
	case err := <-fixture.serverErrors:
		t.Fatalf("fake lease server: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
}
```

Add to `android/app/src/test/java/dev/sship/app/SshipVpnServiceTest.kt`, below the test `reset is offered only for allocation errors`:

```kotlin
    @Test
    fun `an expired lease offers reset`() {
        assertTrue(resettablePeerError("lease_expired: peer address lease expired: the server did not confirm a renewal"))
    }
```

- [ ] **Step 2: Run the client tests to verify they fail**

Run: `go test ./pkg/peer -run 'TestPeerClientAnswersServerProbe|TestPeerClientRenewsLease|TestPeerClientReportsExpiredLease|TestPeerClientStaysQuiet' -count=1`
Expected: FAIL to build (`undefined: leaseHelloTimeout`, `undefined: leaseDuration`, `undefined: leaseRenewDelay`).

The Kotlin test cannot be run locally. Leave it for the Android workflow.

- [ ] **Step 3: Add lease state to the client**

In `pkg/peer/client.go`, add `"sync/atomic"` to the imports if it is not there yet, and add below the `registerRequestHook` variable:

```go
// Lease timings. Variables so tests can shorten them.
var (
	// leaseHelloTimeout bounds the wait for a server's lease_ack. An older
	// server discards lease_hello and never answers.
	leaseHelloTimeout = 5 * time.Second
	leaseRenewTimeout = 10 * time.Second
	leaseRenewRetry   = 30 * time.Second
	// leaseDuration converts the server's whole-second lease time.
	leaseDuration = func(seconds int) time.Duration { return time.Duration(seconds) * time.Second }
	// leaseRenewDelay is the wait before the first renewal of a lease.
	leaseRenewDelay = func(ttl time.Duration) time.Duration { return ttl / 2 }
)
```

Add these fields to the `Client` struct, below `snapshotDone`:

```go
	// controlWriteMu serializes writes to the control stream: the snapshot
	// reader answers probes while the lease worker sends hello and renew.
	controlWriteMu sync.Mutex
	// leaseMessages carries the server's lease replies from the snapshot
	// reader to the lease worker.
	leaseMessages chan LeaseMessage
	// leaseLost stops route updates once the lease expired: the server
	// releases the address and no later snapshot may re-add peer routes.
	leaseLost atomic.Bool
```

In `newClient`, add to the struct literal, below `snapshotDone`:

```go
		leaseMessages: make(chan LeaseMessage, 8),
```

- [ ] **Step 4: Answer probes and hand lease replies to the worker in the reader**

In `readSnapshots`, replace:

```go
		var chunk PeerSnapshot
		if err := ReadControlMessage(control, &chunk); err != nil {
```

with:

```go
		var chunk PeerSnapshot
		var lease LeaseMessage
		isLease, err := ReadLeaseOrSnapshot(control, &lease, &chunk)
		if err != nil {
```

(The rest of that `if` body is unchanged.) Directly after that `if` block, add:

```go
		if isLease {
			c.handleLeaseMessage(control, lease)
			continue
		}
```

and change the route condition from `if c.routes != nil {` to:

```go
		if c.routes != nil && !c.leaseLost.Load() {
```

- [ ] **Step 5: Start the lease worker**

In `run`, replace:

```go
			if c.options.Enabled {
				if !actor.Go("peer-accept", func(ctx context.Context) { c.accept(ctx, actor) }) {
```

with:

```go
			if c.options.Enabled {
				if !actor.Go("peer-lease", func(ctx context.Context) { c.runLease(ctx, result.control) }) {
					return net.ErrClosed
				}
				if !actor.Go("peer-accept", func(ctx context.Context) { c.accept(ctx, actor) }) {
```

- [ ] **Step 6: Implement the lease worker**

Add to `pkg/peer/client.go`:

```go
// handleLeaseMessage is called by the snapshot reader for each typed message.
// Probes are answered at once, from the goroutine that is already reading the
// stream. Replies for the lease worker are passed on without blocking the
// reader: a worker that has given up never waits for another reply.
func (c *Client) handleLeaseMessage(control net.Conn, message LeaseMessage) {
	switch message.Type {
	case LeaseProbe:
		message.Type = LeaseProbeAck
		// A failed write means the stream is broken; the reader fails on its own.
		_ = c.writeControl(control, message)
	case LeaseAck, LeaseRenewAck:
		select {
		case c.leaseMessages <- message:
		default:
		}
	}
}

// writeControl serializes writes to the control stream.
func (c *Client) writeControl(control net.Conn, message LeaseMessage) error {
	c.controlWriteMu.Lock()
	defer c.controlWriteMu.Unlock()
	return WriteControlMessage(control, message)
}

// runLease negotiates lease support and then keeps the registration's lease
// alive. A server that does not answer lease_hello is an older server and
// nothing more is sent. A lease that expires without a renewal is reported as
// a peer failure; the VPN session is left running.
func (c *Client) runLease(ctx context.Context, control net.Conn) {
	if err := c.writeControl(control, LeaseMessage{Type: LeaseHello}); err != nil {
		return
	}
	ack, ok := c.awaitLease(ctx, leaseHelloTimeout)
	if !ok || ack.Type != LeaseAck {
		return
	}
	for {
		ttl := leaseDuration(ack.LeaseTTLSeconds)
		if ttl <= 0 {
			return
		}
		expiresAt := time.Now().Add(ttl)
		if !c.sleepUntil(ctx, leaseRenewDelay(ttl)) {
			return
		}
		renewID := ack.RenewID + 1
		renewed := false
		for !renewed {
			if err := c.writeControl(control, LeaseMessage{Type: LeaseRenew, RenewID: renewID}); err != nil {
				return
			}
			reply, ok := c.awaitLease(ctx, leaseRenewTimeout)
			if ok && reply.Type == LeaseRenewAck && reply.RenewID == renewID {
				ack, renewed = reply, true
				continue
			}
			// No answer is not a failure yet: retry until the lease expires.
			if !time.Now().Add(leaseRenewRetry).Before(expiresAt) {
				c.expireLease()
				return
			}
			if !c.sleepUntil(ctx, leaseRenewRetry) {
				return
			}
		}
	}
}

// awaitLease waits for the worker's next lease reply.
func (c *Client) awaitLease(ctx context.Context, timeout time.Duration) (LeaseMessage, bool) {
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case message := <-c.leaseMessages:
		return message, true
	case <-timer.C:
		return LeaseMessage{}, false
	case <-ctx.Done():
		return LeaseMessage{}, false
	}
}

func (c *Client) sleepUntil(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// expireLease reports a lease that was never renewed and revokes the routes
// derived from the peer snapshots. The session is untouched: this is a peer
// failure, like a rejected registration, not a tunnel failure.
func (c *Client) expireLease() {
	c.leaseLost.Store(true)
	leaseErr := &PeerError{
		Code: "lease_expired", Message: "peer address lease expired: the server did not confirm a renewal",
	}
	if c.routes != nil {
		// Ordinary route errors are logged by the route manager. A route
		// actor panic is reported together with the lease failure.
		if err := c.routes.Reconcile(nil); err != nil {
			var panicErr *lifecycle.PanicError
			if errors.As(err, &panicErr) {
				leaseErr.Message = err.Error()
			}
		}
	}
	c.update(Status{Err: leaseErr})
}
```

- [ ] **Step 7: Offer reset for an expired lease on Android**

In `android/app/src/main/java/dev/sship/app/SshipVpnService.kt`, change `resettablePeerError` to:

```kotlin
/**
 * Forgetting the local lease helps when the server rejected the address
 * allocation, and after a lease expired: reconnecting with a fresh request
 * recovers both. A closed control stream or an unknown error would recur on
 * the next registration, so Reset is not offered for them.
 */
internal fun resettablePeerError(errorMessage: String): Boolean =
    errorMessage.contains("duplicate_client:", ignoreCase = true) ||
        errorMessage.contains("address_conflict:", ignoreCase = true) ||
        errorMessage.contains("lease_expired:", ignoreCase = true)
```

- [ ] **Step 8: Run the tests and the race detector**

Run: `gofmt -l pkg/peer; go vet ./pkg/peer && go test ./pkg/peer -count=1`
Expected: PASS, including all pre-existing client tests.

Run: `go test -race ./pkg/peer ./pkg/engine ./pkg/mobile -count=1`
Expected: PASS. No new goroutine leak reports.

- [ ] **Step 9: Commit**

```bash
git add pkg/peer/client.go pkg/peer/lease_test.go android/app/src/main/java/dev/sship/app/SshipVpnService.kt android/app/src/test/java/dev/sship/app/SshipVpnServiceTest.kt
git commit -m "feat(peer): renew the address lease and report its expiry"
```

---

### Task 6: Docker e2e scenarios and documentation

**Files:**
- Modify: `e2e/scenarios/failure-reconnect.sh:7,14` and add two scenario functions
- Modify: `e2e/scenarios/peer-tunneling.sh:9`, `e2e/scenarios/lifecycle-cleanup.sh:12`, `e2e/smoke-compose.yml:14`
- Modify: `README.md:187,283,314,348`, `README_ZH.md:177,264,286,308`

**Interfaces:**
- Consumes: the completed behaviour of Tasks 1 to 5; the e2e client hooks `SSHIP_E2E_CLIENT_ID` and `SSHIP_E2E_PREFERRED_ADDRESS` that `start_client` in `e2e/lib/network.sh` already passes through.

- [ ] **Step 1: Move the e2e peer pool to the new default**

The e2e server runs without `peer-address-pool`, so it uses the default pool after Task 1. The scenario scripts assert routes against a hard-coded pool.

- In `e2e/scenarios/failure-reconnect.sh` and `e2e/scenarios/peer-tunneling.sh`, change `PEER_POOL=198.18.0.0/16` to `PEER_POOL=198.19.0.0/16`.
- In `e2e/scenarios/lifecycle-cleanup.sh`, change `PEER_POOL=198.18.0.0/16` to `PEER_POOL=198.19.0.0/16`.
- In `e2e/smoke-compose.yml`, change the default to `SSHIP_PEER_ADDRESS_POOL: ${SSHIP_PEER_ADDRESS_POOL:-198.19.0.0/16}`.

Run: `bash -n e2e/scenarios/failure-reconnect.sh e2e/scenarios/peer-tunneling.sh e2e/scenarios/lifecycle-cleanup.sh`
Expected: no output.

- [ ] **Step 2: Add the two scenarios**

In `e2e/scenarios/failure-reconnect.sh`, add `"peer_stale_lease"` and `"peer_address_fallback"` to the `SCENARIOS=(...)` array on line 7, and add these two functions below `scenario_peer_restart`:

```bash
# A client reconnects while the server still holds its previous session. The
# server probes the old session, gets no answer, and hands the lease over, so
# the client keeps its address instead of being rejected as a duplicate.
scenario_peer_stale_lease() {
    compose_up sshd client client-b || return $?
    start_client client ipv4 --ssh-addr 172.28.1.2:22 --peer-sharing=true || return $?
    start_client client-b ipv4 --peer-sharing=true || return $?
    local a b b_device pid
    a=$(assigned_address client) || return $?
    b=$(assigned_address client-b) || return $?
    b_device=$(tun_device client-b) || return $?
    pid=$(client_pid client) || return $?

    # Same fault as network_disconnect: the client's session is black-holed
    # on the server side and the client reconnects over a new one.
    fault_network_disconnect sshd tunnelnet 172.28.1.2 || return $?
    wait_log_count client 'reconnecting:' 1 120 || return $?
    fault_network_reconnect sshd tunnelnet || return $?

    local attempt address
    for ((attempt = 1; attempt <= 120; attempt++)); do
        address=$(assigned_address client)
        if [ "$address" = "$a" ]; then
            break
        fi
        sleep 0.5
    done
    [ "$address" = "$a" ] || { printf 'reconnected peer got %s, want its previous address %s\n' "$address" "$a" >&2; return 1; }
    if compose exec -T client grep -q 'duplicate_client' /tmp/sship.log 2>/dev/null; then
        printf 'reconnected peer was rejected as duplicate_client\n' >&2
        return 1
    fi
    assert_client_pid client "$pid" || return $?
    wait_peer_routes client-b "$b_device" "$a" 80 || return $?
    fault_network_connected sshd tunnelnet 172.28.1.2 || return $?
    stop_client client || return $?
    stop_client client-b || return $?
    printf 'peer_stale_lease: reconnected peer kept %s while its old session was stale\n' "$a"
}

# A client asks for an address that another peer already holds. The server
# allocates a different address; the first peer keeps its own.
scenario_peer_address_fallback() {
    compose_up sshd client client-b || return $?
    start_client client-b ipv4 --peer-sharing=true || return $?
    local b
    b=$(assigned_address client-b) || return $?

    # Request client-b's address under another client ID.
    SSHIP_E2E_CLIENT_ID=address-fallback-client
    SSHIP_E2E_PREFERRED_ADDRESS=$b
    export SSHIP_E2E_CLIENT_ID SSHIP_E2E_PREFERRED_ADDRESS
    start_client client ipv4 --peer-sharing=true
    unset SSHIP_E2E_CLIENT_ID SSHIP_E2E_PREFERRED_ADDRESS
    local a
    a=$(assigned_address client) || return $?
    [ "$a" != "$b" ] || { printf 'client kept the address held by client-b: %s\n' "$a" >&2; return 1; }
    [ "$(assigned_address client-b)" = "$b" ] || { printf 'client-b lost its address %s\n' "$b" >&2; return 1; }
    local a_device
    a_device=$(tun_device client) || return $?
    assert_routes client "$a_device" "$PEER_POOL" "$b" || return $?
    stop_client client || return $?
    stop_client client-b || return $?
    printf 'peer_address_fallback: requested %s held by another peer and received %s\n' "$b" "$a"
}
```

Note: `assigned_address` returns the last address in the client's log, so after a reconnect it reports the newest one.

- [ ] **Step 3: Run the Docker e2e gates**

Run: `make test-e2e`
Expected: all scenario groups pass, including `peer_stale_lease` and `peer_address_fallback`.

Run: `make smoke-linux`
Expected: pass.

If Docker is unavailable or the disk is too full to build the images, do not claim these gates. Record the exact command and the reason in the task report and rely on the Test workflow of the pull request.

- [ ] **Step 4: Update the documentation**

In `README.md` and `README_ZH.md`, replace every `198.18.0.0/16` with `198.19.0.0/16` and `198.18.0.0/255.255.0.0` with `198.19.0.0/255.255.0.0`.

Then add the following paragraphs.

In `README.md`, after the paragraph that ends with “can be changed with the server's `peer-address-pool`” (around line 283):

```markdown
Peer addresses are managed like DHCP leases. A client asks for the address it
used last and normally gets it back. If another peer holds that address, or it
is outside the pool, the server allocates a different free address and the
client keeps using the new one. When a client reconnects before the server has
released its previous session, the server checks whether the old session still
answers; if it does not, the address is handed over within a few seconds
instead of rejecting the client as a duplicate.

Each lease lasts five minutes and is renewed by the client halfway through. If
the server never confirms a renewal before the lease expires, the app reports
“peer address lease expired” and stops using the address. The VPN connection
itself is not affected. Reconnect, or reset the peer address, to recover.
```

In `README_ZH.md`, after the paragraph that ends with “可通过服务端 `peer-address-pool` 修改” (around line 264):

```markdown
peer 地址按租约管理，方式类似 DHCP。客户端会请求上次使用的地址，通常可以拿回。如果该地址已被其他
peer 占用或不在地址池内，服务器会分配另一个空闲地址，客户端随之改用新地址。客户端在服务器尚未释放
其旧会话时重连，服务器会先探测旧会话是否仍然回应；旧会话不回应时，地址会在几秒内交给新会话，而不会
把客户端当作重复客户端拒绝。

每份租约有效期为 5 分钟，客户端在有效期过半时续租。如果直到有效期结束服务器都没有确认续租，应用会
提示“peer 地址续租失败”并停止使用该地址，VPN 连接本身不受影响。手动断开重连或重置 peer 地址即可恢复。
```

- [ ] **Step 5: Run the full verification**

Run: `gofmt -l pkg cmd internal; go vet ./... && go test -race ./... -count=1`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add e2e/scenarios/failure-reconnect.sh e2e/scenarios/peer-tunneling.sh e2e/scenarios/lifecycle-cleanup.sh e2e/smoke-compose.yml README.md README_ZH.md
git commit -m "test(e2e): cover stale lease takeover and address fallback; document lease lifecycle"
```
