# Failure injection and reconnect scenarios. Fault state is persisted below the
# private result directory because the parent shell performs cleanup after the
# scenario child exits (or is killed by the timeout wrapper).
source e2e/lib/network.sh || return 1
source e2e/lib/faults.sh || return 1

SCENARIOS=("bad_auth" "host_key_change" "auto_install" "sshd_restart" "network_disconnect" "netem_delay_loss" "control_interruption" "data_interruption" "peer_restart" "peer_stale_lease" "permanent_no_retry" "connectivity_check" "reconnect_persists")

COMPOSE_FILE=e2e/smoke-compose.yml
export COMPOSE_FILE
TARGET_HTTP=172.28.2.100
# Static address of the dns-server service in e2e/smoke-compose.yml.
DNS_FORWARDER=172.28.1.53
TARGET_UDP=172.28.2.101
TARGET_HALF_CLOSE=172.28.2.102
PEER_POOL=198.19.0.0/16

client_pid() {
    local service=$1 output rc
    output=$(compose exec -T "$service" cat /tmp/e2e-client.pid 2>&1) || {
        rc=$?
        printf 'could not read %s client PID (exit %d): %s\n' "$service" "$rc" "$output" >&2
        return 1
    }
    case "$output" in ''|*[!0-9]*) printf 'invalid %s client PID %q\n' "$service" "$output" >&2; return 1 ;; esac
    printf '%s\n' "$output"
}

wait_log_count() {
    local service=$1 text=$2 wanted=$3 attempts=${4:-40} attempt log count rc
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        log=$(compose exec -T "$service" cat /tmp/sship.log 2>&1) || {
            rc=$?
            printf 'could not read %s log (exit %d): %s\n' "$service" "$rc" "$log" >&2
            return 1
        }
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

wait_file_text() {
    local service=$1 path=$2 text=$3 attempts=${4:-40} attempt output rc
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

assert_client_pid() {
    local service=$1 expected=$2 actual
    actual=$(client_pid "$service") || return 1
    [ "$actual" = "$expected" ] || { printf '%s PID changed: got %s, want %s\n' "$service" "$actual" "$expected" >&2; return 1; }
    compose exec -T "$service" kill -0 "$actual" >/dev/null || return $?
}

assert_failed_client() {
    local service=$1 required=$2 output rc
    output=$(compose exec -T "$service" cat /tmp/e2e-client.pid 2>&1) || return $?
    case "$output" in ''|*[!0-9]*) printf 'invalid failed client PID %q\n' "$output" >&2; return 1 ;; esac
    if output=$(compose exec -T "$service" kill -0 "$output" 2>&1); then
        printf 'failed client is still running\n' >&2
        return 1
    else
        rc=$?
        [[ "$output" == *'No such process'* ]] || { printf 'failed-client liveness was not proved (exit %d): %s\n' "$rc" "$output" >&2; return 1; }
    fi
    output=$(compose exec -T "$service" cat /tmp/sship.log 2>&1) || return $?
    [[ "$output" == *"$required"* ]] || { printf 'client log lacks %q: %s\n' "$required" "$output" >&2; return 1; }
    [[ "$output" != *'sship is up'* ]] || { printf 'failed client announced up\n' >&2; return 1; }
    [[ "$output" != *'reconnecting:'* ]] || { printf 'permanent failure entered reconnect loop: %s\n' "$output" >&2; return 1; }
    output=$(compose exec -T "$service" sh -c 'ip -o link show; ip -o -4 route show 172.28.2.0/24' 2>&1) || return $?
    [[ "$output" != *': tun'* && "$output" != *': utun'* ]] || { printf 'failed client left a TUN device: %s\n' "$output" >&2; return 1; }
    [[ "$output" != *'172.28.2.0/24'* ]] || { printf 'failed client left target route: %s\n' "$output" >&2; return 1; }
    printf '%s failed with %q and left no TUN/target route\n' "$service" "$required"
}

expect_start_failure() {
    local service=$1 stack=$2
    shift 2
    if start_client "$service" "$stack" "$@"; then
        printf '%s unexpectedly started\n' "$service" >&2
        return 1
    fi
}

restart_sshd_process() {
    compose exec -T sshd sh -c '
        pids=$(pidof sshd 2>/dev/null || true)
        for pid in $pids; do kill "$pid" || exit; done
    ' || return $?
    compose exec -T -d sshd sh -c 'exec /usr/sbin/sshd -D -e >/tmp/e2e-sshd.log 2>&1' || return $?
    wait_tcp sshd 127.0.0.1 22 30
}

listener_probe() {
    local service=$1
    compose exec -T "$service" sh -c '
        output=$(socat -T1 - TCP:127.0.0.1:56788 2>&1)
        rc=$?
        if [ "$rc" -eq 0 ]; then
            printf "LISTENER_CONFIRMED\n"
            exit 0
        fi
        if [ "$rc" -eq 1 ]; then
            case "$output" in
                *"Connection refused"*) printf "NO_LISTENER_CONFIRMED\n"; exit 0 ;;
            esac
        fi
        printf "%s\n" "$output" >&2
        exit "$rc"
    '
}

