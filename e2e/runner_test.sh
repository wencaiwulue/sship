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

./e2e/runner_edge_test.sh "$root/edges" all
./e2e/compose_unit_test.sh all
bash e2e/failure_reconnect_unit_test.sh all
./e2e/peer_smoke_unit_test.sh
