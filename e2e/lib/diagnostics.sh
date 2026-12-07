#!/usr/bin/env bash

record_diagnostic_status() {
    local rc=$1
    if [ "$rc" -ne 0 ] && [ "${E2E_DIAGNOSTICS_STATUS:-0}" -eq 0 ]; then
        E2E_DIAGNOSTICS_STATUS=$rc
    fi
}

register_test_pid() {
    local pid=${1:-}
    case "$pid" in
        ''|*[!0-9]*)
            printf 'cannot register invalid test PID: %s\n' "$pid" >&2
            return 2
            ;;
    esac
    if [ "$pid" -le 0 ]; then
        printf 'cannot register invalid test PID %s: PID must be greater than zero\n' "$pid" >&2
        return 2
    fi
    if [ -z "${E2E_CURRENT_RESULT_DIR:-}" ]; then
        printf 'cannot register test PID without E2E_CURRENT_RESULT_DIR\n' >&2
        return 2
    fi
    # A small append is atomic and remains readable by the parent after this
    # scenario shell exits. Background jobs may register additional test PIDs.
    printf '%s\n' "$pid" >>"$E2E_CURRENT_RESULT_DIR/host-pids.txt"
}

diagnostic_capture() {
    local output=$1 rc
    shift
    {
        printf '\n$'
        printf ' %q' "$@"
        printf '\n'
    } >>"$output"
    "$@" >>"$output" 2>&1
    rc=$?
    if [ "$rc" -ne 0 ]; then
        printf '[command exited %d]\n' "$rc" >>"$output"
        record_diagnostic_status "$rc"
    fi
    return "$rc"
}

diagnostic_compose() {
    docker compose -p "$COMPOSE_PROJECT_NAME" "$@"
}

collect_host_processes() {
    local directory=$1 pid attempt rc query registered=''
    if [ -f "$directory/host-pids.txt" ]; then
        registered=$(cat "$directory/host-pids.txt" 2>&1)
        rc=$?
        if [ "$rc" -ne 0 ]; then
            printf 'host PID registration query exited %d: %s\n' "$rc" "$registered" >>"$directory/processes.txt"
            record_diagnostic_status "$rc"
            registered=''
        fi
    fi
    for pid in ${E2E_TEST_PIDS:-} $registered; do
        case "$pid" in
            ''|*[!0-9]*)
                printf 'ignoring invalid test PID %q\n' "$pid" >>"$directory/processes.txt"
                record_diagnostic_status 2
                continue
                ;;
        esac
        if [ "$pid" -le 0 ]; then
            printf 'ignoring invalid test PID %s: PID must be greater than zero; no signal sent\n'                 "$pid" >>"$directory/processes.txt"
            record_diagnostic_status 2
            continue
        fi

        query=$(kill -0 "$pid" 2>&1)
        rc=$?
        if [ "$rc" -ne 0 ]; then
            printf 'host PID %d liveness query exited %d; state unknown: %s\n' \
                "$pid" "$rc" "$query" >>"$directory/processes.txt"
            record_diagnostic_status "$rc"
        else
            diagnostic_capture "$directory/processes.txt" ps -p "$pid" -o pid,ppid,stat,command || true
        fi

        printf '\n== stack for host test PID %d ==\n' "$pid" >>"$directory/stacks.txt"
        if kill -QUIT "$pid" 2>>"$directory/stacks.txt"; then
            printf 'host test PID %d received SIGQUIT; its stack is in scenario.log\n' "$pid" >>"$directory/stacks.txt"
        else
            rc=$?
            printf 'could not SIGQUIT host PID %d (exit %d)\n' "$pid" "$rc" >>"$directory/stacks.txt"
            record_diagnostic_status "$rc"
        fi

        for attempt in $(seq 1 20); do
            query=$(kill -0 "$pid" 2>&1)
            rc=$?
            if [ "$rc" -ne 0 ]; then
                printf 'host PID %d post-SIGQUIT liveness query exited %d; state unknown: %s\n' \
                    "$pid" "$rc" "$query" >>"$directory/processes.txt"
                record_diagnostic_status "$rc"
                break
            fi
            sleep 0.1
        done

        # A failed liveness query is not proof of absence: still try to stop
        # the registered test process and retain the command's real status.
        diagnostic_capture "$directory/processes.txt" kill -TERM "$pid" || true
        for attempt in $(seq 1 20); do
            query=$(kill -0 "$pid" 2>&1)
            rc=$?
            if [ "$rc" -ne 0 ]; then
                printf 'host PID %d post-SIGTERM liveness query exited %d; state unknown: %s\n' \
                    "$pid" "$rc" "$query" >>"$directory/processes.txt"
                record_diagnostic_status "$rc"
                break
            fi
            sleep 0.1
        done
        if [ "$rc" -eq 0 ]; then
            diagnostic_capture "$directory/processes.txt" kill -KILL "$pid" || true
        fi
    done
}

