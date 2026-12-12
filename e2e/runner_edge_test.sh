#!/usr/bin/env bash
set -euo pipefail
root=$1
requested=${2:-all}
mkdir -p "$root"
fixture_prefix=e2e/scenarios/runner_

cleanup_fixtures() {
    rm -f \
        "${fixture_prefix}host.sh" "${fixture_prefix}cleanup.sh" \
        "${fixture_prefix}invalid.sh" "${fixture_prefix}binary.sh" \
        "${fixture_prefix}missing_pid.sh" "${fixture_prefix}writer.sh" \
        "${fixture_prefix}redaction.sh" "${fixture_prefix}prep.sh" \
        "${fixture_prefix}docker.sh" "${fixture_prefix}recovery.sh" \
        "${fixture_prefix}pid_zero.sh" "${fixture_prefix}faults.sh" "${fixture_prefix}fault_publish.sh" \
        "${fixture_prefix}nested.sh" "${fixture_prefix}budget.sh"
    if [ -f "$root/host/host.pid" ]; then
        kill -KILL "$(cat "$root/host/host.pid")" 2>/dev/null || true
    fi
    for pid_file in "$root/nested"/*.pid; do
        [ -f "$pid_file" ] || continue
        pid=$(cat "$pid_file" 2>/dev/null || true)
        case "$pid" in ''|*[!0-9]*) continue ;; esac
        if [ "$pid" -gt 0 ]; then kill -KILL "$pid" 2>/dev/null || true; fi
    done
}
trap cleanup_fixtures EXIT

cat >"${fixture_prefix}host.sh" <<'EOF'
SCENARIOS=("host_pid")
scenario_host_pid() {
    python3 -c '
import os, signal, sys, time
root = os.environ["E2E_FIXTURE_ROOT"]
def quit_stack(signum, frame):
    with open(root + "/host-stack.txt", "a") as output:
        output.write("SIGQUIT stack\n")
def terminate(signum, frame):
    sys.exit(0)
signal.signal(signal.SIGQUIT, quit_stack)
signal.signal(signal.SIGTERM, terminate)
with open(root + "/host.pid", "w") as output:
    output.write(str(os.getpid()))
with open(root + "/host.ready", "w") as output:
    output.write("ready")
while True:
    time.sleep(0.1)
' &
    register_test_pid "$!"
    for attempt in $(seq 1 40); do
        [ -f "$E2E_FIXTURE_ROOT/host.ready" ] && break
        sleep 0.05
    done
    return 1
}
cleanup_runner_host() { printf 'cleaned\n' >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
EOF

cat >"${fixture_prefix}cleanup.sh" <<'EOF'
SCENARIOS=("cleanup_failure")
scenario_cleanup_failure() { return 0; }
cleanup_runner_cleanup() {
    printf 'cleaned\n' >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt"
    return 23
}
docker() {
    if [ "$1" = compose ]; then
        shift
        if [ "$1" = -p ]; then shift 2; fi
        printf '%s\n' "${1:-}" >>"$E2E_FIXTURE_ROOT/compose-events.txt"
        return 0
    fi
    return 0
}
EOF

cat >"${fixture_prefix}budget.sh" <<'EOF'
SCENARIOS=("budget_override" "budget_default")
scenario_budget_override() { python3 -c 'import time; time.sleep(2)'; }
scenario_budget_default() { python3 -c 'import time; time.sleep(2)'; }
# The same work as budget_default, with a larger time budget.
timeout_budget_override() { printf '5\n'; }
cleanup_runner_budget() { printf 'cleaned\n' >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
docker() {
    if [ "$1" = compose ]; then
        shift
        if [ "$1" = -p ]; then shift 2; fi
        printf '%s\n' "${1:-}" >>"$E2E_FIXTURE_ROOT/compose-events.txt"
        return 0
    fi
    return 0
}
EOF

cat >"${fixture_prefix}invalid.sh" <<'EOF'
SCENARIOS=("invalid name")
cleanup_runner_invalid() { printf 'cleaned\n' >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
EOF

cat >"${fixture_prefix}binary.sh" <<'EOF'
SCENARIOS=("binary_artifacts")
scenario_binary_artifacts() {
    python3 - "$E2E_CURRENT_RESULT_DIR" <<'PY'
import pathlib, sys
root = pathlib.Path(sys.argv[1])
(root / "nul.txt").write_bytes(b"\x00runner-test-secret")
(root / "invalid.txt").write_bytes(b"\xffrunner-test-secret")
PY
    return 1
}
cleanup_runner_binary() { printf 'cleaned\n' >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
EOF

cat >"${fixture_prefix}missing_pid.sh" <<'EOF'
SCENARIOS=("missing_host_pid")
scenario_missing_host_pid() {
    register_test_pid 99999999
    return 1
}
cleanup_runner_missing_pid() { printf 'cleaned\n' >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
EOF

cat >"${fixture_prefix}writer.sh" <<'EOF'
SCENARIOS=("write_failure")
scenario_write_failure() { printf 'password=runner-test-secret\n'; }
cleanup_runner_writer() { printf 'cleaned\n' >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
write_result() { return 73; }
EOF

cat >"${fixture_prefix}redaction.sh" <<'EOF'
SCENARIOS=("redaction_failure")
scenario_redaction_failure() { printf 'password=runner-test-secret\n'; }
cleanup_runner_redaction() { printf 'cleaned\n' >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
redact_artifacts() { return 74; }
EOF

cat >"${fixture_prefix}prep.sh" <<'EOF'
SCENARIOS=("prep")
scenario_prep() { printf 'executed\n' >"$E2E_FIXTURE_ROOT/prep-executed"; }
cleanup_runner_prep() { printf 'cleaned\n' >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
EOF

cat >"${fixture_prefix}docker.sh" <<'EOF'
SCENARIOS=("docker_query_failure")
scenario_docker_query_failure() { return 1; }
cleanup_runner_docker() { printf 'cleaned\n' >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
docker() {
    if [ "$1" = compose ]; then
        shift
        if [ "$1" = -p ]; then shift 2; fi
        case "${1:-}" in
            ps) [ "${2:-}" != -q ] || printf 'fake-container\n'; return 0 ;;
            logs|down) return 0 ;;
        esac
    fi
    case "${1:-}" in
        network) return 0 ;;
        ps) printf 'fake-container\n'; return 0 ;;
        inspect) printf 'client\n'; return 0 ;;
        top) return 0 ;;
        exec)
            shift 2
            case "${1:-}" in
                sh) printf '123\n'; return 0 ;;
                kill)
                    printf 'simulated permission/daemon query failure\n' >&2
                    return 43
                    ;;
                test) return 1 ;;
                *) return 0 ;;
            esac
            ;;
    esac
    return 0
}
EOF

cat >"${fixture_prefix}recovery.sh" <<'EOF'
SCENARIOS=("recovery_failure")
scenario_recovery_failure() { printf 'password=runner-test-secret\n'; }
cleanup_runner_recovery() { printf 'cleaned\n' >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
redact_artifacts() {
    E2E_FORCE_RECOVERY_FAILURE=1
    return 74
}
rm() {
    if [ "${E2E_FORCE_RECOVERY_FAILURE:-0}" = 1 ]; then
        case " $* " in
            *"$E2E_ARTIFACTS_ROOT"*)
                printf 'rm %s\n' "$*" >>"$E2E_FIXTURE_ROOT/failed-deletion.txt"
                return 95
                ;;
        esac
    fi
    command rm "$@"
}
mv() {
    if [ "${E2E_FORCE_RECOVERY_FAILURE:-0}" = 1 ]; then
        printf 'mv %s\n' "$*" >>"$E2E_FIXTURE_ROOT/failed-quarantine.txt"
        return 96
    fi
    command mv "$@"
}
EOF

cat >"${fixture_prefix}pid_zero.sh" <<'EOF'
SCENARIOS=("pid_zero")
scenario_pid_zero() {
    register_test_pid 0
    printf '%d\n' "$?" >"$E2E_FIXTURE_ROOT/registration.rc"
    # Bypass registration to cover the parent-readable file collection path.
    printf '0\n' >>"$E2E_CURRENT_RESULT_DIR/host-pids.txt"
    return 1
}
cleanup_runner_pid_zero() { printf 'cleaned\n' >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
kill() {
    printf '%s\n' "$*" >>"$E2E_FIXTURE_ROOT/signal-attempts.txt"
    return 0
}
EOF

cat >"${fixture_prefix}faults.sh" <<'EOF'
SCENARIOS=("fault_state")
scenario_fault_state() {
    mkdir -p "$E2E_CURRENT_RESULT_DIR/faults"
    printf 'service=sshd\ncompose_network=tunnelnet\nip=172.28.1.2\naliases=sshd\n' >"$E2E_CURRENT_RESULT_DIR/faults/network-sshd-tunnelnet.state"
}
cleanup_runner_faults() {
    printf 'cleanup failed; fault state retained\n' >"$E2E_CURRENT_RESULT_DIR/cleanup.txt"
    return 23
}
docker() {
    if [ "$1" = compose ]; then
        shift
        if [ "$1" = -p ]; then shift 2; fi
        case "${1:-}" in down) return 24 ;; esac
        return 0
    fi
    return 0
}
EOF

cat >"${fixture_prefix}fault_publish.sh" <<'EOF'
SCENARIOS=("fault_preserve_failure")
scenario_fault_preserve_failure() {
    mkdir -p "$E2E_CURRENT_RESULT_DIR/faults"
    printf 'device=eth0\noriginal_qdisc=qdisc noqueue 0: root\n' >"$E2E_CURRENT_RESULT_DIR/faults/netem-client.state"
}
cleanup_runner_fault_publish() { printf 'cleaned\n' >"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
cp() {
    case " $* " in *"/fault-recovery/"*) return 75 ;; esac
    command cp "$@"
}
docker() { return 0; }
EOF

cat >"${fixture_prefix}nested.sh" <<'EOF'
SCENARIOS=("nested_timeout" "after_group_timeout")
scenario_nested_timeout() {
    printf 'password=runner-test-secret\n'
    python3 - <<'PY'
import os
import pathlib
import subprocess
import time

root = pathlib.Path(os.environ["E2E_FIXTURE_ROOT"])
child = subprocess.Popen(
    ["python3", "-c", "import time; time.sleep(60)"],
    start_new_session=True,
)
(root / "scenario.pid").write_text(str(os.getpid()))
(root / "descendant.pid").write_text(str(child.pid))
(root / "nested.ready").write_text("ready")
while True:
    time.sleep(1)
PY
}
scenario_after_group_timeout() { : >"$E2E_FIXTURE_ROOT/after-group-timeout"; }
cleanup_runner_nested() { printf 'cleaned\n' >"$E2E_CURRENT_RESULT_DIR/cleanup.txt"; }
docker() {
    if [ "$1" = compose ]; then
        shift
        if [ "$1" = -p ]; then shift 2; fi
        printf '%s\n' "${1:-}" >>"$E2E_FIXTURE_ROOT/compose-events.txt"
        return 0
    fi
    if [ "$1" = network ]; then return 0; fi
    return 0
}
EOF

run_group() {
    local group=$1 directory=$2 artifacts=$3
    mkdir -p "$directory"
    if E2E_FIXTURE_ROOT="$directory" E2E_ARTIFACTS_ROOT="$artifacts" E2E_SCENARIO_TIMEOUT=5 \
        E2E_TEST_PIDS="${E2E_TEST_PIDS:-}" ./e2e/run-scenarios.sh "$group" >"$directory/run.log" 2>&1; then
        printf 'edge group unexpectedly succeeded: %s\n' "$group" >&2
        return 1
    fi
}

assert_common() {
    local directory=$1 name=$2 status=$3
    python3 - "$directory" "$name" "$status" <<'PY'
import json, pathlib, sys
root, name, status = pathlib.Path(sys.argv[1]), sys.argv[2], sys.argv[3]
result = json.loads((root / "result.json").read_text())
assert result["name"] == name, result
assert result["status"] == status, result
assert result["duration_ms"] >= 0, result
assert (root / "scenario.log").is_file()
assert (root / "cleanup.txt").is_file()
PY
}

assert_no_secrets() {
    python3 - "$1" <<'PY'
import pathlib, sys
for path in pathlib.Path(sys.argv[1]).rglob("*"):
    if path.is_file():
        assert b"runner-test-secret" not in path.read_bytes(), path
PY
}

case_host() {
    local directory=$root/host
    local artifacts=$directory/artifacts
    local result=$artifacts/runner_host/host_pid
    run_group runner_host "$directory" "$artifacts"
    assert_common "$result" host_pid FAIL
    grep -q 'SIGQUIT stack' "$directory/host-stack.txt"
    python3 - "$directory/host.pid" <<'PY'
import os, pathlib, subprocess, sys
pid = int(pathlib.Path(sys.argv[1]).read_text())
try:
    os.kill(pid, 0)
except ProcessLookupError:
    pass
else:
    state = subprocess.check_output(["ps", "-p", str(pid), "-o", "stat="], text=True).strip()
    assert state.startswith("Z"), f"host fixture still running: {pid} {state}"
PY
}

case_cleanup() {
    local directory=$root/cleanup
    local artifacts=$directory/artifacts
    local result=$artifacts/runner_cleanup/cleanup_failure
    run_group runner_cleanup "$directory" "$artifacts"
    assert_common "$result" cleanup_failure FAIL
    grep -q 'cleanup exited 23' "$result/result.json"
    [ -f "$result/docker-ps.txt" ]
    [ -f "$result/network.txt" ]
    python3 - "$directory/compose-events.txt" <<'PY'
import pathlib, sys
events = pathlib.Path(sys.argv[1]).read_text().splitlines()
assert "ps" in events and "down" in events, events
assert events.index("ps") < events.index("down"), events
PY
}

case_invalid() {
    local directory=$root/invalid
    local artifacts=$directory/artifacts
    local result=$artifacts/runner_invalid/invalid-1
    run_group runner_invalid "$directory" "$artifacts"
    assert_common "$result" 'invalid name' FAIL
    grep -q 'invalid scenario name' "$result/result.json"
    [ "$(cat "$result/cleanup.txt")" = cleaned ]
    [ -f "$result/docker-ps.txt" ]
}

case_binary() {
    local directory=$root/binary
    local artifacts=$directory/artifacts
    local result=$artifacts/runner_binary/binary_artifacts
    run_group runner_binary "$directory" "$artifacts"
    assert_common "$result" binary_artifacts FAIL
    assert_no_secrets "$directory"
    grep -q 'unsafe artifact removed' "$result/nul.txt"
    grep -q 'unsafe artifact removed' "$result/invalid.txt"
}

case_missing_pid() {
    local directory=$root/missing-pid
    local artifacts=$directory/artifacts
    local result=$artifacts/runner_missing_pid/missing_host_pid
    run_group runner_missing_pid "$directory" "$artifacts"
    assert_common "$result" missing_host_pid FAIL
    grep -q 'host PID 99999999 liveness query exited 1' "$result/processes.txt"
    grep -q 'diagnostics exited 1' "$result/result.json"
}

case_writer() {
    local directory=$root/writer
    local artifacts=$directory/artifacts
    local result=$artifacts/runner_writer/write_failure
    run_group runner_writer "$directory" "$artifacts"
    assert_common "$result" write_failure FAIL
    grep -q 'result writer exited 73' "$result/result.json"
    assert_no_secrets "$directory"
}

case_redaction() {
    local directory=$root/redaction
    local artifacts=$directory/artifacts
    local result=$artifacts/runner_redaction/redaction_failure
    run_group runner_redaction "$directory" "$artifacts"
    assert_common "$result" redaction_failure FAIL
    grep -q 'redaction exited 74' "$result/result.json"
    assert_no_secrets "$directory"
}

case_prep() {
    local directory=$root/prep
    local artifacts=$directory/blocked
    local result=$artifacts.recovered/runner_prep/prep
    mkdir -p "$directory"
    printf 'not a directory\n' >"$artifacts"
    run_group runner_prep "$directory" "$artifacts"
    assert_common "$result" prep FAIL
    grep -q 'result directory preparation failed' "$result/result.json"
    [ ! -e "$directory/prep-executed" ]
    [ "$(cat "$result/cleanup.txt")" = cleaned ]
}

case_docker() {
    local directory=$root/docker
    local artifacts=$directory/artifacts
    local result=$artifacts/runner_docker/docker_query_failure
    run_group runner_docker "$directory" "$artifacts"
    assert_common "$result" docker_query_failure FAIL
    grep -q 'container PID 123 liveness query exited 43' "$result/processes.txt"
    grep -q 'could not SIGQUIT container PID 123' "$result/stacks.txt"
    grep -q 'diagnostics exited 43' "$result/result.json"
}

case_recovery() {
    local directory=$root/recovery
    local artifacts=$directory/artifacts
    local result=$artifacts.recovered/runner_recovery/recovery_failure
    run_group runner_recovery "$directory" "$artifacts"
    assert_common "$result" recovery_failure FAIL
    grep -q 'redaction exited 74' "$result/result.json"
    [ -f "$directory/failed-deletion.txt" ]
    [ -f "$directory/failed-quarantine.txt" ]
    assert_no_secrets "$directory"
}

case_pid_zero() {
    local directory=$root/pid-zero
    local artifacts=$directory/artifacts
    local result=$artifacts/runner_pid_zero/pid_zero
    E2E_TEST_PIDS=0 run_group runner_pid_zero "$directory" "$artifacts"
    assert_common "$result" pid_zero FAIL
    [ "$(cat "$directory/registration.rc")" = 2 ]
    grep -q 'PID must be greater than zero' "$result/processes.txt"
    [ ! -s "$directory/signal-attempts.txt" ]
}

case_faults() {
    local directory=$root/faults
    local artifacts=$directory/artifacts
    local result=$artifacts/runner_faults/fault_state
    run_group runner_faults "$directory" "$artifacts"
    assert_common "$result" fault_state FAIL
    grep -q 'cleanup exited 23' "$result/result.json"
    grep -q 'Compose teardown exited 24' "$result/result.json"
    [ -f "$result/fault-recovery/network-sshd-tunnelnet.state" ]
    grep -q 'aliases=sshd' "$result/fault-recovery/network-sshd-tunnelnet.state"
}

case_fault_publish() {
    local directory=$root/fault-publish
    local artifacts=$directory/artifacts
    local result=$artifacts/runner_fault_publish/fault_preserve_failure
    run_group runner_fault_publish "$directory" "$artifacts"
    python3 - "$result/result.json" <<'PY'
import json, pathlib, sys
result = json.loads(pathlib.Path(sys.argv[1]).read_text())
assert result["status"] == "FAIL", result
assert "fault-state preservation exited 75" in result["reason"], result
assert "fault-state preservation exited 0" not in result["reason"], result
PY
}

case_nested_timeout() {
    local directory=$root/nested
    local artifacts=$directory/artifacts
    local result=$artifacts/runner_nested/nested_timeout
    mkdir -p "$directory"
    python3 -c 'import time; time.sleep(30)' &
    local unrelated=$!
    printf '%s\n' "$unrelated" >"$directory/unrelated.pid"
    set +e
    E2E_FIXTURE_ROOT="$directory" E2E_ARTIFACTS_ROOT="$artifacts" E2E_SCENARIO_TIMEOUT=30 \
        E2E_TIMEOUT_CLEANUP_GRACE=5 python3 e2e/lib/timeout.py 1 \
        ./e2e/run-scenarios.sh runner_nested >"$directory/run.log" 2>&1
    local timeout_rc=$?
    set -e
    [ "$timeout_rc" -eq 124 ]
    assert_common "$result" nested_timeout TIMEOUT
    grep -q 'scenario timed out after 30s' "$result/result.json"
    assert_no_secrets "$directory"
    [ ! -e "$directory/after-group-timeout" ]
    python3 - "$directory" "$unrelated" <<'PY'
import os
import pathlib
import subprocess
import sys
import time

root = pathlib.Path(sys.argv[1])
unrelated = int(sys.argv[2])
os.kill(unrelated, 0)
events = (root / "compose-events.txt").read_text().splitlines()
assert "logs" in events and "down" in events, events
assert events.index("logs") < events.index("down"), events
pids = [int((root / name).read_text()) for name in ("scenario.pid", "descendant.pid")]
deadline = time.monotonic() + 5
while time.monotonic() < deadline:
    surviving = []
    for pid in pids:
        try:
            os.kill(pid, 0)
        except ProcessLookupError:
            continue
        surviving.append(pid)
    if not surviving:
        break
    time.sleep(0.05)
else:
    states = subprocess.check_output(["ps", "-p", ",".join(map(str, pids)), "-o", "pid=,stat=,command="], text=True)
    raise AssertionError(f"nested descendants survived group timeout: {states}")
PY
    kill -TERM "$unrelated"
    wait "$unrelated" 2>/dev/null || true
    rm -f "$directory/unrelated.pid"
}

case_budget() {
    local directory=$root/budget
    local artifacts=$directory/artifacts
    mkdir -p "$directory"
    set +e
    E2E_FIXTURE_ROOT="$directory" E2E_ARTIFACTS_ROOT="$artifacts" E2E_SCENARIO_TIMEOUT=1 \
        ./e2e/run-scenarios.sh runner_budget >"$directory/run.log" 2>&1
    local rc=$?
    set -e
    [ "$rc" -ne 0 ]
    assert_common "$artifacts/runner_budget/budget_override" budget_override PASS
    assert_common "$artifacts/runner_budget/budget_default" budget_default TIMEOUT
    grep -q 'scenario timed out after 1s' "$artifacts/runner_budget/budget_default/result.json"
    assert_no_secrets "$directory"
}

for case_name in host cleanup invalid binary missing_pid writer redaction prep docker recovery pid_zero faults fault_publish nested_timeout budget; do
    if [ "$requested" = all ] || [ "$requested" = "$case_name" ]; then
        "case_$case_name"
        printf 'EDGE %s PASS\n' "$case_name"
    fi
done
