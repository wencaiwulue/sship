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

# Scenario output is raw until redacted. Keep it in a private temporary tree,
# never under the artifact root that CI uploads.
scratch_root=$(mktemp -d "${TMPDIR:-/tmp}/sship-e2e-raw.XXXXXX") || exit 1

collect_failure_diagnostics() {
    diagnostics_collected=1
    if collect_diagnostics; then
        :
    else
        diagnostic_rc=$?
        reason="${reason:+$reason; }diagnostics exited $diagnostic_rc"
    fi
}

preserve_fault_state() {
    local raw=$1 publish=$2 state base
    [ -d "$raw/faults" ] || return 0
    mkdir -p "$publish/fault-recovery" || return 1
    for state in "$raw/faults"/*.state; do
        [ -f "$state" ] || continue
        base=${state##*/}
        cp "$state" "$publish/fault-recovery/$base" || return $?
    done
}

overall=0
results=()
scenario_index=0
for scenario in "${SCENARIOS[@]}"; do
    scenario_index=$((scenario_index + 1))
    started=$(scenario_now_ms)
    safe_name=$scenario
    skipped_reason=''
    case "$scenario" in
        ''|*[!a-z0-9_-]*)
            safe_name="invalid-$scenario_index"
            skipped_reason="invalid scenario name: $scenario"
            ;;
    esac

    publish_dir="$E2E_ARTIFACTS_ROOT/$group/$safe_name"
    if ! rm -rf -- "$publish_dir" || ! mkdir -p "$publish_dir"; then
        publish_dir="${E2E_ARTIFACTS_ROOT}.recovered/$group/$safe_name"
        if ! rm -rf -- "$publish_dir" || ! mkdir -p "$publish_dir"; then
            recovery_root=$(mktemp -d "${TMPDIR:-/tmp}/sship-e2e-results.XXXXXX") || exit 1
            publish_dir="$recovery_root/$safe_name"
            mkdir -p "$publish_dir" || exit 1
        fi
        skipped_reason="result directory preparation failed; sanitized results at $publish_dir"
        printf 'recovered results for %s: %s\n' "$scenario" "$publish_dir" >&2
    fi
    # A group file can give one scenario a larger time budget by defining a
    # function timeout_<scenario> that prints the budget in seconds. The budget
    # only bounds how long a correct run may take: a scenario that moves a lot
    # of data must not fail on a slow runner. The scenario's own assertions
    # stay exactly as they are.
    scenario_timeout=$E2E_SCENARIO_TIMEOUT
    if declare -F "timeout_$safe_name" >/dev/null; then
        budget_override=$( "timeout_$safe_name" ) || budget_override=''
        if [[ "$budget_override" =~ ^[1-9][0-9]*$ ]]; then
            scenario_timeout=$budget_override
        fi
    fi
    raw_dir="$scratch_root/$group/$safe_name"
    if ! mkdir -p "$raw_dir"; then
        printf 'could not prepare private scenario scratch directory\n' >&2
        exit 1
    fi
    E2E_CURRENT_RESULT_DIR=$raw_dir
    export E2E_CURRENT_RESULT_DIR
    compose_init "$group" "$safe_name"
    trap 'compose_teardown; rm -rf -- "$scratch_root" 2>/dev/null || true' EXIT

    if [ -n "$skipped_reason" ]; then
        printf '%s\n' "$skipped_reason" >"$raw_dir/scenario.log"
        scenario_rc=125
    else
        E2E_GROUP_FILE=$group_file python3 e2e/lib/timeout.py "$scenario_timeout" \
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
            ' bash "scenario_$scenario" >"$raw_dir/scenario.log" 2>&1
        scenario_rc=$?
    fi

    status=$(classify_scenario "$scenario_rc")
    reason=''
    if [ -n "$skipped_reason" ]; then
        reason=$skipped_reason
    else
        case "$scenario_rc" in
            0) ;;
            124) reason="scenario timed out after ${scenario_timeout}s" ;;
            *) reason="scenario exited $scenario_rc" ;;
        esac
    fi

    diagnostics_collected=0
    if [ "$scenario_rc" -ne 0 ]; then
        collect_failure_diagnostics
    fi

    cleanup_name="cleanup_${group//-/_}"
    if declare -F "$cleanup_name" >/dev/null; then
        if "$cleanup_name" >>"$raw_dir/scenario.log" 2>&1; then
            :
        else
            cleanup_rc=$?
            reason="${reason:+$reason; }cleanup exited $cleanup_rc"
            if [ "$scenario_rc" -eq 0 ]; then
                status=FAIL
            fi
            if [ "$diagnostics_collected" -eq 0 ]; then
                collect_failure_diagnostics
            fi
        fi
    fi

    if compose_teardown >>"$raw_dir/scenario.log" 2>&1; then
        :
    else
        compose_rc=$?
        reason="${reason:+$reason; }Compose teardown exited $compose_rc"
        if [ "$scenario_rc" -eq 0 ]; then
            status=FAIL
        fi
        if [ "$diagnostics_collected" -eq 0 ]; then
            collect_failure_diagnostics
        fi
    fi

    finished=$(scenario_now_ms)
    duration=$((finished - started))
    if [ "$duration" -lt 0 ]; then duration=0; fi

    finalized=0
    recovery_reason=''
    if write_result "$raw_dir" "$scenario" "$status" "$duration" "$reason"; then
        if redact_artifacts "$raw_dir"; then
            # Copy only after the complete result, including result.json, was
            # successfully sanitized in scratch. Publish contains no raw data.
            # Keep a second, explicitly scoped copy of recovery state even when
            # both fault cleanup and Compose teardown failed above.
            if preserve_fault_state "$raw_dir" "$publish_dir"; then
                if cp -R "$raw_dir"/. "$publish_dir"/; then
                    finalized=1
                else
                    recovery_reason="sanitized result publication exited $?"
                fi
            else
                recovery_reason="fault-state preservation exited $?"
            fi
        else
            recovery_reason="redaction exited $?"
        fi
    else
        recovery_reason="result writer exited $?"
    fi

    if [ "$finalized" -eq 0 ]; then
        if ! recover_result "$publish_dir" "$scenario" "$duration" "$recovery_reason"; then
            publish_dir="${E2E_ARTIFACTS_ROOT}.recovered/$group/$safe_name"
            recover_result "$publish_dir" "$scenario" "$duration" "$recovery_reason" || exit 1
        fi
        status=FAIL
        printf 'recovered sanitized result for %s: %s\n' "$scenario" "$publish_dir" >&2
    fi
    rm -rf -- "$raw_dir" 2>/dev/null || true

    results+=("$scenario $status $duration")
    if [ "$status" != PASS ]; then
        overall=1
    fi
    # An outer group deadline owns termination of the whole run. The active
    # inner wrapper has returned 124 and the normal path above has captured
    # diagnostics, cleanup and a sanitized result; do not start another case.
    if [ -n "${E2E_TIMEOUT_GROUP_EXPIRED:-}" ] && [ -f "$E2E_TIMEOUT_GROUP_EXPIRED" ]; then
        break
    fi
done

for result in "${results[@]}"; do
    printf '%s\n' "$result"
done
rm -rf -- "$scratch_root" 2>/dev/null || true
exit "$overall"
