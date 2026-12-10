# Lifecycle and synchronous-cleanup scenarios. Every query fails closed: an
# empty route/process listing is evidence only when the commanding query worked.
source e2e/lib/network.sh || return 1
source e2e/lib/faults.sh || return 1

SCENARIOS=("prepare_failure" "start_failure" "sigterm" "sigkill" "server_active_close" "concurrent_close" "route_failure_retry" "worker_panic" "external_route_preserved" "subscription_recovery")

COMPOSE_FILE=e2e/smoke-compose.yml
export COMPOSE_FILE
TARGET_HTTP=172.28.2.100
TARGET_UDP=172.28.2.101
PEER_POOL=198.19.0.0/16

lifecycle_pid() {
    local service=$1 output rc
    output=$(compose exec -T "$service" cat /tmp/e2e-client.pid 2>&1) || {
        rc=$?
        printf 'could not read %s client PID (exit %d): %s\n' "$service" "$rc" "$output" >&2
        return 1
    }
    case "$output" in ''|*[!0-9]*) printf 'invalid %s client PID %q\n' "$service" "$output" >&2; return 1 ;; esac
    printf '%s\n' "$output"
}

lifecycle_wait_log() {
    local service=$1 text=$2 wanted=${3:-1} attempts=${4:-60} attempt log count rc
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        log=$(compose exec -T "$service" cat /tmp/sship.log 2>&1) || {
            rc=$?
            printf 'could not read %s log (exit %d): %s\n' "$service" "$rc" "$log" >&2
            return 1
        }
        count=$(grep -Fc "$text" <<<"$log" || true)
        if [ "$count" -ge "$wanted" ]; then
            return 0
        fi
        sleep 0.25
    done
    printf 'timed out waiting for %q x%d in %s log:\n%s\n' "$text" "$wanted" "$service" "$log" >&2
    return 1
}

lifecycle_wait_file() {
    local service=$1 path=$2 text=$3 attempts=${4:-60} attempt output rc
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        if output=$(compose exec -T "$service" cat "$path" 2>&1); then
            if [[ "$output" == *"$text"* ]]; then
                return 0
            fi
        else
            rc=$?
            if [ "$attempt" -eq "$attempts" ]; then
                printf 'could not read %s:%s (exit %d): %s\n' "$service" "$path" "$rc" "$output" >&2
                return 1
            fi
        fi
        sleep 0.25
    done
    printf 'timed out waiting for %q in %s:%s; last content: %s\n' "$text" "$service" "$path" "$output" >&2
    return 1
}

lifecycle_assert_process_absent() {
    local service=$1 pid=$2 output rc
    case "$pid" in ''|*[!0-9]*) printf 'invalid absent-process PID %q\n' "$pid" >&2; return 1 ;; esac
    if output=$(compose exec -T "$service" kill -0 "$pid" 2>&1); then
        printf '%s client PID %s is still running\n' "$service" "$pid" >&2
        return 1
    else
        rc=$?
    fi
    [[ "$output" == *'No such process'* ]] || {
        printf '%s PID absence was not proved (exit %d): %s\n' "$service" "$rc" "$output" >&2
        return 1
    }
    printf '%s client PID %s is absent\n' "$service" "$pid"
}

lifecycle_wait_process_absent() {
    local service=$1 pid=$2 attempts=${3:-40} attempt
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        if lifecycle_assert_process_absent "$service" "$pid" >/dev/null 2>&1; then
            printf '%s client PID %s exited\n' "$service" "$pid"
            return 0
        fi
        sleep 0.25
    done
    lifecycle_assert_process_absent "$service" "$pid"
}

lifecycle_reset_dns() {
    local service=$1
    compose exec -T "$service" sh -c '
        umount /etc/resolv.conf 2>/dev/null || true
        printf "nameserver 127.0.0.11\n" > /etc/resolv.conf
    '
}

lifecycle_assert_dns_restored() {
    local service=$1 output rc
    output=$(compose exec -T "$service" cat /etc/resolv.conf 2>&1) || {
        rc=$?
        printf 'could not query restored DNS on %s (exit %d): %s\n' "$service" "$rc" "$output" >&2
        return 1
    }
    [ "$output" = 'nameserver 127.0.0.11' ] || {
        printf '%s DNS was not restored to its exact pre-client value: %q\n' "$service" "$output" >&2
        return 1
    }
    printf '%s DNS restored exactly\n' "$service"
}

