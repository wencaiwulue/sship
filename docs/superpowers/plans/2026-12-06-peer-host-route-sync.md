# Peer Host-Route Synchronization Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace pool-wide CLI routing with server-pushed full peer snapshots and exact `/32` host routes that are added and removed as peers go online and offline.

**Architecture:** Extend the existing control stream with a `share` flag and chunked full snapshots. PeerRegistry gives each subscriber a bounded, coalescing snapshot writer; clients validate complete snapshots and a PeerRouteManager adds/deletes only owned host routes. Outbound-only clients subscribe without registering or starting ReverseHost; Android keeps its full-tunnel route.

**Tech Stack:** Go 1.26.3, yamux, `internal/lifecycle`, JSON, gVisor, Kotlin coroutines, Android VpnService, Docker/Linux TUN smoke.

## Global Constraints

- Implement `docs/superpowers/specs/2026-12-06-peer-host-route-sync-design.md`; do not add incremental peer events, polling, LAN access, a server lease database or client pool configuration.
- Every control request includes `share`; false requires empty `preferred_address`, allocates no address and starts no ReverseHost, but still subscribes.
- Full snapshots contain every currently registered shared peer address. New subscribers receive the current snapshot before later updates.
- Snapshot frames use version 1, a shared revision, at most 128 addresses per frame, and `complete=true` only on the final frame. Empty snapshots are one complete frame.
- Existing 4096-byte control-message limit remains. Same-snapshot chunks share one revision; different snapshots may skip revisions.
- Registry revision increments only when the shared peer set changes. Subscriber-only changes do not increment it.
- Each subscriber has a snapshot writer actor. Registry never performs blocking network writes; each writer coalesces pending work to the newest snapshot with at most one current and one pending snapshot.
- Writer chunks never interleave. Close expires local read/write deadlines, closes the stream and joins the writer without requiring peer FIN.
- Clients apply only complete validated snapshots. Any malformed chunk or subscription interruption clears all owned peer host routes and reconnects.
- Host routes are `/32`, added before removal, never duplicated and never removed unless owned by PeerRouteManager. Empty snapshots remove all owned peer routes.
- Route failure retries use 1s→30s exponential backoff. New snapshots replace old retry state. Close cancels retries, deletes owned routes, joins workers and joins errors.
- Delete the client `peer-address-pool` setting/flag and all initial/registration pool-route installation. Server `peer-address-pool` remains.
- Android keeps `0.0.0.0/0`; its subscription reads and discards valid snapshots without applying host routes.
- Follow `AGENTS.md` and use TDD for every task. Commit messages end with `Co-Authored-By: Kimi <noreply@moonshot.cn>`.

## File Structure

- `pkg/peer/protocol.go`: `share`, `PeerSnapshot`, validation and snapshot chunk helpers.
- `pkg/peer/routes.go`: PeerRouteManager actor, owned-route reconciliation, retry and close.
- `pkg/peer/client.go`: share-aware registration, snapshot reader and ReverseHost gating.
- `pkg/server/registry.go`: subscriptions, snapshot generation and writer ownership.
- `pkg/server/snapshot.go`: snapshot writer actor and bounded latest-snapshot coalescing.
- `pkg/server/session.go`: share-aware control registration and stream lifecycle.
- `pkg/tun/hostroute.go`: platform-neutral host-route validation/wrappers.
- `pkg/tun/hostroute_linux.go`, `hostroute_darwin.go`, `hostroute_bsd.go`, `hostroute_windows.go`: exact platform add/delete operations.
- `pkg/config/client.go`, `cmd/sship/cmds/client.go`, `pkg/client/client.go`: remove client pool config and use route-enabled peer options.
- `pkg/mobile/mobile.go`, `SshipVpnService.kt`: subscribe even when sharing is disabled while keeping Android routes unchanged.
- `e2e/peer-smoke.sh`: exact host-route and frequent peer churn verification.
- `README.md`, `README_ZH.md`, `docs/en/Architecture.md`, `docs/zh/Architecture.md`: synchronized documentation.

---

### Task 1: Share Flag and Chunked Snapshot Protocol

