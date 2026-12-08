# Real two-client peer tunneling scenarios. The runner supplies an isolated
# Compose project and exports the prebuilt e2e binary for every smoke entrypoint.
source e2e/lib/network.sh || return 1

SCENARIOS=("dynamic_tcp_udp" "frequent_churn" "lease_recovery" "duplicate_client" "address_fallback" "slow_writer" "writer_failure" "pool_exhausted" "invalid_snapshot" "outbound_only" "unregistered_no_fallback" "external_route_preserved")

COMPOSE_FILE=e2e/smoke-compose.yml
export COMPOSE_FILE
PEER_POOL=198.19.0.0/16
TARGET_HTTP=172.28.2.100

start_peer_stack() {
    compose_up "$@" || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788
}

client_log() {
    local service=$1 output rc
    output=$(compose exec -T "$service" cat /tmp/sship.log 2>&1) || {
        rc=$?
        printf 'could not read %s client log (exit %d): %s\n' "$service" "$rc" "$output" >&2
        return 1
    }
    printf '%s\n' "$output"
}

wait_log_count() {
    local service=$1 text=$2 wanted=$3 attempts=${4:-80} attempt log count
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        log=$(client_log "$service") || return 1
        count=$(grep -Fc "$text" <<<"$log" || true)
        if [ "$count" -ge "$wanted" ]; then
            printf '%s log contains %q at least %d times\n' "$service" "$text" "$wanted"
            return 0
        fi
        sleep 0.25
    done
    printf 'timed out waiting for %q x%d in %s log:\n%s\n' "$text" "$wanted" "$service" "$log" >&2
    return 1
}

wait_server_log() {
    local text=$1 attempts=${2:-60} attempt log
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        log=$(compose logs --no-color sshd 2>&1) || return 1
        if [[ "$log" == *"$text"* ]]; then
            printf 'server log contains %q\n' "$text"
            return 0
        fi
        sleep 0.25
    done
    printf 'timed out waiting for server log %q:\n%s\n' "$text" "$log" >&2
    return 1
}

wait_peer_routes() {
    local service=$1 device=$2 pool=$3 expected=${4:-} attempts=${5:-60} attempt output rc
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        if output=$(assert_routes "$service" "$device" "$pool" "$expected" 2>&1); then
            printf '%s\n' "$output"
            return 0
        else
            rc=$?
        fi
        if [ "$attempt" -eq "$attempts" ]; then
            printf '%s route assertion failed (exit %d): %s\n' "$service" "$rc" "$output" >&2
            return 1
        fi
        sleep 0.25
    done
}

assert_client_running() {
    local service=$1 pid output rc
    pid=$(compose exec -T "$service" cat /tmp/e2e-client.pid 2>&1) || return $?
    case "$pid" in ''|*[!0-9]*) printf 'invalid %s client PID %q\n' "$service" "$pid" >&2; return 1 ;; esac
    output=$(compose exec -T "$service" kill -0 "$pid" 2>&1) || {
        rc=$?
        printf '%s client PID %s is not running (exit %d): %s\n' "$service" "$pid" "$rc" "$output" >&2
        return 1
    }
    printf '%s client PID %s remains running\n' "$service" "$pid"
}

wait_client_absent() {
    local service=$1 pid attempt output rc
    pid=$(compose exec -T "$service" cat /tmp/e2e-client.pid 2>&1) || return $?
    case "$pid" in ''|*[!0-9]*) printf 'invalid %s client PID %q\n' "$service" "$pid" >&2; return 1 ;; esac
    for ((attempt = 1; attempt <= 60; attempt++)); do
        if output=$(compose exec -T "$service" kill -0 "$pid" 2>&1); then
            sleep 0.25
            continue
        else
            rc=$?
        fi
        [[ "$output" == *'No such process'* ]] || {
            printf '%s liveness query did not prove absence (exit %d): %s\n' "$service" "$rc" "$output" >&2
            return 1
        }
        compose exec -T "$service" rm -f /tmp/e2e-client.pid || return $?
        printf '%s client PID %s stopped\n' "$service" "$pid"
        return 0
    done
    printf '%s client PID %s did not stop\n' "$service" "$pid" >&2
    return 1
}