assert_no_listener() {
    local service=$1 output rc
    output=$(listener_probe "$service" 2>&1) || {
        rc=$?
        printf 'listener-absence probe on %s failed (exit %d): %s\n' "$service" "$rc" "$output" >&2
        return 1
    }
    [ "$output" = NO_LISTENER_CONFIRMED ] || { printf 'listener absence lacked exact marker: %s\n' "$output" >&2; return 1; }
    printf '%s: NO_LISTENER_CONFIRMED\n' "$service"
}

assert_listener() {
    local service=$1 output rc
    output=$(listener_probe "$service" 2>&1) || {
        rc=$?
        printf 'listener-presence probe on %s failed (exit %d): %s\n' "$service" "$rc" "$output" >&2
        return 1
    }
    [ "$output" = LISTENER_CONFIRMED ] || { printf 'listener presence lacked exact marker: %s\n' "$output" >&2; return 1; }
    printf '%s: LISTENER_CONFIRMED\n' "$service"
}

cleanup_auto_install_oneoff() {
    local name="$COMPOSE_PROJECT_NAME-sshd-1" ids rc
    ids=$(docker ps -a -q --filter "name=^/${name}$" 2>&1) || {
        rc=$?
        printf 'could not query auto-install one-off (exit %d): %s\n' "$rc" "$ids" >&2
        return 1
    }
    if [ -n "$ids" ]; then
        docker rm -f "$name" || return $?
    fi
    rm -f "$E2E_CURRENT_RESULT_DIR/auto-install-oneoff"
}

scenario_bad_auth() {
    compose_up sshd client || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788 || return $?
    expect_start_failure client ipv4 --ssh-password definitely-wrong --known-hosts-path /tmp/e2e-bad-auth-hosts --extra-cidr 172.28.2.0/24 || return $?
    assert_failed_client client 'ssh authentication failed' || return $?
    compose exec -T client grep -q 'unable to authenticate' /tmp/sship.log || return $?
    printf 'bad_auth: wrong password was classified as authentication failure without retry or TUN\n'
}

