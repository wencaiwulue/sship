# Real protocol/network scenarios. The runner supplies an isolated Compose
# project and a private, subsequently redacted result directory for each case.
source e2e/lib/network.sh || return 1

SCENARIOS=("tcp_udp" "pac" "ip_versions" "half_close_delay" "udp_idle_keepalive" "custom_dns_pac" "custom_peer_pool" "large_tcp" "udp_sustained")

TARGET_HTTP=172.28.2.100
TARGET_UDP=172.28.2.101
TARGET_HALF_CLOSE=172.28.2.102
DIRECT_HTTP=172.29.0.100
IP4_HTTP=172.30.0.100
IP6_HTTP=fd00:e2e::100

use_smoke_compose() {
    COMPOSE_FILE=e2e/smoke-compose.yml
    export COMPOSE_FILE
}

expect_http_unreachable() {
    local service=$1 url=$2 output rc
    if output=$(compose exec -T "$service" curl --silent --show-error --max-time 3 "$url" 2>&1); then
        printf 'unexpected direct HTTP success for %s: %s\n' "$url" "$output" >&2
        return 1
    else
        rc=$?
    fi
    # 7 = connect failure, 28 = timeout, 52 = connected but no HTTP response.
    if [ "$rc" -ne 7 ] && [ "$rc" -ne 28 ] && [ "$rc" -ne 52 ]; then
        printf 'HTTP negative probe for %s had unexpected curl exit %d: %s\n' "$url" "$rc" "$output" >&2
        return 1
    fi
    printf 'HTTP %s is unreachable as expected (curl exited %d)\n' "$url" "$rc"
}

expect_udp_unreachable() {
    local service=$1 host=$2 port=$3 payload=$4 output rc
    output=$(compose exec -T "$service" sh -c \
        'printf %s "$1" | socat -t 1 -T 2 - UDP:"$2":"$3"' sh "$payload" "$host" "$port" 2>&1)
    rc=$?
    if [ "$rc" -ne 0 ]; then
        printf 'UDP negative probe for %s:%s failed with status %d: %s\n' "$host" "$port" "$rc" "$output" >&2
        return 1
    fi
    if [ -n "$output" ]; then
        printf 'unexpected direct UDP response from %s:%s: %s\n' "$host" "$port" "$output" >&2
        return 1
    fi
    printf 'UDP %s:%s returned no datagram as expected (probe exited %d)\n' "$host" "$port" "$rc"
}

scenario_tcp_udp() {
    use_smoke_compose
    compose_up sshd httpbin udp-echo client || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788 || return $?
    wait_http sshd "http://$TARGET_HTTP/get" '"url":' || return $?
    expect_http_unreachable client "http://$TARGET_HTTP/get" || return $?
    expect_udp_unreachable client "$TARGET_UDP" 7777 tcp-udp-before || return $?

    start_client client ipv4 --extra-cidr 172.28.2.0/24 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?
    wait_udp client "$TARGET_UDP" 7777 'first udp datagram' || return $?
    wait_udp client "$TARGET_UDP" 7777 'second' || return $?
    stop_client client || return $?
    expect_http_unreachable client "http://$TARGET_HTTP/get" || return $?
    printf 'tcp_udp: exact HTTP response and two exact UDP datagram payloads passed\n'
}

scenario_pac() {
    use_smoke_compose
    compose_up sshd httpbin direct-http pac client || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788 || return $?
    wait_http client "http://$DIRECT_HTTP/" 'direct-local-ok' || return $?
    expect_http_unreachable client "http://$TARGET_HTTP/get" || return $?

    start_client client ipv4 --mode pac --pac "http://pac/proxy.pac" --extra-cidr 172.28.2.0/24 || return $?
    wait_http client "http://$DIRECT_HTTP/" 'direct-local-ok' || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?

    # Pausing the only SSH/server path must not affect the DIRECT response,
    # while the PROXY response must stop being available.
    compose pause sshd || return $?
    wait_http client "http://$DIRECT_HTTP/" 'direct-local-ok' 5 || return $?
    expect_http_unreachable client "http://$TARGET_HTTP/get" || return $?
    compose unpause sshd || return $?
    stop_client client || return $?
    printf 'pac: DIRECT stayed on the local network; PROXY required the tunnel\n'
}

