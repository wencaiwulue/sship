#!/bin/sh
# Two-client peer smoke. The caller (smoke-linux.sh) has built and started the
# compose stack; both client containers run the real Linux sship binary with a
# kernel TUN device. No service registration API is used: the HTTP and UDP
# services start only after each client's one automatic registration.
set -e
if (set -o pipefail) 2>/dev/null; then set -o pipefail; fi
cd "$(dirname "$0")/.."

compose="docker compose -f e2e/smoke-compose.yml"
PEER_POOL=198.18.0.0/16
PEER_POOL_HOST_PREFIX=$(printf '%s\n' "${PEER_POOL%/*}" | awk -F. '{print $1 "." $2 "."}')
HTTP_PORT=18080
UDP_PORT=18081
CHURN_CYCLES=20

client_pid() {
  $compose exec -T "$1" sh -c 'cat /tmp/sship.pid 2>/dev/null || true'
}

client_running() {
  service=$1
  pid=$(client_pid "$service")
  [ -n "$pid" ] && $compose exec -T "$service" kill -0 "$pid" 2>/dev/null
}

stop_client() {
  service=$1
  pid=$(client_pid "$service")
  if [ -n "$pid" ] && $compose exec -T "$service" kill -0 "$pid" 2>/dev/null; then
    $compose exec -T "$service" kill -TERM "$pid"
    for i in $(seq 1 20); do
      if ! $compose exec -T "$service" kill -0 "$pid" 2>/dev/null; then
        break
      fi
      [ "$i" = 20 ] && { echo "ERROR: $service did not stop within 20s" >&2; return 1; }
      sleep 1
    done
  fi
  $compose exec -T "$service" rm -f /tmp/sship.pid
}

start_client() {
  service=$1
  sharing=$2
  # DNS restore intentionally filters loopback servers, including Docker's
  # 127.0.0.11. Reapply the container's resolver before every client process.
  $compose exec -T "$service" sh -c '
    umount /etc/resolv.conf 2>/dev/null || true
    printf "nameserver 127.0.0.11\n" > /etc/resolv.conf'
  $compose exec -T "$service" rm -f /tmp/sship.log /tmp/sship.pid
  $compose exec -T -d "$service" sh -c '
    echo $$ > /tmp/sship.pid
    exec sship client --ssh-addr sshd:22 --ssh-username root --ssh-password testpassword \
      --port 56788 --stack ipv4 \
      --install-server=false --peer-sharing='"$sharing"' > /tmp/sship.log 2>&1'
  for i in $(seq 1 40); do
    if $compose exec -T "$service" grep -q "sship is up" /tmp/sship.log 2>/dev/null; then
      if [ "$sharing" = false ] || [ -n "$(assigned_address "$service")" ]; then
        pid=$(client_pid "$service")
        [ -n "$pid" ] || { echo "ERROR: $service did not record its PID" >&2; return 1; }
        device=$(tun_device "$service") || return 1
        case "$service" in
          client)
            CLIENT_A_PID=$pid
            A_TUN_DEVICE=$device
            ;;
          client-b)
            CLIENT_B_PID=$pid
            B_TUN_DEVICE=$device
            ;;
        esac
        return 0
      fi
    fi
    if ! client_running "$service"; then
      echo "ERROR: $service exited during startup:" >&2
      $compose exec -T "$service" cat /tmp/sship.log >&2 || true
      return 1
    fi
    [ "$i" = 40 ] && {
      echo "ERROR: $service did not finish startup/registration:" >&2
      $compose exec -T "$service" cat /tmp/sship.log >&2 || true
      return 1
    }
    sleep 1
  done
}

assigned_address() {
  $compose exec -T "$1" sh -c \
    'sed -n "s/.*本机虚拟内网地址: \([0-9][0-9.]*\).*/\1/p" /tmp/sship.log 2>/dev/null | tail -n 1' |
    tr -d '\r'
}