lifecycle_assert_kernel_clean() {
    local service=$1 device=${2:-}
    compose exec -T "$service" python3 - "$device" "$PEER_POOL" <<'PY'
import ipaddress
import subprocess
import sys

captured_device, pool_text = sys.argv[1:]
def query(*args):
    result = subprocess.run(args, capture_output=True, text=True)
    if result.returncode != 0:
        print(result.stdout, result.stderr, file=sys.stderr)
        raise SystemExit(f"query {args!r} exited {result.returncode}")
    return result.stdout

links = query("ip", "-o", "link", "show")
names = [line.split(":", 2)[1].strip() for line in links.splitlines()]
tuns = [name for name in names if name.startswith("tun") or name.startswith("utun")]
assert not tuns, f"TUN devices remain: {tuns}; links={links}"
if captured_device:
    assert captured_device not in names, f"captured TUN {captured_device} remains"
routes4 = query("ip", "-o", "-4", "route", "show", "table", "all")
routes6 = query("ip", "-o", "-6", "route", "show", "table", "all")
for line in (routes4 + routes6).splitlines():
    fields = line.replace("\\", " ").split()
    if not fields:
        continue
    destination = fields[1] if fields[0] in {"unicast", "local", "broadcast", "multicast", "throw", "unreachable", "blackhole", "prohibit", "nat"} and len(fields) > 1 else fields[0]
    assert destination != "172.28.2.0/24", f"target route remains: {line}"
    try:
        network = ipaddress.ip_network(destination)
    except ValueError:
        continue
    if network.version == 4 and network.network_address in ipaddress.ip_network(pool_text):
        raise AssertionError(f"peer route remains: {line}")
print("no TUN, target route, or peer-pool route remains")
PY
}

lifecycle_ssh_session_count() {
    local output rc count
    output=$(compose exec -T sshd netstat -tn 2>&1) || {
        rc=$?
        printf 'netstat SSH query exited %d: %s\n' "$rc" "$output" >&2
        return "$rc"
    }
    count=$(awk 'NR > 2 && $4 ~ /:22$/ && $6 == "ESTABLISHED" { count++ } END { print count + 0 }' <<<"$output") || return $?
    printf '%s\n' "$count"
}

lifecycle_wait_ssh_sessions() {
    local wanted=$1 attempts=${2:-40} attempt output rc
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        output=$(lifecycle_ssh_session_count 2>&1) || {
            rc=$?
            printf 'SSH session query failed (exit %d): %s\n' "$rc" "$output" >&2
            return 1
        }
        case "$output" in ''|*[!0-9]*) printf 'invalid SSH session count %q\n' "$output" >&2; return 1 ;; esac
        if [ "$output" -eq "$wanted" ]; then
            printf 'established SSH session count is %s\n' "$wanted"
            return 0
        fi
        sleep 0.25
    done
    printf 'established SSH session count %s, want %s\n' "$output" "$wanted" >&2
    return 1
}

lifecycle_expect_start_failure() {
    local service=$1
    shift
    if start_client "$service" "$@"; then
        printf '%s unexpectedly reached Running under a startup fault\n' "$service" >&2
        return 1
    fi
    return 0
}

lifecycle_wait_routes() {
    local service=$1 device=$2 expected=$3 attempts=${4:-60} attempt output rc
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        if output=$(assert_routes "$service" "$device" "$PEER_POOL" "$expected" 2>&1); then
            printf '%s\n' "$output"
            return 0
        else
            rc=$?
        fi
        sleep 0.25
    done
    printf 'route condition failed (exit %d): %s\n' "$rc" "$output" >&2
    return 1
}

