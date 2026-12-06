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