scenario_host_key_change() {
    compose_up sshd httpbin client || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788 || return $?
    compose exec -T sshd sh -c '
        rm -rf /tmp/e2e-original-host-keys
        mkdir -p /tmp/e2e-original-host-keys
        cp -a /etc/ssh/ssh_host_* /tmp/e2e-original-host-keys/
        ssh-keyscan sshd 2>/dev/null
    ' >"$E2E_CURRENT_RESULT_DIR/original-known-hosts" || return $?
    [ -s "$E2E_CURRENT_RESULT_DIR/original-known-hosts" ] || { printf 'empty ssh-keyscan result\n' >&2; return 1; }
    compose cp "$E2E_CURRENT_RESULT_DIR/original-known-hosts" client:/tmp/e2e-known-hosts || return $?
    start_client client ipv4 --known-hosts-path /tmp/e2e-known-hosts --extra-cidr 172.28.2.0/24 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?
    stop_client client || return $?
    local original_sum
    original_sum=$(compose exec -T client sha256sum /tmp/e2e-known-hosts) || return $?

    compose exec -T sshd sh -c '
        rm -f /etc/ssh/ssh_host_*
        ssh-keygen -A
    ' || return $?
    restart_sshd_process || return $?
    expect_start_failure client ipv4 --known-hosts-path /tmp/e2e-known-hosts --extra-cidr 172.28.2.0/24 || return $?
    assert_failed_client client 'host key mismatch' || return $?
    [ "$(compose exec -T client sha256sum /tmp/e2e-known-hosts)" = "$original_sum" ] || { printf 'pinned profile changed on rejection\n' >&2; return 1; }

    # An absent profile retains the product's accept-and-warn TOFU behavior; it
    # does not silently overwrite the separate pinned profile.
    start_client client ipv4 --known-hosts-path /tmp/e2e-tofu-hosts --extra-cidr 172.28.2.0/24 || return $?
    compose exec -T client grep -q 'not in known_hosts; accepting with fingerprint' /tmp/sship.log || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?
    stop_client client || return $?

    compose exec -T sshd sh -c '
        rm -f /etc/ssh/ssh_host_*
        cp -a /tmp/e2e-original-host-keys/. /etc/ssh/
    ' || return $?
    restart_sshd_process || return $?
    start_client client ipv4 --known-hosts-path /tmp/e2e-known-hosts --extra-cidr 172.28.2.0/24 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?
    stop_client client || return $?
    printf 'host_key_change: pinned change failed without retry; TOFU and restored original key passed\n'
}

make_release_fixture() {
    local valid=$1 version output rc
    if ! output=$(compose exec -T client sship version 2>&1); then
        rc=$?
        printf 'could not query e2e binary version (exit %d): %s\n' "$rc" "$output" >&2
        return 1
    fi
    # Auto-install downloads by release tag, which `sship version` reports on
    # the Release line. The Version line carries the full build version
    # (tag + build timestamp), which is not a release name.
    version=''
    while IFS= read -r line; do
        if [[ "$line" =~ Release:[[:space:]]*(v[^[:space:]]+) ]]; then version=${BASH_REMATCH[1]}; fi
    done <<<"$output"
    [ -n "$version" ] || { printf 'e2e binary has no released version: %s\n' "$output" >&2; return 1; }
    SSHIP_E2E_RELEASE_TAG=$version
    export SSHIP_E2E_RELEASE_TAG
    compose exec -T client python3 - "$version" "$valid" <<'PY'
import hashlib
import os
import sys
import zipfile

version, valid = sys.argv[1:]
root = "/tmp/e2e-release"
os.makedirs(root + "/bin", exist_ok=True)
binary = root + "/bin/sship"
digest = hashlib.sha256(open(binary, "rb").read()).hexdigest()
if valid != "valid":
    digest = "0" * 64
with open(root + "/checksums.txt", "w") as f:
    f.write(digest + "  bin/sship\n")
asset = root + f"/{version}/sship_{version}_linux_{os.uname().machine}.zip"
# Go and uname use the same arm64 spelling; normalize the other common name.
asset = asset.replace("aarch64.zip", "arm64.zip").replace("x86_64.zip", "amd64.zip")
os.makedirs(os.path.dirname(asset), exist_ok=True)
with zipfile.ZipFile(asset, "w", zipfile.ZIP_DEFLATED) as z:
    z.write(binary, "bin/sship")
    z.write(root + "/checksums.txt", "checksums.txt")
print(asset)
PY
}

stop_installed_server() {
    compose exec -T sshd sh -c '
        pids=$(pidof sship 2>/dev/null || true)
        for pid in $pids; do kill "$pid" || exit; done
    ' || return $?
    local attempt output rc
    for ((attempt = 1; attempt <= 20; attempt++)); do
        output=$(listener_probe sshd 2>&1) || {
            rc=$?
            printf 'installed-server probe failed (exit %d): %s\n' "$rc" "$output" >&2
            return 1
        }
        case "$output" in
            NO_LISTENER_CONFIRMED) return 0 ;;
            LISTENER_CONFIRMED) sleep 0.25 ;;
            *) printf 'unknown listener probe result: %s\n' "$output" >&2; return 1 ;;
        esac
    done
    printf 'installed server listener did not stop\n' >&2
    return 1
}

