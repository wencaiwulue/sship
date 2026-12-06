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
        case "$service" in
          client) CLIENT_A_PID=$pid ;;
          client-b) CLIENT_B_PID=$pid ;;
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

# Normal routes in the peer pool must be exact host routes. Local-table entries
# for a client's own TUN address start with "local" and are intentionally ignored.
peer_host_routes() {
  $compose exec -T "$1" ip -o -4 route show table all |
    awk '$1 ~ /^198\.18\.[0-9]+\.[0-9]+(\/32)?$/ { sub(/\/32$/, "", $1); print $1 }' |
    sort
}

assert_no_pool_route() {
  for service in "$@"; do
    routes=$($compose exec -T "$service" ip -4 route show exact "$PEER_POOL")
    [ -z "$routes" ] || {
      echo "ERROR: $service has forbidden pool route $PEER_POOL: $routes" >&2
      return 1
    }
  done
}

wait_for_peer_routes() {
  service=$1
  expected=$2
  for i in $(seq 1 30); do
    assert_no_pool_route "$service"
    actual=$(peer_host_routes "$service")
    if [ "$actual" = "$expected" ]; then
      return 0
    fi
    [ "$i" = 30 ] && {
      echo "ERROR: $service peer host routes did not converge" >&2
      echo "expected: [$expected]" >&2
      echo "actual:   [$actual]" >&2
      $compose exec -T "$service" ip -o -4 route show table all >&2 || true
      $compose exec -T "$service" tail -n 60 /tmp/sship.log >&2 || true
      return 1
    }
    sleep 1
  done
}

# B's expected routes come first, then A's. With only these two clients, exact
# equality proves both route removal and the absence of accumulation.
wait_for_route_state() {
  wait_for_peer_routes client-b "$1"
  wait_for_peer_routes client "$2"
  assert_no_pool_route client client-b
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
if $compose exec -T client-b curl -fsS -m 5 -o /dev/null "http://$A_ADDRESS:$HTTP_PORT/" \
  > /tmp/peer-disabled.out 2>&1; then
  echo "ERROR: B reached A after A disabled peer-sharing" >&2
  exit 1
fi
echo "sharing disabled: B lost A's /32 and could not open the previous address; A retained B's /32"

# 9. Stop every client, then remove the test-owned services and assert that no
# peer host/pool routes, established SSH sessions, or test service processes remain.
stop_client client
stop_client client-b
stop_test_services client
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
if $compose exec -T client nc -z 127.0.0.1 "$HTTP_PORT" 2>/dev/null; then
  echo "ERROR: test HTTP service still accepts connections" >&2
  exit 1
fi
if $compose exec -T client ss -H -u -l | grep -F "127.0.0.1:$UDP_PORT" >/dev/null; then
  echo "ERROR: test UDP listener is still present" >&2
  exit 1
fi

echo "cleanup: clients, peer routes, SSH sessions, and test services are gone"
echo "PEER SMOKE OK"
