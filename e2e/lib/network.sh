# Network helpers for real-container scenarios. Every state query is captured
# before parsing so a failed Docker/ip/log query cannot become an empty success.

wait_tcp() {
    local service=$1 host=$2 port=$3 attempts=${4:-30} attempt output rc
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        if output=$(compose exec -T "$service" nc -z -w 1 "$host" "$port" 2>&1); then
            return 0
        else
            rc=$?
        fi
        if [ "$attempt" -eq "$attempts" ]; then
            printf 'TCP %s:%s on %s did not become ready (exit %d): %s\n' \
                "$host" "$port" "$service" "$rc" "$output" >&2
            return 1
        fi
        sleep 0.5
    done
}

wait_http() {
    local service=$1 url=$2 expected=$3 attempts=${4:-30} attempt output rc
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        if output=$(compose exec -T "$service" sh -c '
            if command -v curl >/dev/null 2>&1; then
                curl --fail --silent --show-error --max-time 3 "$1"
            else
                wget -q -T 3 -O - "$1"
            fi
        ' sh "$url" 2>&1); then
            if [[ "$output" == *"$expected"* ]]; then
                printf '%s\n' "$output"
                return 0
            fi
            printf 'HTTP %s response did not contain %q: %s\n' "$url" "$expected" "$output" >&2
        else
            rc=$?
            printf 'HTTP %s probe exited %d: %s\n' "$url" "$rc" "$output" >&2
        fi
        if [ "$attempt" -eq "$attempts" ]; then
            return 1
        fi
        sleep 0.5
    done
}

wait_udp() {
    local service=$1 host=$2 port=$3 expected=$4 attempts=${5:-20} attempt output rc
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        if output=$(compose exec -T "$service" sh -c \
            'printf %s "$1" | socat -t 1 -T 2 - UDP:"$2":"$3"' sh "$expected" "$host" "$port" 2>&1); then
            if [ "$output" = "$expected" ]; then
                printf 'UDP %s:%s echoed %q\n' "$host" "$port" "$output"
                return 0
            fi
            printf 'UDP %s:%s response %q, want %q\n' "$host" "$port" "$output" "$expected" >&2
        else
            rc=$?
            printf 'UDP %s:%s probe exited %d: %s\n' "$host" "$port" "$rc" "$output" >&2
        fi
        if [ "$attempt" -eq "$attempts" ]; then
            return 1
        fi
        sleep 0.5
    done
}

assigned_address() {
    local service=$1 log line address=''
    if ! log=$(compose exec -T "$service" cat /tmp/sship.log 2>&1); then
        printf 'could not read %s client log: %s\n' "$service" "$log" >&2
        return 1
    fi
    while IFS= read -r line; do
        if [[ "$line" =~ 本机虚拟内网地址:\ ([0-9]+\.[0-9]+\.[0-9]+\.[0-9]+) ]]; then
            address=${BASH_REMATCH[1]}
        fi
    done <<<"$log"
    if [ -z "$address" ]; then
        printf 'no assigned peer address in %s log\n' "$service" >&2
        return 1
    fi
    printf '%s\n' "$address"
}

tun_device() {
    local service=$1 log line device=''
    if ! log=$(compose exec -T "$service" cat /tmp/sship.log 2>&1); then
        printf 'could not read %s TUN log: %s\n' "$service" "$log" >&2
        return 1
    fi
    while IFS= read -r line; do
        if [[ "$line" =~ \[tun\].*name:\ ([^,[:space:]]+) ]]; then
            device=${BASH_REMATCH[1]}
        fi
    done <<<"$log"
    if [ -z "$device" ]; then
        printf 'no TUN device in %s log\n' "$service" >&2
        return 1
    fi
    printf '%s\n' "$device"
}

# Assert that every route in the pool is an exact main-table unicast /32 on
# the captured TUN, and that the complete host-route set equals the expected
# peer addresses. An empty fourth argument requires the empty set.
assert_routes() {
    local service=$1 device=$2 pool=$3 expected=${4:-}
    [ -n "$device" ] || { printf 'empty TUN device for %s\n' "$service" >&2; return 1; }
    compose exec -T "$service" python3 - "$device" "$pool" "$expected" <<'PY'
import ipaddress
import shlex
import subprocess
import sys

device, pool_text, expected_text = sys.argv[1:]
pool = ipaddress.ip_network(pool_text)
expected = {ipaddress.ip_address(value) for value in expected_text.split()}
query = subprocess.run(["ip", "-o", "-4", "route", "show", "table", "all"], capture_output=True, text=True)
if query.returncode != 0:
    print(query.stdout, query.stderr, file=sys.stderr)
    raise SystemExit(f"IPv4 route query exited {query.returncode}")
actual = set()
errors = []
for line in query.stdout.splitlines():
    fields = shlex.split(line.replace("\\", " "))
    if not fields:
        continue
    kind = "unicast"
    if fields[0] in {"unicast", "local", "broadcast", "multicast", "throw", "unreachable", "blackhole", "prohibit", "nat"}:
        kind = fields.pop(0)
    if not fields:
        continue
    try:
        destination = ipaddress.ip_network(fields[0])
    except ValueError:
        continue
    if destination.network_address not in pool or destination.version != pool.version:
        continue
    attributes = fields[1:]
    table = "main"
    route_device = None
    for index, value in enumerate(attributes[:-1]):
        if value == "table":
            table = attributes[index + 1]
        if value == "dev":
            route_device = attributes[index + 1]
    if kind != "unicast" or destination.prefixlen != 32 or table != "main" or route_device != device:
        errors.append(line)
        continue
    actual.add(destination.network_address)
if errors:
    raise SystemExit("forbidden/misplaced pool routes:\n" + "\n".join(errors))
if actual != expected:
    raise SystemExit(f"pool host routes {sorted(map(str, actual))}, want {sorted(map(str, expected))}")
print(f"exact {pool} host routes: {sorted(map(str, actual))}")
PY
}

assert_ip_routes() {
    local service=$1 mode=$2 device
    device=$(tun_device "$service") || return 1
    compose exec -T "$service" python3 - "$device" "$mode" <<'PY'
import subprocess
import sys

device, mode = sys.argv[1:]
def routes(family):
    query = subprocess.run(["ip", "-o", family, "route", "show", "table", "all"], capture_output=True, text=True)
    if query.returncode != 0:
        print(query.stdout, query.stderr, file=sys.stderr)
        raise SystemExit(f"{family} route query exited {query.returncode}")
    return query.stdout.splitlines()

v4 = routes("-4")
v6 = routes("-6")
v4_target = [line for line in v4 if line.split()[0] == "172.30.0.0/24"]
v6_target = [line for line in v6 if line.split()[0] == "fd00:e2e::/64"]
if mode in {"ipv4", "dual", "downgraded"}:
    assert len(v4_target) == 1 and f" dev {device} " in f" {v4_target[0]} ", (device, v4)
else:
    assert not v4_target, v4_target
if mode in {"ipv6", "dual"}:
    assert len(v6_target) == 1 and f" dev {device} " in f" {v6_target[0]} ", (device, v6)
elif mode == "downgraded":
    # A downgraded client may retain configured v6 routes, but they must not
    # become explicit blackholes and IPv4 must remain usable after v6 fails.
    assert not any(line.split()[0] in {"blackhole", "unreachable", "prohibit"} for line in v4 + v6), (v4, v6)
else:
    assert not v6_target, v6_target
print(f"{mode}: target routes match the enabled IP versions on {device}")
PY
}

start_client() {
    local service=$1 stack=$2 output pid attempt rc require_address=1 argument name
    local hook_env=()
    for name in SSHIP_E2E_CLOSE_CONTROL SSHIP_E2E_CLOSE_DATA SSHIP_E2E_RELEASE_BASE_URL SSHIP_E2E_RELEASE_TAG \
        SSHIP_E2E_START_FAILURE SSHIP_E2E_ROUTE_FAIL_ADD SSHIP_E2E_ROUTE_FAIL_DELETE \
        SSHIP_E2E_WORKER_PANIC SSHIP_E2E_TRACE_CLEANUP SSHIP_E2E_TRACE_RECONCILE \
        SSHIP_E2E_CLIENT_ID SSHIP_E2E_PREFERRED_ADDRESS SSHIP_E2E_CONNECTIVITY_INTERVAL_MS; do
        if [ -n "${!name:-}" ]; then
            hook_env+=(-e "$name=${!name}")
        fi
    done
    # Bash 3.2 treats an empty array expansion as unbound under `set -u`.
    hook_env+=(-e SSHIP_E2E_RUNNER=1)
    shift 2
    for argument in "$@"; do
        if [ "$argument" = --peer-sharing=false ]; then
            require_address=0
        fi
    done
    compose exec -T "$service" sh -c '
        umount /etc/resolv.conf 2>/dev/null || true
        printf "nameserver 127.0.0.11\n" > /etc/resolv.conf
        rm -f /tmp/sship.log /tmp/e2e-client.pid' || return $?
    compose exec -T -d "${hook_env[@]}" "$service" sh -c '
        echo $$ > /tmp/e2e-client.pid
        stack=$1
        shift
        exec sship client --ssh-addr sshd:22 --ssh-username root --ssh-password testpassword \
            --port 56788 --install-server=false --stack "$stack" "$@" > /tmp/sship.log 2>&1
    ' sh "$stack" "$@" || return $?

    for ((attempt = 1; attempt <= 40; attempt++)); do
        output=$(compose exec -T "$service" cat /tmp/e2e-client.pid 2>&1) || {
            rc=$?
            printf 'could not query %s PID (exit %d): %s\n' "$service" "$rc" "$output" >&2
            return 1
        }
        pid=$output
        if compose exec -T "$service" grep -q 'sship is up' /tmp/sship.log 2>/dev/null; then
            # Registration is asynchronous with respect to the up log line.
            if [ "$require_address" -eq 0 ] || assigned_address "$service" >/dev/null 2>&1; then
                printf '%s client is up with PID %s\n' "$service" "$pid"
                return 0
            fi
        fi
        output=$(compose exec -T "$service" kill -0 "$pid" 2>&1) || {
            rc=$?
            compose exec -T "$service" cat /tmp/sship.log >&2 || true
            printf '%s exited during startup (liveness exit %d): %s\n' "$service" "$rc" "$output" >&2
            return 1
        }
        sleep 0.25
    done
    compose exec -T "$service" cat /tmp/sship.log >&2 || true
    printf '%s did not start within 10s\n' "$service" >&2
    return 1
}

stop_client() {
    local service=$1 pid output attempt rc
    pid=$(compose exec -T "$service" cat /tmp/e2e-client.pid 2>&1) || {
        rc=$?
        printf 'could not query %s client PID (exit %d): %s\n' "$service" "$rc" "$pid" >&2
        return 1
    }
    case "$pid" in ''|*[!0-9]*) printf 'invalid %s PID %q\n' "$service" "$pid" >&2; return 1 ;; esac
    output=$(compose exec -T "$service" kill -0 "$pid" 2>&1) || {
        rc=$?
        printf 'could not confirm %s client is running (exit %d): %s\n' "$service" "$rc" "$output" >&2
        return 1
    }
    compose exec -T "$service" kill -TERM "$pid" || return $?
    for ((attempt = 1; attempt <= 40; attempt++)); do
        if output=$(compose exec -T "$service" kill -0 "$pid" 2>&1); then
            sleep 0.25
        else
            if [[ "$output" != *'No such process'* ]]; then
                printf '%s client liveness query failed: %s\n' "$service" "$output" >&2
                return 1
            fi
            compose exec -T "$service" rm -f /tmp/e2e-client.pid || return $?
            printf '%s client stopped\n' "$service"
            return 0
        fi
    done
    printf '%s client PID %s did not stop within 10s\n' "$service" "$pid" >&2
    return 1
}

