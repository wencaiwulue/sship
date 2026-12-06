# Reverse Peer Tunnel Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Automatically assign each participating client a stable virtual IPv4 address and let trusted peers reach any TCP/UDP service on that client's loopback through reverse streams on its existing outbound SSH/yamux session.

**Architecture:** Add a versioned control stream for client registration and a server-side PeerRegistry for address leases. A relay opens a reverse yamux stream to the target client, rewrites the target to `127.0.0.1` with the original port, and reuses the existing TCP/UDP forwarding implementation. CLI and Android persist only the client ID and preferred address.

**Tech Stack:** Go 1.26.3, yamux v0.1.2, gVisor, `internal/lifecycle`, YAML, Kotlin coroutines, Jetpack Compose, gomobile.

## Global Constraints

- Implement `docs/superpowers/specs/2026-12-05-reverse-peer-tunnel-design.md`; do not add full IP packet routing, LAN access, user ACLs, port scanning, service discovery or a server lease database.
- `peer-sharing` defaults to true. Disabled clients do not register or accept reverse streams but may access participating peers.
- One client receives one virtual IPv4 address; the port is unchanged. Only `127.0.0.1` is a valid reverse target.
- Default pool is `198.18.0.0/16`, configurable with server YAML `peer-address-pool`; reserve `.1` and allocate `.2` through `.255.254`. CLI also accepts client YAML/flag `peer-address-pool` as the initial route hint. Registered clients install the server-returned pool; outbound-only clients must configure the same custom pool as the server. Android retains its `0.0.0.0/0` route.
- Control uses `ProtoControl = 0x03`, two-byte big-endian length plus JSON, maximum 4096 bytes, protocol version 1.
- Registration response timeout is 10 seconds; reverse Open and local target dial each use 5 seconds. Yamux keepalive remains 15 seconds; UDP idle remains 60 seconds.
- Server errors: `invalid_request`, `duplicate_client`, `address_conflict`, `address_out_of_pool`, `pool_exhausted`. `registration_timeout` is generated locally by the client.
- Client IDs are stable identifiers, not credentials. `display_name` is informational and need not be unique.
- CLI state is `~/.local/state/sship/peer-lease.json`, written atomically with directory mode 0700 and file mode 0600. Android stores the preferred address in the profile using the existing atomic store.
- No new public listener is exposed. An unregistered pool address must be rejected and must never fall back to ordinary server egress.
- All new actors follow `AGENTS.md`: synchronous idempotent Close, no untracked goroutines, close-driven unblocking, worker joining, panic propagation and `errors.Join` cleanup.
- Preserve existing TCP half-close, delayed responses, UDP framing and normal non-peer traffic behavior.
- Use TDD for every task and end commit messages with `Co-Authored-By: Kimi <noreply@moonshot.cn>`.

## File Structure

- `pkg/peer/protocol.go`: registration types, framing and validation shared by client/server.
- `pkg/peer/client.go`: client registration, reverse Accept loop and lifecycle.
- `pkg/peer/client_test.go`: registration/reverse-host tests.
- `pkg/netstack/proxyinfo.go`: proxy-header parsing helpers for an already-read protocol byte.
- `pkg/netstack/handler.go`: policy-based stream dispatch and exported `Pipe` wrapper.
- `pkg/server/registry.go`: PeerRegistry actor and address allocation.
- `pkg/server/session.go`: PeerSession actor and control-stream handling.
- `pkg/server/relay.go`: reverse stream creation and relay lifecycle.
- `pkg/server/server.go`: configured server composition and shutdown.
- `pkg/config/client.go`, `pkg/config/server.go`: `peer-sharing` and `peer-address-pool` settings.
- `pkg/engine/runtime.go`, `pkg/engine/engine.go`: peer runtime options and Engine ownership.
- `pkg/client/lease_store.go`: atomic CLI lease persistence.
- `pkg/client/client.go`, `cmd/sship/cmds/client.go`: CLI registration options and reset flag.
- `pkg/mobile/mobile.go`: gomobile peer configuration and status events.
- `android/app/src/main/java/dev/sship/app/Profile.kt`, `ProfilesStore.kt`, `SshipVpnService.kt`, `ui/ProfilesScreen.kt`, `ui/ConnectScreen.kt`: Android persistence, toggle and peer-address display.
- `e2e/smoke-compose.yml`, `e2e/smoke-linux.sh`: two-client real TUN verification.
- `README.md`, `README_ZH.md`, `docs/en/Architecture.md`, `docs/zh/Architecture.md`: user and architecture documentation.