scenario_prepare_failure() {
    compose_up sshd client || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788 || return $?
    lifecycle_reset_dns client || return $?
    # The unavailable PAC is loaded after SSH, remote DNS and IPv6 probing.
    lifecycle_expect_start_failure client ipv4 --mode pac --pac http://172.28.1.54/missing.pac --extra-cidr 172.28.2.0/24 || return $?
    local pid log sshd_log
    pid=$(lifecycle_pid client) || return $?
    lifecycle_assert_process_absent client "$pid" || return $?
    log=$(compose exec -T client cat /tmp/sship.log 2>&1) || return $?
    [[ "$log" == *'load PAC:'* && "$log" != *'sship is up'* ]] || { printf 'prepare failure did not follow the expected post-SSH path: %s\n' "$log" >&2; return 1; }
    sshd_log=$(compose logs sshd 2>&1) || return $?
    [[ "$sshd_log" == *'Accepted password for root'* ]] || { printf 'SSH acquisition was not observed: %s\n' "$sshd_log" >&2; return 1; }
    lifecycle_wait_ssh_sessions 0 || return $?
    lifecycle_assert_kernel_clean client || return $?
    lifecycle_assert_dns_restored client || return $?
    printf 'prepare_failure: post-SSH PAC failure closed SSH and left no TUN/routes/DNS changes\n'
}

scenario_start_failure() {
    compose_up sshd client || return $?
    lifecycle_reset_dns client || return $?
    SSHIP_E2E_START_FAILURE=1
    export SSHIP_E2E_START_FAILURE
    lifecycle_expect_start_failure client ipv4 --extra-cidr 172.28.2.0/24 || return $?
    lifecycle_wait_log client 'e2e: injected start failure after stack/TUN acquisition' 1 5 || return $?
    local pid device
    pid=$(lifecycle_pid client) || return $?
    device=$(tun_device client) || return $?
    lifecycle_assert_process_absent client "$pid" || return $?
    lifecycle_wait_ssh_sessions 0 || return $?
    lifecycle_assert_kernel_clean client "$device" || return $?
    lifecycle_assert_dns_restored client || return $?
    printf 'start_failure: acquired stack/TUN/DNS/SSH Runtime was synchronously rolled back\n'
}

scenario_sigterm() {
    compose_up sshd httpbin udp-echo client || return $?
    lifecycle_reset_dns client || return $?
    start_client client ipv4 --extra-cidr 172.28.2.0/24 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?
    wait_udp client "$TARGET_UDP" 7777 sigterm-before || return $?
    local pid device
    pid=$(lifecycle_pid client) || return $?
    device=$(tun_device client) || return $?
    stop_client client || return $?
    lifecycle_assert_process_absent client "$pid" || return $?
    lifecycle_wait_ssh_sessions 0 || return $?
    lifecycle_assert_kernel_clean client "$device" || return $?
    lifecycle_assert_dns_restored client || return $?
    printf 'sigterm: real client exited after restoring DNS and removing TUN/routes\n'
}

scenario_sigkill() {
    compose_up sshd httpbin client || return $?
    start_client client ipv4 --extra-cidr 172.28.2.0/24 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?
    local pid device dns_after
    pid=$(lifecycle_pid client) || return $?
    device=$(tun_device client) || return $?
    compose exec -T client kill -KILL "$pid" || return $?
    lifecycle_wait_process_absent client "$pid" || return $?
    lifecycle_wait_ssh_sessions 0 || return $?
    # SIGKILL cannot run deferred Go cleanup. Assert only externally observable
    # kernel/process aftermath; userspace resolv.conf restoration is not claimed.
    lifecycle_assert_kernel_clean client "$device" || return $?
    dns_after=$(compose exec -T client cat /etc/resolv.conf 2>&1) || return $?
    printf 'sigkill: PID/TUN/routes disappeared through process/kernel aftermath; DNS observed without a destructor claim: %q\n' "$dns_after"
}