assert_registration_rejected() {
    local service=$1 code=$2 log
    log=$(client_log "$service") || return 1
    [[ "$log" == *"$code"* ]] || { printf '%s log lacks %q: %s\n' "$service" "$code" "$log" >&2; return 1; }
    [[ "$log" == *'sship is up'* ]] || { printf '%s ordinary VPN did not start: %s\n' "$service" "$log" >&2; return 1; }
    [[ "$log" != *'本机虚拟内网地址:'* ]] || { printf '%s silently acquired a peer address: %s\n' "$service" "$log" >&2; return 1; }
    assert_client_running "$service"
}

run_peer_smoke_case() {
    local selected=$1 before after
    [ "${SSHIP_BINARY:-}" = bin/sship-e2e ] || { printf 'unexpected scenario binary %q\n' "${SSHIP_BINARY:-}" >&2; return 1; }
    [ "${SSHIP_USE_PREBUILT:-}" = 1 ] || { printf 'prebuilt binary inheritance is disabled\n' >&2; return 1; }
    before=$(cksum "$SSHIP_BINARY") || return $?
    start_peer_stack sshd client client-b || return $?
    PEER_SMOKE_CASE="$selected" ./e2e/peer-smoke.sh || return $?
    after=$(cksum "$SSHIP_BINARY") || return $?
    [ "$before" = "$after" ] || { printf 'peer smoke overwrote %s\n' "$SSHIP_BINARY" >&2; return 1; }
}

scenario_dynamic_tcp_udp() {
    run_peer_smoke_case dynamic_tcp_udp
}

scenario_frequent_churn() {
    run_peer_smoke_case frequent_churn
}

scenario_lease_recovery() {
    run_peer_smoke_case lease_recovery
}

scenario_duplicate_client() {
    start_peer_stack sshd httpbin client client-b || return $?
    export SSHIP_E2E_CLIENT_ID=duplicate-client
    start_client client ipv4 --peer-sharing=true || return $?
    local a a_device b_device original_pid
    a=$(assigned_address client) || return $?
    a_device=$(tun_device client) || return $?
    original_pid=$(compose exec -T client cat /tmp/e2e-client.pid) || return $?
    if start_client client-b ipv4 --peer-sharing=true --extra-cidr 172.28.2.0/24; then
        printf 'duplicate client unexpectedly acquired a lease\n' >&2
        return 1
    fi
    assert_registration_rejected client-b duplicate_client || return $?
    [ "$(compose exec -T client cat /tmp/e2e-client.pid)" = "$original_pid" ] || { printf 'duplicate replaced the first client process\n' >&2; return 1; }
    [ "$(assigned_address client)" = "$a" ] || { printf 'first client lease changed\n' >&2; return 1; }
    b_device=$(tun_device client-b) || return $?
    wait_peer_routes client "$a_device" "$PEER_POOL" '' || return $?
    wait_peer_routes client-b "$b_device" "$PEER_POOL" '' || return $?
    wait_http client-b "http://$TARGET_HTTP/get" '"url":' || return $?
    printf 'duplicate_client: second registration rejected; first lease and ordinary VPN remained usable\n'
}