collect_container_diagnostics() {
    local directory=$1 containers container service rc pids pid attempt log_name query output state state_file server_output process_alive
    containers=$(docker ps -q --filter "label=com.docker.compose.project=$COMPOSE_PROJECT_NAME" 2>>"$directory/processes.txt")
    rc=$?
    if [ "$rc" -ne 0 ]; then
        for output in processes.txt routes.txt dns.txt sockets.txt stacks.txt; do
            printf 'container query exited %d; container state is unknown\n' "$rc" >>"$directory/$output"
        done
        record_diagnostic_status "$rc"
        return "$rc"
    fi
    if [ -z "$containers" ]; then
        for output in processes.txt routes.txt dns.txt sockets.txt stacks.txt; do
            printf 'no live Compose containers; no container state to collect\n' >>"$directory/$output"
        done
    fi

    for container in $containers; do
        service=$(docker inspect --format '{{index .Config.Labels "com.docker.compose.service"}}' "$container" 2>>"$directory/processes.txt")
        rc=$?
        if [ "$rc" -ne 0 ]; then
            printf 'container identity query for %s exited %d\n' "$container" "$rc" >>"$directory/processes.txt"
            record_diagnostic_status "$rc"
        fi
        if [ -z "$service" ]; then service=$container; fi
        printf '\n== container %s (%s) ==\n' "$service" "$container" >>"$directory/processes.txt"
        diagnostic_capture "$directory/processes.txt" docker top "$container" || true
        diagnostic_capture "$directory/processes.txt" docker exec "$container" ps -ef || true
        diagnostic_capture "$directory/routes.txt" docker exec "$container" ip route show || true
        diagnostic_capture "$directory/dns.txt" docker exec "$container" cat /etc/resolv.conf || true
        diagnostic_capture "$directory/sockets.txt" docker exec "$container" ss -lntup || true

        if [ "$service" = sshd ]; then
            # The regular Compose command writes its pre-exec PID. Auto-install's
            # overridden one-off starts only sshd, so fall back to exactly one
            # pidof match and validate the real process identity before signaling.
            server_output=$(docker exec "$container" sh -c '
                validate_server_pid() {
                    pid=$1
                    case "$pid" in ""|*[!0-9]*) printf "invalid sship PID: %s\n" "$pid" >&2; return 2 ;; esac
                    if [ "$pid" -le 0 ]; then printf "sship PID must be positive\n" >&2; return 2; fi
                    comm=$(cat "/proc/$pid/comm" 2>&1) || return $?
                    if [ "$comm" != sship ]; then
                        printf "PID %s comm is %s, not sship\n" "$pid" "$comm" >&2
                        return 46
                    fi
                    cmdline=$(tr "\0" " " <"/proc/$pid/cmdline") || return $?
                    case "$cmdline" in
                        "sship server "*|"/usr/local/bin/sship server "*|"/root/.local/bin/sship server "*) ;;
                        *) printf "PID %s is not an sship server: %s\n" "$pid" "$cmdline" >&2; return 46 ;;
                    esac
                }
                if [ -r /tmp/sship-server.pid ]; then
                    pid=$(cat /tmp/sship-server.pid) || exit $?
                    validate_server_pid "$pid" || exit $?
                    printf "SSHIP_E2E_SERVER_PID=%s\n" "$pid"
                    exit 0
                fi
                found=$(pidof sship 2>&1)
                rc=$?
                if [ "$rc" -eq 1 ] && [ -z "$found" ]; then
                    printf "SSHIP_E2E_SERVER_ABSENT\n"
                    exit 0
                fi
                if [ "$rc" -ne 0 ]; then printf "%s\n" "$found" >&2; exit "$rc"; fi
                set -- $found
                if [ "$#" -ne 1 ]; then
                    printf "ambiguous sship server PIDs: %s\n" "$found" >&2
                    exit 45
                fi
                validate_server_pid "$1" || exit $?
                printf "SSHIP_E2E_SERVER_PID=%s\n" "$1"
            ' 2>>"$directory/processes.txt")
            rc=$?
            pids=''
            if [ "$rc" -ne 0 ]; then
                printf 'server process discovery for %s exited %d; stack state is unknown\n' \
                    "$container" "$rc" >>"$directory/processes.txt"
                record_diagnostic_status "$rc"
            else
                case "$server_output" in
                    SSHIP_E2E_SERVER_PID=*) pids=${server_output#SSHIP_E2E_SERVER_PID=} ;;
                    SSHIP_E2E_SERVER_ABSENT)
                        state=required
                        state_file="$directory/auto-install-server.state"
                        if [ -f "$state_file" ]; then
                            state=$(cat "$state_file" 2>&1)
                            rc=$?
                            if [ "$rc" -ne 0 ]; then
                                printf 'could not read auto-install server state: %s\n' "$state" >>"$directory/processes.txt"
                                record_diagnostic_status "$rc"
                                state=invalid
                            fi
                        fi
                        case "$state" in
                            pre-install|stopped)
                                printf 'intentional auto-install server absence (%s); no stack to collect\n' \
                                    "$state" >>"$directory/processes.txt"
                                ;;
                            running|required)
                                printf 'expected sship server is absent (state %s); cannot collect goroutine stack\n' \
                                    "$state" >>"$directory/processes.txt"
                                record_diagnostic_status 1
                                ;;
                            *)
                                printf 'invalid auto-install server state: %s\n' "$state" >>"$directory/processes.txt"
                                record_diagnostic_status 2
                                ;;
                        esac
                        ;;
                    *)
                        printf 'server discovery returned an invalid result marker: %s\n' \
                            "$server_output" >>"$directory/processes.txt"
                        record_diagnostic_status 2
                        ;;
                esac
            fi
        else
            pids=$(docker exec "$container" sh -c '
                for file in /tmp/sship.pid /tmp/sship-client.pid /tmp/e2e-client.pid; do
                    if [ -r "$file" ]; then cat "$file"; fi
                done' 2>>"$directory/processes.txt")
            rc=$?
            if [ "$rc" -ne 0 ]; then
                printf 'PID query for container %s exited %d; process state is unknown\n' "$container" "$rc" >>"$directory/processes.txt"
                record_diagnostic_status "$rc"
                pids=''
            fi
        fi
        for pid in $pids; do
            case "$pid" in
                ''|*[!0-9]*)
                    printf 'ignoring invalid container PID %q\n' "$pid" >>"$directory/processes.txt"
                    record_diagnostic_status 2
                    continue
                    ;;
            esac
            if [ "$pid" -le 0 ]; then
                printf 'ignoring invalid container PID %s: PID must be greater than zero; no signal sent\n' \
                    "$pid" >>"$directory/processes.txt"
                record_diagnostic_status 2
                continue
            fi

            query=$(docker exec "$container" kill -0 "$pid" 2>&1)
            rc=$?
            if [ "$rc" -ne 0 ]; then
                printf 'container PID %d liveness query exited %d; state unknown: %s\n' \
                    "$pid" "$rc" "$query" >>"$directory/processes.txt"
                record_diagnostic_status "$rc"
            fi
            printf '\n== stack for %s PID %d ==\n' "$service" "$pid" >>"$directory/stacks.txt"
            if docker exec "$container" kill -QUIT "$pid" 2>>"$directory/stacks.txt"; then
                printf 'SIGQUIT sent to container PID %d\n' "$pid" >>"$directory/stacks.txt"
            else
                rc=$?
                printf 'could not SIGQUIT container PID %d (exit %d)\n' "$pid" "$rc" >>"$directory/stacks.txt"
                record_diagnostic_status "$rc"
            fi

            process_alive=1
            for attempt in $(seq 1 20); do
                query=$(docker exec "$container" kill -0 "$pid" 2>&1)
                rc=$?
                if [ "$rc" -ne 0 ]; then
                    case "$query" in
                        *'No such process'*)
                            process_alive=0
                            printf 'container PID %d exited after SIGQUIT (proven ESRCH)\n' \
                                "$pid" >>"$directory/processes.txt"
                            ;;
                        *)
                            process_alive=2
                            printf 'container PID %d post-SIGQUIT liveness query exited %d; state unknown: %s\n' \
                                "$pid" "$rc" "$query" >>"$directory/processes.txt"
                            record_diagnostic_status "$rc"
                            ;;
                    esac
                    break
                fi
                sleep 0.1
            done
            if docker exec "$container" test -f /tmp/sship.log 2>/dev/null; then
                diagnostic_capture "$directory/stacks.txt" docker exec "$container" cat /tmp/sship.log || true
            elif docker exec "$container" test -f /root/.sship-server.log 2>/dev/null; then
                diagnostic_capture "$directory/stacks.txt" docker exec "$container" cat /root/.sship-server.log || true
            else
                printf 'no sship process log; see docker.log for process stderr\n' >>"$directory/stacks.txt"
            fi
            # Unknown state is not absence. Attempt termination after the
            # SIGQUIT/stack interval unless ESRCH proved the process exited.
            if [ "${process_alive:-1}" -ne 0 ]; then
                diagnostic_capture "$directory/processes.txt" docker exec "$container" kill -TERM "$pid" || true
            fi
        done

        case "$service" in
            client) log_name=client-a.log ;;
            client-b) log_name=client-b.log ;;
            sshd) log_name=server.log ;;
            *) log_name="${service}.log" ;;
        esac
        if docker exec "$container" test -f /tmp/sship.log 2>/dev/null; then
            docker exec "$container" cat /tmp/sship.log >"$directory/$log_name" 2>>"$directory/processes.txt"
            rc=$?
            if [ "$rc" -ne 0 ]; then
                printf 'could not read /tmp/sship.log from %s (exit %d)\n' "$container" "$rc" >>"$directory/processes.txt"
                record_diagnostic_status "$rc"
            fi
        fi
    done
    return 0
}