---

### Task 1: Shared Control Protocol and Stream Dispatch

**Files:**
- Create: `pkg/peer/protocol.go`
- Create: `pkg/peer/protocol_test.go`
- Modify: `pkg/netstack/proxyinfo.go`
- Modify: `pkg/netstack/handler.go`
- Modify: `pkg/netstack/handler_test.go`

**Interfaces:**
- Produces: `ControlProtocolVersion = 1`, `MaxControlMessage = 4096`, `RegisterRequest`, `RegisterResponse`, `PeerError`.
- Produces: `WriteControlMessage(io.Writer, any) error`, `ReadControlMessage(io.Reader, any) error`.
- Produces: `netstack.ReadProxyInfoBody(io.Reader, byte)`, `netstack.HandleFlow(net.Conn, byte, stack.TransportEndpointID)`, `netstack.HandleStreamWithPolicy(net.Conn, func(byte, stack.TransportEndpointID) error)`, and `netstack.Pipe(net.Conn, net.Conn) error`.

- [ ] **Step 1: Write failing protocol tests**

Create table tests covering a round trip, empty/oversized payloads, unknown version, invalid JSON, a truncated body, empty/65-byte client IDs and malformed preferred IP addresses. The central round-trip test is:

```go
func TestControlMessageRoundTrip(t *testing.T) {
    input := RegisterRequest{
        Version: ControlProtocolVersion, ClientID: "client-1", DisplayName: "laptop",
        PreferredAddress: "198.18.0.2",
    }
    var wire bytes.Buffer
    if err := WriteControlMessage(&wire, input); err != nil {
        t.Fatal(err)
    }
    if wire.Len() > MaxControlMessage+2 {
        t.Fatalf("wire size = %d", wire.Len())
    }
    var output RegisterRequest
    if err := ReadControlMessage(&wire, &output); err != nil {
        t.Fatal(err)
    }
    if !reflect.DeepEqual(output, input) {
        t.Fatalf("output = %#v, want %#v", output, input)
    }
}
```

Add a dispatch test proving a non-loopback reverse target is rejected without calling `HandleTCPStream` or dialing. Add a normal `HandleStream` regression proving existing TCP dispatch remains unchanged.

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/peer ./pkg/netstack -run 'TestControl|TestHandleStream|TestReverse' -count=1`
Expected: compile failure because the protocol types and policy dispatch do not exist.

- [ ] **Step 3: Implement protocol types and bounded framing**

Use these exact types:

```go
package peer

const (
    ControlProtocolVersion = 1
    MaxControlMessage = 4096
    ProtoControl byte = 0x03
)

type RegisterRequest struct {
    Version          int    `json:"version"`
    ClientID         string `json:"client_id"`
    DisplayName      string `json:"display_name,omitempty"`
    PreferredAddress string `json:"preferred_address,omitempty"`
}

type PeerError struct {
    Code    string `json:"code"`
    Message string `json:"message"`
}

func (e *PeerError) Error() string { return e.Code + ": " + e.Message }

func (r RegisterRequest) Validate() error {
    if r.Version != ControlProtocolVersion {
        return fmt.Errorf("unsupported control version %d", r.Version)
    }
    if len(r.ClientID) == 0 || len(r.ClientID) > 64 {
        return fmt.Errorf("client_id length must be 1..64 bytes")
    }
    if r.PreferredAddress != "" && net.ParseIP(r.PreferredAddress) == nil {
        return fmt.Errorf("invalid preferred_address %q", r.PreferredAddress)
    }
    return nil
}

