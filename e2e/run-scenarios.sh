#!/usr/bin/env bash
set -uo pipefail

cd "$(dirname "$0")/.." || exit 1
source e2e/lib/scenario.sh || exit 1
source e2e/lib/compose.sh || exit 1
source e2e/lib/diagnostics.sh || exit 1

if [ "$#" -ne 1 ]; then
    printf 'usage: %s <group>\n' "$0" >&2
    exit 2
fi
group=$1
case "$group" in
    ''|*[!a-z0-9_-]*)
        printf 'invalid scenario group: %s\n' "$group" >&2
        exit 2
        ;;
esac
group_file="e2e/scenarios/$group.sh"
if [ ! -f "$group_file" ]; then
    printf 'unknown scenario group: %s\n' "$group" >&2
    exit 2
fi
if ! source "$group_file"; then
    printf 'could not load scenario group: %s\n' "$group" >&2
    exit 2
fi
case "$(declare -p SCENARIOS 2>/dev/null)" in
    'declare -a SCENARIOS='*) ;;
    *)
        printf 'scenario group %s does not define a SCENARIOS array\n' "$group" >&2
        exit 2
        ;;
esac
if [ "${#SCENARIOS[@]}" -eq 0 ]; then
    printf 'scenario group %s has no scenarios\n' "$group" >&2
    exit 2
fi

E2E_ARTIFACTS_ROOT=${E2E_ARTIFACTS_ROOT:-e2e/artifacts}
E2E_SCENARIO_TIMEOUT=${E2E_SCENARIO_TIMEOUT:-120}
SSHIP_BINARY=${SSHIP_BINARY:-bin/sship-e2e}
SSHIP_USE_PREBUILT=1
export E2E_ARTIFACTS_ROOT E2E_SCENARIO_TIMEOUT SSHIP_BINARY SSHIP_USE_PREBUILT

overall=0
results=()
for scenario in "${SCENARIOS[@]}"; do
    case "$scenario" in
        ''|*[!a-z0-9_-]*)
            printf 'invalid scenario name: %s\n' "$scenario" >&2
            overall=1
            continue
            ;;
    esac
    result_dir="$E2E_ARTIFACTS_ROOT/$group/$scenario"
    if ! rm -rf -- "$result_dir" || ! mkdir -p "$result_dir"; then
        printf 'could not prepare result directory: %s\n' "$result_dir" >&2
        overall=1
        results+=("$scenario FAIL 0")
        continue
    fi
    E2E_CURRENT_RESULT_DIR=$result_dir
    export E2E_CURRENT_RESULT_DIR
    compose_init "$group" "$scenario"

    started=$(scenario_now_ms)
    E2E_GROUP_FILE=$group_file python3 e2e/lib/timeout.py "$E2E_SCENARIO_TIMEOUT" \
        bash -c '
            set -uo pipefail
            source e2e/lib/scenario.sh || exit 1
            source e2e/lib/compose.sh || exit 1
            source e2e/lib/diagnostics.sh || exit 1
            source "$E2E_GROUP_FILE" || exit 1
            if ! declare -F "$1" >/dev/null; then
                printf "scenario function not found: %s\n" "$1" >&2
                exit 127
            fi
            "$1"
        ' bash "scenario_$scenario" >"$result_dir/scenario.log" 2>&1
    scenario_rc=$?
    status=$(classify_scenario "$scenario_rc")
    reason=''
    case "$scenario_rc" in
        0) ;;
        124) reason="scenario timed out after ${E2E_SCENARIO_TIMEOUT}s" ;;
        *) reason="scenario exited $scenario_rc" ;;
    esac

    if [ "$scenario_rc" -ne 0 ]; then
        collect_diagnostics || true
    fi

    cleanup_name="cleanup_$group"
    if declare -F "$cleanup_name" >/dev/null; then
        if "$cleanup_name" >>"$result_dir/scenario.log" 2>&1; then
            :
        else
            cleanup_rc=$?
            reason="${reason:+$reason; }cleanup exited $cleanup_rc"
            if [ "$scenario_rc" -eq 0 ]; then
                status=FAIL
            fi
        fi
    fi
    if compose_teardown >>"$result_dir/scenario.log" 2>&1; then
        :
    else
        compose_rc=$?
        reason="${reason:+$reason; }Compose teardown exited $compose_rc"
        if [ "$scenario_rc" -eq 0 ]; then
            status=FAIL
        fi
    fi

    finished=$(scenario_now_ms)
    duration=$((finished - started))
    if ! write_result "$result_dir" "$scenario" "$status" "$duration" "$reason"; then
        printf 'could not write result for %s\n' "$scenario" >&2
        overall=1
        results+=("$scenario FAIL $duration")
        continue
    fi
    if ! redact_artifacts "$result_dir"; then
        printf 'could not redact artifacts for %s; removing unsafe result directory\n' "$scenario" >&2
        rm -rf -- "$result_dir"
        overall=1
        results+=("$scenario FAIL $duration")
        continue
    fi

    results+=("$scenario $status $duration")
    if [ "$status" != PASS ]; then
        overall=1
    fi
done

for result in "${results[@]}"; do
    printf '%s\n' "$result"
done
exit "$overall"