collect_diagnostics() {
    local directory=$E2E_CURRENT_RESULT_DIR networks rc output
    E2E_DIAGNOSTICS_STATUS=0
    for output in docker.log docker-ps.txt network.txt processes.txt routes.txt dns.txt sockets.txt stacks.txt; do
        : >>"$directory/$output"
    done
    diagnostic_capture "$directory/docker-ps.txt" diagnostic_compose ps || true
    diagnostic_capture "$directory/docker.log" diagnostic_compose logs --no-color || true

    networks=$(docker network ls --quiet --filter "label=com.docker.compose.project=$COMPOSE_PROJECT_NAME" 2>>"$directory/network.txt")
    rc=$?
    if [ "$rc" -ne 0 ]; then
        printf 'network query exited %d; network state is unknown\n' "$rc" >>"$directory/network.txt"
        record_diagnostic_status "$rc"
    elif [ -z "$networks" ]; then
        printf 'no Compose networks found for project %s\n' "$COMPOSE_PROJECT_NAME" >>"$directory/network.txt"
    else
        diagnostic_capture "$directory/network.txt" docker network inspect $networks || true
    fi

    collect_host_processes "$directory"
    collect_container_diagnostics "$directory" || true
    # SIGQUIT may stop a container's PID 1; capture its final stack via Docker.
    diagnostic_capture "$directory/docker.log" diagnostic_compose logs --no-color || true
    return "$E2E_DIAGNOSTICS_STATUS"
}