set_auto_install_server_state() {
    local state=$1
    case "$state" in
        pre-install|running|stopped) ;;
        *) printf 'invalid auto-install server state: %s\n' "$state" >&2; return 2 ;;
    esac
    printf '%s\n' "$state" >"$E2E_CURRENT_RESULT_DIR/auto-install-server.state"
}

scenario_auto_install() {
    set_auto_install_server_state pre-install || return $?
    compose_up client httpbin udp-echo || return $?
    compose_build sshd || return $?
    # Establish recovery before compose run can create the one-off. The cleanup
    # helper treats a confirmed absent container as already cleaned, but daemon
    # query failures remain failures.
    : >"$E2E_CURRENT_RESULT_DIR/auto-install-oneoff" || return $?
    trap 'rc=$?; cleanup_auto_install_oneoff; cleanup_rc=$?; if [ "$rc" -ne 0 ]; then exit "$rc"; fi; exit "$cleanup_rc"' EXIT
    # A one-off container keeps the pinned sshd service configuration but runs
    # only SSH: no sship listener exists until the product installs it.
    compose run -d --no-deps --name "$COMPOSE_PROJECT_NAME-sshd-1" sshd sh -c 'exec /usr/sbin/sshd -D -e' || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    assert_no_listener sshd || return $?
    compose exec -T client rm -rf /tmp/e2e-release || return $?
    compose exec -T client mkdir -p /tmp/e2e-release/bin || return $?
    compose cp "$SSHIP_BINARY" client:/tmp/e2e-release/bin/sship || return $?
    compose exec -T client chmod 755 /tmp/e2e-release/bin/sship || return $?
    make_release_fixture valid || return $?
    compose exec -T -d client sh -c '
        echo $$ >/tmp/e2e-release-http.pid
        exec python3 -m http.server 18090 --bind 0.0.0.0 --directory /tmp/e2e-release >/tmp/e2e-release-http.log 2>&1
    ' || return $?
    wait_tcp client 127.0.0.1 18090 || return $?

    SSHIP_E2E_RELEASE_BASE_URL=http://client:18090
    export SSHIP_E2E_RELEASE_BASE_URL
    start_client client ipv4 --ssh-addr "$COMPOSE_PROJECT_NAME-sshd-1:22" --install-server=true --extra-cidr 172.28.2.0/24 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?
    wait_udp client "$TARGET_UDP" 7777 auto-install-valid || return $?
    compose exec -T sshd test -x /root/.local/bin/sship || return $?
    assert_listener sshd || return $?
    set_auto_install_server_state running || return $?
    stop_client client || return $?
    # Exercise the real failure-diagnostic path while the installed server is
    # alive. The one-off has no Compose PID file, so this proves exact-process
    # discovery, SIGQUIT and stack capture before any server/container teardown.
    compose stop httpbin || return $?
    collect_diagnostics || return $?
    grep -q 'SIGQUIT sent to container PID' "$E2E_CURRENT_RESULT_DIR/stacks.txt" || return $?
    grep -q 'SIGQUIT: quit' "$E2E_CURRENT_RESULT_DIR/stacks.txt" || return $?
    grep -q 'goroutine ' "$E2E_CURRENT_RESULT_DIR/stacks.txt" || return $?
    stop_installed_server || return $?
    assert_no_listener sshd || return $?
    set_auto_install_server_state stopped || return $?

    make_release_fixture invalid || return $?
    expect_start_failure client ipv4 --ssh-addr "$COMPOSE_PROJECT_NAME-sshd-1:22" --install-server=true --extra-cidr 172.28.2.0/24 || return $?
    assert_failed_client client 'install server:' || return $?
    compose exec -T client grep -F 'bin/sship: FAILED' /tmp/sship.log || return $?
    compose exec -T client grep -E 'computed checksums? did NOT match' /tmp/sship.log || return $?
    assert_no_listener sshd || return $?
    make_release_fixture valid >/dev/null || return $?
    printf 'auto_install: local versioned binary and checksum installed; mismatch was rejected\n'
}