type RegisterResponse struct {
    Version          int        `json:"version"`
    VirtualAddress   string     `json:"virtual_address,omitempty"`
    PeerAddressPool  string     `json:"peer_address_pool,omitempty"`
    Error            *PeerError `json:"error,omitempty"`
}
```

`WriteControlMessage` marshals once, rejects payloads larger than 4096 bytes, and writes a two-byte length followed by the payload. `ReadControlMessage` rejects zero-length or oversized frames and uses `io.ReadFull`; `json.Decoder.DisallowUnknownFields` rejects unknown fields and trailing JSON values.

- [ ] **Step 4: Split proxy parsing and add policy dispatch**

Refactor `ReadProxyInfo` into a first-byte reader plus:

```go
func ReadProxyInfoBody(r io.Reader, proto byte) (stack.TransportEndpointID, error)
```

The body reader reads the remaining six header bytes and validates the existing port/address fields. Keep all existing wire bytes unchanged.

Add:

```go
func HandleFlow(stream net.Conn, proto byte, id stack.TransportEndpointID) {
    switch proto {
    case ProtoTCP:
        HandleTCPStream(stream, id)
    case ProtoUDP:
        HandleUDPStream(stream, id)
    default:
        log.Warnf("unknown protocol byte %#x", proto)
        _ = stream.Close()
    }
}
```

`HandleStreamWithPolicy` reads the header, invokes the policy, closes the stream on policy rejection, and otherwise calls `HandleFlow`. Existing `HandleStream` delegates with an allow-all policy. `Pipe` returns `pipe(a, b)` and does not add another goroutine.

- [ ] **Step 5: Verify GREEN and commit**

Run: `go test -race ./pkg/peer ./pkg/netstack -count=1`
Expected: PASS, including all pre-existing proxy and half-close tests.

```bash
git add pkg/peer pkg/netstack/proxyinfo.go pkg/netstack/handler.go pkg/netstack/handler_test.go
git commit -m "feat: add reverse peer control protocol" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 2: Server Pool Configuration and Address Allocator

**Files:**
- Modify: `pkg/config/server.go`
- Modify: `pkg/config/config_test.go`
- Create: `pkg/server/pool.go`
- Create: `pkg/server/pool_test.go`
- Modify: `examples/server.yaml`

**Interfaces:**
- Produces: `ServerConfig.PeerAddressPool string`, default `198.18.0.0/16`.
- Produces: `newAddressPool(string) (*addressPool, error)`, `Allocate(preferred string) (string, error)`, `Release(string)`, `CIDR() string`.

- [ ] **Step 1: Write failing configuration and allocation tests**

Cover the default, valid custom pool, malformed/non-IPv4 pool, first address `.2`, sequential allocation, preferred reuse, preferred conflict, out-of-pool rejection, release/reuse and exhaustion with a `/30` test pool.

```go
func TestAddressPoolRestoresPreferredLease(t *testing.T) {
    pool, err := newAddressPool("198.18.0.0/16")
    if err != nil {
        t.Fatal(err)
    }
    first, err := pool.Allocate("")
    if err != nil || first != "198.18.0.2" {
        t.Fatalf("Allocate = %q, %v", first, err)
    }
    pool.Release(first)
    restored, err := pool.Allocate(first)
    if err != nil || restored != first {
        t.Fatalf("preferred Allocate = %q, %v; want %q", restored, err)
    }
}
```

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/config ./pkg/server -run 'Test.*Pool|TestServerConfig' -count=1`
Expected: compile failure for the new setting and allocator.

- [ ] **Step 3: Implement pool and configuration**

Store the parsed `*net.IPNet`, a sorted allocation cursor and `map[string]struct{}` for active addresses. Allocation is atomic under a mutex. `Allocate("")` scans from `.2` through the last host, wrapping once. A preferred address must be IPv4, within the configured CIDR, not the network/broadcast/reserved `.1`, and unused. Return sentinel errors wrapping `address_conflict`, `address_out_of_pool` or `pool_exhausted` so Registry can map them directly.

Add to `ServerConfig`:

```go
PeerAddressPool string `yaml:"peer-address-pool"`
```

Set the default to `198.18.0.0/16`; `Apply` calls the same CIDR validation and rejects malformed or non-IPv4 pools. Update the example YAML with the exact default and a short comment.

- [ ] **Step 4: Verify GREEN and commit**

Run: `go test -race ./pkg/config ./pkg/server -count=1`
Expected: PASS.

```bash
git add pkg/config/server.go pkg/config/config_test.go pkg/server/pool.go pkg/server/pool_test.go examples/server.yaml
git commit -m "feat: add configurable peer address allocation" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 3: PeerRegistry Registration and Revocation