start_loopback_http() {
    local service=$1 port=$2 body=$3
    compose exec -T "$service" rm -f "/tmp/e2e-http-$port.pid" "/tmp/e2e-http-$port.log" || return $?
    compose exec -T -d "$service" sh -c '
        port=$1
        body=$2
        mkdir -p "/tmp/e2e-http-$port"
        printf "%s\n" "$body" > "/tmp/e2e-http-$port/index.html"
        echo $$ > "/tmp/e2e-http-$port.pid"
        exec busybox-extras httpd -f -p "127.0.0.1:$port" -h "/tmp/e2e-http-$port" \
            > "/tmp/e2e-http-$port.log" 2>&1
    ' sh "$port" "$body" || return $?
    wait_tcp "$service" 127.0.0.1 "$port" 20
}

start_loopback_udp() {
    local service=$1 port=$2
    compose exec -T "$service" rm -f "/tmp/e2e-udp-$port.pid" "/tmp/e2e-udp-$port.log" || return $?
    compose exec -T -d "$service" sh -c '
        port=$1
        echo $$ > "/tmp/e2e-udp-$port.pid"
        exec socat "UDP4-LISTEN:$port,bind=127.0.0.1,reuseaddr,fork" ECHO \
            > "/tmp/e2e-udp-$port.log" 2>&1
    ' sh "$port" || return $?
    wait_udp "$service" 127.0.0.1 "$port" loopback-ready 10
}

