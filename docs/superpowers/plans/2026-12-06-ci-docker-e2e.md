# Grouped Docker E2E Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Run a complete, diagnostic-rich Docker e2e scenario matrix on every pull request, covering protocol behavior, failures, lifecycle cleanup and peer tunneling.

**Architecture:** Add a reusable scenario runner with per-scenario timeout, result classification, artifacts and cleanup. Implement four scenario groups and execute them as parallel GitHub matrix jobs. Use an `e2e`-tagged test binary for controlled fault injection while leaving release binaries unchanged.

**Tech Stack:** Bash, Docker Compose, Python 3 result generation, Go 1.26.3, GitHub Actions, yamux/gVisor, Linux TUN, tc netem.

## Global Constraints

- Implement `docs/superpowers/specs/2026-12-06-ci-docker-e2e-design.md`; every PR runs all four groups: `protocol-network`, `failure-reconnect`, `lifecycle-cleanup`, `peer-tunneling`.
- Matrix groups run in parallel with `fail-fast: false`; a scenario failure does not prevent remaining scenarios in that group from running.
- Scenario status is exactly `PASS`, `FAIL`, `INFRA` or `TIMEOUT`; every failure makes the matrix job fail.
- Scenario timeout is 120 seconds, group hard timeout 15 minutes, GitHub job `timeout-minutes: 20`.
- Every scenario has logs, `result.json`, cleanup and failure diagnostics. Query failure must fail closed rather than looking like an empty route/process set.
- Use condition polling, not fixed long sleeps. No automatic whole-scenario rerun hides flaky behavior.
- Use `make build-e2e` with Go tag `e2e`; build `bin/sship-e2e` for `GOOS=linux` and the Docker daemon's `GOARCH`. `SSHIP_E2E_*` fault injection exists only in that binary, and ordinary builds must never overwrite it.
- Do not expose secrets or upload credentials/private keys. Do not modify the runner host network.
- Keep `make test-e2e` in the existing test job. Move the standalone Linux smoke job into the peer scenario group without losing any existing assertion.
- Alpine/go-httpbin use an explicit version and a digest resolved and recorded with `docker buildx imagetools inspect`; no `latest` dependency.
- Android remains outside Docker and must not be marked verified by these jobs.
- Record every unexecuted or infrastructure-blocked check explicitly; never report it as passing.
- Follow `AGENTS.md`, use TDD, and end commits with `Co-Authored-By: Kimi <noreply@moonshot.cn>`.

## File Structure

- `e2e/run-scenarios.sh`: group dispatcher, scenario continuation, timeout and final status.
- `e2e/lib/timeout.py`: portable process-group timeout used on macOS and Linux runners.
- `e2e/lib/scenario.sh`: result records, status classification and artifact layout.
- `e2e/lib/diagnostics.sh`: container/network/process/route/goroutine evidence and redaction.
- `e2e/lib/compose.sh`: isolated Compose project lifecycle and logs.
- `e2e/smoke-linux.sh`: optional prebuilt-binary reuse; normal smoke still builds `bin/sship`.
- `e2e/docker-compose.yml`, `e2e/smoke-compose.yml`: selectable binary mount, pinned images and additional test services.
- `e2e/docker-compose.ci.yml`, `e2e/smoke-compose.ci.yml`: CI-only buildx/GitHub Actions cache configuration.
- `e2e/scenarios/*.sh`: four concrete scenario groups.
- `e2e/runner_test.sh`: runner unit tests using fake scenarios.
- `pkg/*/testhooks_e2e.go`: narrowly scoped fault injection compiled only with tag `e2e`.
- `Makefile`: Linux/Docker-architecture `build-e2e` target with a dedicated output path.
- `.github/workflows/test.yml`: matrix, timeout, permissions, artifacts and smoke-job migration.

---

### Task 1: Scenario Runner, Results and Diagnostics