# A client asks for an address that another peer already holds. The server
# allocates a different address; the first peer keeps its own.
scenario_address_fallback() {
    start_peer_stack sshd httpbin client client-b || return $?
    export SSHIP_E2E_PREFERRED_ADDRESS=198.19.0.40
    export SSHIP_E2E_CLIENT_ID=address-a
    start_client client ipv4 --peer-sharing=true || return $?
    local a a_device b b_device original_pid
    a=$(assigned_address client) || return $?
    [ "$a" = 198.19.0.40 ] || { printf 'A address %s, want forced 198.19.0.40\n' "$a" >&2; return 1; }
    a_device=$(tun_device client) || return $?
    original_pid=$(compose exec -T client cat /tmp/e2e-client.pid) || return $?
    export SSHIP_E2E_CLIENT_ID=address-b
    start_client client-b ipv4 --peer-sharing=true --extra-cidr 172.28.2.0/24 || return $?
    b=$(assigned_address client-b) || return $?
    [ "$b" != "$a" ] || { printf 'B kept the address held by A: %s\n' "$b" >&2; return 1; }
    [ "$(compose exec -T client cat /tmp/e2e-client.pid)" = "$original_pid" ] || { printf 'address fallback replaced A\n' >&2; return 1; }
    [ "$(assigned_address client)" = "$a" ] || { printf 'A address silently changed from %s\n' "$a" >&2; return 1; }
    b_device=$(tun_device client-b) || return $?
    wait_peer_routes client "$a_device" "$PEER_POOL" "$b" || return $?
    wait_peer_routes client-b "$b_device" "$PEER_POOL" "$a" || return $?
    wait_http client-b "http://$TARGET_HTTP/get" '"url":' || return $?
    printf 'address_fallback: A kept %s; B requested it and received %s instead\n' "$a" "$b"
}

scenario_slow_writer() {
    export SSHIP_E2E_SNAPSHOT_CLIENT_ID=slow-b
    export SSHIP_E2E_WRITER_GATE=/tmp/sship-e2e-slow-writer-release
    start_peer_stack sshd client client-b || return $?
    compose exec -T sshd rm -f /tmp/sship-e2e-slow-writer-release || return $?
    export SSHIP_E2E_CLIENT_ID=slow-a
    start_client client ipv4 --peer-sharing=true || return $?
    local a a_device
    a=$(assigned_address client) || return $?
    a_device=$(tun_device client) || return $?
    export SSHIP_E2E_CLIENT_ID=slow-b
    start_client client-b ipv4 --peer-sharing=true || return $?
    local b b_device
    b=$(assigned_address client-b) || return $?
    b_device=$(tun_device client-b) || return $?
    wait_server_log 'e2e: snapshot writer for slow-b waiting on gate /tmp/sship-e2e-slow-writer-release' || return $?
    # B's writer is blocked inside its supervised actor. A's independent writer
    # and the registry event loop must nevertheless publish and use B's lease.
    wait_peer_routes client "$a_device" "$PEER_POOL" "$b" 20 || return $?
    assert_routes client-b "$b_device" "$PEER_POOL" '' || return $?
    start_loopback_http client-b 18080 slow-writer-http-ok || return $?
    wait_http client "http://$b:18080/" slow-writer-http-ok 10 || return $?
    # Reverse traffic and A's route progress happened while B was definitely gated.
    compose exec -T sshd touch /tmp/sship-e2e-slow-writer-release || return $?
    wait_peer_routes client-b "$b_device" "$PEER_POOL" "$a" || return $?
    printf 'slow_writer: A converged and used B while B writer was gated; release restored B convergence\n'
}

scenario_writer_failure() {
    export SSHIP_E2E_SNAPSHOT_CLIENT_ID=writer-failure-b
    export SSHIP_E2E_WRITER_FAILURE=1
    start_peer_stack sshd client client-b || return $?
    export SSHIP_E2E_CLIENT_ID=writer-failure-a
    start_client client ipv4 --peer-sharing=true || return $?
    local a a_device
    a=$(assigned_address client) || return $?
    a_device=$(tun_device client) || return $?

    # Stop B during the existing one-second reconnect delay. This makes the
    # revoked lease observable before proving that a fresh subscription recovers.
    compose exec -T client-b sh -c '
        for i in $(seq 1 100); do
            if grep -q "peer subscription interrupted; reconnecting:" /tmp/sship.log 2>/dev/null; then
                kill -TERM "$(cat /tmp/e2e-client.pid)"
                exit 0
            fi
            sleep 0.1
        done
        exit 1
    ' &
    local watcher=$!
    export SSHIP_E2E_CLIENT_ID=writer-failure-b
    if ! start_client client-b ipv4 --peer-sharing=true; then
        wait "$watcher" || true
        return 1
    fi
    wait "$watcher" || { printf 'writer failure did not interrupt B subscription\n' >&2; return 1; }
    wait_client_absent client-b || return $?
    wait_server_log 'e2e: failing snapshot writer for writer-failure-b' || return $?
    wait_peer_routes client "$a_device" "$PEER_POOL" '' || return $?
    assert_client_running client || return $?

    start_client client-b ipv4 --peer-sharing=true || return $?
    local b b_device
    b=$(assigned_address client-b) || return $?
    b_device=$(tun_device client-b) || return $?
    wait_peer_routes client "$a_device" "$PEER_POOL" "$b" || return $?
    wait_peer_routes client-b "$b_device" "$PEER_POOL" "$a" || return $?
    start_loopback_http client-b 18080 writer-recovery-http-ok || return $?
    wait_http client "http://$b:18080/" writer-recovery-http-ok || return $?
    printf 'writer_failure: failed writer revoked B, A converged without it, and fresh B subscription recovered\n'
}