scenario_server_active_close() {
    compose_up sshd httpbin udp-echo client || return $?
    compose exec -T -d udp-echo socat 'TCP4-LISTEN:18083,bind=0.0.0.0,reuseaddr,fork' ECHO || return $?
    wait_tcp udp-echo 127.0.0.1 18083 || return $?
    # Dial the server by its tunnel-network address. This scenario stops and
    # restarts the sshd container, and Docker's embedded DNS was seen to
    # answer SERVFAIL for the container name for a while after that; the
    # reconnect must measure the server-side close, not the name lookup.
    start_client client ipv4 --ssh-addr 172.28.1.2:22 --extra-cidr 172.28.2.0/24 || return $?
    compose exec -T client sh -c 'cat >/tmp/e2e-active.py' <<'PY' || return $?
import os
import socket
import sys
import time

with open('/tmp/e2e-active.log', 'w', buffering=1) as evidence:
    try:
        tcp = socket.create_connection((sys.argv[1], 18083), timeout=5)
        tcp.settimeout(5)
        tcp.sendall(b'active-tcp-ready')
        assert tcp.recv(65536) == b'active-tcp-ready'
        udp = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        udp.settimeout(5)
        udp.connect((sys.argv[2], 7777))
        udp.send(b'active-udp-ready')
        assert udp.recv(65535) == b'active-udp-ready'
        print('active-flows-ready', file=evidence)
        tcp.settimeout(0.25)
        # Keep both sockets open across the server stop. Once the replacement
        # session is ready, the old TCP connection must never echo through it.
        deadline = time.monotonic() + 30
        while not os.path.exists('/tmp/e2e-reconnected'):
            if time.monotonic() > deadline:
                raise TimeoutError('replacement session was not announced')
            try:
                if not tcp.recv(65536):
                    print('active-flow-stale-rejected', file=evidence)
                    raise SystemExit(0)
            except socket.timeout:
                pass
        tcp.sendall(b'stale-flow-must-not-echo')
        tcp.settimeout(3)
        try:
            response = tcp.recv(65536)
            if response:
                raise AssertionError(f'stale flow echoed through new session: {response!r}')
        except socket.timeout:
            pass
        print('active-flow-stale-rejected', file=evidence)
        tcp.close()
        udp.close()
    except (ConnectionResetError, BrokenPipeError, ConnectionAbortedError):
        print('active-flow-stale-rejected', file=evidence)
    except Exception as exc:
        print(f'active-driver-error: {exc!r}', file=evidence)
        raise
PY
    compose exec -T -d client sh -c 'echo $$ >/tmp/e2e-active.pid; exec python3 -u /tmp/e2e-active.py "$1" "$2"' sh "$TARGET_UDP" "$TARGET_UDP" || return $?
    lifecycle_wait_file client /tmp/e2e-active.log active-flows-ready || return $?
    lifecycle_wait_ssh_sessions 1 || return $?
    local pid
    pid=$(lifecycle_pid client) || return $?
    compose stop -t 1 sshd || return $?
    # The cause is logged once per outage and may be the peer subscription
    # or the tunnel, whichever noticed the close first.
    lifecycle_wait_log client 'reconnecting:' 1 80 || return $?
    compose start sshd || return $?
    wait_tcp sshd 127.0.0.1 22 40 || return $?
    wait_tcp sshd 127.0.0.1 56788 40 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' 60 || return $?
    wait_udp client "$TARGET_UDP" 7777 active-close-new-udp 40 || return $?
    lifecycle_wait_log client 'sship is up' 2 20 || return $?
    compose exec -T client touch /tmp/e2e-reconnected || return $?
    lifecycle_wait_file client /tmp/e2e-active.log active-flow-stale-rejected 40 || return $?
    local current
    current=$(lifecycle_pid client) || return $?
    [ "$current" = "$pid" ] || { printf 'client process was replaced instead of supervised reconnect\n' >&2; return 1; }
    lifecycle_wait_ssh_sessions 1 || return $?
    stop_client client || return $?
    lifecycle_wait_ssh_sessions 0 || return $?
    printf 'server_active_close: stale active TCP could not echo; fresh TCP/UDP and exactly one SSH session replaced the stopped server session\n'
}