stop_test_service() {
    local service=$1 kind=$2 port=$3 pid output attempt rc
    local pidfile="/tmp/e2e-$kind-$port.pid"
    pid=$(compose exec -T "$service" cat "$pidfile" 2>&1) || {
        rc=$?
        printf 'could not query %s %s PID (exit %d): %s\n' "$service" "$kind" "$rc" "$pid" >&2
        return 1
    }
    case "$pid" in ''|*[!0-9]*) printf 'invalid %s PID %q\n' "$kind" "$pid" >&2; return 1 ;; esac
    output=$(compose exec -T "$service" kill -0 "$pid" 2>&1) || {
        rc=$?
        printf '%s %s PID query failed (exit %d): %s\n' "$service" "$kind" "$rc" "$output" >&2
        return 1
    }
    compose exec -T "$service" kill -TERM "$pid" || return $?
    for ((attempt = 1; attempt <= 20; attempt++)); do
        if output=$(compose exec -T "$service" kill -0 "$pid" 2>&1); then
            sleep 0.25
        else
            if [[ "$output" != *'No such process'* ]]; then
                printf '%s %s liveness query failed: %s\n' "$service" "$kind" "$output" >&2
                return 1
            fi
            compose exec -T "$service" rm -f "$pidfile" || return $?
            return 0
        fi
    done
    printf '%s %s service PID %s did not stop\n' "$service" "$kind" "$pid" >&2
    return 1
}

