# Fail-closed process and listener primitives for peer-smoke.sh. The caller sets
# compose to its Docker Compose command. Absence is returned only after an exact
# successful probe; Docker, permission and parsing failures remain failures.

read_pidfile() {
  service=$1
  path=$2
  if output=$($compose exec -T "$service" sh -c '
    path=$1
    if [ ! -f "$path" ]; then
      printf "SSHIP_E2E_PID_ABSENT\n"
      exit 0
    fi
    value=$(cat "$path") || exit $?
    case "$value" in
      ""|*[!0-9]*) printf "invalid PID file contents\n" >&2; exit 2 ;;
    esac
    if [ "$value" -le 0 ]; then printf "PID must be positive\n" >&2; exit 2; fi
    printf "SSHIP_E2E_PID=%s\n" "$value"
  ' sh "$path" 2>&1); then
    :
  else
    rc=$?
    echo "ERROR: could not read $service PID file $path (exit $rc): $output" >&2
    return "$rc"
  fi
  case "$output" in
    SSHIP_E2E_PID_ABSENT) return 44 ;;
    SSHIP_E2E_PID=*)
      pid=${output#SSHIP_E2E_PID=}
      case "$pid" in
        ''|*[!0-9]*) echo "ERROR: invalid $service PID marker: $output" >&2; return 1 ;;
      esac
      [ "$pid" -gt 0 ] || { echo "ERROR: $service PID must be positive" >&2; return 1; }
      printf '%s\n' "$pid"
      ;;
    *) echo "ERROR: $service PID read lacked a success marker: $output" >&2; return 1 ;;
  esac
}

client_pid() {
  read_pidfile "$1" /tmp/sship.pid
}

process_state() {
  service=$1
  pid=$2
  case "$pid" in
    ''|*[!0-9]*) echo "ERROR: invalid $service process PID: $pid" >&2; return 1 ;;
  esac
  [ "$pid" -gt 0 ] || { echo "ERROR: $service PID must be positive" >&2; return 1; }
  if output=$($compose exec -T "$service" sh -c '
    pid=$1
    result=$(kill -0 "$pid" 2>&1)
    rc=$?
    if [ "$rc" -eq 0 ]; then
      printf "SSHIP_E2E_PROCESS_RUNNING\n"
      exit 0
    fi
    case "$result" in
      *"No such process"*) printf "SSHIP_E2E_PROCESS_ABSENT\n"; exit 0 ;;
    esac
    printf "%s\n" "$result" >&2
    exit "$rc"
  ' sh "$pid" 2>&1); then
    :
  else
    rc=$?
    echo "ERROR: $service PID $pid liveness was not proved (exit $rc): $output" >&2
    return "$rc"
  fi
  case "$output" in
    SSHIP_E2E_PROCESS_RUNNING|SSHIP_E2E_PROCESS_ABSENT) printf '%s\n' "$output" ;;
    *) echo "ERROR: $service liveness lacked an exact marker: $output" >&2; return 1 ;;
  esac
}

client_running() {
  service=$1
  if pid=$(client_pid "$service"); then
    :
  else
    rc=$?
    [ "$rc" -eq 44 ] && return 44
    return "$rc"
  fi
  state=$(process_state "$service" "$pid") || return $?
  [ "$state" = SSHIP_E2E_PROCESS_RUNNING ] && return 0
  return 44
}

stop_client() {
  service=$1
  if pid=$(client_pid "$service"); then
    :
  else
    rc=$?
    [ "$rc" -eq 44 ] || return "$rc"
    $compose exec -T "$service" rm -f /tmp/sship.pid || return $?
    return 0
  fi
  state=$(process_state "$service" "$pid") || return $?
  if [ "$state" = SSHIP_E2E_PROCESS_RUNNING ]; then
    $compose exec -T "$service" kill -TERM "$pid" || return $?
    for i in $(seq 1 200); do
      state=$(process_state "$service" "$pid") || return $?
      [ "$state" = SSHIP_E2E_PROCESS_ABSENT ] && break
      [ "$i" = 200 ] && { echo "ERROR: $service did not stop within 20s" >&2; return 1; }
      sleep 0.1
    done
  fi
  $compose exec -T "$service" rm -f /tmp/sship.pid || return $?
}

stop_test_services() {
  service=$1
  for name in httpd udp-echo; do
    pidfile=/tmp/$name.pid
    if pid=$(read_pidfile "$service" "$pidfile"); then
      :
    else
      rc=$?
      [ "$rc" -eq 44 ] || return "$rc"
      continue
    fi
    state=$(process_state "$service" "$pid") || return $?
    if [ "$state" = SSHIP_E2E_PROCESS_RUNNING ]; then
      $compose exec -T "$service" kill -TERM "$pid" || return $?
    fi
    for i in $(seq 1 100); do
      state=$(process_state "$service" "$pid") || return $?
      [ "$state" = SSHIP_E2E_PROCESS_ABSENT ] && break
      [ "$i" = 100 ] && { echo "ERROR: $service test service $name did not stop" >&2; return 1; }
      sleep 0.1
    done
  done
  $compose exec -T "$service" rm -f /tmp/httpd.pid /tmp/udp-echo.pid || return $?
}

assert_process_absent() {
  service=$1
  pid=$2
  state=$(process_state "$service" "$pid") || return $?
  [ "$state" = SSHIP_E2E_PROCESS_ABSENT ] || {
    echo "ERROR: $service process $pid is still running" >&2
    return 1
  }
}

assert_tcp_refused() {
  service=$1
  address=$2
  port=$3
  if output=$($compose exec -T "$service" python3 - "$address" "$port" 2>&1 <<'PY'
import socket
import sys

address, port = sys.argv[1], int(sys.argv[2])
sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
sock.settimeout(2)
try:
    sock.connect((address, port))
except ConnectionRefusedError:
    print("SSHIP_E2E_TCP_REFUSED")
except OSError as exc:
    print(f"TCP absence probe failed: {exc!r}", file=sys.stderr)
    raise SystemExit(1)
else:
    print("TCP port still accepts connections", file=sys.stderr)
    raise SystemExit(1)
finally:
    sock.close()
PY
  ); then
    :
  else
    rc=$?
    echo "ERROR: $service TCP $address:$port absence probe failed (exit $rc): $output" >&2
    return "$rc"
  fi
  [ "$output" = SSHIP_E2E_TCP_REFUSED ] || {
    echo "ERROR: $service TCP absence lacked its exact marker: $output" >&2
    return 1
  }
}

assert_udp_listener_absent() {
  service=$1
  address=$2
  port=$3
  if output=$($compose exec -T "$service" ss -H -u -l 2>&1); then
    :
  else
    rc=$?
    echo "ERROR: $service UDP listener query failed (exit $rc): $output" >&2
    return "$rc"
  fi
  case "$output" in
    *"$address:$port"*) echo "ERROR: $service UDP listener $address:$port remains: $output" >&2; return 1 ;;
  esac
}