**Files:**
- Create: `pkg/server/registry.go`
- Create: `pkg/server/registry_test.go`

**Interfaces:**
- Consumes: Task 1 protocol and Task 2 allocator.
- Produces: `newPeerRegistry(context.Context, *addressPool) *PeerRegistry`.
- Produces: synchronous `Register(peerRegistration) (RegisterResponse, error)`, `Unregister(sessionID string) error`, `Lookup(address string) (peerRecord, bool)`, `Close() error`.
- `peerRegistration` contains session ID, yamux session, client ID, display name, preferred address and the registration stream.

Define the shared server records exactly:

```go
type peerRecord struct {
    sessionID   string
    clientID    string
    displayName string
    address     string
    session     *yamux.Session
}

type peerRegistration struct {
    version          int
    sessionID        string
    clientID         string
    displayName      string
    preferredAddress string
    session          *yamux.Session
    control          net.Conn
}
```

`PeerRegistry` has an `onRevoke func(sessionID string)` hook installed by the server in Task 4. Task 3 uses a no-op default; Task 4 uses it to close all relays whose initiator or target is the revoked session.

- [ ] **Step 1: Write failing Registry tests**

Cover successful registration, response address/pool, duplicate active clientID, preferred conflict, pool exhaustion, lookup, unregister and re-registration. Add a test proving closing a registration stream revokes the record and another proving Close is synchronous and idempotent.

Define the test fixtures explicitly:

```go
func newTestPool(t *testing.T) *addressPool {
    t.Helper()
    pool, err := newAddressPool("198.18.0.0/16")
    if err != nil {
        t.Fatal(err)
    }
    return pool
}

func testRegistration(sessionID, clientID, preferred string, control net.Conn) peerRegistration {
    return peerRegistration{
        sessionID: sessionID, clientID: clientID, displayName: clientID,
        preferredAddress: preferred, control: control,
    }
}
```

Then add:

```go
func TestRegistryUnregisterClosesRegistrationAndReleasesAddress(t *testing.T) {
    registry := newPeerRegistry(context.Background(), newTestPool(t))
    stream, peer := net.Pipe()
    registration := testRegistration("session-1", "client-1", "198.18.0.2", stream)
    response, err := registry.Register(registration)
    if err != nil || response.VirtualAddress != "198.18.0.2" {
        t.Fatalf("Register = %#v, %v", response, err)
    }
    if err := registry.Unregister("session-1"); err != nil {
        t.Fatal(err)
    }
    if _, ok := registry.Lookup("198.18.0.2"); ok {
        t.Fatal("unregistered address still resolves")
    }
    _ = peer.Close()
}
```

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/server -run TestRegistry -count=1`
Expected: compile failure because PeerRegistry is undefined.

- [ ] **Step 3: Implement the Registry actor**

Keep all maps in the Registry event loop: by address, by session ID and by client ID. PeerSession copies the original request version into `peerRegistration`; `Register` reconstructs `RegisterRequest` with that exact version and calls `RegisterRequest.Validate` before allocation. Version 2 returns `invalid_request` without consuming an address. `Register` rejects an active duplicate clientID, allocates through the pool, then atomically publishes the record and starts one tracked control-stream watcher. Any failure before publication closes the supplied stream; no partial record remains.

`Unregister` deletes the record, closes the registration stream, releases the address and invokes `onRevoke(sessionID)` so the server closes relays involving that session. `Lookup` returns a copy of the record. `Close` rejects new commands, unregisters every session, joins watchers and returns joined cleanup errors. Unknown or stale unregister events are no-ops.

- [ ] **Step 4: Verify GREEN and commit**

Run: `go test -race ./pkg/server -count=10`
Expected: PASS with no duplicate registration or watcher leaks.

```bash
git add pkg/server/registry.go pkg/server/registry_test.go
git commit -m "feat: supervise peer registration and leases" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 4: Server PeerSession and Reverse Relay