scenario_sshd_restart() {
    compose_up sshd httpbin udp-echo client || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788 || return $?
    start_client client ipv4 --extra-cidr 172.28.2.0/24 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?
    local pid
    pid=$(client_pid client) || return $?
    compose stop -t 1 sshd || return $?
    wait_log_count client 'reconnecting:' 1 40 || return $?
    compose start sshd || return $?
    wait_tcp sshd 127.0.0.1 22 40 || return $?
    wait_tcp sshd 127.0.0.1 56788 40 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' 50 || return $?
    wait_udp client "$TARGET_UDP" 7777 sshd-restart-recovered 40 || return $?
    assert_client_pid client "$pid" || return $?
    wait_log_count client 'sship is up' 2 10 || return $?
    stop_client client || return $?
    printf 'sshd_restart: same client retried the interrupted session and restored TCP/UDP\n'
}

scenario_network_disconnect() {
    compose_up sshd httpbin udp-echo client || return $?
    start_client client ipv4 --ssh-addr 172.28.1.2:22 --extra-cidr 172.28.2.0/24 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?
    local pid
    pid=$(client_pid client) || return $?
    fault_network_disconnect sshd tunnelnet 172.28.1.2 || return $?
    wait_log_count client 'reconnecting:' 1 120 || return $?
    fault_network_reconnect sshd tunnelnet || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' 50 || return $?
    wait_udp client "$TARGET_UDP" 7777 network-reconnect-recovered 40 || return $?
    assert_client_pid client "$pid" || return $?
    fault_network_connected sshd tunnelnet 172.28.1.2 || return $?
    stop_client client || return $?
    printf 'network_disconnect: original IP/aliases were restored and the same client recovered\n'
}

# The path to the server disappears after the tunnel is up. Every reconnect
# attempt times out; the client keeps retrying instead of exiting, and
# recovers in the same process once the path is back.
scenario_reconnect_persists() {
    compose_up sshd httpbin client || return $?
    start_client client ipv4 --ssh-addr 172.28.1.2:22 --extra-cidr 172.28.2.0/24 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?
    local pid
    pid=$(client_pid client) || return $?

    fault_network_disconnect sshd tunnelnet 172.28.1.2 || return $?
    # Two failed attempts prove the loop goes on past a single failure.
    wait_log_count client 'reconnect attempt failed; retrying in' 2 240 || return $?
    assert_client_pid client "$pid" || return $?

    fault_network_reconnect sshd tunnelnet || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' 60 || return $?
    assert_client_pid client "$pid" || return $?
    fault_network_connected sshd tunnelnet 172.28.1.2 || return $?
    stop_client client || return $?
    printf 'reconnect_persists: the client retried through a network outage and recovered in the same process\n'
}

scenario_netem_delay_loss() {
    compose_up sshd httpbin udp-echo client || return $?
    start_client client ipv4 --extra-cidr 172.28.2.0/24 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?
    local pid
    pid=$(client_pid client) || return $?
    fault_netem_apply client 172.28.1.2 100ms 20ms 5% || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' 30 || return $?
    fault_netem_clear client || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' 20 || return $?
    wait_udp client "$TARGET_UDP" 7777 netem-recovered 30 || return $?
    assert_client_pid client "$pid" || return $?
    stop_client client || return $?
    printf 'netem_delay_loss: bounded 100ms/20ms/5%% impairment was removed; TCP/UDP recovered\n'
}