**Files:**
- Create: `e2e/run-scenarios.sh`
- Create: `e2e/lib/timeout.py`
- Create: `e2e/lib/scenario.sh`
- Create: `e2e/lib/diagnostics.sh`
- Create: `e2e/lib/compose.sh`
- Create: `e2e/scenarios/smoke.sh`
- Create: `e2e/runner_test.sh`
- Modify: `Makefile`
- Modify: `e2e/smoke-linux.sh`
- Modify: `e2e/docker-compose.yml`
- Modify: `e2e/smoke-compose.yml`

**Interfaces:**
- Scenario group files expose a Bash array `SCENARIOS` and one function `scenario_<name>` per entry. An optional `cleanup_<group>` function runs once per scenario with `E2E_CURRENT_RESULT_DIR` set, including after failure and timeout.
- A scenario returns 0 for PASS, 90 for INFRA, 124 from the timeout wrapper for TIMEOUT, and any other nonzero value for FAIL.
- Runner usage: `./e2e/run-scenarios.sh <group>`.
- `E2E_ARTIFACTS_ROOT` defaults to `e2e/artifacts`; each result directory is `$E2E_ARTIFACTS_ROOT/<group>/<scenario>`.
- `SSHIP_BINARY` is a repository-relative binary path used by both Compose files. The scenario runner defaults it to `bin/sship-e2e` and sets `SSHIP_USE_PREBUILT=1`; ordinary `make smoke-linux` defaults to `bin/sship` and retains its normal build.

- [ ] **Step 1: Write failing runner tests**

Create `e2e/scenarios/smoke.sh` as the fake group. Its `fail` case deliberately writes a known test-only secret so the test can prove that no artifact retains it:

```bash
SCENARIOS=("pass" "fail" "infra" "timeout" "after_failure")
scenario_pass() { printf 'pass ran\n'; }
scenario_fail() { printf 'password=runner-test-secret\n'; return 1; }
scenario_infra() { return 90; }
scenario_timeout() { sleep 2; }
scenario_after_failure() { printf 'after_failure ran\n'; }
cleanup_smoke() { printf 'cleaned\n' >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
```

Create `e2e/runner_test.sh` with this complete assertion driver. It proves all five scenarios execute, statuses are exact, the runner exits nonzero, the final scenario runs after a failure, cleanup is called for every scenario and artifacts are redacted:

```bash
#!/usr/bin/env bash
set -euo pipefail
root=$1
export E2E_ARTIFACTS_ROOT="$root/artifacts"
export E2E_SCENARIO_TIMEOUT=1
./e2e/run-scenarios.sh smoke >"$root/run.log" 2>&1 && {
    printf 'runner unexpectedly succeeded\n' >&2
    exit 1
}
python3 - "$root" <<'PY'
import json, pathlib, sys
root = pathlib.Path(sys.argv[1]) / "artifacts" / "smoke"
expected = {"pass": "PASS", "fail": "FAIL", "infra": "INFRA", "timeout": "TIMEOUT", "after_failure": "PASS"}
for name, want in expected.items():
    directory = root / name
    result = json.loads((directory / "result.json").read_text())
    assert result["status"] == want, (name, result)
    assert result["duration_ms"] >= 0
    assert (directory / "scenario.log").is_file()
    assert (directory / "cleanup.txt").read_text() == "cleaned\n"
assert "after_failure ran" in (root / "after_failure" / "scenario.log").read_text()
for path in root.rglob("*"):
    if path.is_file():
        assert b"runner-test-secret" not in path.read_bytes(), path
PY
```

- [ ] **Step 2: Verify RED**

Run: `bash -n e2e/runner_test.sh && ./e2e/runner_test.sh "$(mktemp -d)"`
Expected: FAIL because `run-scenarios.sh` and its libraries do not exist.

- [ ] **Step 3: Implement the runner and result format**

