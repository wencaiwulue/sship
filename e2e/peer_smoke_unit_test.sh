#!/usr/bin/env bash
set -euo pipefail

root=$(mktemp -d "${TMPDIR:-/tmp}/sship-peer-smoke-unit.XXXXXX")
trap 'rm -rf "$root"' EXIT
mkdir -p "$root/bin"
cat >"$root/bin/docker" <<'EOF'
#!/bin/sh
printf '%s\n' "$*" >>"$FAKE_DOCKER_EVENTS"
case "$FAKE_DOCKER_MODE" in
    query_error|process_permission|tcp_query_error|udp_query_error)
        case "$FAKE_DOCKER_MODE:$*" in
            query_error:*SSHIP_E2E_PID_*) printf 'simulated PID read failure\n' >&2; exit 42 ;;
            process_permission:*SSHIP_E2E_PROCESS_*) printf 'kill: Operation not permitted\n' >&2; exit 43 ;;
            tcp_query_error:*python3*) printf 'simulated Docker exec failure\n' >&2; exit 44 ;;
            udp_query_error:*ss\ -H\ -u\ -l*) printf 'simulated socket query failure\n' >&2; exit 45 ;;
        esac
        ;;
    invalid_pid)
        case "$*" in *SSHIP_E2E_PID_*) printf 'SSHIP_E2E_PID=0\n'; exit 0 ;; esac
        ;;
    absent)
        case "$*" in
            *SSHIP_E2E_PID_*) printf 'SSHIP_E2E_PID_ABSENT\n'; exit 0 ;;
            *SSHIP_E2E_PROCESS_*) printf 'SSHIP_E2E_PROCESS_ABSENT\n'; exit 0 ;;
            *python3*) printf 'SSHIP_E2E_TCP_REFUSED\n'; exit 0 ;;
            *ss\ -H\ -u\ -l*) exit 0 ;;
        esac
        ;;
    listener_present)
        case "$*" in *ss\ -H\ -u\ -l*) printf 'udp UNCONN 0 0 127.0.0.1:18081 0.0.0.0:*\n'; exit 0 ;; esac
        ;;
esac
case "$*" in *SSHIP_E2E_PID_*)
    printf 'SSHIP_E2E_PID=123\n'
    exit 0
    ;;
esac
exit 0
EOF
chmod +x "$root/bin/docker"
export PATH="$root/bin:$PATH"
export FAKE_DOCKER_EVENTS="$root/events"
: >"$FAKE_DOCKER_EVENTS"

source e2e/lib/peer-smoke.sh
compose='docker compose -f e2e/smoke-compose.yml'

expect_failure() {
    if "$@"; then
        printf 'unexpected success: %s\n' "$*" >&2
        return 1
    fi
}

FAKE_DOCKER_MODE=query_error expect_failure read_pidfile client /tmp/sship.pid
FAKE_DOCKER_MODE=query_error expect_failure stop_test_services client
FAKE_DOCKER_MODE=process_permission expect_failure process_state client 123
FAKE_DOCKER_MODE=process_permission expect_failure assert_process_absent client 123
FAKE_DOCKER_MODE=process_permission expect_failure stop_client client
! grep -q 'rm -f /tmp/sship.pid' "$FAKE_DOCKER_EVENTS"
FAKE_DOCKER_MODE=process_permission expect_failure stop_test_services client
FAKE_DOCKER_MODE=tcp_query_error expect_failure assert_tcp_refused client 127.0.0.1 18080
FAKE_DOCKER_MODE=udp_query_error expect_failure assert_udp_listener_absent client 127.0.0.1 18081
FAKE_DOCKER_MODE=invalid_pid expect_failure read_pidfile client /tmp/sship.pid
FAKE_DOCKER_MODE=listener_present expect_failure assert_udp_listener_absent client 127.0.0.1 18081

FAKE_DOCKER_MODE=absent stop_client client
FAKE_DOCKER_MODE=absent stop_test_services client
FAKE_DOCKER_MODE=absent assert_process_absent client 123
FAKE_DOCKER_MODE=absent assert_tcp_refused client 127.0.0.1 18080
FAKE_DOCKER_MODE=absent assert_udp_listener_absent client 127.0.0.1 18081

# The real /bin/sh entrypoint must load its library under dash before the
# existing invalid-case guard exits. No Docker operation is needed or allowed.
set +e
PEER_SMOKE_CASE=load_probe dash ./e2e/peer-smoke.sh >"$root/dash.log" 2>&1
rc=$?
set -e
[ "$rc" -eq 2 ]
grep -q 'unknown PEER_SMOKE_CASE load_probe' "$root/dash.log"
! grep -q 'source: not found' "$root/dash.log"
printf 'PEER SMOKE DASH LOAD PASS\n'
printf 'PEER SMOKE UNIT PASS\n'