scenario_control_interruption() {
    compose_up sshd client client-b || return $?
    start_client client ipv4 --peer-sharing=true || return $?
    start_loopback_http client 18080 control-http-ok || return $?
    start_loopback_udp client 18081 || return $?
    SSHIP_E2E_CLOSE_CONTROL=1
    export SSHIP_E2E_CLOSE_CONTROL
    start_client client-b ipv4 --peer-sharing=true || return $?
    local a b pid b_device a_device
    a=$(assigned_address client) || return $?
    b=$(assigned_address client-b) || return $?
    pid=$(client_pid client-b) || return $?
    wait_http client-b "http://$a:18080/" control-http-ok || return $?
    wait_udp client-b "$a" 18081 control-before || return $?

    compose exec -T client-b kill -USR1 "$pid" || return $?
    wait_log_count client-b 'e2e: closing peer control stream' 1 10 || return $?
    wait_log_count client-b 'peer subscription interrupted; reconnecting:' 1 30 || return $?
    wait_log_count client-b 'sship is up' 2 40 || return $?
    wait_log_count client-b '本机虚拟内网地址:' 2 20 || return $?
    assert_client_pid client-b "$pid" || return $?
    [ "$(assigned_address client-b)" = "$b" ] || { printf 'preferred address changed after control reconnect\n' >&2; return 1; }
    start_loopback_http client-b 18080 control-reverse-http-ok || return $?
    wait_http client-b "http://$a:18080/" control-http-ok 40 || return $?
    wait_udp client-b "$a" 18081 control-after 40 || return $?
    wait_http client "http://$b:18080/" control-reverse-http-ok 40 || return $?
    a_device=$(tun_device client) || return $?
    b_device=$(tun_device client-b) || return $?
    assert_routes client "$a_device" "$PEER_POOL" "$b" || return $?
    assert_routes client-b "$b_device" "$PEER_POOL" "$a" || return $?
    stop_client client-b || return $?
    stop_client client || return $?
    printf 'control_interruption: only control EOF forced fresh registration/full snapshot and restored both peers\n'
}

scenario_data_interruption() {
    compose_up sshd httpbin udp-echo client || return $?
    compose exec -T -d udp-echo socat 'TCP4-LISTEN:18083,bind=0.0.0.0,reuseaddr,fork' ECHO || return $?
    wait_tcp udp-echo 127.0.0.1 18083 || return $?
    SSHIP_E2E_CLOSE_DATA=1
    export SSHIP_E2E_CLOSE_DATA
    start_client client ipv4 --extra-cidr 172.28.2.0/24 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?
    local pid
    pid=$(client_pid client) || return $?
    compose exec -T client sh -c 'cat >/tmp/e2e-data.py' <<'PY' || return $?
import socket
import sys
import time

with open('/tmp/e2e-data.log', 'w', buffering=1) as evidence:
    try:
        with socket.create_connection((sys.argv[1], int(sys.argv[2])), timeout=5) as conn:
            conn.settimeout(5)
            conn.sendall(b'data-flow-before')
            assert conn.recv(65536) == b'data-flow-before'
            print('data-flow-ready', file=evidence)
            # Give the scenario time to send the hooked process SIGUSR1. This
            # established TCP connection must EOF/reset rather than echo data.
            time.sleep(2)
            try:
                conn.sendall(b'data-flow-must-be-closed')
                response = conn.recv(65536)
                if response:
                    raise AssertionError(f'closed TCP flow unexpectedly echoed {response!r}')
            except (ConnectionResetError, BrokenPipeError):
                pass
            print('active-flow-interrupted', file=evidence)
    except Exception as exc:
        print(f'data-driver-error: {exc!r}', file=evidence)
        raise
PY
    compose exec -T -d client python3 -u /tmp/e2e-data.py "$TARGET_UDP" 18083 || return $?
    wait_file_text client /tmp/e2e-data.log data-flow-ready 30 || return $?
    compose exec -T client kill -USR1 "$pid" || return $?
    wait_log_count client 'e2e: interrupted one active data stream' 1 15 || return $?
    wait_file_text client /tmp/e2e-data.log active-flow-interrupted 30 || return $?
    assert_client_pid client "$pid" || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' 20 || return $?
    wait_udp client "$TARGET_UDP" 7777 data-after-interruption 20 || return $?
    local log
    log=$(compose exec -T client cat /tmp/sship.log) || return $?
    [ "$(grep -Fc 'sship is up' <<<"$log" || true)" -eq 1 ] || { printf 'data fault restarted the session: %s\n' "$log" >&2; return 1; }
    [[ "$log" != *'peer subscription interrupted; reconnecting:'* ]] || { printf 'data fault interrupted peer control\n' >&2; return 1; }
    stop_client client || return $?
    printf 'data_interruption: one active TCP stream closed; session stayed up and new TCP/UDP flows passed\n'
}

wait_peer_routes() {
    local service=$1 device=$2 expected=$3 attempts=${4:-40} attempt output rc
    for ((attempt = 1; attempt <= attempts; attempt++)); do
        if output=$(assert_routes "$service" "$device" "$PEER_POOL" "$expected" 2>&1); then
            printf '%s\n' "$output"
            return 0
        else
            rc=$?
        fi
        sleep 0.25
    done
    printf 'peer route condition failed (exit %d): %s\n' "$rc" "$output" >&2
    return 1
}