`run-scenarios.sh` uses Bash, validates the group, sources `e2e/scenarios/<group>.sh`, and iterates `SCENARIOS` without aborting on a scenario failure. It exports `SSHIP_BINARY="${SSHIP_BINARY:-bin/sship-e2e}"` and `SSHIP_USE_PREBUILT=1`, and sets `E2E_CURRENT_RESULT_DIR` for each scenario. Each scenario runs through `python3 e2e/lib/timeout.py <seconds> <command>` (tests override `E2E_SCENARIO_TIMEOUT`); this works on macOS without GNU timeout and on Ubuntu. `timeout.py` starts the command in its own process group and, on expiry, sends SIGQUIT to that group, allows two seconds for Go stack output, then sends SIGTERM followed by SIGKILL after another two seconds, and returns 124. Capture output in `scenario.log`; after any nonzero result, collect container/process diagnostics before Compose teardown. Always invoke `cleanup_<group>` when present and the Compose cleanup, join their errors without replacing the original failure status, and write `result.json`; a cleanup error changes an otherwise passing scenario to FAIL. After the loop, print one `<scenario> <status> <duration-ms>` line per result and return nonzero if any status is not PASS.

Use this result writer contract:

```bash
# write_result <directory> <name> <PASS|FAIL|INFRA|TIMEOUT> <duration-ms> <reason>
write_result() {
    directory=$1 name=$2 status=$3 duration=$4 reason=$5
    python3 - "$directory" "$name" "$status" "$duration" "$reason" <<'PY'
import json, pathlib, sys
p, name, status, duration, reason = sys.argv[1:]
path = pathlib.Path(p)
path.mkdir(parents=True, exist_ok=True)
(path / "result.json").write_text(json.dumps({
    "name": name, "status": status, "duration_ms": int(duration),
    "log": "scenario.log", "reason": reason,
}, indent=2) + "\n")
PY
}
```

`diagnostics.sh` collects `docker compose ps`, logs, networks, routes, DNS, `ss -lntup` and process state. For each live test PID, including clients inside containers, send SIGQUIT and save the stack before terminating. Redact values matching `password`, `keyfile`, `private_key` and known test secret values from every text artifact, including `scenario.log` and `result.json`; do not leave an unredacted raw copy in the upload directory. Never copy the user's home directory or real key files.

`compose.sh` gives each scenario a unique `COMPOSE_PROJECT_NAME`, passes it with `docker compose -p`, writes `docker.log`, and traps `down -v --remove-orphans`; the runner also invokes teardown after a killed scenario shell. Remove the fixed top-level `name: sship-smoke` from `smoke-compose.yml`; `smoke-linux.sh` exports `COMPOSE_PROJECT_NAME="${COMPOSE_PROJECT_NAME:-sship-smoke}"` so standalone behavior keeps its old project name while scenarios remain isolated. Wrap daemon checks and image pulls in at most three attempts with 2-second and 4-second backoff; classify daemon, registry, DNS and pull failures as INFRA (90), never as PASS or a product assertion failure. Add this target below the existing `DOCKER_GOARCH` declaration so the binary matches the Linux Docker daemon on both CI and Apple Silicon:

```make
.PHONY: build-e2e
build-e2e:
	@if [ -z "$(DOCKER_GOARCH)" ]; then \
		echo "error: docker daemon not reachable; needed for build-e2e" >&2; \
		exit 1; \
	fi
	CGO_ENABLED=0 GOOS=linux GOARCH=$(DOCKER_GOARCH) go build -tags=e2e -o $(OUTPUT_DIR)/sship-e2e ${FOLDER}
```

Change every sship bind mount in both Compose files to:

```yaml
- ../${SSHIP_BINARY:-bin/sship}:/usr/local/bin/sship:ro
```

In `e2e/smoke-linux.sh`, preserve the existing default build but skip it when the scenario runner supplies the already-built e2e binary:

```bash
SSHIP_BINARY=${SSHIP_BINARY:-bin/sship}
if [ "${SSHIP_USE_PREBUILT:-0}" != 1 ]; then
  CGO_ENABLED=0 GOOS=linux GOARCH="$GOARCH" go build -o "$SSHIP_BINARY" ./cmd/sship
fi
export SSHIP_BINARY
```

- [ ] **Step 4: Verify GREEN and commit**

Run: `make build-e2e && ./e2e/runner_test.sh "$(mktemp -d)"` and `bash -n e2e/run-scenarios.sh e2e/lib/*.sh e2e/scenarios/smoke.sh`
Expected: PASS; all five scenarios execute, result files classify correctly, cleanup runs five times, no artifact contains `runner-test-secret`, and `bin/sship-e2e` is a Linux binary for the Docker daemon architecture.