scenario_ip_versions() {
    use_smoke_compose
    SSHIP_TEST_IPV6_PROBE=1
    export SSHIP_TEST_IPV6_PROBE
    compose_up sshd sshd-v4 httpbin client || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788 || return $?
    wait_tcp sshd-v4 127.0.0.1 56788 || return $?

    start_client client ipv4 --extra-cidr 172.30.0.0/24 || return $?
    wait_http client "http://$IP4_HTTP/get" '"url": "http://172.30.0.100/get"' || return $?
    expect_http_unreachable client "http://[$IP6_HTTP]/get" || return $?
    assert_ip_routes client ipv4 || return $?
    stop_client client || return $?

    start_client client ipv6 --extra-cidr fd00:e2e::/64 || return $?
    wait_http client "http://[$IP6_HTTP]/get" '"url": "http://[fd00:e2e::100]/get"' || return $?
    expect_http_unreachable client "http://$IP4_HTTP/get" || return $?
    assert_ip_routes client ipv6 || return $?
    stop_client client || return $?

    start_client client dual --extra-cidr 172.30.0.0/24 --extra-cidr fd00:e2e::/64 || return $?
    wait_http client "http://$IP4_HTTP/get" '"url": "http://172.30.0.100/get"' || return $?
    wait_http client "http://[$IP6_HTTP]/get" '"url": "http://[fd00:e2e::100]/get"' || return $?
    assert_ip_routes client dual || return $?
    stop_client client || return $?

    # This server has no IPv6 target interface. Dual mode must retain working
    # IPv4 and reject IPv6 promptly rather than leaving a blackhole route.
    start_client client dual --ssh-addr sshd-v4:22 --extra-cidr 172.30.0.0/24 --extra-cidr fd00:e2e::/64 || return $?
    wait_http client "http://$IP4_HTTP/get" '"url": "http://172.30.0.100/get"' || return $?
    expect_http_unreachable client "http://[$IP6_HTTP]/get" || return $?
    wait_http client "http://$IP4_HTTP/get" '"url": "http://172.30.0.100/get"' 5 || return $?
    assert_ip_routes client downgraded || return $?
    compose exec -T client grep -q 'server has no IPv6 connectivity; using IPv4 only' /tmp/sship.log || return $?
    stop_client client || return $?
    printf 'ip_versions: IPv4, IPv6, dual, and IPv4-only-server downgrade passed\n'
}

scenario_half_close_delay() {
    use_smoke_compose
    compose_up sshd half-close client || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788 || return $?
    wait_tcp half-close 127.0.0.1 18082 || return $?
    start_client client ipv4 --extra-cidr 172.28.2.0/24 || return $?
    compose exec -T client python3 - "$TARGET_HALF_CLOSE" 18082 <<'PY' || return $?
import socket
import sys
import time

host, port = sys.argv[1], int(sys.argv[2])
started = time.monotonic()
with socket.create_connection((host, port), timeout=5) as conn:
    conn.settimeout(5)
    conn.sendall(b"GET /half-close HTTP/1.1\r\nHost: half-close\r\n\r\n")
    conn.shutdown(socket.SHUT_WR)
    chunks = []
    while True:
        chunk = conn.recv(65536)
        if not chunk:
            break
        chunks.append(chunk)
elapsed = time.monotonic() - started
response = b"".join(chunks)
body = b"half-close-delay-complete"
head = b"HTTP/1.1 200 OK\r\nContent-Length: " + str(len(body)).encode() + b"\r\nConnection: close\r\n\r\n"
assert response == head + body, (response, head + body)
assert elapsed >= 0.18, elapsed
print(f"half_close_delay: complete delayed body received after {elapsed:.3f}s")
PY
    stop_client client || return $?
}