scenario_pool_exhausted() {
    export SSHIP_PEER_ADDRESS_POOL=198.18.0.0/30
    start_peer_stack sshd httpbin client client-b || return $?
    start_client client ipv4 --peer-sharing=true || return $?
    local a a_device b_device
    a=$(assigned_address client) || return $?
    [ "$a" = 198.18.0.2 ] || { printf '/30 first lease %s, want 198.18.0.2\n' "$a" >&2; return 1; }
    a_device=$(tun_device client) || return $?
    if start_client client-b ipv4 --peer-sharing=true --extra-cidr 172.28.2.0/24; then
        printf 'second /30 client unexpectedly acquired a lease\n' >&2
        return 1
    fi
    assert_registration_rejected client-b pool_exhausted || return $?
    b_device=$(tun_device client-b) || return $?
    wait_peer_routes client "$a_device" 198.18.0.0/30 '' || return $?
    wait_peer_routes client-b "$b_device" 198.18.0.0/30 '' || return $?
    wait_http client-b "http://$TARGET_HTTP/get" '"url":' || return $?
    [ "$(assigned_address client)" = 198.18.0.2 ] || { printf 'pool exhaustion changed A lease\n' >&2; return 1; }
    printf 'pool_exhausted: second shared client rejected; A kept .2 and B ordinary VPN worked\n'
}

scenario_invalid_snapshot() {
    export SSHIP_E2E_SNAPSHOT_CLIENT_ID=invalid-snapshot-b
    export SSHIP_E2E_SNAPSHOT_FAULT=sequence
    export SSHIP_E2E_SNAPSHOT_FAULT_GATE_DIR=/tmp/sship-e2e-invalid-snapshot
    start_peer_stack sshd client client-b || return $?
    compose exec -T sshd sh -c 'rm -rf /tmp/sship-e2e-invalid-snapshot; mkdir /tmp/sship-e2e-invalid-snapshot' || return $?
    export SSHIP_E2E_TRACE_RECONCILE=1
    export SSHIP_E2E_CLIENT_ID=invalid-snapshot-a
    start_client client ipv4 --peer-sharing=true || return $?
    local a a_device
    a=$(assigned_address client) || return $?
    a_device=$(tun_device client) || return $?
    export SSHIP_E2E_CLIENT_ID=invalid-snapshot-b
    start_client client-b ipv4 --peer-sharing=true || return $?

    local b b_device fault fault_text index
    for ((index = 0; index < 3; index++)); do
        case "$index" in
            0) fault=duplicate; fault_text='duplicate snapshot address' ;;
            1) fault=mixed-revision; fault_text='snapshot revision changed' ;;
            2) fault=malformed; fault_text='invalid snapshot address \"not-an-ip\"' ;;
        esac
        wait_server_log "e2e: valid snapshot before $fault for invalid-snapshot-b sequence=$index" || return $?
        b=$(assigned_address client-b) || return $?
        b_device=$(tun_device client-b) || return $?
        # Every bad frame is preceded by a valid complete frame whose real route
        # operations have succeeded on both peers.
        wait_peer_routes client-b "$b_device" "$PEER_POOL" "$a" || return $?
        wait_peer_routes client "$a_device" "$PEER_POOL" "$b" || return $?
        wait_log_count client-b "peer route reconcile complete addresses=[$a] error=<nil>" "$((index + 1))" || return $?
        compose exec -T sshd touch "/tmp/sship-e2e-invalid-snapshot/release-$index" || return $?
        wait_log_count client-b "$fault_text" 1 || return $?
        wait_log_count client-b 'peer route reconcile complete addresses=[] error=<nil>' "$((index + 1))" || return $?
        wait_log_count client-b 'peer subscription interrupted; reconnecting:' "$((index + 1))" || return $?
    done

    client_log client-b >"$E2E_CURRENT_RESULT_DIR/invalid-client-b.log" || return $?
    python3 - "$E2E_CURRENT_RESULT_DIR/invalid-client-b.log" "$a" <<'PY' || return $?