```bash
git add e2e/run-scenarios.sh e2e/lib e2e/scenarios/smoke.sh e2e/runner_test.sh Makefile e2e/smoke-linux.sh e2e/docker-compose.yml e2e/smoke-compose.yml
git commit -m "test: add diagnostic Docker scenario runner" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 2: Protocol and Network Scenario Group

**Files:**
- Create: `e2e/scenarios/protocol-network.sh`
- Create: `e2e/lib/network.sh`
- Modify: `e2e/docker-compose.yml`
- Modify: `e2e/smoke-compose.yml`
- Modify: `e2e/client/Dockerfile`

**Interfaces:**
- Uses the Task 1 runner and real client/server containers.
- Exposes `SCENARIOS=("tcp_udp" "pac" "ip_versions" "half_close_delay" "udp_idle_keepalive" "custom_dns_pac" "custom_peer_pool")` and corresponding functions.

- [ ] **Step 1: Write the scenarios with real assertions**

Encode these scenarios and assertions:
- `tcp_udp`: reuse the existing real SSH TCP/UDP e2e assertions and assert response bodies/datagram payloads.
- `pac`: serve a PAC file through a container HTTP service; prove DIRECT traffic stays local and PROXY traffic crosses the tunnel.
- `ip_versions`: enable IPv6 on a dedicated Compose network and prove IPv4-only, IPv6-only and dual behavior; a server without IPv6 must downgrade dual to IPv4 without blackholing.
- `half_close_delay`: use a local target that reads the request to EOF, delays 200ms, then responds; prove the complete delayed response survives.
- `udp_idle_keepalive`: verify zero-length datagrams keep the flow alive and an idle flow is reaped after the existing timeout.
- `custom_dns_pac`: use a custom DNS configuration and PAC URL; PAC URL failure must abort rather than silently using global mode.
- `custom_peer_pool`: configure server pool `10.42.0.0/24`, register two clients, prove dynamic TCP/UDP access and exact host routes without client pool configuration.

Each scenario uses bounded polling and a unique Compose project. The scenario list is executable test content, not a placeholder for future cases.

- [ ] **Step 2: Verify scenario wiring fails before implementation**

Run: `./e2e/run-scenarios.sh protocol-network`
Expected: FAIL because the reusable network helpers and scenario support do not exist yet.

- [ ] **Step 3: Implement reusable network helpers and scenarios**

`network.sh` provides `wait_tcp`, `wait_http`, `wait_udp`, `assert_routes`, `start_client`, `stop_client`, `start_loopback_http` and `start_loopback_udp`. Every helper checks command status explicitly and returns nonzero on query failure.

Add a PAC HTTP service to Compose, use IPv6-enabled dedicated networks for the IP-version cases, and add `socat`/BusyBox tools needed by targets. Pin Alpine and go-httpbin by version and the actual digest obtained with `docker buildx imagetools inspect`; record both in the Compose files.

- [ ] **Step 4: Verify the complete group**

Run: `make build-e2e && ./e2e/run-scenarios.sh protocol-network`
Expected: all seven scenarios PASS, artifacts exist and no containers/routes remain.

```bash
git add e2e/scenarios/protocol-network.sh e2e/lib/network.sh e2e/docker-compose.yml e2e/smoke-compose.yml e2e/client/Dockerfile
git commit -m "test: add protocol and network e2e scenarios" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 3: Failure and Reconnect Scenario Group

**Files:**
- Create: `e2e/scenarios/failure-reconnect.sh`
- Create: `e2e/lib/faults.sh`
- Create: `pkg/engine/testhooks_e2e.go`
- Create: `pkg/peer/testhooks_e2e.go`

**Interfaces:**
- Exposes `SCENARIOS=("bad_auth" "host_key_change" "auto_install" "sshd_restart" "network_disconnect" "netem_delay_loss" "control_interruption" "data_interruption" "peer_restart" "permanent_no_retry")`.
- Uses only the e2e-tagged binary for fault hooks.