**Files:**
- Modify: `pkg/server/server.go`
- Create: `pkg/server/session.go`
- Create: `pkg/server/relay.go`
- Create: `pkg/server/session_test.go`
- Modify: `pkg/server/server_test.go`

**Interfaces:**
- Consumes: PeerRegistry, control protocol and netstack stream helpers.
- Produces: `newPeerSession(ctx, id, conn, registry) *PeerSession`, synchronous `Close() error`.
- Produces: `newPeerRelay(ctx, initiator net.Conn, id stack.TransportEndpointID, target peerRecord) *peerRelay`.
- Changes server entry to `Serve(ctx context.Context, cfg *config.ServerConfig) error`; update the command caller accordingly.

- [ ] **Step 1: Write failing control and relay tests**

Use two real yamux sessions over `net.Pipe`. Test registration, a TCP reverse request reaching a loopback listener, a UDP datagram exchange, and target rewrite to `127.0.0.1` with unchanged port. Add negative tests for unregistered pool addresses and a target session that has disconnected.

The core relay test starts a TCP listener on `127.0.0.1:0`, registers a fake target session, sends a request through the initiator stream, and asserts the listener receives the payload and its response returns unchanged.

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/server -run 'TestPeerSession|TestPeerRelay|TestReverse' -count=1`
Expected: compile failure because PeerSession/Relay are undefined.

- [ ] **Step 3: Implement PeerSession dispatch**

The PeerSession accept loop reads one protocol byte. For `ProtoControl`, reject a second control stream with `invalid_request`; otherwise call the Registry registration handler with a 10-second response deadline and then retain the stream. For TCP/UDP, parse the body using `ReadProxyInfoBody`.

If the target is outside the configured pool, call `HandleFlow` normally. If it is inside the pool, require `Registry.Lookup`; missing leases close the stream without egress. A successful lookup creates a peerRelay and registers it for lifecycle tracking.

`PeerSession.Close` closes the yamux session, unregisters its record, closes owned relays and joins the accept loop. Context cancellation follows the same path.

- [ ] **Step 4: Implement reverse relay**

Clone the incoming endpoint ID and rewrite only the local target:

```go
targetID := id
targetID.LocalAddress = tcpip.AddrFromSlice(net.ParseIP("127.0.0.1").To4())
targetID.LocalPort = id.LocalPort
```

Call `target.session.Open()` with a 5-second overall operation bound, write the proxy header with `WriteProxyInfo`, then call `netstack.Pipe(initiator, reverse)`. Because yamux Open has no context parameter, use a tracked operation worker plus `context.AfterFunc` that closes the target session on timeout and joins the callback; timeout therefore also revokes that dead PeerSession through Registry rather than leaving an Open blocked forever. Close both streams on every exit and join copier completion. Preserve UDP framing by treating the stream as bytes; do not decode/re-encode datagrams on the server.

- [ ] **Step 5: Integrate configured server shutdown**

Construct the pool and Registry in `Serve`, close the listener on context cancellation, close all PeerSessions/Relays/Registry, join workers, then return the terminal context/listener result. Update `cmd/sship/cmds/server.go` and tests to pass the config pointer.

- [ ] **Step 6: Verify GREEN and commit**

Run: `go test -race ./pkg/server ./pkg/netstack -count=10`
Expected: PASS, including real TCP/UDP reverse streams and shutdown.

```bash
git add pkg/server cmd/sship/cmds/server.go pkg/netstack
git commit -m "feat: relay peer flows through reverse yamux streams" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 5: Client PeerRegistration, ReverseHost and Engine Integration

**Files:**
- Create: `pkg/peer/client.go`
- Create: `pkg/peer/client_test.go`
- Modify: `pkg/engine/runtime.go`
- Modify: `pkg/engine/engine.go`
- Modify: `pkg/engine/engine_test.go`