observe_udp_idle_reaping() {
    local attempt output rc count line sl local_address remote state started=0 saw_two=0 now elapsed
    local evidence=$E2E_CURRENT_RESULT_DIR/udp-flow-counts.txt
    : >"$evidence" || return 1
    for ((attempt = 1; attempt <= 320; attempt++)); do
        output=$(compose exec -T sshd cat /proc/net/udp 2>&1) || {
            rc=$?
            printf 'server UDP socket query exited %d: %s\n' "$rc" "$output" >>"$evidence"
            return 1
        }
        count=0
        while read -r sl local_address remote state line; do
            # 172.28.2.101:7777 in /proc's little-endian hexadecimal form.
            if [ "$remote" = 65021CAC:1E61 ]; then
                count=$((count + 1))
            fi
        done <<<"$output"
        now=$(date +%s)
        if [ "$count" -ge 2 ] && [ "$saw_two" -eq 0 ]; then
            saw_two=1
            started=$now
            printf 'both UDP server flows observed at %s\n' "$started" >>"$evidence"
        elif [ "$saw_two" -eq 1 ] && [ "$count" -eq 1 ]; then
            elapsed=$((now - started))
            printf 'idle flow reaped; one keepalive flow remains after %ds\n' "$elapsed" >>"$evidence"
            if [ "$elapsed" -ge 55 ] && [ "$elapsed" -le 75 ]; then
                return 0
            fi
            return 1
        elif [ "$saw_two" -eq 1 ] && [ "$count" -eq 0 ]; then
            printf 'keepalive flow also disappeared unexpectedly\n' >>"$evidence"
            return 1
        fi
        sleep 0.25
    done
    printf 'timed out waiting for two flows then one flow (last count %d)\n' "$count" >>"$evidence"
    return 1
}

scenario_udp_idle_keepalive() {
    use_smoke_compose
    compose_up sshd udp-echo client || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788 || return $?
    start_client client ipv4 --extra-cidr 172.28.2.0/24 || return $?
    local observer client_rc
    observe_udp_idle_reaping &
    observer=$!
    compose exec -T client python3 - "$TARGET_UDP" 7777 <<'PY'
import socket
import sys
import time

host, port = sys.argv[1], int(sys.argv[2])
keepalive = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
idle = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
for sock in (keepalive, idle):
    sock.settimeout(5)
    sock.connect((host, port))
for sock, payload in ((keepalive, b"keepalive-start"), (idle, b"idle-start")):
    sock.send(payload)
    assert sock.recv(65535) == payload
print(f"keepalive_port={keepalive.getsockname()[1]} idle_port={idle.getsockname()[1]}", flush=True)

# Both flows start together. The idle flow crosses the existing 60-second
# timeout while zero-length datagrams rearm only the keepalive flow. Absolute
# schedule times avoid a tight loop and keep this case below 120 seconds.
started = time.monotonic()
for schedule in (15, 30, 45, 60, 65):
    remaining = schedule - (time.monotonic() - started)
    if remaining > 0:
        time.sleep(remaining)
    keepalive.send(b"")
    assert keepalive.recv(65535) == b"", "zero-length echo was not preserved"
    print(f"zero-length keepalive at {time.monotonic() - started:.1f}s", flush=True)

keepalive.send(b"keepalive-after-idle-timeout")
assert keepalive.recv(65535) == b"keepalive-after-idle-timeout"
# Leave both client sockets present while the observer proves that only the
# idle server-side flow was reaped. Do not send on idle: that would be a new flow.
time.sleep(2)
keepalive.close()
idle.close()
print("udp_idle_keepalive: zero-length flow survived 65s; idle flow was reaped")
PY
    client_rc=$?
    if ! wait "$observer"; then
        printf 'UDP server flow observer failed; see udp-flow-counts.txt\n' >&2
        return 1
    fi
    [ "$client_rc" -eq 0 ] || return "$client_rc"
    stop_client client || return $?
}