**Files:**
- Modify: `pkg/peer/protocol.go`
- Modify: `pkg/peer/protocol_test.go`

**Interfaces:**
- Produces: `RegisterRequest.Share bool` with JSON `share`.
- Produces: `SnapshotChunkSize = 128`, `PeerSnapshot{Version int, Revision uint64, Addresses []string, Complete bool}`.
- Produces: `SplitSnapshot(revision uint64, addresses []string) ([]PeerSnapshot, error)` and `ValidateSnapshotChunk(previous *PeerSnapshot, chunk PeerSnapshot) error`.

- [ ] **Step 1: Write failing protocol tests**

Add table tests for `share=true/false`, false with a preferred address, and snapshot counts 0, 1, 128, 129 and 1024. Include mixed revisions, duplicate/invalid addresses, unknown versions, an empty non-final snapshot and an invalid empty final frame.

```go
func TestSplitSnapshotChunksAndReassembles(t *testing.T) {
    addresses := make([]string, 129)
    for i := range addresses {
        addresses[i] = fmt.Sprintf("198.18.%d.%d", i/255, i%255+1)
    }
    chunks, err := SplitSnapshot(42, addresses)
    if err != nil {
        t.Fatal(err)
    }
    if len(chunks) != 2 || len(chunks[0].Addresses) != 128 || len(chunks[1].Addresses) != 1 {
        t.Fatalf("chunk sizes = %d, %d", len(chunks[0].Addresses), len(chunks[1].Addresses))
    }
    if chunks[0].Complete || !chunks[1].Complete {
        t.Fatal("complete must be set only on the final chunk")
    }
    var previous *PeerSnapshot
    for _, chunk := range chunks {
        if err := ValidateSnapshotChunk(previous, chunk); err != nil {
            t.Fatal(err)
        }
        copy := chunk
        if previous == nil {
            previous = &copy
        } else {
            previous.Addresses = append(previous.Addresses, chunk.Addresses...)
        }
    }
}
```

Add an empty-snapshot test requiring exactly one frame with `complete=true` and no addresses.

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/peer -run 'Test.*Snapshot|TestRegisterRequest' -count=1`
Expected: compile failure for PeerSnapshot/SplitSnapshot and share-validation failure.

- [ ] **Step 3: Implement protocol and validation**

Add `Share bool `json:"share"`` to `RegisterRequest`. `Validate` rejects `!Share && PreferredAddress != ""` with `invalid_request: preferred_address must be empty when share=false`.

Define `PeerSnapshot` with the exact JSON names `version`, `revision`, `addresses`, `complete`. `SplitSnapshot` sorts a defensive copy, rejects duplicate or invalid IPv4 addresses, emits at most 128 per chunk, marks only the final chunk complete and returns one complete empty frame for no addresses.

`ValidateSnapshotChunk` checks version 1, IPv4 addresses, no duplicates against all accumulated previous addresses or within the current chunk, and that a previous aggregate exists with the same revision when `previous != nil`. The caller appends each accepted chunk to the aggregate's Addresses, so cross-chunk duplicates are rejected. Keep the existing bounded control reader/writer unchanged.

- [ ] **Step 4: Verify GREEN and commit**

Run: `go test -race ./pkg/peer -count=10`
Expected: PASS.

```bash
git add pkg/peer/protocol.go pkg/peer/protocol_test.go
git commit -m "feat: add chunked peer snapshot protocol" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 2: Bounded Snapshot Writers

**Files:**
- Create: `pkg/server/snapshot.go`
- Create: `pkg/server/snapshot_test.go`

**Interfaces:**
- Consumes: Task 1 `PeerSnapshot` and `SplitSnapshot`.
- Produces: `newSnapshotWriter(ctx, control net.Conn) *snapshotWriter`, `Offer(PeerSnapshot) bool`, `Close() error`.
- Produces: `Snapshot(addresses []string, revision uint64) PeerSnapshot` constructor that defensively copies the address slice and returns `Version: 1`, the supplied revision and `Complete: true`; the writer calls SplitSnapshot before writing.

- [ ] **Step 1: Write failing writer tests**