**Interfaces:**
- Produces: `peer.Options{Enabled bool, ClientID, DisplayName, PreferredAddress string, OnUpdate func(Status)}`.
- Produces: `Status{Address, Pool string; Err error}`.
- Produces: `newClient(ctx, session, options) *Client`, `Done()`, `Wait()`, `Close() error`. Engine monitors peer completion: ordinary registration rejection remains nonfatal, while a peer `lifecycle.PanicError` terminates Engine after full cleanup.
- Extends `engine.Runtime` with `Peer *peer.Options`.

- [ ] **Step 1: Write failing registration and ReverseHost tests**

Use a real yamux pair and a fake server control handler. Verify first registration, preferred address in the request, success update, error response, 10-second timeout using an injected shorter test timeout, duplicate client failure and ordinary VPN continuation after registration failure.

For ReverseHost, verify `127.0.0.1` TCP and UDP targets succeed, while `127.0.0.2`, a LAN address, IPv6 `::1`, zero port and unknown protocol are rejected without dialing.

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/peer ./pkg/engine -run 'TestPeerClient|TestReverseHost|TestEnginePeer' -count=1`
Expected: compile failure because Client and Runtime.Peer are undefined.

- [ ] **Step 3: Implement the peer client**

`newClient` creates one actor supervising registration, Accept and reverse-flow workers. When enabled, registration validates the request with `RegisterRequest.Validate`, opens a control stream, writes `ProtoControl` and the request, waits at most 10 seconds for the response, and emits exactly one status update. Registration errors call `OnUpdate(Status{Err: err})` without closing the Engine's yamux session.

The Accept loop handles only reverse TCP/UDP data streams. Use `HandleStreamWithPolicy` with this policy:

```go
func allowReverseTarget(proto byte, id stack.TransportEndpointID) error {
    if proto != netstack.ProtoTCP && proto != netstack.ProtoUDP {
        return fmt.Errorf("unsupported reverse protocol %d", proto)
    }
    if id.LocalPort == 0 || !id.LocalAddress.Is4() || !net.IP(id.LocalAddress.AsSlice()).Equal(net.IPv4(127, 0, 0, 1)) {
        return fmt.Errorf("reverse target must be 127.0.0.1 with a valid port")
    }
    return nil
}
```

`Close` cancels registration and reverse work, closes active streams and joins workers. Engine retains ownership of the yamux session; client Close does not independently close it.

- [ ] **Step 4: Integrate with Engine without shortening lifetimes**

Add `Peer *peer.Options` to Runtime. After successful DataPlane Start, create the peer client if non-nil and enabled. Store it in `engineState` so shutdown closes it and joins its workers. Shutdown closes stack, transport/session and flows before waiting for the peer Accept loop, ensuring `session.Accept` is unblocked before `Client.Close` returns.

Registration status is emitted through `OnUpdate`; it does not fail ordinary Running VPN operation. No callback may mutate Engine actor state directly.

- [ ] **Step 5: Verify GREEN and commit**

Run: `go test -race ./pkg/peer ./pkg/engine -count=10`
Expected: PASS with registration, reverse target policy and close/join coverage.

```bash
git add pkg/peer pkg/engine
git commit -m "feat: add automatic client peer registration" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 6: CLI Configuration and Atomic Lease Persistence

**Files:**
- Modify: `pkg/config/client.go`
- Modify: `pkg/config/config_test.go`
- Modify: `pkg/client/client.go`
- Create: `pkg/client/lease_store.go`
- Create: `pkg/client/lease_store_test.go`
- Modify: `cmd/sship/cmds/client.go`
- Modify: `examples/client.yaml`

**Interfaces:**
- Produces: `ClientConfig.PeerSharing bool` with default true and YAML `peer-sharing`; `ClientConfig.PeerAddressPool string` with default `198.18.0.0/16`, YAML/flag `peer-address-pool`, and automatic CLI TUN pool routing.
- Produces: `loadPeerLease(serverKey string) (clientID, preferred string, err error)` and `savePeerLease(serverKey, clientID, preferred string) error`.
- Produces: CLI `--reset-peer-lease`.

- [ ] **Step 1: Write failing CLI and lease tests**