scenario_custom_dns_pac() {
    use_smoke_compose
    SSHIP_TEST_DNS_SERVER=172.28.1.53
    export SSHIP_TEST_DNS_SERVER
    compose_up sshd httpbin pac dns-server client || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788 || return $?
    write_client_pac_config client dual "http://pac/proxy.pac" || return $?
    start_client client dual --config /tmp/e2e-client.yaml --extra-cidr 172.28.2.0/24 || return $?
    assert_client_dns client 172.28.1.53 || return $?
    local dns_answer
    dns_answer=$(compose exec -T client nslookup custom.test 172.28.1.53) || return $?
    [[ "$dns_answer" == *"$TARGET_HTTP"* ]] || { printf 'custom DNS answer was %s\n' "$dns_answer" >&2; return 1; }
    wait_http client "http://custom.test/get" '"url": "http://custom.test/get"' || return $?
    stop_client client || return $?

    # No service listens on this PAC address. Startup must fail closed rather
    # than falling back to global mode and exposing a working tunnel route.
    write_client_pac_config client dual "http://172.28.1.54/missing.pac" || return $?
    if start_client client dual --config /tmp/e2e-client.yaml --extra-cidr 172.28.2.0/24; then
        printf 'custom_dns_pac: unavailable PAC URL unexpectedly started\n' >&2
        return 1
    fi
    assert_client_stopped client || return $?
    expect_http_unreachable client "http://$TARGET_HTTP/get" || return $?
    printf 'custom_dns_pac: custom DNS/PAC worked; PAC fetch failure aborted startup\n'
}

scenario_custom_peer_pool() {
    use_smoke_compose
    SSHIP_PEER_ADDRESS_POOL=10.42.0.0/24
    export SSHIP_PEER_ADDRESS_POOL
    compose_up sshd client client-b || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788 || return $?
    start_client client ipv4 --peer-sharing=true || return $?
    start_client client-b ipv4 --peer-sharing=true || return $?

    local a b a_device b_device
    a=$(assigned_address client) || return $?
    b=$(assigned_address client-b) || return $?
    [ "$a" = 10.42.0.2 ] || { printf 'client A address %s, want 10.42.0.2\n' "$a" >&2; return 1; }
    [ "$b" = 10.42.0.3 ] || { printf 'client B address %s, want 10.42.0.3\n' "$b" >&2; return 1; }
    a_device=$(tun_device client) || return $?
    b_device=$(tun_device client-b) || return $?
    assert_routes client "$a_device" 10.42.0.0/24 "$b" || return $?
    assert_routes client-b "$b_device" 10.42.0.0/24 "$a" || return $?

    # Start both services only after registration. No client pool option or
    # whole-pool extra CIDR is used anywhere in this scenario.
    start_loopback_http client 18080 'custom-pool-http-ok' || return $?
    start_loopback_udp client 18081 || return $?
    wait_http client-b "http://$a:18080/" 'custom-pool-http-ok' || return $?
    wait_udp client-b "$a" 18081 'custom-pool-udp-ok' || return $?
    stop_test_service client http 18080 || return $?
    stop_test_service client udp 18081 || return $?
    stop_client client || return $?
    stop_client client-b || return $?
    assert_routes client "$a_device" 10.42.0.0/24 '' || return $?
    assert_routes client-b "$b_device" 10.42.0.0/24 '' || return $?
    printf 'custom_peer_pool: 10.42.0.0/24 issued .2/.3 with dynamic TCP/UDP and exact /32 routes\n'
}

# large_tcp receives 8 MiB through the tunnel and checks every byte. That
# takes about 15 seconds on a quiet runner, but has exceeded the default
# 120 seconds on a heavily loaded one. The scenario checks correctness, not
# speed, so it gets a larger budget and keeps its assertions unchanged.
timeout_large_tcp() { printf '300\n'; }