scenario_peer_restart() {
    compose_up sshd client client-b || return $?
    start_client client ipv4 --peer-sharing=true || return $?
    start_client client-b ipv4 --peer-sharing=true || return $?
    local a b old_pid new_pid b_device a_device
    a=$(assigned_address client) || return $?
    b=$(assigned_address client-b) || return $?
    old_pid=$(client_pid client) || return $?
    start_loopback_http client 18080 peer-restart-http-ok || return $?
    start_loopback_udp client 18081 || return $?
    wait_http client-b "http://$a:18080/" peer-restart-http-ok || return $?
    wait_udp client-b "$a" 18081 peer-restart-before || return $?
    b_device=$(tun_device client-b) || return $?

    stop_client client || return $?
    wait_peer_routes client-b "$b_device" '' || return $?
    start_client client ipv4 --peer-sharing=true || return $?
    new_pid=$(client_pid client) || return $?
    [ "$new_pid" != "$old_pid" ] || { printf 'peer restart did not create a new process\n' >&2; return 1; }
    [ "$(assigned_address client)" = "$a" ] || { printf 'peer did not reuse preferred address %s\n' "$a" >&2; return 1; }
    wait_peer_routes client-b "$b_device" "$a" || return $?
    wait_http client-b "http://$a:18080/" peer-restart-http-ok 40 || return $?
    wait_udp client-b "$a" 18081 peer-restart-after 40 || return $?
    a_device=$(tun_device client) || return $?
    assert_routes client "$a_device" "$PEER_POOL" "$b" || return $?
    stop_client client || return $?
    stop_client client-b || return $?
    printf 'peer_restart: restarted peer reused %s; routes and existing HTTP/UDP services recovered\n' "$a"
}

# A client reconnects while the server still holds its previous session. The
# server probes the old session, gets no answer, and hands the lease over, so
# the client keeps its address instead of being rejected as a duplicate.
scenario_peer_stale_lease() {
    compose_up sshd client client-b || return $?
    start_client client ipv4 --ssh-addr 172.28.1.2:22 --peer-sharing=true || return $?
    start_client client-b ipv4 --peer-sharing=true || return $?
    local a b_device pid
    a=$(assigned_address client) || return $?
    b_device=$(tun_device client-b) || return $?
    pid=$(client_pid client) || return $?

    # Same fault as network_disconnect: the client's session is black-holed
    # on the server side and the client reconnects over a new one.
    fault_network_disconnect sshd tunnelnet 172.28.1.2 || return $?
    wait_log_count client 'reconnecting:' 1 120 || return $?
    fault_network_reconnect sshd tunnelnet || return $?

    # assigned_address returns the last address line in the log. Until the
    # reconnected client has registered again, that is still the line written
    # before the disconnect, so wait for a second one before reading it.
    wait_log_count client '本机虚拟内网地址' 2 240 || return $?
    local address
    address=$(assigned_address client) || return $?
    [ "$address" = "$a" ] || { printf 'reconnected peer got %s, want its previous address %s\n' "$address" "$a" >&2; return 1; }
    if compose exec -T client grep -q 'duplicate_client' /tmp/sship.log 2>/dev/null; then
        printf 'reconnected peer was rejected as duplicate_client\n' >&2
        return 1
    fi
    assert_client_pid client "$pid" || return $?
    wait_peer_routes client-b "$b_device" "$a" 80 || return $?
    fault_network_connected sshd tunnelnet 172.28.1.2 || return $?
    stop_client client || return $?
    stop_client client-b || return $?
    printf 'peer_stale_lease: reconnected peer kept %s while its old session was stale\n' "$a"
}

