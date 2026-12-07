#!/usr/bin/env bash

scenario_now_ms() {
    python3 -c 'import time; print(time.time_ns() // 1_000_000)'
}

classify_scenario() {
    case "$1" in
        0) printf 'PASS\n' ;;
        90) printf 'INFRA\n' ;;
        124) printf 'TIMEOUT\n' ;;
        *) printf 'FAIL\n' ;;
    esac
}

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


# Recover mandatory sanitized results after a writer/redaction failure.
recover_result() {
    local directory=$1 name=$2 duration=$3 recovery_reason=$4 quarantine artifact
    # Recovery normally targets an empty publish directory. Never require
    # deletion of a nonexistent fallback destination to succeed.
    if [ -e "$directory" ] || [ -L "$directory" ]; then
        if ! rm -rf -- "$directory"; then
            quarantine=$(mktemp -d "${TMPDIR:-/tmp}/sship-e2e-quarantine.XXXXXX") || return 1
            mv "$directory" "$quarantine/unsafe-result" || return 1
        fi
    fi
    mkdir -p "$directory" || return 1
    printf 'unsafe original artifacts were removed; see result.json\n' >"$directory/scenario.log" || return 1
    printf 'original cleanup evidence was removed during artifact recovery\n' >"$directory/cleanup.txt" || return 1
    for artifact in docker.log docker-ps.txt network.txt processes.txt routes.txt dns.txt sockets.txt stacks.txt; do
        printf 'original diagnostics were removed during artifact recovery\n' >"$directory/$artifact" || return 1
    done
    python3 - "$directory" "$name" "$duration" "$recovery_reason" <<'PY'
import json, pathlib, sys
p, name, duration, reason = sys.argv[1:]
for secret in ("runner-test-secret", "testpassword"):
    name = name.replace(secret, "[REDACTED]")
path = pathlib.Path(p)
(path / "result.json").write_text(json.dumps({
    "name": name,
    "status": "FAIL",
    "duration_ms": max(0, int(duration)),
    "log": "scenario.log",
    "reason": reason + "; unsafe original artifacts removed",
}, indent=2) + "\n")
PY
}
