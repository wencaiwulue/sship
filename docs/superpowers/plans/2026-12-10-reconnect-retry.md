# Persistent Reconnect Retries Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** After an established tunnel is interrupted, the CLI and the Android app keep retrying transient connection failures until the connection is back or the user stops, while errors that cannot heal by themselves still stop at once.

**Architecture:** The CLI's `Connect` loop gains a retry loop around the reconnect attempt, driven by a pure classifier that mirrors the Android `isRetriable` list; a test compares the two lists so they cannot drift. Android's `connectWithRetry` drops its attempt limit for reconnects only. One Docker scenario proves that the CLI survives a network outage and recovers in the same process.

**Tech Stack:** Go 1.26, Android Kotlin/coroutines, Bash Docker e2e scenarios.

## Global Constraints

- 只针对连接中断后的重连阶段。首次连接的行为不变：命令行首次连接失败仍然立即退出；Android 首次连接仍然最多尝试 5 次。
- 每次重连之前的等待时间依次为 1、2、4、8、16 秒，之后保持 16 秒。连接成功后再次中断时，间隔重新从 1 秒开始。
- 临时性故障一直重试：命令行直到用户按 Ctrl-C，Android 直到用户点“断开”。停止时立即退出等待，不再发起新的连接。
- 不会自行恢复的错误立即停止并报告原因。分类与 Android 现有的 `isRetriable` 相同，不改变哪些错误属于这一类。
- 命令行每次重连失败并准备重试时，日志输出一条警告：`reconnect attempt failed; retrying in <等待时间>: <失败原因>`。
- Android 重连期间显示“正在重连（第 N 次）”。
- 遵守 `AGENTS.md`：每个资源有唯一所有者，`Close` 同步且幂等，未执行的检查必须标记为未验证。
- 本机没有 Android 工具链；Android 的构建和单元测试以 CI 为准。

---

### Task 1: CLI classification of connection failures

**Files:**
- Create: `pkg/client/reconnect.go`
- Test: `pkg/client/reconnect_test.go` (create)

**Interfaces:**
- Consumes: `ssh.ErrSSHConnect` from `pkg/ssh` (every failure to dial or handshake with the SSH server wraps it).
- Produces (used by Task 2):
  - `var permanentConnectMarkers []string`
  - `var connectAuthMarkers = []string{"unable to authenticate", "authentication failed"}`
  - `var connectHandshakeAuthMarkers = []string{"password", "publickey"}`
  - `const connectHandshakeMarker = "ssh: handshake"`
  - `func isConnectAuthFailure(message string) bool`
  - `func retriableConnectFailure(err error) bool`
  - `const androidServiceSource = "../../android/app/src/main/java/dev/sship/app/SshipVpnService.kt"`

- [ ] **Step 1: Write the failing tests**

Create `pkg/client/reconnect_test.go`:

```go
package client

import (
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/wencaiwulue/sship/pkg/ssh"
)

// dialError builds the error a session returns when it cannot reach the
// server, the way pkg/ssh and the engine wrap it.
func dialError(message string) error {
	return fmt.Errorf("ssh dial: dial SSH sshd:22: %w: %w", errors.New(message), ssh.ErrSSHConnect)
}

func TestRetriableConnectFailure(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		// Transient: nothing the user can fix by editing anything.
		{"dns server failing", dialError("dial tcp: lookup sshd on 127.0.0.11:53: server misbehaving"), true},
		{"dial timeout", dialError("dial tcp 203.0.113.10:22: i/o timeout"), true},
		{"network unreachable", dialError("dial tcp 203.0.113.10:22: connect: network is unreachable"), true},
		{"handshake interrupted", fmt.Errorf("ssh dial: %w", ssh.ErrSSHConnect), true},
		// Permanent: the same list Android uses.
		{"connection refused", dialError("dial tcp 203.0.113.10:22: connect: connection refused"), false},
		{"no such host", dialError("dial tcp: lookup ssh.example.com: no such host"), false},
		{"host key changed", dialError("ssh: handshake failed: host key changed for sshd:22"), false},
		{"password rejected", dialError("ssh: handshake failed: unable to authenticate, attempted methods [none password], no supported methods remain"), false},
		{"key rejected", fmt.Errorf("ssh dial: %w: %w", errors.New("ssh: handshake failed: publickey"), ssh.ErrSSHConnect), false},
		{"invalid mode", errors.New(`invalid mode "bogus"`), false},
		{"key file missing", errors.New("cannot read SSH key file"), false},
		{"tun unavailable", errors.New("create tun device: operation not permitted"), false},
		{"install failed", errors.New("install server: download release: 404"), false},
		{"nil", nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := retriableConnectFailure(c.err); got != c.want {
				t.Fatalf("retriableConnectFailure(%v) = %v, want %v", c.err, got, c.want)
			}
		})
	}
}

// quotedLiterals returns every string literal inside text.
func quotedLiterals(text string) []string {
	matches := regexp.MustCompile(`"([^"\n]*)"`).FindAllStringSubmatch(text, -1)
	literals := make([]string, 0, len(matches))
	for _, match := range matches {
		literals = append(literals, match[1])
	}
	sort.Strings(literals)
	return literals
}