scenario_permanent_no_retry() {
    compose_up sshd client || return $?
    wait_tcp sshd 127.0.0.1 22 || return $?
    wait_tcp sshd 127.0.0.1 56788 || return $?
    expect_start_failure client ipv4 --mode invalid --extra-cidr 172.28.2.0/24 || return $?
    assert_failed_client client 'invalid mode "invalid"' || return $?
    local log
    log=$(compose exec -T client cat /tmp/sship.log) || return $?
    [ "$(grep -Fc 'invalid mode "invalid"' <<<"$log" || true)" -eq 1 ] || { printf 'permanent config error was attempted more than once: %s\n' "$log" >&2; return 1; }
    printf 'permanent_no_retry: invalid mode failed once without transient reconnect/backoff\n'
}

# Name resolution through the server fails while the SSH tunnel stays up.
# The client reconnects once, then warns; it recovers when resolution works.
scenario_connectivity_check() {
    compose_up sshd httpbin dns-server client || return $?
    # The server's resolver becomes a local forwarder to the stack's own
    # dns-server, so the scenario can switch name resolution off and on
    # without touching the tunnel or depending on external DNS.
    compose exec -T sshd sh -c 'printf "nameserver 127.0.0.1\n" > /etc/resolv.conf' || return $?
    local forwarder="echo \$\$ > /tmp/e2e-dns-forwarder.pid; exec socat UDP4-RECVFROM:53,fork,bind=127.0.0.1 UDP4-SENDTO:$DNS_FORWARDER:53"
    compose exec -T -d sshd sh -c "$forwarder" || return $?
    SSHIP_E2E_CONNECTIVITY_INTERVAL_MS=300
    export SSHIP_E2E_CONNECTIVITY_INTERVAL_MS
    start_client client ipv4 --extra-cidr 172.28.2.0/24
    unset SSHIP_E2E_CONNECTIVITY_INTERVAL_MS
    local pid count
    pid=$(client_pid client) || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' || return $?

    # The resolver goes away; the tunnel does not.
    compose exec -T sshd sh -c 'kill "$(cat /tmp/e2e-dns-forwarder.pid)" 2>/dev/null; rm -f /tmp/e2e-dns-forwarder.pid' || return $?
    wait_log_count client 'tunnel connectivity check failed; reconnecting' 1 120 || return $?
    wait_log_count client 'name resolution through the tunnel fails' 1 120 || return $?
    # The outage continues: the client stays connected and warns, and never
    # reconnects a second time for it.
    sleep 3
    count=$(compose exec -T client grep -c 'tunnel connectivity check failed; reconnecting' /tmp/sship.log)
    if [ $? -ne 0 ]; then
        printf 'client log has no reconnect line for the connectivity check; want exactly 1\n' >&2
        return 1
    fi
    [ "$count" = 1 ] || { printf 'client reconnected %s times for one outage, want 1\n' "$count" >&2; return 1; }
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' 10 || return $?
    assert_client_pid client "$pid" || return $?

    # Name resolution works again: the warning is cleared.
    compose exec -T -d sshd sh -c "$forwarder" || return $?
    wait_log_count client 'tunnel connectivity recovered' 1 120 || return $?
    wait_http client "http://$TARGET_HTTP/get" '"url": "http://172.28.2.100/get"' 20 || return $?
    stop_client client || return $?
    printf 'connectivity_check: one reconnect for a broken resolver, warning until recovery\n'
}

cleanup_failure_reconnect() {
    local rc=0
    fault_restore_all || rc=$?
    cleanup_test_services client || rc=$?
    cleanup_test_services client-b || rc=$?
    cleanup_client client || rc=$?
    cleanup_client client-b || rc=$?
    if [ -f "$E2E_CURRENT_RESULT_DIR/auto-install-oneoff" ]; then
        cleanup_auto_install_oneoff || rc=$?
    fi
    local containers
    containers=$(compose ps -q client 2>&1) || rc=$?
    if [ -n "$containers" ]; then
        compose exec -T client sh -c '
            if [ -f /tmp/e2e-release-http.pid ]; then
                pid=$(cat /tmp/e2e-release-http.pid)
                kill "$pid" 2>/dev/null || true
                rm -f /tmp/e2e-release-http.pid
            fi
        ' || rc=$?
    fi
    : >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt" || return 1
    printf 'failure/reconnect cleanup and fault restoration completed (status %d)\n' "$rc" >>"$E2E_CURRENT_RESULT_DIR/cleanup.txt" || return 1
    return "$rc"
}