redact_artifacts() {
    python3 - "$1" <<'PY'
import os
import pathlib
import re
import sys

root = pathlib.Path(sys.argv[1])
known = ["runner-test-secret", "testpassword"]
known.extend(value for value in os.environ.get("E2E_TEST_SECRETS", "").splitlines() if value)
private_key = re.compile(
    r"-----BEGIN [^-\r\n]*PRIVATE KEY-----.*?-----END [^-\r\n]*PRIVATE KEY-----",
    re.DOTALL,
)
assignment = re.compile(
    r"(?i)(\b[\w.-]*(?:password|keyfile|private_key)[\w.-]*\b[\"']?\s*[:=]\s*)(?:([\"']).*?\2|[^\s,\"'}\]]+)"
)
argument = re.compile(
    r"(?i)((?:--)?[\w.-]*(?:password|keyfile|private_key)[\w.-]*\s+)(?:([\"']).*?\2|[^\s\"']+)"
)


def redact_value(match):
    quote = match.group(2) or ""
    return match.group(1) + quote + "[REDACTED]" + quote


def replace_unsafe(path):
    path.unlink()
    path.write_text("unsafe artifact removed\n")


for path in root.rglob("*"):
    if path.is_symlink():
        replace_unsafe(path)
        continue
    if not path.is_file():
        continue
    try:
        data = path.read_bytes()
    except OSError:
        replace_unsafe(path)
        continue
    if b"\0" in data:
        replace_unsafe(path)
        continue
    try:
        text = data.decode("utf-8")
    except UnicodeDecodeError:
        replace_unsafe(path)
        continue
    text = private_key.sub("[REDACTED PRIVATE KEY]", text)
    text = assignment.sub(redact_value, text)
    text = argument.sub(redact_value, text)
    for secret in sorted(set(known), key=len, reverse=True):
        text = text.replace(secret, "[REDACTED]")
    try:
        path.write_text(text)
    except OSError:
        replace_unsafe(path)
PY
}