scenario_concurrent_close() {
    compose_up sshd client client-b || return $?
    lifecycle_reset_dns client-b || return $?
    start_client client ipv4 --peer-sharing=true || return $?
    local a
    a=$(assigned_address client) || return $?
    SSHIP_E2E_TRACE_CLEANUP=1
    export SSHIP_E2E_TRACE_CLEANUP
    start_client client-b ipv4 --peer-sharing=true || return $?
    local pid device log deletions tun_closes
    pid=$(lifecycle_pid client-b) || return $?
    device=$(tun_device client-b) || return $?
    lifecycle_wait_routes client-b "$device" "$a" || return $?
    # Two stop actions are issued without waiting for the first one. ESRCH on
    # the second is acceptable only because both target the same real PID.
    compose exec -T client-b sh -c '
        kill -TERM "$1" & first=$!
        kill -TERM "$1" 2>/tmp/e2e-second-stop.err & second=$!
        wait "$first" || true
        wait "$second" || true
    ' sh "$pid" || return $?
    lifecycle_wait_process_absent client-b "$pid" || return $?
    lifecycle_assert_kernel_clean client-b "$device" || return $?
    lifecycle_assert_dns_restored client-b || return $?
    log=$(compose exec -T client-b cat /tmp/sship.log 2>&1) || return $?
    deletions=$(grep -Fc "e2e: deleting peer route $a" <<<"$log" || true)
    tun_closes=$(grep -Fc 'tun device closed' <<<"$log" || true)
    [ "$deletions" -eq 1 ] && [ "$tun_closes" -eq 1 ] || {
        printf 'overlapping stops produced route deletions=%s TUN closes=%s, want exactly one each:\n%s\n' "$deletions" "$tun_closes" "$log" >&2
        return 1
    }
    [[ "$log" != *"delete peer route $a during close:"* ]] || {
        printf 'peer route cleanup ran after TUN teardown and failed: %s\n' "$log" >&2
        return 1
    }
    stop_client client || return $?
    printf 'concurrent_close: overlapping SIGTERM actions produced one peer-route/TUN cleanup sequence\n'
}

scenario_route_failure_retry() {
    compose_up sshd client client-b || return $?
    start_client client ipv4 --peer-sharing=true || return $?
    local a b_device log
    a=$(assigned_address client) || return $?
    start_loopback_http client 18080 route-retry-http || return $?
    start_loopback_udp client 18081 || return $?
    SSHIP_E2E_ROUTE_FAIL_ADD=$a
    SSHIP_E2E_ROUTE_FAIL_DELETE=$a
    export SSHIP_E2E_ROUTE_FAIL_ADD SSHIP_E2E_ROUTE_FAIL_DELETE
    start_client client-b ipv4 --peer-sharing=true || return $?
    b_device=$(tun_device client-b) || return $?
    lifecycle_wait_log client-b "e2e: injected route add failure for $a" || return $?
    # The fault log is the barrier. A fast retry may already have converged, so
    # never assert an immediate intermediate route state here.
    lifecycle_wait_log client-b "peer route reconciliation degraded: add peer route $a:" || return $?
    log=$(compose exec -T client-b cat /tmp/sship.log 2>&1) || return $?
    [[ "$log" == *"add peer route $a:"* && "$log" == *'injected route add failure'* ]] || { printf 'add diagnostic lacks address/failure: %s\n' "$log" >&2; return 1; }
    lifecycle_wait_routes client-b "$b_device" "$a" || return $?
    wait_http client-b "http://$a:18080/" route-retry-http || return $?
    wait_udp client-b "$a" 18081 route-retry-after-add || return $?

    stop_client client || return $?
    lifecycle_wait_log client-b "e2e: injected route delete failure for $a" || return $?
    lifecycle_wait_log client-b "peer route reconciliation degraded: delete peer route $a:" || return $?
    log=$(compose exec -T client-b cat /tmp/sship.log 2>&1) || return $?
    [[ "$log" == *"delete peer route $a during close:"* || "$log" == *"delete peer route $a:"* ]] || { printf 'delete diagnostic lacks affected address: %s\n' "$log" >&2; return 1; }
    lifecycle_wait_routes client-b "$b_device" '' || return $?
    stop_client client-b || return $?
    printf 'route_failure_retry: one-shot add/delete faults named %s, retried, and converged\n' "$a"
}