Run `go get github.com/google/uuid@v1.6.0` to add the UUID dependency used for first-run client IDs.

Test default true, explicit false, generated stable UUID reuse, preferred address round trip, server-key isolation, reset, missing file, malformed JSON, and interruption-safe atomic save. Use a temporary `HOME` and verify directory/file permissions.

```go
func TestPeerLeaseRoundTrip(t *testing.T) {
    t.Setenv("HOME", t.TempDir())
    serverKey := "root@example.com:22"
    id, preferred, err := loadPeerLease(serverKey)
    if err != nil || id == "" || preferred != "" {
        t.Fatalf("initial lease = %q, %q, %v", id, preferred, err)
    }
    if err := savePeerLease(serverKey, id, "198.18.0.2"); err != nil {
        t.Fatal(err)
    }
    _, got, err := loadPeerLease(serverKey)
    if err != nil || got != "198.18.0.2" {
        t.Fatalf("load preferred = %q, %v", got, err)
    }
}
```

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/config ./pkg/client -run 'TestPeer|TestClientConfig' -count=1`
Expected: compile failure for the new config and lease functions.

- [ ] **Step 3: Implement configuration and lease store**

Use a versioned JSON document keyed by `SSH address + "\x00" + username`. Generate a UUID once with `uuid.NewString()`, save it before network registration, and never replace it during preferred-address updates. Write to a same-directory temporary file, `Sync`, `Close`, chmod 0600, rename, and sync the directory. Loading a missing file creates a new record; malformed JSON returns an actionable error instead of silently changing identity.

`Connect` constructs `peer.Options` with the stored identity, hostname display name and `OnUpdate` logging. `buildTunConf` adds the configured client pool as the initial route; successful registration calls the existing TUN route helper with the returned pool, then saves the returned address before logging the peer endpoint. Outbound-only mode retains the configured initial route. `--reset-peer-lease` deletes the record before loading so a fresh clientID and address are requested.

- [ ] **Step 4: Verify GREEN and commit**

Run: `go test -race ./pkg/config ./pkg/client ./cmd/sship/cmds -count=1`
Expected: PASS.

```bash
git add pkg/config/client.go pkg/config/config_test.go pkg/client cmd/sship/cmds/client.go examples/client.yaml go.mod go.sum
git commit -m "feat: persist CLI peer leases automatically" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 7: gomobile and Android Peer Sharing

**Files:**
- Modify: `pkg/mobile/mobile.go`
- Modify: `pkg/mobile/mobile_test.go`
- Modify: `android/app/src/main/java/dev/sship/app/Profile.kt`
- Modify: `android/app/src/main/java/dev/sship/app/ProfilesStore.kt`
- Modify: `android/app/src/main/java/dev/sship/app/SshipVpnService.kt`
- Modify: `android/app/src/main/java/dev/sship/app/VpnController.kt`
- Modify: `android/app/src/main/java/dev/sship/app/ui/ProfilesScreen.kt`
- Modify: `android/app/src/main/java/dev/sship/app/ui/ConnectScreen.kt`
- Modify: Android profile/store/service tests already present under `android/app/src/test/`.

**Interfaces:**
- Adds `MobileConfig.PeerSharing bool`, `ClientID string`, `DisplayName string`, `PreferredAddress string`.
- Adds mobile `PeerAddress() string` and `ResetPeerLease()` methods; gomobile keeps all parameters bindable.
- Adds `Profile.peerSharing: Boolean = true` and `preferredPeerAddress: String = ""`.

- [ ] **Step 1: Write failing mobile/profile tests**

