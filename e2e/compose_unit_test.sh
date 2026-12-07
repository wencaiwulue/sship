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
    [[ "$auto_install" == *'set_auto_install_server_state pre-install'* ]]
    [[ "$auto_install" == *'set_auto_install_server_state running'* ]]
    [[ "$auto_install" == *'set_auto_install_server_state stopped'* ]]
    [[ "$auto_install" == *'set_auto_install_server_state running'*'collect_diagnostics'*'stop_installed_server'* ]]
    [[ "$auto_install" == *'SIGQUIT sent to container PID'* ]]
    [[ "$auto_install" == *'goroutine'* ]]
    set_auto_install_server_state pre-install
    [ "$(cat "$E2E_CURRENT_RESULT_DIR/auto-install-server.state")" = pre-install ]
    set_auto_install_server_state running
    [ "$(cat "$E2E_CURRENT_RESULT_DIR/auto-install-server.state")" = running ]
    if set_auto_install_server_state unknown; then
        printf 'invalid auto-install state unexpectedly accepted\n' >&2
        return 1
    fi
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
diagnostics = pathlib.Path("e2e/lib/diagnostics.sh").read_text()
assert "pidof sship" in diagnostics
assert '/proc/$pid/comm' in diagnostics
assert '/proc/$pid/cmdline' in diagnostics
assert "SSHIP_E2E_SERVER_PID=" in diagnostics
assert "auto-install-server.state" in diagnostics
PY
}

case_server_diagnostics() (
    source e2e/lib/diagnostics.sh
    sleep() { :; }
    local mode
    for mode in valid valid_exits_after_quit preinstall_absent stopped_absent installed_absent unexpected_absent zero invalid ambiguous query_failure; do
        directory="$root/diagnostics-$mode"
        mkdir -p "$directory"
        export E2E_CURRENT_RESULT_DIR="$directory"
        export COMPOSE_PROJECT_NAME=sship-diagnostics-unit
        PID_MODE=$mode
        case "$mode" in
            preinstall_absent) printf 'pre-install\n' >"$directory/auto-install-server.state" ;;
            stopped_absent) printf 'stopped\n' >"$directory/auto-install-server.state" ;;
            installed_absent|ambiguous|query_failure) printf 'running\n' >"$directory/auto-install-server.state" ;;
        esac
        diagnostic_compose() { return 0; }
        docker() {
            case "$1" in
                ps) printf 'container-1\n'; return 0 ;;
                inspect) printf 'sshd\n'; return 0 ;;
                network) return 0 ;;
                top) return 0 ;;
                exec)
                    shift 2
                    case "$1" in
                        sh)
                            case "$PID_MODE" in
                                valid|valid_exits_after_quit) printf 'SSHIP_E2E_SERVER_PID=321\n' ;;
                                preinstall_absent|stopped_absent|installed_absent|unexpected_absent)
                                    printf 'SSHIP_E2E_SERVER_ABSENT\n'
                                    ;;
                                zero) printf 'SSHIP_E2E_SERVER_PID=0\n' ;;
                                invalid) printf 'SSHIP_E2E_SERVER_PID=not-a-pid\n' ;;
                                ambiguous) printf 'multiple sship server processes: 321 322\n' >&2; return 45 ;;
                                query_failure) printf 'simulated pidof/proc query failure\n' >&2; return 47 ;;
                            esac
                            return 0
                            ;;
                        kill)
                            printf '%s\n' "$*" >>"$directory/signals.txt"
                            if [ "$PID_MODE" = valid_exits_after_quit ]; then
                                case "$2" in
                                    -QUIT) : >"$directory/quit-sent" ;;
                                    -0)
                                        if [ -f "$directory/quit-sent" ]; then
                                            printf 'kill: No such process\n' >&2
                                            return 1
                                        fi
                                        ;;
                                esac
                            fi
                            return 0
                            ;;
                        test)
                            if [ "$PID_MODE" = valid_exits_after_quit ] && [ "${3:-}" = /root/.sship-server.log ]; then return 0; fi
                            return 1
                            ;;
                        cat)
                            if [ "${2:-}" = /root/.sship-server.log ]; then printf 'goroutine 1 [running]\n'; fi
                            return 0
                            ;;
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

        # A server-PID problem must never skip the rest of the container's
        # process, route, DNS, socket, or Docker-log evidence.
        grep -q 'ps -ef' "$directory/processes.txt"
        grep -q 'ip route show' "$directory/routes.txt"
        grep -q 'cat /etc/resolv.conf' "$directory/dns.txt"
        grep -q 'ss -lntup' "$directory/sockets.txt"
        grep -q 'logs --no-color' "$directory/docker.log"

        case "$mode" in
            valid)
                [ "$rc" -eq 0 ]
                python3 - "$directory/signals.txt" <<'PY'
import pathlib, sys
signals = pathlib.Path(sys.argv[1]).read_text().splitlines()
quit_index = signals.index("kill -QUIT 321")
term_index = signals.index("kill -TERM 321")
assert quit_index < term_index, signals
PY
                ;;
            valid_exits_after_quit)
                [ "$rc" -eq 0 ]
                grep -q 'kill -QUIT 321' "$directory/signals.txt"
                ! grep -q 'kill -TERM 321' "$directory/signals.txt"
                grep -q 'goroutine 1 \[running\]' "$directory/stacks.txt"
                ;;
            preinstall_absent|stopped_absent)
                [ "$rc" -eq 0 ]
                [ ! -e "$directory/signals.txt" ]
                grep -q 'intentional auto-install server absence' "$directory/processes.txt"
                ;;
            *)
                [ "$rc" -ne 0 ]
                [ ! -e "$directory/signals.txt" ]
                grep -Eq 'server|PID' "$directory/processes.txt"
                ;;
        esac
    done
)

for case_name in build_classification server_pid_configuration server_diagnostics; do
    if [ "${1:-all}" = all ] || [ "${1:-}" = "$case_name" ]; then
        "case_$case_name"
        printf 'COMPOSE %s PASS\n' "$case_name"
    fi
done