# Discover the device from the actual TUN address in the client log rather than
# assuming a device name. Cache the result while the client is running so the
# same device can be checked after the TUN has been torn down.
tun_device() {
  service=$1
  if ! log=$($compose exec -T "$service" cat /tmp/sship.log); then
    echo "ERROR: could not read $service TUN log" >&2
    return 1
  fi
  address=$(printf '%s\n' "$log" |
    sed -n 's/.*\[tun\] \([0-9][0-9.]*\): name:.*/\1/p') || return 1
  [ -n "$address" ] || {
    echo "ERROR: could not discover $service TUN address" >&2
    return 1
  }
  if ! addresses=$($compose exec -T "$service" ip -o -4 addr show); then
    echo "ERROR: could not query $service interface addresses" >&2
    return 1
  fi
  devices=$(printf '%s\n' "$addresses" | awk -v address="$address" '
    { split($4, cidr, "/"); if (cidr[1] == address) print $2 }
  ') || return 1
  set -- $devices
  [ "$#" = 1 ] || {
    echo "ERROR: $service TUN address $address matched $# devices, want exactly one" >&2
    return 1
  }
  printf '%s\n' "$1"
}

# Return only unicast /32 routes in the main table on the actual TUN device.
# Every pool destination in every table must have that exact shape; this rejects
# pool/ subnet routes and wrong-table, wrong-device, or non-unicast host routes.
# Command substitutions deliberately capture and check docker exec before awk or
# sort: dash has no pipefail, and a failed query must never become an empty set.
peer_host_routes() {
  service=$1
  device=$2
  [ -n "$device" ] || {
    echo "ERROR: $service TUN device was not captured" >&2
    return 1
  }
  if ! main_routes=$($compose exec -T "$service" ip -o -4 route show table main); then
    echo "ERROR: could not query $service main route table" >&2
    return 1
  fi
  if ! all_routes=$($compose exec -T "$service" ip -o -4 route show table all); then
    echo "ERROR: could not query $service all route tables" >&2
    return 1
  fi
  if ! invalid_routes=$(printf '%s\n' "$all_routes" | awk \
    -v pool_prefix="$PEER_POOL_HOST_PREFIX" -v device="$device" '
    # 0 = outside this /16 pool, 1 = pool non-host route, 2 = pool host route.
    function pool_kind(destination, parts, address, mask, rest, octets) {
      if (split(destination, parts, "/") > 2) return 0
      address = parts[1]
      mask = (2 in parts) ? parts[2] : "32"
      if (mask !~ /^[0-9]+$/ || mask > 32) return 1
      if (substr(address, 1, length(pool_prefix)) != pool_prefix) return 0
      rest = substr(address, length(pool_prefix) + 1)
      if (split(rest, octets, ".") != 2) return 0
      if (octets[1] !~ /^[0-9]+$/ || octets[2] !~ /^[0-9]+$/ ||
          octets[1] > 255 || octets[2] > 255) return 0
      return mask == 32 ? 2 : 1
    }
    {
      type = "unicast"
      destination = $1
      dev_field = 2
      if ($1 ~ /^(unicast|local|broadcast|multicast|throw|unreachable|blackhole|prohibit|nat)$/) {
        type = $1
        destination = $2
        dev_field = 3
      }
      kind = pool_kind(destination)
      if (kind == 0) next
      table = "main"
      for (i = 1; i <= NF; i++) {
        if ($i == "table") table = $(i + 1)
      }
      if (kind != 2 || type != "unicast" || table != "main" ||
          $dev_field != "dev" || $(dev_field + 1) != device) print
    }
  '); then
    echo "ERROR: could not validate $service route tables" >&2
    return 1
  fi
  [ -z "$invalid_routes" ] || {
    echo "ERROR: $service has forbidden or misplaced routes in $PEER_POOL:" >&2
    printf '%s\n' "$invalid_routes" >&2
    return 1
  }
  if ! host_routes=$(printf '%s\n' "$main_routes" | awk \
    -v pool_prefix="$PEER_POOL_HOST_PREFIX" -v device="$device" '
    function is_pool_host(destination, parts, address, rest, octets) {
      if (split(destination, parts, "/") > 1 && parts[2] != "32") return 0
      address = parts[1]
      if (substr(address, 1, length(pool_prefix)) != pool_prefix) return 0
      rest = substr(address, length(pool_prefix) + 1)
      return split(rest, octets, ".") == 2 &&
        octets[1] ~ /^[0-9]+$/ && octets[2] ~ /^[0-9]+$/ &&
        octets[1] <= 255 && octets[2] <= 255
    }
    $2 == "dev" && $3 == device && is_pool_host($1) {
      sub(/\/32$/, "", $1)
      print $1
    }
  '); then
    echo "ERROR: could not parse $service main route table" >&2
    return 1
  fi
  printf '%s\n' "$host_routes" | sort
}

# B's expected routes come first, then A's. Require two identical observations
# one second apart so a transient match or delayed resurrection cannot pass.
wait_for_route_state() {
  expected_b=$1
  expected_a=$2
  previous_b=
  previous_a=
  stable=0
  actual_b=
  actual_a=
  for i in $(seq 1 30); do
    actual_b=$(peer_host_routes client-b "$B_TUN_DEVICE") || return 1
    actual_a=$(peer_host_routes client "$A_TUN_DEVICE") || return 1
    if [ "$actual_b" = "$expected_b" ] && [ "$actual_a" = "$expected_a" ]; then
      if [ "$stable" = 1 ] && [ "$actual_b" = "$previous_b" ] && [ "$actual_a" = "$previous_a" ]; then
        return 0
      fi
      stable=1
    else
      stable=0
    fi
    previous_b=$actual_b
    previous_a=$actual_a
    [ "$i" = 30 ] && {
      echo "ERROR: peer host routes did not remain converged for two observations" >&2
      echo "B expected: [$expected_b], actual: [$actual_b]" >&2
      echo "A expected: [$expected_a], actual: [$actual_a]" >&2
      $compose exec -T client-b ip -o -4 route show table all >&2 || true
      $compose exec -T client ip -o -4 route show table all >&2 || true
      $compose exec -T client-b tail -n 60 /tmp/sship.log >&2 || true
      $compose exec -T client tail -n 60 /tmp/sship.log >&2 || true
      return 1
    }
    sleep 1
  done
}

wait_for_peer_http() {
  address=$1
  code=000
  for i in $(seq 1 20); do
    if code=$($compose exec -T client-b curl -sS -m 3 -o /dev/null -w '%{http_code}' \
      "http://$address:$HTTP_PORT/") && [ "$code" = 200 ]; then
      return 0
    fi
    [ "$i" = 20 ] && {
      echo "ERROR: peer HTTP did not recover for $address:$HTTP_PORT (last status $code)" >&2
      $compose exec -T client-b tail -n 60 /tmp/sship.log >&2 || true
      return 1
    }
    sleep 1
  done
}

stop_test_services() {
  service=$1
  for name in httpd udp-echo; do
    pid=$($compose exec -T "$service" sh -c "cat /tmp/$name.pid 2>/dev/null || true")
    if [ -n "$pid" ] && $compose exec -T "$service" kill -0 "$pid" 2>/dev/null; then
      $compose exec -T "$service" kill -TERM "$pid" 2>/dev/null || true
    fi
  done
  for name in httpd udp-echo; do
    pid=$($compose exec -T "$service" sh -c "cat /tmp/$name.pid 2>/dev/null || true")
    if [ -n "$pid" ]; then
      for i in $(seq 1 10); do
        if ! $compose exec -T "$service" kill -0 "$pid" 2>/dev/null; then
          break
        fi
        [ "$i" = 10 ] && { echo "ERROR: $service test service $name did not stop" >&2; return 1; }
        sleep 1
      done
    fi
  done
  $compose exec -T "$service" rm -f /tmp/httpd.pid /tmp/udp-echo.pid
}

cleanup() {
  stop_client client >/dev/null 2>&1 || true
  stop_client client-b >/dev/null 2>&1 || true
  stop_test_services client >/dev/null 2>&1 || true
  stop_test_services client-b >/dev/null 2>&1 || true
}
trap cleanup EXIT

# Remove state from the single-client smoke and from previous local runs. The
# first registration has no preferred address; later restart intentionally does.
cleanup
for service in client client-b; do
  $compose exec -T "$service" sh -c '
    umount /etc/resolv.conf 2>/dev/null || true
    printf "nameserver 127.0.0.11\n" > /etc/resolv.conf
    rm -rf /root/.local/state/sship /tmp/peer-http
    rm -f /tmp/sship.log /tmp/sship.pid /tmp/httpd.pid /tmp/udp-echo.pid'
done

# 1-2. One automatic registration per client, then read the assigned addresses.
start_client client true
start_client client-b true
A_ADDRESS=$(assigned_address client)
B_ADDRESS=$(assigned_address client-b)
[ -n "$A_ADDRESS" ] && [ -n "$B_ADDRESS" ] || { echo "ERROR: missing assigned peer address" >&2; exit 1; }
[ "$A_ADDRESS" != "$B_ADDRESS" ] || { echo "ERROR: clients share address $A_ADDRESS" >&2; exit 1; }
echo "registration: client A=$A_ADDRESS, client B=$B_ADDRESS"
wait_for_route_state "$A_ADDRESS" "$B_ADDRESS"
echo "routes: both clients have exactly one peer /32 and no $PEER_POOL route"

# 3. Start a loopback-only HTTP service only after both registrations completed.
$compose exec -T -d client sh -c '
  mkdir -p /tmp/peer-http
  printf "peer-http-ok\n" > /tmp/peer-http/index.html
  busybox-extras httpd -f -p 127.0.0.1:'"$HTTP_PORT"' -h /tmp/peer-http > /tmp/httpd.log 2>&1 &
  echo $! > /tmp/httpd.pid
  wait'
for i in $(seq 1 10); do
  if $compose exec -T client nc -z 127.0.0.1 "$HTTP_PORT" 2>/dev/null; then
    break
  fi
  [ "$i" = 10 ] && { echo "ERROR: loopback HTTP service did not start" >&2; exit 1; }
  sleep 1
done
HTTPD_PID=$($compose exec -T client sh -c 'cat /tmp/httpd.pid 2>/dev/null || true')
[ -n "$HTTPD_PID" ] || { echo "ERROR: HTTP service did not record its PID" >&2; exit 1; }

# 4. No second registration: B uses A's virtual IP and the unchanged port.
if ! HTTP_CODE=$($compose exec -T client-b curl -sS -m 10 -o /tmp/peer-http-response \
  -w '%{http_code}' "http://$A_ADDRESS:$HTTP_PORT/"); then
  echo "ERROR: peer HTTP connection failed" >&2
  $compose exec -T client-b cat /tmp/sship.log >&2 || true
  exit 1
fi
[ "$HTTP_CODE" = 200 ] || { echo "ERROR: peer HTTP status $HTTP_CODE, want 200" >&2; exit 1; }
$compose exec -T client-b grep -q peer-http-ok /tmp/peer-http-response
echo "TCP: B received HTTP 200 from $A_ADDRESS:$HTTP_PORT after dynamic service start"

# 5. Start a second, loopback-only UDP echo service after registration as well.
$compose exec -T -d client sh -c '
  socat UDP-LISTEN:'"$UDP_PORT"',bind=127.0.0.1,pf=ip4,reuseaddr ECHO > /tmp/udp-echo.log 2>&1 &
  echo $! > /tmp/udp-echo.pid
  wait'
for i in $(seq 1 10); do
  if $compose exec -T client ss -H -u -l | grep -q "127.0.0.1:$UDP_PORT"; then
    break
  fi
  [ "$i" = 10 ] && {
    echo "ERROR: loopback UDP service did not start" >&2
    $compose exec -T client cat /tmp/udp-echo.log >&2 || true
    exit 1
  }
  sleep 1
done
UDP_ECHO_PID=$($compose exec -T client sh -c 'cat /tmp/udp-echo.pid 2>/dev/null || true')
[ -n "$UDP_ECHO_PID" ] || { echo "ERROR: UDP service did not record its PID" >&2; exit 1; }
UDP_STARTED=$(date +%s)
if ! UDP_RESPONSE=$($compose exec -T client-b sh -c \
  "printf peer-udp-ok | socat -t 5 -T 5 - UDP:$A_ADDRESS:$UDP_PORT"); then
  echo "ERROR: peer UDP echo failed" >&2
  $compose exec -T client cat /tmp/udp-echo.log >&2 || true
  exit 1
fi
UDP_ELAPSED=$(($(date +%s) - UDP_STARTED))
[ "$UDP_RESPONSE" = peer-udp-ok ] || {
  echo "ERROR: peer UDP response '$UDP_RESPONSE', want 'peer-udp-ok' (elapsed ${UDP_ELAPSED}s)" >&2
  echo "--- UDP echo log ---" >&2
  $compose exec -T client cat /tmp/udp-echo.log >&2 || true
  echo "--- client A log ---" >&2
  $compose exec -T client tail -n 60 /tmp/sship.log >&2 || true
  echo "--- client B log ---" >&2
  $compose exec -T client-b tail -n 60 /tmp/sship.log >&2 || true
  echo "--- server log ---" >&2
  $compose logs --tail 80 sshd >&2 || true
  exit 1
}
echo "UDP: B received echo from $A_ADDRESS:$UDP_PORT after dynamic service start"

# 6. Restart only A. Its persisted client identity and preferred address must
# recover the original lease; B remains connected throughout.
stop_client client
start_client client true
RESTARTED_A_ADDRESS=$(assigned_address client)
[ "$RESTARTED_A_ADDRESS" = "$A_ADDRESS" ] || {
  echo "ERROR: A address changed after restart: $A_ADDRESS -> $RESTARTED_A_ADDRESS" >&2
  exit 1
}
wait_for_route_state "$A_ADDRESS" "$B_ADDRESS"
HTTP_CODE=$($compose exec -T client-b curl -sS -m 10 -o /dev/null -w '%{http_code}' \
  "http://$RESTARTED_A_ADDRESS:$HTTP_PORT/")
[ "$HTTP_CODE" = 200 ] || { echo "ERROR: HTTP after A restart returned $HTTP_CODE" >&2; exit 1; }
echo "restart: A reused $A_ADDRESS and served B without another service registration"

# 7. Churn A while B stays connected. Every transition waits for the complete
# route state, not merely for A's own route to appear or disappear.
cycle=1
while [ "$cycle" -le "$CHURN_CYCLES" ]; do
  stop_client client
  wait_for_route_state "" ""

  start_client client true
  CHURNED_A_ADDRESS=$(assigned_address client)
  [ "$CHURNED_A_ADDRESS" = "$A_ADDRESS" ] || {
    echo "ERROR: A address changed during churn cycle $cycle: $A_ADDRESS -> $CHURNED_A_ADDRESS" >&2
    exit 1
  }
  wait_for_route_state "$A_ADDRESS" "$B_ADDRESS"
  wait_for_peer_http "$A_ADDRESS"
  echo "churn $cycle/$CHURN_CYCLES: offline routes removed; online /32 routes and HTTP recovered"
  cycle=$((cycle + 1))
done

# 8. An ordinary reconnect with sharing disabled must unregister the old address
# while retaining an outbound-only subscription to B.
stop_client client
wait_for_route_state "" ""
start_client client false
wait_for_route_state "" "$B_ADDRESS"

# Prove outbound-only reachability with a real loopback service on B, not just a
# route assertion. B's dynamic service needs no additional registration either.
$compose exec -T -d client-b sh -c '
  mkdir -p /tmp/peer-http
  printf "peer-b-http-ok\n" > /tmp/peer-http/index.html
  busybox-extras httpd -f -p 127.0.0.1:'"$HTTP_PORT"' -h /tmp/peer-http > /tmp/httpd.log 2>&1 &
  echo $! > /tmp/httpd.pid
  wait'
for i in $(seq 1 10); do
  if $compose exec -T client-b nc -z 127.0.0.1 "$HTTP_PORT" 2>/dev/null; then
    break
  fi
  [ "$i" = 10 ] && { echo "ERROR: B loopback HTTP service did not start" >&2; exit 1; }
  sleep 1
done
B_HTTPD_PID=$($compose exec -T client-b sh -c 'cat /tmp/httpd.pid 2>/dev/null || true')
[ -n "$B_HTTPD_PID" ] || { echo "ERROR: B HTTP service did not record its PID" >&2; exit 1; }
if ! DISABLED_HTTP_CODE=$($compose exec -T client curl -sS -m 10 \
  -o /tmp/peer-b-http-response -w '%{http_code}' "http://$B_ADDRESS:$HTTP_PORT/"); then
  echo "ERROR: outbound-only A could not connect to B's HTTP service" >&2
  $compose exec -T client tail -n 60 /tmp/sship.log >&2 || true
  exit 1
fi
[ "$DISABLED_HTTP_CODE" = 200 ] || {
  echo "ERROR: outbound-only A received HTTP $DISABLED_HTTP_CODE from B, want 200" >&2
  exit 1
}
$compose exec -T client grep -q peer-b-http-ok /tmp/peer-b-http-response

if $compose exec -T client-b curl -fsS -m 5 -o /dev/null "http://$A_ADDRESS:$HTTP_PORT/" \
  > /tmp/peer-disabled.out 2>&1; then
  echo "ERROR: B reached A after A disabled peer-sharing" >&2
  exit 1
fi
echo "sharing disabled: outbound-only A reached B over TCP; B lost A's /32 and was rejected"

# 9. Stop every client, then remove the test-owned services and assert that no
# peer host/pool routes, established SSH sessions, or test service processes remain.
stop_client client
stop_client client-b
stop_test_services client
stop_test_services client-b
wait_for_route_state "" ""
for service in client client-b; do
  case "$service" in
    client) pid=$CLIENT_A_PID ;;
    client-b) pid=$CLIENT_B_PID ;;
  esac
  [ -n "$pid" ] || { echo "ERROR: $service PID was not captured" >&2; exit 1; }
  if $compose exec -T "$service" kill -0 "$pid" 2>/dev/null; then
    echo "ERROR: $service client process $pid is still running" >&2
    exit 1
  fi
  SESSIONS=$($compose exec -T "$service" ss -H -tn state established '( dport = :22 )')
  [ -z "$SESSIONS" ] || { echo "ERROR: $service retained SSH session: $SESSIONS" >&2; exit 1; }
done
for name in httpd udp-echo; do
  case "$name" in
    httpd) pid=$HTTPD_PID ;;
    udp-echo) pid=$UDP_ECHO_PID ;;
  esac
  if $compose exec -T client kill -0 "$pid" 2>/dev/null; then
    echo "ERROR: test service $name process $pid is still running" >&2
    exit 1
  fi
done
if $compose exec -T client-b kill -0 "$B_HTTPD_PID" 2>/dev/null; then
  echo "ERROR: B test HTTP service process $B_HTTPD_PID is still running" >&2
  exit 1
fi
if $compose exec -T client nc -z 127.0.0.1 "$HTTP_PORT" 2>/dev/null; then
  echo "ERROR: A test HTTP service still accepts connections" >&2
  exit 1
fi
if $compose exec -T client-b nc -z 127.0.0.1 "$HTTP_PORT" 2>/dev/null; then
  echo "ERROR: B test HTTP service still accepts connections" >&2
  exit 1
fi
if $compose exec -T client ss -H -u -l | grep -F "127.0.0.1:$UDP_PORT" >/dev/null; then
  echo "ERROR: test UDP listener is still present" >&2
  exit 1
fi

# Recheck after every other cleanup assertion to catch delayed route resurrection.
wait_for_route_state "" ""
echo "cleanup: clients, stable empty peer routes, SSH sessions, and test services are gone"
echo "PEER SMOKE OK"