- [ ] **Step 1: Write concrete failure scenarios and assertions**

- `bad_auth`: wrong password fails with an authentication error and no TUN is left.
- `host_key_change`: a changed key is rejected; TOFU/profile behavior remains correct.
- `auto_install`: with no listener, install from a local release HTTP server using a binary and valid checksums; a checksum mismatch is rejected.
- `sshd_restart`: stop/restart sshd and prove the existing retry policy restores traffic.
- `network_disconnect`: use Docker network disconnect/connect to force a tunnel drop and recovery.
- `netem_delay_loss`: apply bounded delay/loss via `tc netem`, then remove it and verify recovery.
- `control_interruption`: close only the peer control stream and prove a fresh registration/full snapshot restores access.
- `data_interruption`: close only an active TCP/UDP stream without destroying the whole session; a new flow succeeds.
- `peer_restart`: restart one peer and prove its preferred address and services recover.
- `permanent_no_retry`: invalid mode/config or host-key mismatch fails without the retry loop used for transient errors.

Use `faults.sh` for `docker network` and `tc` operations, checking every result and always restoring the original network state.

- [ ] **Step 2: Verify RED**

Run: `./e2e/run-scenarios.sh failure-reconnect`
Expected: FAIL because the fault helpers and e2e hooks are missing.

- [ ] **Step 3: Add narrow e2e-only fault hooks**

Use `testhooks_e2e.go` files only with `//go:build e2e`. Add environment-controlled hooks for control-stream closure and one-shot data-flow interruption. Do not add environment checks to ordinary production builds and do not change release behavior.

For auto-install, use a local HTTP release server that serves the current test binary plus its SHA256 checksum file; never download an arbitrary latest release during CI.

- [ ] **Step 4: Verify GREEN and commit**

Run: `make build-e2e && ./e2e/run-scenarios.sh failure-reconnect`
Expected: all ten scenarios PASS, and every failure log is available.

```bash
git add e2e/scenarios/failure-reconnect.sh e2e/lib/faults.sh pkg/engine/testhooks_e2e.go pkg/peer/testhooks_e2e.go
git commit -m "test: add failure and reconnect e2e scenarios" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 4: Lifecycle and Cleanup Scenario Group

**Files:**
- Create: `e2e/scenarios/lifecycle-cleanup.sh`
- Create: `pkg/tun/testhooks_e2e.go`
- Modify: `pkg/peer/testhooks_e2e.go`

**Interfaces:**
- Exposes `SCENARIOS=("prepare_failure" "start_failure" "sigterm" "sigkill" "server_active_close" "concurrent_close" "route_failure_retry" "worker_panic" "external_route_preserved" "subscription_recovery")`.

- [ ] **Step 1: Write lifecycle scenarios and assertions**

- `prepare_failure`: fail after SSH acquisition; assert SSH/TUN/routes/DNS are cleaned.
- `start_failure`: fail during stack/TUN setup; assert no Runtime resource survives.
- `sigterm`: real client exits and all TUN/routes/DNS state is restored.
- `sigkill`: kill the container's client and verify container-level cleanup/observation, without claiming user-process destructors run after SIGKILL.
- `server_active_close`: stop the server while TCP and UDP flows are active; clients fail/reconnect without stale sessions.
- `concurrent_close`: issue overlapping stop actions and verify exactly one resource cleanup sequence.
- `route_failure_retry`: inject route add/delete failure and prove retries plus eventual recovery; assert diagnostics include the affected address.
- `worker_panic`: trigger a panic after resource acquisition; verify the process terminates/cleans or the supervisor recovers according to the production contract, with no silent Running state.
- `external_route_preserved`: preinstall a peer host route and prove peer removal and client Close do not delete it.
- `subscription_recovery`: interrupt only the subscription and prove a fresh session/snapshot restores peer access.

Do not claim SIGKILL runs deferred Go cleanup; its assertion is limited to the observable container/process aftermath.

- [ ] **Step 2: Verify RED**

Run: `./e2e/run-scenarios.sh lifecycle-cleanup`
Expected: FAIL because the lifecycle test hooks are missing.

- [ ] **Step 3: Add lifecycle-only fault hooks**

Use e2e-tagged files for startup failures, one-shot route failures and worker panic. Existing package seams should be wrapped where possible rather than duplicating business logic. Hooks are disabled in normal builds and tests must verify that absence.

- [ ] **Step 4: Verify GREEN and commit**

Run: `make build-e2e && ./e2e/run-scenarios.sh lifecycle-cleanup`
Expected: all ten scenarios PASS; no container/process/route remains.

```bash
git add e2e/scenarios/lifecycle-cleanup.sh pkg/tun/testhooks_e2e.go pkg/peer/testhooks_e2e.go
git commit -m "test: add lifecycle cleanup e2e scenarios" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 5: Peer Tunneling Scenario Group