Cover in-order chunk writing, no interleaving, coalescing multiple pending snapshots to the newest, a slow control writer not blocking Offer, malformed-write failure propagation, repeated/concurrent Close and real-yamux close without remote FIN.

Use a gated `net.Conn` whose Write blocks until released to prove Offer remains nonblocking:

```go
func TestSnapshotWriterCoalescesPendingSnapshots(t *testing.T) {
    conn := newGatedWriteConn()
    writer := newSnapshotWriter(context.Background(), conn)
    first := Snapshot([]string{"198.18.0.2"}, 1)
    if !writer.Offer(first) {
        t.Fatal("initial Offer rejected")
    }
    <-conn.writeStarted
    for revision := uint64(2); revision <= 10; revision++ {
        if !writer.Offer(Snapshot([]string{"198.18.0.2"}, revision)) {
            t.Fatal("Offer blocked or rejected")
        }
    }
    conn.releaseWrite()
    if err := writer.Close(); err != nil {
        t.Fatal(err)
    }
    if got := conn.lastRevision(); got != 10 {
        t.Fatalf("last written revision = %d, want 10", got)
    }
}
```

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/server -run TestSnapshotWriter -count=1`
Expected: compile failure for snapshotWriter and its fixtures.

- [ ] **Step 3: Implement bounded latest-snapshot coalescing**

Use a lifecycle actor and this state:

```go
type snapshotWriter struct {
    actor   *lifecycle.Actor
    mu      sync.Mutex
    pending *PeerSnapshot
    closed  bool
    wake    chan struct{}
    control net.Conn
}
```

`Offer` locks, replaces `pending` with a defensive copy and signals the capacity-one wake channel. The writer sends all chunks of the current snapshot serially. It then atomically installs the newest pending snapshot. At most the current and one pending snapshot exist.

On write error, return the error through the actor. On Close, reject future offers, expire both deadlines, close control and wait for the actor. A write that is already in progress must either finish or fail from the deadline before Close returns. Do not close command/wake channels.

- [ ] **Step 4: Verify GREEN and commit**

Run: `go test -race ./pkg/server -run TestSnapshotWriter -count=20`
Expected: PASS with no blocking, interleaving or leaked writer.

```bash
git add pkg/server/snapshot.go pkg/server/snapshot_test.go
git commit -m "feat: coalesce peer snapshot writes safely" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 3: Registry Subscriptions and Snapshot Broadcast

**Files:**
- Modify: `pkg/server/registry.go`
- Modify: `pkg/server/registry_test.go`
- Modify: `pkg/server/session.go`
- Modify: `pkg/server/session_test.go`

**Interfaces:**
- Consumes: `RegisterRequest.Share` and `snapshotWriter`.
- Produces: Registry `Subscribe(sessionID, clientID, displayName string, control net.Conn) error`.
- Produces: `CurrentSnapshot() PeerSnapshot`; existing Unregister handles both shared and subscription-only records.

- [ ] **Step 1: Write failing subscription tests**

Cover initial empty/current snapshots, share=false without allocation, registration broadcast to other subscribers, unregister broadcast, new-subscriber catch-up, duplicate clientID for both modes, slow-subscriber nonblocking Registry and Close joining all writers.

Define the test fixtures explicitly:

```go
type registryTestControl struct {
    net.Conn
    peer net.Conn
}

func newRegistryTestControl(t *testing.T) *registryTestControl {
    t.Helper()
    serverSide, clientSide := net.Pipe()
    t.Cleanup(func() { _ = serverSide.Close(); _ = clientSide.Close() })
    return &registryTestControl{Conn: serverSide, peer: clientSide}
}

func testSharedRegistration(t *testing.T, sessionID, clientID string) peerRegistration {
    t.Helper()
    control := newRegistryTestControl(t)
    return peerRegistration{
        sessionID: sessionID, clientID: clientID, displayName: clientID,
        control: control, version: peer.ControlProtocolVersion, share: true,
    }
}
```

