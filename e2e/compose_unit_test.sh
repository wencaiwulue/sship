#!/usr/bin/env bash
set -euo pipefail

root=$(mktemp -d "${TMPDIR:-/tmp}/sship-compose-unit.XXXXXX")
trap 'rm -rf "$root"' EXIT

case_build_classification() (
    export E2E_CURRENT_RESULT_DIR="$root/build"
    mkdir -p "$E2E_CURRENT_RESULT_DIR"
    source e2e/lib/compose.sh
    compose_pull() { printf 'pull\n' >>"$root/events"; }
    compose_require_daemon() { return 0; }
    sleep() { :; }
    compose() {
        printf '%s\n' "$*" >>"$root/events"
        case "$MODE:$1" in
            build_fail:build) return 1 ;;
            up_fail:up) return 23 ;;
        esac
        return 0
    }

    MODE=success compose_up sshd client
    python3 - "$root/events" <<'PY'
import pathlib, sys
events = pathlib.Path(sys.argv[1]).read_text().splitlines()
assert events == ["pull", "build sshd client", "up -d --no-build sshd client"], events
PY

    : >"$root/events"
    set +e
    MODE=build_fail compose_up sshd
    rc=$?
    set -e
    [ "$rc" -eq 90 ]
    ! grep -q '^up ' "$root/events"
    [ "$(grep -c '^build sshd$' "$root/events")" -eq 3 ]

    : >"$root/events"
    set +e
    MODE=up_fail compose_up sshd
    rc=$?
    set -e
    [ "$rc" -eq 23 ]
    grep -q '^up -d --no-build sshd$' "$root/events"

    source e2e/scenarios/failure-reconnect.sh
    auto_install=$(declare -f scenario_auto_install)
    [[ "$auto_install" == *'compose_build sshd'* ]]
    [[ "$auto_install" != *'compose build sshd'* ]]
)

case_server_pid_configuration() {
    python3 - <<'PY'
import pathlib
for name, count in (("e2e/docker-compose.yml", 1), ("e2e/smoke-compose.yml", 2)):
    text = pathlib.Path(name).read_text()
    registration = "echo $$$$ > /tmp/sship-server.pid"
    assert text.count(registration) == count, (name, text.count(registration))
    position = 0
    for _ in range(count):
        position = text.index(registration, position)
        execution = text.index("exec sship server", position)
        assert position < execution, name
        position += len(registration)
PY
}

case_server_diagnostics() (
    source e2e/lib/diagnostics.sh
    sleep() { :; }
    for mode in valid absent zero invalid; do
        directory="$root/diagnostics-$mode"
        mkdir -p "$directory"
        export E2E_CURRENT_RESULT_DIR="$directory"
        export COMPOSE_PROJECT_NAME=sship-diagnostics-unit
        PID_MODE=$mode
        diagnostic_compose() {
            if [ "$1" = ps ] && [ "${2:-}" = -q ]; then printf 'container-1\n'; fi
            return 0
        }
        docker() {
            case "$1" in
                inspect) printf 'sshd\n'; return 0 ;;
                network) return 0 ;;
                top) return 0 ;;
                exec)
                    shift 2
                    case "$1" in
                        sh)
                            case "$PID_MODE" in
                                valid) printf '321\n' ;;
                                absent) return 44 ;;
                                zero) printf '0\n' ;;
                                invalid) printf 'not-a-pid\n' ;;
                            esac
                            return 0
                            ;;
                        kill)
                            printf '%s\n' "$*" >>"$directory/signals.txt"
                            return 0
                            ;;
                        test) return 1 ;;
                        *) return 0 ;;
                    esac
                    ;;
            esac
            return 0
        }
        set +e
        collect_diagnostics >/dev/null 2>&1
        rc=$?
        set -e
        if [ "$mode" = valid ]; then
            [ "$rc" -eq 0 ]
            python3 - "$directory/signals.txt" <<'PY'
import pathlib, sys
signals = pathlib.Path(sys.argv[1]).read_text().splitlines()
quit_index = signals.index("kill -QUIT 321")
term_index = signals.index("kill -TERM 321")
assert quit_index < term_index, signals
PY
        else
            [ "$rc" -ne 0 ]
            [ ! -e "$directory/signals.txt" ]
            grep -Eq 'no server PID|invalid container PID|PID must be greater than zero' "$directory/processes.txt"
        fi
    done
)

for case_name in build_classification server_pid_configuration server_diagnostics; do
    if [ "${1:-all}" = all ] || [ "${1:-}" = "$case_name" ]; then
        "case_$case_name"
        printf 'COMPOSE %s PASS\n' "$case_name"
    fi
done