Test gomobile field forwarding, peer address update, registration failure without core disconnect, reset behavior, profile defaults, JSON round trip and legacy profiles lacking both fields. Add service tests proving a stale peer callback cannot update a newer connect generation.

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/mobile -run 'TestPeer' -count=1`
Expected: compile failure for the new fields/methods.
Run: `cd android && gradle testDebugUnitTest`
Expected when the toolchain exists: FAIL for missing profile fields; otherwise record the exact prerequisite failure.

- [ ] **Step 3: Implement gomobile and service wiring**

Extend `MobileConfig` with plain bindable fields. Runtime receives a `peer.Options` whose callback stores the assigned address atomically and logs errors without terminating core VPN. `PeerAddress()` returns the current snapshot; `ResetPeerLease()` clears it and the profile's preferred address on the next reconnect.

In `SshipVpnService`, pass the current profile ID/display name and preferred address into mobile config. Apply callbacks only when the engine identity and connect generation still match. Persist a newly assigned preferred address through `ProfilesStore` before displaying it. Peer registration failure updates peer status/log only and does not trigger VPN reconnect by itself.

- [ ] **Step 4: Implement profile persistence and UI**

Add the two fields with defaults to `Profile`, `toJson` and `fromJson`. Preserve legacy profile loading and atomic store behavior. The profile editor adds a single Switch labeled `Allow clients on this server to access local services`, default on. No service/port list is added.

Extend `VpnState.Connected` with `peerAddress: String? = null` and `peerError: String? = null` so existing constructors remain source-compatible. The Connect screen shows `Local peer address: <address>` with a Copy action when present and a peer-specific error when registration fails. Reset clears the preferred address through the existing store transaction and reconnects before requesting another address.

- [ ] **Step 5: Verify GREEN and commit**

Run: `go test -race ./pkg/mobile -count=10`
Run: `cd android && gradle testDebugUnitTest lint assembleDebug assembleRelease`
Expected: Go PASS; Android commands PASS when prerequisites exist, otherwise report them as unverified.

```bash
git add pkg/mobile android
git commit -m "feat: expose automatic peer sharing on Android" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 8: Documentation and Real Two-Client Verification

**Files:**
- Modify: `README.md`, `README_ZH.md`
- Modify: `docs/en/Architecture.md`, `docs/zh/Architecture.md`
- Modify: `e2e/smoke-compose.yml`
- Modify: `e2e/smoke-linux.sh`
- Modify: `e2e/client/Dockerfile`
- Create: `e2e/peer-smoke.sh`

**Interfaces:**
- Verifies the complete approved feature without adding production API.

- [ ] **Step 1: Add a failing two-client smoke test**

Extend the compose stack with `client-b` using the same privileged TUN setup. Add `socat` to `e2e/client/Dockerfile`; use Alpine's `busybox httpd` for a loopback HTTP service and `socat UDP-LISTEN` for UDP echo. `peer-smoke.sh` must:

1. Start both clients with `peer-sharing: true`.
2. Read their assigned addresses from logs.
3. Start a TCP HTTP service on client A **after registration completes**.
4. Assert client B receives HTTP 200 from `A_virtual_IP:port` without a second registration.
5. Start a UDP echo service after registration and verify a datagram response.
6. Restart A and assert its preferred address is reused.
7. Disable A's peer-sharing and assert B cannot open the previous address.
8. Stop both clients and assert routes, sessions and test services are gone using captured PIDs for direct `kill -0` checks; also assert the UDP listener is gone. Do not pass a manual peer-pool `--extra-cidr`, so the default automatic CLI routing is exercised.

Run the new script before wiring the feature to prove it fails with connection refusal, then implement/fix until it passes.

- [ ] **Step 2: Update documentation**

Document automatic address allocation, one-address-per-client, unchanged ports, localhost-only exposure, default-enabled peer-sharing, same-server trust, reset behavior, IPv4/dual requirement and custom PAC requirements in both READMEs. Add PeerRegistry/PeerSession/Relay and ReverseHost to both architecture documents. Do not claim user-level ACL or LAN access.

- [ ] **Step 3: Run all verification gates**

```bash
gofmt -w pkg/peer pkg/server pkg/netstack pkg/engine pkg/client pkg/config pkg/mobile cmd/sship/cmds
go test -race ./... -count=1
go vet ./...
make test-e2e
make smoke-linux
make android
git diff --check
```

Expected: all executed gates PASS. Record any unavailable Docker/Android prerequisite exactly and mark it unverified rather than passed.

- [ ] **Step 4: Commit the verified feature documentation and smoke coverage**

```bash
git add README.md README_ZH.md docs e2e
git commit -m "test: verify automatic peer tunneling end to end" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```