```go
func readOneCompleteSnapshot(t *testing.T, control *registryTestControl) peer.PeerSnapshot {
    t.Helper()
    var result peer.PeerSnapshot
    for {
        var chunk peer.PeerSnapshot
        if err := peer.ReadControlMessage(control.peer, &chunk); err != nil {
            t.Fatal(err)
        }
        result.Addresses = append(result.Addresses, chunk.Addresses...)
        result.Revision = chunk.Revision
        if chunk.Complete {
            return result
        }
    }
}
```

The core test is:

```go
func TestRegistryBroadcastsFullSnapshotOnPeerChanges(t *testing.T) {
    registry := newPeerRegistry(context.Background(), newTestPool(t))
    first := newRegistryTestControl(t)
    second := newRegistryTestControl(t)
    if err := registry.Subscribe("session-1", "client-1", "first", first); err != nil {
        t.Fatal(err)
    }
    if err := registry.Subscribe("session-2", "client-2", "second", second); err != nil {
        t.Fatal(err)
    }
    response, err := registry.Register(testSharedRegistration("session-3", "client-3"))
    if err != nil || response.VirtualAddress == "" {
        t.Fatalf("Register = %#v, %v", response, err)
    }
    for _, control := range []net.Conn{first, second} {
        snapshot := readOneCompleteSnapshot(t, control)
        if len(snapshot.Addresses) != 1 || snapshot.Addresses[0] != response.VirtualAddress {
            t.Fatalf("snapshot = %#v", snapshot)
        }
    }
}
```

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/server -run 'TestRegistry.*Snapshot|TestRegistrySubscribe|TestPeerSessionShare' -count=1`
Expected: compile failure for Subscribe and missing broadcast behavior.

- [ ] **Step 3: Implement Registry subscription ownership**

Add event-loop-owned maps for subscriptions and shared records. `Subscribe` validates client identity, rejects duplicate active clientID/control stream, creates one snapshotWriter and offers `CurrentSnapshot` before returning. A subscription-only client has no address and no ReverseHost registration.

On shared registration/unregister, increment the revision once, build a sorted address list and call `Offer` on every other active subscriber. Do not increment for subscription-only join/leave. Offering is nonblocking and slow clients cannot delay the event loop.

Unregister removes the shared record and/or subscriber, closes its writer/control, releases any address, and preserves the existing `NextRevocation` relay cleanup. A separate tracked watcher observes each writer's actor completion and asynchronously sends exact-entry revocation on write error/panic, then broadcasts the new full snapshot. Stale watcher events use exact entry identity. Close rejects new work, closes all writers, joins them and retains cleanup errors.

- [ ] **Step 4: Wire share-aware PeerSession control**

Copy the original request version and `share` into `peerRegistration`. For `share=false`, call Subscribe and return success with an empty virtual address. For `share=true`, register and subscribe as one event-loop operation so no peer update is missed between them. A second control stream returns `invalid_request`.

- [ ] **Step 5: Verify GREEN and commit**

Run: `go test -race ./pkg/server -count=10`
Expected: PASS with snapshots, revocation and existing relay tests.

```bash
git add pkg/server/registry.go pkg/server/registry_test.go pkg/server/session.go pkg/server/session_test.go
git commit -m "feat: broadcast online peer snapshots" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 4: Platform Host-Route Add/Delete

**Files:**
- Create: `pkg/tun/hostroute.go`
- Create: `pkg/tun/hostroute_linux.go`
- Create: `pkg/tun/hostroute_darwin.go`
- Create: `pkg/tun/hostroute_bsd.go`
- Create: `pkg/tun/hostroute_windows.go`
- Create: `pkg/tun/hostroute_test.go`

**Interfaces:**
- Produces: `AddPeerHostRoute(deviceName string, address net.IP) (installed bool, err error)` and `DeletePeerHostRoute(deviceName string, address net.IP) error`. Existing foreign routes return `installed=false, err=nil` and are never adopted.
- Produces: test seams `runHostRouteCommand` on command-based platforms and `deleteWindowsPeerRoute` on Windows.

- [ ] **Step 1: Write failing validation and command tests**

Reject nil/non-IPv4 addresses and empty device names. Verify exact commands and that deleting a missing route is a no-op when the command reports absence:

- Linux add: `ip route add 198.18.0.2/32 dev tun0` (never `replace`; an existing route returns installed=false)
- Linux delete: `ip route del 198.18.0.2/32 dev tun0`
- Darwin add: `route -n add -host 198.18.0.2 -interface tun0`
- Darwin delete: `route -n delete -host 198.18.0.2 -interface tun0`
- BSD uses the same host-route form with its existing command conventions.
- Windows uses `AddRoute`/`DeleteRoute` with the `/32` prefix and zero next hop.

```go
func TestDeletePeerHostRouteUsesExactHost(t *testing.T) {
    old := runHostRouteCommand
    t.Cleanup(func() { runHostRouteCommand = old })
    var got []string
    runHostRouteCommand = func(name string, args ...string) error {
        got = append([]string{name}, args...)
        return nil
    }
    if err := DeletePeerHostRoute("tun0", net.ParseIP("198.18.0.2")); err != nil {
        t.Fatal(err)
    }
    if got[0] != "ip" || strings.Join(got[1:], " ") != "route del 198.18.0.2/32 dev tun0" {
        t.Fatalf("command = %v", got)
    }
}
```

Run the command-specific assertion only for the current platform; test other platforms through cross-compilation and shared argument builders.

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/tun -run 'Test.*PeerHostRoute' -count=1`
Expected: compile failure because the functions are undefined.

- [ ] **Step 3: Implement validated platform operations**

The shared wrapper validates IPv4 and device name and computes `address/32`. `AddPeerHostRoute` returns `(installed bool, err error)`. Linux uses non-destructive `ip route add` and `ip route del`. Darwin/BSD use `route add`/`route delete`; a genuine existing-route failure returns `installed=false, nil`, and a missing route delete returns nil. Windows uses `winipcfg.LUIDFromIndex`, `AddRoute` and `DeleteRoute`; `ERROR_OBJECT_ALREADY_EXISTS` returns `installed=false, nil`, while `ERROR_NOT_FOUND` and `ERROR_FILE_NOT_FOUND` make deletion a no-op. Existing foreign routes are never adopted, overwritten or deleted.

Every error wraps the operation, device and host address. `runHostRouteCommand` is a shared injectable variable whose default uses `exec.CommandContext` with a 10-second timeout, one-second WaitDelay and at most 4096 bytes of diagnostic stderr, so tests compile on every platform and child processes cannot block indefinitely. No command starts a persistent process or goroutine.

- [ ] **Step 4: Verify GREEN, cross-build and commit**

Run:
```bash
go test -race ./pkg/tun -count=10
GOOS=windows GOARCH=amd64 go test ./pkg/tun -run '^$'
GOOS=linux GOARCH=amd64 go test ./pkg/tun -run '^$'
GOOS=freebsd GOARCH=amd64 go test ./pkg/tun -run '^$'
```
Expected: PASS/compile success.

```bash
git add pkg/tun/hostroute*
git commit -m "feat: add exact peer host-route operations" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 5: PeerRouteManager Reconciliation and Retry

**Files:**
- Create: `pkg/peer/routes.go`
- Create: `pkg/peer/routes_test.go`

**Interfaces:**
- Produces: `newPeerRouteManager(device string) *PeerRouteManager`, `SetOwnAddress(address string)`, `Reconcile(addresses []string) error`, `Close() error`.
- Produces: injectable `addPeerHostRoute`/`deletePeerHostRoute` variables defaulting to the Task 4 tun functions.

- [ ] **Step 1: Write failing route-manager tests**

Cover add-only-new, delete-only-removed, no duplicate add, exclude own address, empty snapshot, never delete non-owned routes, add failure not becoming owned, delete failure retry, new snapshot replacing retry and Close aggregating cleanup errors.

Define the recorder fixture with synchronized slices and inject the package seams:

```go
type routeRecorder struct {
    mu      sync.Mutex
    added   []string
    deleted []string
}

func newTestRouteManager(t *testing.T, device string) (*PeerRouteManager, *routeRecorder) {
    t.Helper()
    recorder := &routeRecorder{}
    oldAdd, oldDelete := addPeerHostRoute, deletePeerHostRoute
    addPeerHostRoute = func(_ string, address net.IP) error {
        recorder.mu.Lock()
        recorder.added = append(recorder.added, address.String())
        recorder.mu.Unlock()
        return nil
    }
    deletePeerHostRoute = func(_ string, address net.IP) error {
        recorder.mu.Lock()
        recorder.deleted = append(recorder.deleted, address.String())
        recorder.mu.Unlock()
        return nil
    }
    manager := newPeerRouteManager(device)
    t.Cleanup(func() {
        _ = manager.Close()
        addPeerHostRoute, deletePeerHostRoute = oldAdd, oldDelete
    })
    return manager, recorder
}
```


Then add:

```go
func TestRouteManagerAddsAndDeletesOnlyOwnedPeers(t *testing.T) {
    manager, recorder := newTestRouteManager(t, "tun0")
    if err := manager.Reconcile([]string{"198.18.0.2", "198.18.0.3"}); err != nil {
        t.Fatal(err)
    }
    if err := manager.Reconcile([]string{"198.18.0.2"}); err != nil {
        t.Fatal(err)
    }
    if err := manager.Reconcile([]string{"198.18.0.2"}); err != nil {
        t.Fatal(err)
    }
    if got := recorder.added; len(got) != 2 {
        t.Fatalf("Add calls = %v, want exactly two", got)
    }
    if got := recorder.deleted; len(got) != 1 || got[0] != "198.18.0.3" {
        t.Fatalf("Delete calls = %v", got)
    }
    if err := manager.Close(); err != nil {
        t.Fatal(err)
    }
}
```

Add a deterministic retry test using an actor/timer test seam rather than sleeping through the full production backoff.

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/peer -run TestRouteManager -count=1`
Expected: compile failure for PeerRouteManager.

- [ ] **Step 3: Implement actor-owned route reconciliation**

Keep `owned`, latest desired set and retry state in the actor event loop. `SetOwnAddress` stores the currently registered address and Reconcile always excludes it. Reconcile validates the full set, computes differences, adds new routes before deleting removed routes, and updates owned only after each successful operation. `Close` cancels pending retry, deletes every owned route, joins all errors and waits for the actor.

Use a `lifecycle.Actor`-owned event loop and timer with delays 1, 2, 4, 8, 16 and 30 seconds, then 30 seconds repeatedly. Add/delete panics become terminal `lifecycle.PanicError` results and release pending Reconcile/Close callers. New snapshots cancel and replace the timer. On subscription interruption, Reconcile with an empty set so all owned routes are deleted. Only routes for which Add returned installed=true are ever owned or deleted; installed=false produces a degraded existing-route error.

- [ ] **Step 4: Verify GREEN and commit**

Run: `go test -race ./pkg/peer -run TestRouteManager -count=20`
Expected: PASS with no timer or worker leaks.

```bash
git add pkg/peer/routes.go pkg/peer/routes_test.go
git commit -m "feat: reconcile exact peer host routes" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 6: Client Subscription, CLI and Android Migration

**Files:**
- Modify: `pkg/peer/client.go`
- Modify: `pkg/peer/client_test.go`
- Modify: `pkg/client/client.go`
- Modify: `pkg/client/client_peer_test.go`
- Modify: `pkg/config/client.go`
- Modify: `pkg/config/config_test.go`
- Modify: `cmd/sship/cmds/client.go`
- Modify: `pkg/mobile/mobile.go`
- Modify: `pkg/mobile/mobile_test.go`
- Modify: `android/app/src/main/java/dev/sship/app/SshipVpnService.kt`
- Modify: `examples/client.yaml`

**Interfaces:**
- Adds `Options.RouteDevice string`; nonempty creates and owns a PeerRouteManager.
- Adds `RegisterRequest.Share` wiring and a snapshot reader on every successful control stream.
- Removes `ClientConfig.PeerAddressPool` and `--peer-address-pool`.

- [ ] **Step 1: Write failing client and migration tests**

Verify share=true starts ReverseHost and subscription, share=false subscribes without allocation/ReverseHost, snapshot chunks are applied only after complete, malformed/interrupted subscriptions clear routes, and Close joins the reader/route manager.