import sys
log_path, a = sys.argv[1:]
events = []
for line in open(log_path):
    if f"peer route reconcile complete addresses=[{a}] error=<nil>" in line:
        events.append("valid")
    if "peer route reconcile complete addresses=[] error=<nil>" in line:
        events.append("empty")
    if "peer subscription interrupted; reconnecting:" in line:
        if "duplicate snapshot address" in line:
            events.append("duplicate")
        elif "snapshot revision changed" in line:
            events.append("mixed")
        elif "invalid snapshot address" in line and "not-an-ip" in line:
            events.append("malformed")
expected = ["valid", "empty", "duplicate", "valid", "empty", "mixed", "valid", "empty", "malformed"]
assert events[:9] == expected, (events, expected)
assert all(event == "valid" for event in events[9:]), events
print("invalid_snapshot: each valid reconciliation was removed before its faulted reconnect")
PY
    b=$(assigned_address client-b) || return $?
    b_device=$(tun_device client-b) || return $?
    wait_peer_routes client "$a_device" "$PEER_POOL" "$b" || return $?
    wait_peer_routes client-b "$b_device" "$PEER_POOL" "$a" || return $?
    start_loopback_http client-b 18080 invalid-snapshot-recovery-ok || return $?
    wait_http client "http://$b:18080/" invalid-snapshot-recovery-ok || return $?
    printf 'invalid_snapshot: valid routes preceded and were removed by each duplicate/mixed/malformed stream; recovery passed\n'
}

scenario_outbound_only() {
    run_peer_smoke_case outbound_only
}

scenario_unregistered_no_fallback() {
    start_peer_stack sshd httpbin client || return $?
    start_client client ipv4 --peer-sharing=true --extra-cidr 172.28.2.0/24 || return $?
    local device unregistered=198.19.255.254 output rc curl_rc hits attempt
    device=$(tun_device client) || return $?
    compose exec -T client ip route add "$unregistered/32" dev "$device" || return $?
    assert_routes client "$device" "$PEER_POOL" "$unregistered" || return $?
    compose exec -T sshd sh -c '
        ip addr add 198.19.255.254/32 dev lo
        cat > /tmp/unregistered-response.sh <<"SH"
#!/bin/sh
printf "HTTP/1.1 200 OK\\r\\nContent-Length: 12\\r\\nConnection: close\\r\\n\\r\\nBAD-FALLBACK"
echo hit >> /tmp/unregistered-hits
SH
        chmod +x /tmp/unregistered-response.sh
        rm -f /tmp/unregistered-hits /tmp/unregistered-socat.log
    ' || return $?
    compose exec -T -d sshd sh -c '
        echo $$ > /tmp/unregistered-socat.pid
        exec socat TCP4-LISTEN:18090,bind=198.19.255.254,reuseaddr,fork EXEC:/tmp/unregistered-response.sh \
            > /tmp/unregistered-socat.log 2>&1
    ' || return $?
    wait_http sshd "http://$unregistered:18090/" BAD-FALLBACK 20 || return $?
    # The responder records its hit only after finishing the readiness response.
    # Once one hit is visible it has no later writes; never clear that evidence.
    for ((attempt = 1; attempt <= 100; attempt++)); do
        hits=$(compose exec -T sshd sh -c 'if [ -f /tmp/unregistered-hits ]; then wc -l < /tmp/unregistered-hits; else printf "0\n"; fi') || return $?
        [ "$hits" = 1 ] && break
        [ "$hits" = 0 ] || { printf 'unexpected readiness hit count %s\n' "$hits" >&2; return 1; }
        [ "$attempt" = 100 ] && { printf 'readiness responder did not finish\n' >&2; return 1; }
        sleep 0.1
    done
    wait_http client "http://$TARGET_HTTP/get" '"url":' || return $?
    output=$(compose exec -T client curl --fail --silent --show-error --max-time 4 "http://$unregistered:18090/" 2>&1) && {
        printf 'unregistered pool address reached server listener: %s\n' "$output" >&2
        return 1
    }
    rc=$?
    curl_rc=$rc
    case "$rc" in 7|28|52|56) ;; *) printf 'unexpected negative curl exit %d: %s\n' "$rc" "$output" >&2; return 1 ;; esac
    hits=$(compose exec -T sshd sh -c 'if [ -f /tmp/unregistered-hits ]; then wc -l < /tmp/unregistered-hits; else printf "0\n"; fi') || return $?
    [ "$hits" = 1 ] || { printf 'server listener hit count %s, want only the one readiness hit\n' "$hits" >&2; return 1; }
    assert_routes client "$device" "$PEER_POOL" "$unregistered" || return $?
    printf 'unregistered_no_fallback: listener retained only its readiness hit; client foreign /32 remained (curl %d)\n' "$curl_rc"
}