cleanup_client() {
    local service=$1 containers pid output rc
    if ! containers=$(compose ps -q "$service" 2>&1); then
        printf 'could not query %s container: %s\n' "$service" "$containers" >&2
        return 1
    fi
    [ -n "$containers" ] || return 0
    if ! pid=$(compose exec -T "$service" sh -c 'if [ -f /tmp/e2e-client.pid ]; then cat /tmp/e2e-client.pid; fi' 2>&1); then
        printf 'could not query %s client PID: %s\n' "$service" "$pid" >&2
        return 1
    fi
    case "$pid" in
        '') return 0 ;;
        *[!0-9]*) printf 'invalid cleanup PID %q\n' "$pid" >&2; return 1 ;;
    esac
    if output=$(compose exec -T "$service" kill -0 "$pid" 2>&1); then
        compose exec -T "$service" kill -TERM "$pid" || return $?
    else
        rc=$?
        [[ "$output" == *'No such process'* ]] || {
            printf '%s cleanup liveness query exited %d: %s\n' "$service" "$rc" "$output" >&2
            return 1
        }
    fi
    compose exec -T "$service" rm -f /tmp/e2e-client.pid
}

cleanup_test_services() {
    local service=$1 containers port kind pid output rc
    if ! containers=$(compose ps -q "$service" 2>&1); then
        printf 'could not query %s service container: %s\n' "$service" "$containers" >&2
        return 1
    fi
    [ -n "$containers" ] || return 0
    for kind in http udp; do
        for port in 18080 18081; do
            if ! pid=$(compose exec -T "$service" sh -c 'if [ -f "$1" ]; then cat "$1"; fi' sh "/tmp/e2e-$kind-$port.pid" 2>&1); then
                printf 'could not query %s/%s PID: %s\n' "$kind" "$port" "$pid" >&2
                return 1
            fi
            case "$pid" in
                '') continue ;;
                *[!0-9]*) printf 'invalid service cleanup PID %q\n' "$pid" >&2; return 1 ;;
            esac
            if output=$(compose exec -T "$service" kill -0 "$pid" 2>&1); then
                compose exec -T "$service" kill -TERM "$pid" || return $?
            else
                rc=$?
                [[ "$output" == *'No such process'* ]] || {
                    printf '%s %s cleanup liveness query exited %d: %s\n' "$service" "$kind" "$rc" "$output" >&2
                    return 1
                }
            fi
            compose exec -T "$service" rm -f "/tmp/e2e-$kind-$port.pid" || return $?
        done
    done
}