Add CLI tests proving both sharing modes return nonnil peer Options, false has an empty preferred address, RouteDevice is set once the TUN device is known, and no pool configuration or pool-route calls remain. Add mobile tests proving disabled sharing still creates a subscription with no reverse host.

- [ ] **Step 2: Verify RED**

Run: `go test ./pkg/peer ./pkg/client ./pkg/mobile -run 'TestPeer|TestRoute|TestClientConfig' -count=1`
Expected: compile failure for the new subscription/options behavior.

- [ ] **Step 3: Implement client snapshot reading and ownership**

Send `Share: options.Enabled` in the registration request. A successful share=false response is valid with an empty address. Start ReverseHost only when enabled; start the snapshot reader for every successful control stream.

The reader uses `ValidateSnapshotChunk`, accumulates until complete and calls RouteManager.Reconcile with a defensive copy. After a successful shared registration, call `SetOwnAddress(response.VirtualAddress)` before starting the reader; share=false leaves it empty. Nil RouteDevice discards valid snapshots. Reader error/EOF reconciles an empty set before returning a distinguished `ErrPeerSubscription`; Engine shuts down with that cause and the CLI/Android outer reconnect creates a fresh session. Intentional Close remains nil. Close closes the control stream, joins the reader and then closes RouteManager. Initial registration errors still leave the ordinary Engine Running state untouched.

- [ ] **Step 4: Remove client pool configuration and migrate callers**

Delete the client field, CLI flag, initial pool route in `buildTunConf`, `withPeerPoolRoute` and associated tests/examples. `peerOptionsForConfig` always returns Options for both sharing modes; false uses an empty preferred address and never persists or logs an assigned address. Set `RouteDevice` after the TUN device is known. Engine continues to own the resulting Runtime.

For gomobile, return peer Options even when PeerSharing is false. Android still supplies no RouteDevice and retains `0.0.0.0/0`. Existing peer-sharing UI and preferred-address reset remain unchanged.

- [ ] **Step 5: Verify GREEN and commit**

Run: `go test -race ./pkg/peer ./pkg/client ./pkg/config ./pkg/mobile ./cmd/sship/cmds -count=10`
Expected: PASS.

```bash
git add pkg/peer pkg/client pkg/config cmd/sship/cmds pkg/mobile android/app/src/main/java/dev/sship/app/SshipVpnService.kt examples/client.yaml
git commit -m "feat: subscribe clients to exact peer routes" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 7: Documentation and Frequent-Churn Verification

**Files:**
- Modify: `README.md`, `README_ZH.md`
- Modify: `docs/en/Architecture.md`, `docs/zh/Architecture.md`
- Modify: `e2e/peer-smoke.sh`

**Interfaces:**
- Verifies the full approved host-route behavior without new production API.

- [ ] **Step 1: Add failing frequent-churn smoke assertions**

Extend `peer-smoke.sh` to perform at least 20 A offline/online cycles while B remains connected. After each offline step, assert A's `/32` route is absent from B. After each online step, assert the `/32` route exists and the dynamic HTTP service is reachable. Assert no `198.18.0.0/16` route exists at any point and routes do not accumulate across cycles. Keep UDP, lease reuse, disabled-sharing and final process/socket cleanup checks.

Run once against the old pool-routing implementation and require the no-pool-route assertion to fail before final implementation verification.

- [ ] **Step 2: Update bilingual documentation**

Document server-driven full snapshots, exact `/32` routes, removal on offline, retry/degraded behavior, outbound-only subscription, removal of client pool configuration, Android full tunnel and custom PAC requirements. Update both architecture documents with SnapshotWriter and PeerRouteManager.

- [ ] **Step 3: Run all gates**

```bash
gofmt -w pkg/peer pkg/server pkg/tun pkg/client pkg/config pkg/mobile cmd/sship/cmds
go test -race ./... -count=1
go vet ./...
make test-e2e
make smoke-linux
make android
git diff --check
```

Expected: all executed gates PASS; Android prerequisite failures remain explicitly unverified if the toolchain is unavailable.

- [ ] **Step 4: Commit verification**

```bash
git add README.md README_ZH.md docs e2e/peer-smoke.sh
git commit -m "test: verify peer host routes during frequent churn" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```