scenario_worker_panic() {
    compose_up sshd client client-b || return $?
    lifecycle_reset_dns client-b || return $?
    start_client client ipv4 --peer-sharing=true || return $?
    local a pid device log
    a=$(assigned_address client) || return $?
    SSHIP_E2E_WORKER_PANIC=$a
    export SSHIP_E2E_WORKER_PANIC
    # Startup may win the race with the asynchronous snapshot worker; either
    # way the injected panic must become the terminal result, never silent Up.
    local start_rc
    if start_client client-b ipv4 --peer-sharing=true; then
        :
    else
        start_rc=$?
        # A failed startup is acceptable only when the fresh log independently
        # proves that the expected worker panic, not infrastructure, caused it.
        lifecycle_wait_log client-b "peer-route-manager panic: e2e worker panic for $a" 1 5 || return "$start_rc"
    fi
    lifecycle_wait_log client-b "peer-route-manager panic: e2e worker panic for $a" 1 30 || return $?
    pid=$(lifecycle_pid client-b) || return $?
    device=$(tun_device client-b) || return $?
    lifecycle_wait_process_absent client-b "$pid" || return $?
    log=$(compose exec -T client-b cat /tmp/sship.log 2>&1) || return $?
    [[ "$log" == *'panic:'* && "$log" == *'goroutine '* ]] || { printf 'worker panic lacked terminal stack diagnostics: %s\n' "$log" >&2; return 1; }
    [[ "$log" != *'peer subscription interrupted; reconnecting:'* && "$log" != *'session interrupted; reconnecting:'* ]] || { printf 'worker panic was hidden by a reconnect\n' >&2; return 1; }
    lifecycle_assert_kernel_clean client-b "$device" || return $?
    lifecycle_assert_dns_restored client-b || return $?
    stop_client client || return $?
    printf 'worker_panic: post-acquisition route-worker panic terminated the session with stack diagnostics and cleanup\n'
}

lifecycle_assert_foreign_route() {
    local service=$1 address=$2 present=$3
    compose exec -T "$service" python3 - "$address" "$present" <<'PY'
import ipaddress
import subprocess
import sys
address, present = sys.argv[1], sys.argv[2] == "present"
query = subprocess.run(["ip", "-o", "-4", "route", "show", "table", "all"], capture_output=True, text=True)
if query.returncode != 0:
    print(query.stdout, query.stderr, file=sys.stderr)
    raise SystemExit(query.returncode)
expected = ipaddress.ip_network(address + "/32")
matching = []
for line in query.stdout.splitlines():
    fields = line.replace("\\", " ").split()
    if not fields or " dev eth0 " not in f" {line} ":
        continue
    try:
        destination = ipaddress.ip_network(fields[0])
    except ValueError:
        continue
    if destination == expected:
        matching.append(line)
if present and len(matching) != 1:
    raise SystemExit(f"foreign {expected} via eth0 not preserved: {query.stdout}")
if not present and matching:
    raise SystemExit(f"cleanup left foreign {expected}: {matching}")
print(f"foreign {expected} via eth0 present={present}")
PY
}

scenario_external_route_preserved() {
    compose_up sshd client client-b || return $?
    start_client client ipv4 --peer-sharing=true || return $?
    local a log
    a=$(assigned_address client) || return $?
    # A same-prefix route on eth0 is foreign to the future TUN route manager.
    # Unlike a route on the TUN itself, it survives TUN destruction and therefore
    # provides a meaningful assertion after client Close.
    compose exec -T client-b ip route add "$a/32" dev eth0 || return $?
    printf 'address=%s\n' "$a" >"$E2E_CURRENT_RESULT_DIR/foreign-route" || return $?
    lifecycle_assert_foreign_route client-b "$a" present || return $?
    SSHIP_E2E_TRACE_RECONCILE=1
    export SSHIP_E2E_TRACE_RECONCILE
    start_client client-b ipv4 --peer-sharing=true || return $?
    lifecycle_wait_log client-b "add peer route $a:" 1 30 || return $?
    log=$(compose exec -T client-b cat /tmp/sship.log 2>&1) || return $?
    [[ "$log" == *"$a"* && "$log" == *'peer host route already exists'* ]] || { printf 'foreign route was not rejected as unowned: %s\n' "$log" >&2; return 1; }
    lifecycle_assert_foreign_route client-b "$a" present || return $?
    stop_client client || return $?
    lifecycle_wait_ssh_sessions 1 40 || return $?
    lifecycle_wait_log client-b 'e2e: peer route reconcile complete addresses=[] error=<nil>' 1 40 || return $?
    # The empty desired set has been applied before checking peer-removal
    # survival. Client Close is a separate observation below.
    lifecycle_assert_foreign_route client-b "$a" present || return $?
    stop_client client-b || return $?
    lifecycle_assert_foreign_route client-b "$a" present || return $?
    compose exec -T client-b ip route del "$a/32" dev eth0 || return $?
    lifecycle_assert_foreign_route client-b "$a" absent || return $?
    rm -f "$E2E_CURRENT_RESULT_DIR/foreign-route" || return $?
    printf 'external_route_preserved: foreign eth0 route survived snapshot removal and client Close\n'
}