scenario_large_tcp() {
    use_smoke_compose
    compose_up sshd half-close client || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788 || return $?
    compose exec -T half-close sh -c 'rm -f /tmp/e2e-large-tcp.ready; cat > /tmp/e2e-large-tcp.py' <<'PY' || return $?
import hashlib
import socket

payload = bytes(range(256)) * (8 * 1024 * 1024 // 256)
digest = hashlib.sha256(payload).hexdigest()
listener = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
listener.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
listener.bind(("0.0.0.0", 18084))
listener.listen(1)
with open("/tmp/e2e-large-tcp.ready", "w") as ready:
    ready.write("listening\n")
conn, _ = listener.accept()
with conn:
    header = f"{len(payload)} {digest}\n".encode()
    conn.sendall(header + payload)
    conn.shutdown(socket.SHUT_WR)
conn.close()
listener.close()
PY
    compose exec -T -d half-close python3 -u /tmp/e2e-large-tcp.py || return $?
    local attempt
    for ((attempt = 1; attempt <= 50; attempt++)); do
        if compose exec -T half-close test -f /tmp/e2e-large-tcp.ready; then break; fi
        [ "$attempt" -eq 50 ] && { printf 'large TCP target did not listen\n' >&2; return 1; }
        sleep 0.1
    done
    start_client client ipv4 --extra-cidr 172.28.2.0/24 || return $?
    compose exec -T client python3 - "$TARGET_HALF_CLOSE" 18084 <<'PY' || return $?
import hashlib
import socket
import sys
import time

host, port = sys.argv[1], int(sys.argv[2])
expected_length = 8 * 1024 * 1024
expected_digest = "7d212b9c884f5c77896de960ae17cc341cda43b14d6a971f34ca29ebd4badf7f"
started = time.monotonic()
with socket.create_connection((host, port), timeout=10) as conn:
    conn.settimeout(30)
    data = bytearray()
    while b"\n" not in data:
        chunk = conn.recv(4096)
        assert chunk, "large TCP header was truncated"
        data.extend(chunk)
    header, initial = bytes(data).split(b"\n", 1)
    length_text, digest = header.decode().split(" ", 1)
    length = int(length_text)
    assert length == expected_length, (length, expected_length)
    assert digest == expected_digest, (digest, expected_digest)
    body = bytearray(initial)
    while len(body) < length:
        chunk = conn.recv(min(262144, length - len(body)))
        assert chunk, f"large TCP body truncated at {len(body)}/{length}"
        body.extend(chunk)
    assert len(body) == length
    assert conn.recv(1) == b"", "large TCP response contained trailing bytes"
actual_digest = hashlib.sha256(body).hexdigest()
assert actual_digest == expected_digest, (actual_digest, expected_digest)
print(f"large_tcp: received exactly {len(body)} bytes with SHA-256 {actual_digest} in {time.monotonic() - started:.3f}s")
PY
    stop_client client || return $?
}

scenario_udp_sustained() {
    use_smoke_compose
    compose_up sshd udp-echo client || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788 || return $?
    start_client client ipv4 --extra-cidr 172.28.2.0/24 || return $?
    compose exec -T client python3 - "$TARGET_UDP" 7777 <<'PY' || return $?
import socket
import sys
import time

host, port = sys.argv[1], int(sys.argv[2])
datagrams = 4096
payload_length = 1000
received = 0
started = time.monotonic()
with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
    sock.settimeout(5)
    sock.connect((host, port))
    for sequence in range(datagrams):
        prefix = f"udp-sequence-{sequence:06d}:".encode()
        payload = prefix + bytes([sequence % 251]) * (payload_length - len(prefix))
        assert len(payload) == payload_length
        sock.send(payload)
        try:
            response = sock.recv(2048)
        except socket.timeout as exc:
            raise AssertionError(f"lost UDP datagram {sequence}; received={received}") from exc
        assert response == payload, f"UDP payload/order mismatch at {sequence}: received={received}"
        received += 1
assert received == datagrams
elapsed = time.monotonic() - started
print(f"udp_sustained: {received}/{datagrams} exact {payload_length}-byte datagrams, loss=0, {elapsed:.3f}s")
PY
    stop_client client || return $?
}

cleanup_protocol_network() {
    local rc=0
    if [ "${COMPOSE_FILE:-}" = e2e/smoke-compose.yml ]; then
        cleanup_test_services client || rc=$?
        cleanup_test_services client-b || rc=$?
        cleanup_client client || rc=$?
        cleanup_client client-b || rc=$?
    fi
    : >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt" || return 1
    printf 'protocol/network cleanup completed (status %d)\n' "$rc" >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt" || return 1
    return "$rc"
}