scenario_external_route_preserved() {
    start_peer_stack sshd client client-b || return $?
    start_client client ipv4 --peer-sharing=true || return $?
    local a a_device b b_device before after tun_route
    a=$(assigned_address client) || return $?
    a_device=$(tun_device client) || return $?
    # A same-prefix route on eth0 is foreign to the future TUN route manager.
    # Unlike a route on the TUN itself, it survives TUN destruction.
    compose exec -T client-b ip route add "$a/32" dev eth0 || return $?
    before=$(compose exec -T client-b ip -o -4 route show "$a/32" table main) || return $?
    [ -n "$before" ] || { printf 'foreign route was not installed\n' >&2; return 1; }

    export SSHIP_E2E_TRACE_RECONCILE=1
    start_client client-b ipv4 --peer-sharing=true || return $?
    b=$(assigned_address client-b) || return $?
    b_device=$(tun_device client-b) || return $?
    wait_log_count client-b 'peer host route already exists' 1 || return $?
    after=$(compose exec -T client-b ip -o -4 route show "$a/32" table main) || return $?
    [ "$after" = "$before" ] || { printf 'foreign route changed on registration: %q -> %q\n' "$before" "$after" >&2; return 1; }
    tun_route=$(compose exec -T client-b ip -o -4 route show "$a/32" dev "$b_device") || return $?
    [ -z "$tun_route" ] || { printf 'foreign route was adopted onto TUN: %s\n' "$tun_route" >&2; return 1; }
    assert_routes client "$a_device" "$PEER_POOL" "$b" || return $?

    stop_client client || return $?
    wait_peer_routes client "$a_device" "$PEER_POOL" '' || return $?
    wait_log_count client-b 'e2e: peer route reconcile complete addresses=[] error=<nil>' 1 || return $?
    after=$(compose exec -T client-b ip -o -4 route show "$a/32" table main) || return $?
    [ "$after" = "$before" ] || { printf 'foreign route changed on peer removal: %q -> %q\n' "$before" "$after" >&2; return 1; }
    stop_client client-b || return $?
    after=$(compose exec -T client-b ip -o -4 route show "$a/32" table main) || return $?
    [ "$after" = "$before" ] || { printf 'foreign route changed on Close: %q -> %q\n' "$before" "$after" >&2; return 1; }
    compose exec -T client-b ip route del "$a/32" dev eth0 || return $?
    after=$(compose exec -T client-b ip -o -4 route show "$a/32" table main) || return $?
    [ -z "$after" ] || { printf 'test-owned foreign route cleanup failed: %s\n' "$after" >&2; return 1; }
    printf 'external_route_preserved: %s survived registration rejection, peer removal and client Close unchanged\n' "$before"
}