**Files:**
- Create: `e2e/scenarios/peer-tunneling.sh`
- Modify: `e2e/peer-smoke.sh`
- Modify: `pkg/peer/testhooks_e2e.go`
- Create: `pkg/server/testhooks_e2e.go`

**Interfaces:**
- Exposes `SCENARIOS=("dynamic_tcp_udp" "frequent_churn" "lease_recovery" "duplicate_client" "address_conflict" "slow_writer" "writer_failure" "pool_exhausted" "invalid_snapshot" "outbound_only" "unregistered_no_fallback" "external_route_preserved")`.

- [ ] **Step 1: Write the peer scenarios and assertions**

- `dynamic_tcp_udp`: call the existing real two-client dynamic-service smoke without losing its assertions.
- `frequent_churn`: at least 20 online/offline cycles, exact `/32` presence/absence and no route accumulation.
- `lease_recovery`: restart a peer and reuse its preferred address.
- `duplicate_client`: force the same client ID on two clients; the second receives `duplicate_client` without replacing the first.
- `address_conflict`: force the same preferred address; the conflict is explicit and no address is silently changed.
- `slow_writer`: delay one subscriber's writer and prove Registry/other peers continue.
- `writer_failure`: fail one writer; prove its lease is revoked, other clients converge and a fresh subscription can recover.
- `pool_exhausted`: use a `/30` pool; the second shared client receives `pool_exhausted` while ordinary VPN remains usable.
- `invalid_snapshot`: inject a malformed/duplicate/mixed-revision chunk; the subscription fails closed and reconnects.
- `outbound_only`: sharing-disabled A successfully accesses B's service, while B cannot access A.
- `unregistered_no_fallback`: an unassigned pool address is rejected even if a real server-side listener could otherwise be dialed.
- `external_route_preserved`: preexisting foreign host routes survive both peer removal and client Close.

Use existing smoke helpers and add only the e2e hooks needed for deterministic writer/client identity/snapshot faults. Every existing smoke entry point invoked by this group inherits the runner's exported `SSHIP_BINARY=bin/sship-e2e` and `SSHIP_USE_PREBUILT=1`; `smoke-linux.sh` must not rebuild or overwrite that binary. Standalone `make smoke-linux` still builds and uses `bin/sship`.

- [ ] **Step 2: Verify RED**

Run: `./e2e/run-scenarios.sh peer-tunneling`
Expected: FAIL because the server/peer fault hooks are missing.

- [ ] **Step 3: Implement server/peer test hooks**

Add e2e-only hooks for forcing client ID, preferred address, writer delay/failure and malformed snapshot output. Keep the production default path unchanged and do not create untracked fault-injection goroutines.

- [ ] **Step 4: Verify GREEN and commit**

Run: `make build-e2e && ./e2e/run-scenarios.sh peer-tunneling`
Expected: all twelve scenarios PASS; the existing 20-cycle smoke remains green and `bin/sship-e2e` is not overwritten by smoke entry points.