scenario_subscription_recovery() {
    compose_up sshd client client-b || return $?
    start_client client ipv4 --peer-sharing=true || return $?
    start_loopback_http client 18080 subscription-http || return $?
    start_loopback_udp client 18081 || return $?
    SSHIP_E2E_CLOSE_CONTROL=1
    export SSHIP_E2E_CLOSE_CONTROL
    start_client client-b ipv4 --peer-sharing=true || return $?
    local a b pid device current
    a=$(assigned_address client) || return $?
    b=$(assigned_address client-b) || return $?
    pid=$(lifecycle_pid client-b) || return $?
    device=$(tun_device client-b) || return $?
    wait_http client-b "http://$a:18080/" subscription-http || return $?
    wait_udp client-b "$a" 18081 subscription-before || return $?
    compose exec -T client-b kill -USR1 "$pid" || return $?
    lifecycle_wait_log client-b 'e2e: closing peer control stream' 1 15 || return $?
    lifecycle_wait_log client-b 'peer subscription interrupted; reconnecting:' 1 40 || return $?
    lifecycle_wait_log client-b 'sship is up' 2 60 || return $?
    lifecycle_wait_log client-b '本机虚拟内网地址:' 2 30 || return $?
    lifecycle_wait_routes client-b "$device" "$a" || return $?
    wait_http client-b "http://$a:18080/" subscription-http 40 || return $?
    wait_udp client-b "$a" 18081 subscription-after 40 || return $?
    current=$(lifecycle_pid client-b) || return $?
    [ "$current" = "$pid" ] || { printf 'subscription recovery replaced the CLI process\n' >&2; return 1; }
    [ "$(assigned_address client-b)" = "$b" ] || { printf 'fresh registration changed preferred peer address\n' >&2; return 1; }
    lifecycle_wait_ssh_sessions 2 || return $?
    stop_client client-b || return $?
    stop_client client || return $?
    printf 'subscription_recovery: only control EOF caused a fresh session/full snapshot and restored peer TCP/UDP\n'
}

cleanup_lifecycle_cleanup() {
    local rc=0 containers service address
    fault_restore_all || rc=$?
    cleanup_test_services client || rc=$?
    cleanup_test_services client-b || rc=$?
    cleanup_client client || rc=$?
    cleanup_client client-b || rc=$?
    if [ -f "$E2E_CURRENT_RESULT_DIR/foreign-route" ]; then
        address=''
        while IFS='=' read -r key value; do [ "$key" = address ] && address=$value; done <"$E2E_CURRENT_RESULT_DIR/foreign-route"
        containers=$(compose ps -q client-b 2>&1) || rc=$?
        if [ -n "$containers" ] && [ -n "$address" ]; then
            compose exec -T client-b sh -c 'ip route del "$1/32" dev eth0 2>/dev/null || true' sh "$address" || rc=$?
        fi
    fi
    for service in client client-b; do
        containers=$(compose ps -q "$service" 2>&1) || { rc=$?; continue; }
        [ -n "$containers" ] || continue
        compose exec -T "$service" sh -c '
            if [ -f /tmp/e2e-active.pid ]; then
                pid=$(cat /tmp/e2e-active.pid)
                kill "$pid" 2>/dev/null || true
                rm -f /tmp/e2e-active.pid
            fi
        ' || rc=$?
    done
    : >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt" || return 1
    printf 'lifecycle cleanup completed (status %d)\n' "$rc" >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt" || return 1
    return "$rc"
}