write_client_pac_config() {
    local service=$1 stack=$2 pac=$3
    compose exec -T "$service" sh -c '
        printf "mode: pac\npac: %s\nstack: %s\n" "$1" "$2" > /tmp/e2e-client.yaml
    ' sh "$pac" "$stack"
}

assert_client_dns() {
    local service=$1 expected=$2 output
    if ! output=$(compose exec -T "$service" cat /etc/resolv.conf 2>&1); then
        printf 'could not query client DNS: %s\n' "$output" >&2
        return 1
    fi
    if ! grep -Fx "nameserver $expected" <<<"$output" >/dev/null; then
        printf 'client resolver %q does not contain custom server %s\n' "$output" "$expected" >&2
        return 1
    fi
    printf 'client custom DNS: %s\n' "$output"
}

assert_client_stopped() {
    local service=$1 pid output rc
    pid=$(compose exec -T "$service" cat /tmp/e2e-client.pid 2>&1) || {
        rc=$?
        printf 'failed-start PID query exited %d: %s\n' "$rc" "$pid" >&2
        return 1
    }
    case "$pid" in ''|*[!0-9]*) printf 'invalid failed-start PID %q\n' "$pid" >&2; return 1 ;; esac
    if output=$(compose exec -T "$service" kill -0 "$pid" 2>&1); then
        printf 'failed-start client PID %s is still running\n' "$pid" >&2
        return 1
    else
        rc=$?
        if [[ "$output" != *'No such process'* ]]; then
            printf 'failed-start liveness query exited %d without proving absence: %s\n' "$rc" "$output" >&2
            return 1
        fi
    fi
    if ! output=$(compose exec -T "$service" cat /tmp/sship.log 2>&1); then
        printf 'failed-start log query failed: %s\n' "$output" >&2
        return 1
    fi
    [[ "$output" == *'parse PAC'* ]] || { printf 'missing PAC failure in log: %s\n' "$output" >&2; return 1; }
    [[ "$output" != *'sship is up'* ]] || { printf 'failed PAC startup announced up\n' >&2; return 1; }
    if ! output=$(compose exec -T "$service" ip -o -4 route show 172.28.2.0/24 2>&1); then
        printf 'failed-start route query failed: %s\n' "$output" >&2
        return 1
    fi
    [ -z "$output" ] || { printf 'failed PAC startup left route: %s\n' "$output" >&2; return 1; }
}