```bash
git add e2e/scenarios/peer-tunneling.sh e2e/peer-smoke.sh pkg/peer/testhooks_e2e.go pkg/server/testhooks_e2e.go
git commit -m "test: add peer tunneling e2e scenarios" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

---

### Task 6: GitHub Matrix, Artifacts and Final Verification

**Files:**
- Modify: `.github/workflows/test.yml`
- Create: `e2e/docker-compose.ci.yml`
- Create: `e2e/smoke-compose.ci.yml`
- Modify: `e2e/lib/compose.sh`
- Modify: `e2e/smoke-linux.sh`
- Modify: `README.md`
- Modify: `README_ZH.md`

**Interfaces:**
- Adds a matrix job named `e2e-scenarios` with four groups and check names that include each group.
- Uploads one artifact per group on every run.

- [ ] **Step 1: Add the matrix and artifact upload**

Set workflow `permissions: contents: read`, PR concurrency with `cancel-in-progress: true`, matrix `fail-fast: false`, and job `timeout-minutes: 20`. Each job runs:

```bash
set -o pipefail
mkdir -p "e2e/artifacts/${{ matrix.group }}"
make build-e2e 2>&1 | tee "e2e/artifacts/${{ matrix.group }}/build.log"
python3 e2e/lib/timeout.py 900 ./e2e/run-scenarios.sh "${{ matrix.group }}" 2>&1 | tee "e2e/artifacts/${{ matrix.group }}/group.log"
```

Add `docker/setup-buildx-action@v3` before the build. When `GITHUB_ACTIONS=true`, `compose.sh` and `smoke-linux.sh` append the cache override matching their base Compose file. Keep the overrides out of local/default runs. `e2e/docker-compose.ci.yml` contains:

```yaml
services:
  sshd:
    build:
      cache_from:
        - type=gha,scope=sshd
      cache_to:
        - type=gha,mode=max,scope=sshd
```

`e2e/smoke-compose.ci.yml` uses the same `sshd` block plus:

```yaml
services:
  client:
    build:
      cache_from:
        - type=gha,scope=client
      cache_to:
        - type=gha,mode=max,scope=client
```

The group wrapper uses the same SIGQUIT/SIGTERM/SIGKILL process-group policy as scenario timeouts, so a hard group timeout still leaves diagnostic output before termination. Upload `e2e/artifacts/${{ matrix.group }}` using `actions/upload-artifact@v4` with `if: always()`, `if-no-files-found: error` and seven-day retention. Remove the old standalone `smoke-linux` job only after its exact assertions are included in `peer-tunneling`.

- [ ] **Step 2: Validate workflow and documentation**

Run `go run github.com/rhysd/actionlint/cmd/actionlint@v1.7.7 .github/workflows/test.yml`. Update both README testing sections with the local four-group commands, artifacts, timeout/status meanings and the fact that Android is separate.

- [ ] **Step 3: Run all local gates**

```bash
./e2e/runner_test.sh "$(mktemp -d)"
make build-e2e
./e2e/run-scenarios.sh protocol-network
./e2e/run-scenarios.sh failure-reconnect
./e2e/run-scenarios.sh lifecycle-cleanup
./e2e/run-scenarios.sh peer-tunneling
go test -race ./... -count=1
go vet ./...
make test-e2e
make smoke-linux
git diff --check
```

Expected: all executed commands PASS and no containers/routes/processes remain. The scenario groups use the prebuilt `bin/sship-e2e`; the final ordinary e2e/smoke targets write only `bin/sship`, so they cannot remove the e2e fault hooks.

- [ ] **Step 4: Commit the workflow and documentation**

```bash
git add .github/workflows/test.yml e2e/docker-compose.ci.yml e2e/smoke-compose.ci.yml e2e/lib/compose.sh e2e/smoke-linux.sh README.md README_ZH.md
git commit -m "ci: run full Docker e2e scenario matrix" -m "Co-Authored-By: Kimi <noreply@moonshot.cn>"
```

- [ ] **Step 5: Verify on the actual PR**

Push the committed branch, create the PR, and watch `gh pr checks --watch` from the branch. Confirm all four matrix jobs execute and upload artifacts. Task 1's fake failure/infra/timeout scenarios provide failure-artifact coverage; do not add a deliberate product failure to the PR. Record the Android gate as unverified if its prerequisites are unavailable.