// The CLI and Android must classify the same failures as permanent. Android
// keeps its own list because its unit tests cannot call Go; this test reads
// both sources and fails when a marker is added or removed on one side only.
func TestPermanentConnectMarkersMatchAndroid(t *testing.T) {
	source, err := os.ReadFile(androidServiceSource)
	if err != nil {
		t.Fatalf("read the Android service: %v", err)
	}
	kotlin := string(source)

	permanent := regexp.MustCompile(`(?s)permanentMarkers = listOf\((.*?)\)`).FindStringSubmatch(kotlin)
	if permanent == nil {
		t.Fatal("permanentMarkers list not found in the Android service")
	}
	want := quotedLiterals(permanent[1])
	if got := quotedLiterals(strings.Join(permanentConnectMarkers, "\n")); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("CLI permanent markers %v differ from Android %v", got, want)
	}

	auth := regexp.MustCompile(`(?s)fun isAuthFailure\(msg: String\): Boolean =(.*?)\n\n`).FindStringSubmatch(kotlin)
	if auth == nil {
		t.Fatal("isAuthFailure not found in the Android service")
	}
	wantAuth := quotedLiterals(auth[1])
	gotAuth := quotedLiterals(strings.Join(append(append([]string{}, connectAuthMarkers...), connectHandshakeAuthMarkers...), "\n") + "\n" + connectHandshakeMarker)
	if fmt.Sprint(gotAuth) != fmt.Sprint(wantAuth) {
		t.Fatalf("CLI authentication markers %v differ from Android %v", gotAuth, wantAuth)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./pkg/client -run 'TestRetriableConnectFailure|TestPermanentConnectMarkersMatchAndroid' -count=1`
Expected: FAIL to build (`undefined: retriableConnectFailure`, `undefined: permanentConnectMarkers`).

- [ ] **Step 3: Implement the classifier**

Create `pkg/client/reconnect.go`:

```go
package client

import (
	"errors"
	"strings"

	"github.com/wencaiwulue/sship/pkg/ssh"
)

// androidServiceSource is the Kotlin file that holds the Android copy of the
// connection failure classification. A test compares the two lists.
const androidServiceSource = "../../android/app/src/main/java/dev/sship/app/SshipVpnService.kt"

// permanentConnectMarkers are message fragments of connection failures that
// do not heal by retrying: the server is not running, an address or a local
// file is wrong, the server's DNS is unusable. The list is the same as the
// one in the Android service; keep the two in step.
var permanentConnectMarkers = []string{
	"connect: connection refused",
	"ssh config invalid",
	"cannot resolve SSH key file path",
	"cannot read SSH key file",
	"cannot parse SSH key file",
	"parse PAC ",
	"invalid mode ",
	"remote DNS is loopback-only",
	"host key changed",
	"no such host",
	"missing port in address",
	"too many colons in address",
}

// Authentication failures reported without the handshake wording.
var connectAuthMarkers = []string{"unable to authenticate", "authentication failed"}

// An SSH handshake failure that mentions one of these is an authentication
// failure as well.
var connectHandshakeAuthMarkers = []string{"password", "publickey"}

const connectHandshakeMarker = "ssh: handshake"

// isConnectAuthFailure reports a rejected password or key. It matches the
// same messages as the Android service.
func isConnectAuthFailure(message string) bool {
	message = strings.ToLower(message)
	for _, marker := range connectAuthMarkers {
		if strings.Contains(message, marker) {
			return true
		}
	}
	if !strings.Contains(message, connectHandshakeMarker) {
		return false
	}
	for _, marker := range connectHandshakeAuthMarkers {
		if strings.Contains(message, marker) {
			return true
		}
	}
	return false
}

// retriableConnectFailure reports whether a failed attempt to open a session
// may succeed if it is tried again later. Only a failure to reach the SSH
// server can heal by itself, and only when it is not one of the permanent
// failures: a rejected login, a server that is not running, a wrong address
// or a local configuration error. Every other session error, such as a tunnel
// device that cannot be created or a failed server installation, is final.
func retriableConnectFailure(err error) bool {
	if err == nil || !errors.Is(err, ssh.ErrSSHConnect) {
		return false
	}
	message := err.Error()
	if isConnectAuthFailure(message) {
		return false
	}
	for _, marker := range permanentConnectMarkers {
		if strings.Contains(strings.ToLower(message), strings.ToLower(marker)) {
			return false
		}
	}
	return true
}
```

- [ ] **Step 4: Run the tests**

Run: `gofmt -l pkg/client; go vet ./pkg/client && go test ./pkg/client -run 'TestRetriableConnectFailure|TestPermanentConnectMarkersMatchAndroid' -count=1`
Expected: PASS.

If the drift test fails, compare the two lists: either a literal in the plan differs from the Kotlin file (fix the Go list to match Kotlin, because the classification must not change) or the regular expression does not match the Kotlin formatting (fix the expression). Say which in the report.

- [ ] **Step 5: Commit**

```bash
git add pkg/client/reconnect.go pkg/client/reconnect_test.go
git commit -m "feat(client): classify connection failures like the Android app"
```

---

### Task 2: The CLI keeps retrying transient reconnect failures

**Files:**
- Modify: `pkg/client/client.go` (the variables `runClientSession` and `peerSubscriptionReconnectDelay`, and `Connect`)
- Modify: `pkg/client/client_peer_test.go`, `pkg/client/connectivity_test.go` (they set `peerSubscriptionReconnectDelay`)
- Test: `pkg/client/reconnect_test.go`

**Interfaces:**
- Consumes: `retriableConnectFailure` from Task 1; the existing `connectivityState`, `errConnectivityReconnect` and `runClientSession` seam.
- Produces:
  - `var reconnectBaseDelay = time.Second`, `var reconnectMaxDelay = 16 * time.Second`
  - `var reconnectWait = func(ctx context.Context, d time.Duration) error` (waits for `d` or until `ctx` ends; returns `ctx.Err()` in the latter case)
  - `func reconnectable(err error) bool`, `func logReconnectCause(err error)`

- [ ] **Step 1: Write the failing loop tests**

Append to `pkg/client/reconnect_test.go`. Add `"context"` and `"time"` to its imports, and import `"github.com/wencaiwulue/sship/pkg/config"` and `"github.com/wencaiwulue/sship/pkg/engine"`.

```go
// shortenReconnectDelays makes the retry loop fast and records every wait.
func shortenReconnectDelays(t *testing.T) *[]time.Duration {
	t.Helper()
	oldBase, oldMax, oldWait := reconnectBaseDelay, reconnectMaxDelay, reconnectWait
	reconnectBaseDelay, reconnectMaxDelay = time.Millisecond, 4*time.Millisecond
	waits := &[]time.Duration{}
	reconnectWait = func(ctx context.Context, d time.Duration) error {
		*waits = append(*waits, d)
		return ctx.Err()
	}
	t.Cleanup(func() {
		reconnectBaseDelay, reconnectMaxDelay, reconnectWait = oldBase, oldMax, oldWait
	})
	return waits
}

// sessionScript returns a session function that returns the scripted results
// in order and counts the sessions. The last result repeats.
func sessionScript(results ...error) (func(context.Context, *config.ClientConfig, *connectivityState) error, *int) {
	sessions := 0
	return func(_ context.Context, _ *config.ClientConfig, _ *connectivityState) error {
		result := results[len(results)-1]
		if sessions < len(results) {
			result = results[sessions]
		}
		sessions++
		return result
	}, &sessions
}

func installSessionScript(t *testing.T, results ...error) *int {
	t.Helper()
	oldRun := runClientSession
	run, sessions := sessionScript(results...)
	runClientSession = run
	t.Cleanup(func() { runClientSession = oldRun })
	return sessions
}

// The waits before successive reconnect attempts double up to the maximum.
func TestConnectRetriesTransientFailuresUntilConnected(t *testing.T) {
	waits := shortenReconnectDelays(t)
	transient := dialError("dial tcp: lookup sshd on 127.0.0.11:53: server misbehaving")
	sessions := installSessionScript(t, engine.ErrTunnelClosed, transient, transient, transient, transient, transient, transient, nil)

	if err := Connect(context.Background(), &config.ClientConfig{}); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	if *sessions != 8 {
		t.Fatalf("sessions = %d, want 8", *sessions)
	}
	want := []time.Duration{time.Millisecond, 2 * time.Millisecond, 4 * time.Millisecond, 4 * time.Millisecond, 4 * time.Millisecond, 4 * time.Millisecond, 4 * time.Millisecond}
	if fmt.Sprint(*waits) != fmt.Sprint(want) {
		t.Fatalf("waits = %v, want %v", *waits, want)
	}
}

// An error that cannot heal ends the loop at once with that error.
func TestConnectStopsOnPermanentReconnectFailure(t *testing.T) {
	shortenReconnectDelays(t)
	permanent := dialError("dial tcp 203.0.113.10:22: connect: connection refused")
	sessions := installSessionScript(t, engine.ErrTunnelClosed, permanent, nil)

	err := Connect(context.Background(), &config.ClientConfig{})
	if !errors.Is(err, permanent) {
		t.Fatalf("Connect = %v, want the permanent error", err)
	}
	if *sessions != 2 {
		t.Fatalf("sessions = %d, want 2: the permanent failure must not be retried", *sessions)
	}
}

// A session that ran and was interrupted again is a new outage: the waits
// start over from the base delay.
func TestConnectRestartsDelaysAfterARunningSession(t *testing.T) {
	waits := shortenReconnectDelays(t)
	transient := dialError("dial tcp 203.0.113.10:22: i/o timeout")
	installSessionScript(t, engine.ErrTunnelClosed, transient, transient, engine.ErrTunnelClosed, transient, nil)

	if err := Connect(context.Background(), &config.ClientConfig{}); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	want := []time.Duration{time.Millisecond, 2 * time.Millisecond, time.Millisecond, 2 * time.Millisecond}
	if fmt.Sprint(*waits) != fmt.Sprint(want) {
		t.Fatalf("waits = %v, want %v", *waits, want)
	}
}

// Ctrl-C during a wait ends Connect without another attempt.
func TestConnectCancelDuringReconnectWait(t *testing.T) {
	shortenReconnectDelays(t)
	transient := dialError("dial tcp 203.0.113.10:22: i/o timeout")
	sessions := installSessionScript(t, engine.ErrTunnelClosed, transient, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	reconnectWait = func(context.Context, time.Duration) error {
		cancel()
		return ctx.Err()
	}

	if err := Connect(ctx, &config.ClientConfig{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Connect = %v, want context.Canceled", err)
	}
	if *sessions != 1 {
		t.Fatalf("sessions = %d, want 1: no session may start after the cancel", *sessions)
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./pkg/client -run 'TestConnectRetriesTransient|TestConnectStopsOnPermanent|TestConnectRestartsDelays|TestConnectCancelDuring' -count=1`
Expected: FAIL to build (`undefined: reconnectBaseDelay`, `undefined: reconnectWait`).

- [ ] **Step 3: Rename the delay variable**

In `pkg/client`, rename every occurrence of `peerSubscriptionReconnectDelay` to `reconnectBaseDelay` (in `client.go`, `client_peer_test.go` and `connectivity_test.go`). Run this and check that nothing else changes:

```bash
grep -rl 'peerSubscriptionReconnectDelay' pkg/client | xargs sed -i '' 's/peerSubscriptionReconnectDelay/reconnectBaseDelay/g'
grep -rn 'peerSubscriptionReconnectDelay' pkg/client
```

Expected: the second command prints nothing. On Linux use `sed -i` without the empty argument.

- [ ] **Step 4: Implement the retry loop**

In `pkg/client/client.go`, replace the variable block and the `Connect` function with:

```go
var (
	runClientSession = connectSession
	// reconnectBaseDelay is the wait before the first reconnect attempt.
	reconnectBaseDelay = time.Second
	// reconnectMaxDelay caps the wait between further attempts.
	reconnectMaxDelay = 16 * time.Second
	// reconnectWait waits for d or until ctx ends. A test seam.
	reconnectWait = func(ctx context.Context, d time.Duration) error {
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return nil
		}
	}
)

// reconnectable reports a session that ran and then ended because the tunnel,
// the peer subscription or the connectivity check was interrupted.
func reconnectable(err error) bool {
	return errors.Is(err, peer.ErrPeerSubscription) ||
		errors.Is(err, errConnectivityReconnect) ||
		errors.Is(err, engine.ErrTunnelClosed)
}

// logReconnectCause says why a new session is started.
func logReconnectCause(err error) {
	if errors.Is(err, peer.ErrPeerSubscription) {
		log.Warnf("peer subscription interrupted; reconnecting: %v", err)
	} else if !errors.Is(err, errConnectivityReconnect) {
		// The connectivity path already logged why it reconnects.
		log.Warnf("session interrupted; reconnecting: %v", err)
	}
}

// Connect runs CLI sessions until an error that cannot heal by retrying, or
// until the user stops it. Peer-subscription and established-transport
// interruptions get a fresh Engine, registration and full snapshot.
// A reconnect that fails for a transient reason, such as a network that is
// still down after sleep, is retried: the wait doubles from
// reconnectBaseDelay up to reconnectMaxDelay and starts over whenever a
// session runs again. Errors that cannot heal by themselves end Connect at
// once with that error. The first connection is not retried.
// A failed connectivity check also gets a fresh session, at most once per
// outage: connectivityState remembers whether this outage already reconnected.
func Connect(ctx context.Context, cfg *config.ClientConfig) error {
	connectivity := &connectivityState{}
	err := runClientSession(ctx, cfg, connectivity)
	if !reconnectable(err) {
		// A first connection, or a reconnect attempt, ended for good.
		return err
	}
	// The session ran and was interrupted: a new outage, so the waits start
	// from the base delay.
	delay := reconnectBaseDelay
	for {
		logReconnectCause(err)
		if waitErr := reconnectWait(ctx, delay); waitErr != nil {
			return waitErr
		}
		delay = min(delay*2, reconnectMaxDelay)
		err = runClientSession(ctx, cfg, connectivity)
		if reconnectable(err) {
			// This session ran too and was interrupted: a new outage, so the
			// waits start over.
			delay = reconnectBaseDelay
			continue
		}
		if !retriableConnectFailure(err) {
			return err
		}
		log.Warnf("reconnect attempt failed; retrying in %s: %v", delay, err)
	}
}
```

`min` on durations is the built-in minimum of Go 1.21 and later. `errors` and `log` are already imported in this file.

- [ ] **Step 5: Run the tests**

Run: `gofmt -l pkg/client; go vet ./pkg/client && go test -race ./pkg/client -count=3`
Expected: PASS, including the pre-existing peer and connectivity tests, which now use `reconnectBaseDelay`.

Run: `go test ./... -count=1`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add pkg/client/client.go pkg/client/client_peer_test.go pkg/client/connectivity_test.go pkg/client/reconnect_test.go
git commit -m "feat(client): keep retrying transient reconnect failures"
```

---

### Task 3: Android keeps retrying reconnects

**Files:**
- Modify: `android/app/src/main/java/dev/sship/app/SshipVpnService.kt` (`connectWithRetry`)
- Test: `android/app/src/test/java/dev/sship/app/SshipVpnServiceTest.kt`

**Interfaces:**
- Consumes: the existing `isRetriable`, `BASE_BACKOFF_MS`, `MAX_BACKOFF_MS`, `MAX_ATTEMPTS` and `connectWithRetry`.
- Produces: `internal fun shouldAttemptConnect(resumed: Boolean, attempt: Int): Boolean`, `internal fun nextConnectBackoff(currentBackoffMs: Long): Long`.

- [ ] **Step 1: Write the failing Kotlin tests**

Add to `android/app/src/test/java/dev/sship/app/SshipVpnServiceTest.kt`, below the test `the first connectivity failure reconnects and later failures only warn`:

```kotlin
    @Test
    fun `a reconnect has no attempt limit but a fresh connect keeps five attempts`() {
        assertTrue(shouldAttemptConnect(resumed = true, attempt = 1))
        assertTrue(shouldAttemptConnect(resumed = true, attempt = 5))
        assertTrue(shouldAttemptConnect(resumed = true, attempt = 500))
        assertTrue(shouldAttemptConnect(resumed = false, attempt = 5))
        assertFalse(shouldAttemptConnect(resumed = false, attempt = 6))
    }

    @Test
    fun `reconnect backoff doubles up to sixteen seconds`() {
        assertEquals(2_000L, nextConnectBackoff(1_000L))
        assertEquals(16_000L, nextConnectBackoff(8_000L))
        assertEquals(16_000L, nextConnectBackoff(16_000L))
    }
```

`assertEquals` with `Long` arguments uses `org.junit.Assert.assertEquals(long, long)`; the file already imports `assertEquals`.

The Kotlin tests cannot be run locally. Leave them for the Android workflow.

- [ ] **Step 2: Change the reconnect loop**

In `android/app/src/main/java/dev/sship/app/SshipVpnService.kt`, replace the comment and the loop condition of `connectWithRetry`. The new comment and the first lines:

```kotlin
    /**
     * The single reconnect loop. A fresh connect (`resumed = false`) tries
     * once immediately and then retries at most [MAX_ATTEMPTS] times in total.
     * After a drop (`resumed = true`) there is no attempt limit: every attempt
     * is preceded by the backoff delay and a Reconnecting state, for as long
     * as the failure may heal by itself, until the user disconnects.
     * Authentication, consent, refused connections, and permanent
     * configuration failures break out immediately — they do not self-heal.
     */
    private suspend fun connectWithRetry(p: Profile, generation: Long, resumed: Boolean) {
        var attempt = 1
        var backoffMs = BASE_BACKOFF_MS
        var immediate = !resumed
        var last: Exception? = null
        while (shouldAttemptConnect(resumed, attempt)) {
```

In the same function, replace:

```kotlin
                backoffMs = minOf(backoffMs * 2, MAX_BACKOFF_MS)
```

with:

```kotlin
                backoffMs = nextConnectBackoff(backoffMs)
```

The lines that report the failure after the loop stay as they are: a reconnect loop only leaves the loop on an error that is not retriable, so the reported reason is that error. A fresh connect still reports `reconnect failed after $MAX_ATTEMPTS attempts`.

Add below `isRetriable`:

```kotlin
    /**
     * Whether another connection attempt may follow. A fresh connect is
     * bounded by [MAX_ATTEMPTS]; a reconnect after an established session is
     * not, because a network that is still down after sleep must be retried
     * until it is back or the user disconnects.
     */
    internal fun shouldAttemptConnect(resumed: Boolean, attempt: Int): Boolean =
        resumed || attempt <= MAX_ATTEMPTS

    /** The wait before the next attempt: double the last one, at most [MAX_BACKOFF_MS]. */
    internal fun nextConnectBackoff(currentBackoffMs: Long): Long =
        minOf(currentBackoffMs * 2, MAX_BACKOFF_MS)
```

- [ ] **Step 3: Run the Go gates and note what CI must cover**

Run: `go vet ./... && go test ./... -count=1`
Expected: PASS (no Go code changed in this task; this confirms the tree still builds).

Do not claim the Kotlin change as verified. Record in the task report that the Android workflow of the pull request compiles it and runs the unit tests.

- [ ] **Step 4: Commit**

```bash
git add android/app/src/main/java/dev/sship/app/SshipVpnService.kt android/app/src/test/java/dev/sship/app/SshipVpnServiceTest.kt
git commit -m "feat(android): keep retrying reconnects until the user disconnects"
```

---

### Task 4: Docker e2e scenario and documentation

**Files:**
- Modify: `e2e/scenarios/failure-reconnect.sh` (`SCENARIOS` and a new scenario)
- Modify: `README.md`, `README_ZH.md`

**Interfaces:**
- Consumes: the CLI log line `reconnect attempt failed; retrying in` from Task 2; the existing helpers `fault_network_disconnect`, `fault_network_reconnect`, `fault_network_connected` in `e2e/lib/faults.sh` and `wait_log_count`, `wait_http`, `assert_client_pid` in `e2e/scenarios/failure-reconnect.sh`.

- [ ] **Step 1: Add the scenario**

In `e2e/scenarios/failure-reconnect.sh`, add `"reconnect_persists"` to the `SCENARIOS=(...)` array on line 7, and add this function below `scenario_network_disconnect`:

```bash
# The path to the server disappears after the tunnel is up. Every reconnect
# attempt times out; the client keeps retrying instead of exiting, and
# recovers in the same process once the path is back.
scenario_reconnect_persists() {
    compose_up sshd httpbin client || return $?
    start_client client ipv4 --ssh-addr 172.28.1.2:22 --extra-cidr 172.28.2.0/24 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?
    local pid
    pid=$(client_pid client) || return $?

    fault_network_disconnect sshd tunnelnet 172.28.1.2 || return $?
    # Two failed attempts prove the loop goes on past a single failure.
    wait_log_count client 'reconnect attempt failed; retrying in' 2 240 || return $?
    assert_client_pid client "$pid" || return $?

    fault_network_reconnect sshd tunnelnet || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' 60 || return $?
    assert_client_pid client "$pid" || return $?
    fault_network_connected sshd tunnelnet 172.28.1.2 || return $?
    stop_client client || return $?
    printf 'reconnect_persists: the client retried through a network outage and recovered in the same process\n'
}
```

- [ ] **Step 2: Run the scenario groups**

Run: `make build-e2e && python3 e2e/lib/timeout.py 900 ./e2e/run-scenarios.sh failure-reconnect`
Expected: every scenario PASS, including `reconnect_persists`.

If a scenario fails with `Pool overlaps with other one on this address space`, remove containers and networks whose names start with `sship-` from an interrupted run and run the group again; say so in the report. If Docker cannot run, record the exact command and the reason instead of claiming a pass.

Run: `python3 e2e/lib/timeout.py 900 ./e2e/run-scenarios.sh lifecycle-cleanup`
Expected: PASS. Its `server_active_close` scenario is the one that used to fail intermittently when a single reconnect hit a transient DNS error.

- [ ] **Step 3: Document the behaviour**

In `README.md`, replace the paragraph under `### CLI failure behavior`:

```markdown
Invalid modes such as `--mode bogus` are rejected with an error; the client
does not silently fall back to global mode. If the tunnel dies, the CLI logs
`tunnel closed` and reconnects. When a reconnect fails for a transient reason,
for example because the network is still down after the computer woke from
sleep, the CLI keeps retrying: the wait doubles from 1 second to 16 seconds and
starts over whenever a connection is established again. Errors that cannot heal
by themselves, such as a rejected login, a wrong address or a server that is not
running, end the client at once with that error. Press Ctrl-C to stop retrying.
```

In `README_ZH.md`, replace the corresponding paragraph under `### CLI 故障行为`:

```markdown
无效的模式（如 `--mode bogus`）会直接报错，客户端不会悄悄回退到 global 模式。隧道断开时，CLI
记录 `tunnel closed` 并重连。如果重连因为临时性故障失败，例如电脑唤醒后网络尚未恢复，CLI 会一直
重试：等待时间从 1 秒开始逐次加倍，最长 16 秒；连接建立后再次断开时，等待时间重新从 1 秒开始。
无法自行恢复的错误，例如登录被拒绝、地址错误或服务器没有运行，会让客户端立即退出并报告原因。
按 Ctrl-C 可以停止重试。
```

In both files, in the Android section where reconnecting is described, add one sentence: on Android a reconnect is retried until it succeeds or the user taps Disconnect; only the first connection gives up after five attempts. Find the place by searching for `reconnect` in the Android section; if the section has no sentence about reconnecting, add the sentence at the end of the section that describes connecting.

- [ ] **Step 4: Run the full verification**

Run: `gofmt -l pkg cmd internal; go vet ./... && go test -race ./... -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add e2e/scenarios/failure-reconnect.sh README.md README_ZH.md
git commit -m "test(e2e): cover persistent reconnects; document the retry behaviour"
```