cleanup_nested_pid_file() {
    local service=$1 path=$2 pid output rc attempt
    if ! pid=$(compose exec -T "$service" sh -c 'if [ -f "$1" ]; then cat "$1"; fi' sh "$path" 2>&1); then
        printf 'could not query nested PID file %s:%s: %s\n' "$service" "$path" "$pid" >&2
        return 1
    fi
    case "$pid" in
        '') return 0 ;;
        *[!0-9]*) printf 'invalid nested PID %q in %s:%s\n' "$pid" "$service" "$path" >&2; return 1 ;;
    esac
    if output=$(compose exec -T "$service" kill -0 "$pid" 2>&1); then
        if output=$(compose exec -T "$service" kill -TERM "$pid" 2>&1); then
            :
        else
            rc=$?
            if [[ "$output" == *'No such process'* ]]; then
                compose exec -T "$service" rm -f "$path" || return $?
                return 0
            fi
            printf 'could not terminate nested PID %s in %s:%s (exit %d): %s\n' "$pid" "$service" "$path" "$rc" "$output" >&2
            return 1
        fi
    else
        rc=$?
        [[ "$output" == *'No such process'* ]] || {
            printf 'nested PID liveness query failed for %s:%s (exit %d): %s\n' "$service" "$path" "$rc" "$output" >&2
            return 1
        }
        compose exec -T "$service" rm -f "$path" || return $?
        return 0
    fi
    for ((attempt = 1; attempt <= 100; attempt++)); do
        if output=$(compose exec -T "$service" kill -0 "$pid" 2>&1); then
            sleep 0.1
            continue
        else
            rc=$?
        fi
        [[ "$output" == *'No such process'* ]] || {
            printf 'nested PID exit query failed for %s:%s (exit %d): %s\n' "$service" "$path" "$rc" "$output" >&2
            return 1
        }
        compose exec -T "$service" rm -f "$path" || return $?
        return 0
    done
    printf 'nested PID %s from %s:%s did not stop within 10s\n' "$pid" "$service" "$path" >&2
    return 1
}

cleanup_nested_peer_smoke() {
    local rc=0 service path containers
    for service in client client-b; do
        if ! containers=$(compose ps -q "$service" 2>&1); then
            printf 'could not query nested-smoke container %s: %s\n' "$service" "$containers" >&2
            rc=1
            continue
        fi
        [ -n "$containers" ] || continue
        for path in /tmp/sship.pid /tmp/httpd.pid /tmp/udp-echo.pid; do
            cleanup_nested_pid_file "$service" "$path" || rc=1
        done
    done
    return "$rc"
}

cleanup_peer_tunneling() {
    local rc=0 containers
    cleanup_nested_peer_smoke || rc=$?
    cleanup_test_services client || rc=$?
    cleanup_test_services client-b || rc=$?
    cleanup_client client || rc=$?
    cleanup_client client-b || rc=$?
    if containers=$(compose ps -q sshd 2>&1) && [ -n "$containers" ]; then
        compose exec -T sshd sh -c '
            if [ -f /tmp/unregistered-socat.pid ]; then
                kill -TERM "$(cat /tmp/unregistered-socat.pid)" 2>/dev/null || true
            fi
            rm -f /tmp/unregistered-socat.pid /tmp/unregistered-response.sh /tmp/unregistered-hits \
                /tmp/sship-e2e-slow-writer-release
            rm -rf /tmp/sship-e2e-invalid-snapshot
        ' || rc=$?
    fi
    # Scenario assertions and owned-process cleanup are complete. Stop the
    # remaining fixture containers promptly; the runner still performs down -v.
    compose stop -t 1 || rc=$?
    : >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt" || return 1
    printf 'peer-tunneling cleanup completed (status %d)\n' "$rc" >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt" || return 1
    return "$rc"
}
