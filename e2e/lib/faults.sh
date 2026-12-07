#!/usr/bin/env bash
# Docker/network fault helpers. All mutable state is recorded in the current
# private result directory so the runner's parent can restore it after a normal
# return, failure, or scenario timeout.

fault_state_dir() {
    printf '%s/faults\n' "$E2E_CURRENT_RESULT_DIR"
}

fault_container() {
    local service=$1 output rc
    output=$(compose ps -q "$service" 2>&1) || {
        rc=$?
        printf 'could not resolve %s container (exit %d): %s\n' "$service" "$rc" "$output" >&2
        return 1
    }
    case "$output" in
        ''|*[!0-9a-fA-F]*) printf 'invalid container ID for %s: %q\n' "$service" "$output" >&2; return 1 ;;
    esac
    printf '%s\n' "$output"
}

fault_network_name() {
    local network=$1
    case "$network" in ''|*[!a-zA-Z0-9_.-]*) printf 'invalid Compose network %q\n' "$network" >&2; return 1 ;; esac
    printf '%s_%s\n' "$COMPOSE_PROJECT_NAME" "$network"
}

fault_network_state() {
    local service=$1 network=$2
    printf '%s/network-%s-%s.state\n' "$(fault_state_dir)" "$service" "$network"
}

fault_network_dump() {
    local container=$1 network_name=$2 output rc
    output=$(docker inspect "$container" --format '{{json .NetworkSettings.Networks}}' 2>&1) || {
        rc=$?
        printf 'docker inspect network state exited %d: %s\n' "$rc" "$output" >&2
        return 1
    }
    python3 - "$network_name" "$output" <<'PY'
import json
import sys

name, raw = sys.argv[1:]
networks = json.loads(raw)
endpoint = networks.get(name)
if endpoint is None:
    raise SystemExit(2)
print(endpoint.get("IPAddress") or "")
print(" ".join(endpoint.get("Aliases") or []))
PY
}

fault_aliases_match() {
    python3 - "$1" "$2" <<'PY'
import sys

expected = set(sys.argv[1].split())
actual = set(sys.argv[2].split())
if expected != actual:
    print(f"aliases differ: expected={sorted(expected)} actual={sorted(actual)}", file=sys.stderr)
    raise SystemExit(1)
PY
}

fault_network_connected() {
    local service=$1 network=$2 expected_ip=${3:-} container network_name dump ip aliases
    container=$(fault_container "$service") || return 1
    network_name=$(fault_network_name "$network") || return 1
    dump=$(fault_network_dump "$container" "$network_name") || return 1
    { IFS= read -r ip; IFS= read -r aliases; } <<<"$dump"
    [ -n "$ip" ] || { printf '%s has empty IP on %s\n' "$service" "$network_name" >&2; return 1; }
    if [ -n "$expected_ip" ] && [ "$ip" != "$expected_ip" ]; then
        printf '%s IP on %s is %s, want %s\n' "$service" "$network_name" "$ip" "$expected_ip" >&2
        return 1
    fi
    if [ "$#" -ge 4 ]; then
        fault_aliases_match "$4" "$aliases" || return 1
    fi
    printf '%s remains attached to %s at %s (aliases: %s)\n' "$service" "$network_name" "$ip" "$aliases"
}

fault_network_disconnect() {
    local service=$1 network=$2 expected_ip=$3 container network_name dump ip aliases state
    container=$(fault_container "$service") || return 1
    network_name=$(fault_network_name "$network") || return 1
    dump=$(fault_network_dump "$container" "$network_name") || return 1
    { IFS= read -r ip; IFS= read -r aliases; } <<<"$dump"
    [ "$ip" = "$expected_ip" ] || { printf '%s IP %s, want %s before disconnect\n' "$service" "$ip" "$expected_ip" >&2; return 1; }
    mkdir -p "$(fault_state_dir)" || return 1
    state=$(fault_network_state "$service" "$network") || return 1
    printf 'service=%s\ncompose_network=%s\ncontainer=%s\nnetwork=%s\nip=%s\naliases=%s\n' "$service" "$network" "$container" "$network_name" "$ip" "$aliases" >"$state" || return 1
    docker network disconnect -f "$network_name" "$container" || return $?
    local inspection
    inspection=$(docker inspect "$container" --format '{{json .NetworkSettings.Networks}}' 2>&1) || {
        rc=$?
        printf 'post-disconnect inspect exited %d: %s\n' "$rc" "$inspection" >&2
        return 1
    }
    if python3 -c 'import json, sys; name = sys.argv[1]; raise SystemExit(0 if name not in json.loads(sys.argv[2]) else 1)' "$network_name" "$inspection"; then
        printf 'disconnected %s from %s; restoration state is %s\n' "$service" "$network_name" "$state"
        return 0
    fi
    printf 'docker network disconnect returned success but endpoint remains\n' >&2
    return 1
}

fault_network_reconnect() {
    local service=$1 network=$2 state container network_name ip aliases current args alias dump_rc
    state=$(fault_network_state "$service" "$network") || return 1
    [ -f "$state" ] || { printf 'network restoration state missing: %s\n' "$state" >&2; return 1; }
    container='' network_name='' ip='' aliases=''
    while IFS='=' read -r key value; do
        case "$key" in
            container) container=$value ;;
            network) network_name=$value ;;
            ip) ip=$value ;;
            aliases) aliases=$value ;;
        esac
    done <"$state"
    [ -n "$container" ] && [ -n "$network_name" ] && [ -n "$ip" ] || { printf 'invalid network state %s\n' "$state" >&2; return 1; }

    local actual_ip='' actual_aliases='' needs_repair=0
    current=$(fault_network_dump "$container" "$network_name")
    dump_rc=$?
    if [ "$dump_rc" -eq 0 ]; then
        { IFS= read -r actual_ip; IFS= read -r actual_aliases; } <<<"$current"
        if [ "$actual_ip" != "$ip" ] || ! fault_aliases_match "$aliases" "$actual_aliases"; then
            needs_repair=1
        fi
    elif [ "$dump_rc" -eq 2 ]; then
        needs_repair=1
    else
        printf 'could not query endpoint before restoration (exit %d)\n' "$dump_rc" >&2
        return "$dump_rc"
    fi
    if [ "$needs_repair" -eq 1 ]; then
        if [ "$dump_rc" -eq 0 ]; then
            docker network disconnect -f "$network_name" "$container" || return $?
        fi
        args=(network connect --ip "$ip")
        for alias in $aliases; do
            args+=(--alias "$alias")
        done
        docker "${args[@]}" "$network_name" "$container" || return $?
    fi
    fault_network_connected "$service" "$network" "$ip" "$aliases" || return 1
    rm -f "$state" || return $?
    printf 'restored %s on %s at %s with original aliases\n' "$service" "$network_name" "$ip"
}

fault_netem_state() {
    printf '%s/netem-%s.state\n' "$(fault_state_dir)" "$1"
}

fault_root_qdisc() {
    local service=$1 device=$2 output rc line root=''
    output=$(compose exec -T "$service" tc qdisc show dev "$device" 2>&1) || {
        rc=$?
        printf 'root qdisc query exited %d: %s\n' "$rc" "$output" >&2
        return 1
    }
    while IFS= read -r line; do
        case "$line" in
            *' root '*)
                [ -z "$root" ] || { printf 'multiple root qdiscs on %s/%s\n' "$service" "$device" >&2; return 1; }
                root=$line
                ;;
        esac
    done <<<"$output"
    [ -n "$root" ] || { printf 'root qdisc absent on %s/%s: %s\n' "$service" "$device" "$output" >&2; return 1; }
    printf '%s\n' "$root"
}

fault_netem_apply() {
    local service=$1 target=$2 delay=$3 jitter=$4 loss=$5 route device state output original rc
    route=$(compose exec -T "$service" ip -o route get "$target" 2>&1) || {
        rc=$?
        printf 'route query for netem exited %d: %s\n' "$rc" "$route" >&2
        return 1
    }
    if [[ "$route" =~ dev[[:space:]]+([^[:space:]]+) ]]; then device=${BASH_REMATCH[1]}; else printf 'no device in route: %s\n' "$route" >&2; return 1; fi
    original=$(fault_root_qdisc "$service" "$device") || return 1
    [[ "$original" != *'netem'* ]] || { printf 'refusing to replace existing netem on %s/%s\n' "$service" "$device" >&2; return 1; }
    mkdir -p "$(fault_state_dir)" || return 1
    state=$(fault_netem_state "$service") || return 1
    printf 'device=%s\noriginal_qdisc=%s\n' "$device" "$original" >"$state" || return 1
    compose exec -T "$service" tc qdisc replace dev "$device" root netem delay "$delay" "$jitter" loss "$loss" || return $?
    output=$(compose exec -T "$service" tc qdisc show dev "$device" 2>&1) || {
        rc=$?
        printf 'netem verification query exited %d: %s\n' "$rc" "$output" >&2
        return 1
    }
    [[ "$output" == *'netem'* && "$output" == *"$delay"* && "$output" == *"$jitter"* && "$output" == *"$loss"* ]] || {
        printf 'installed qdisc does not match requested fault: %s\n' "$output" >&2
        return 1
    }
    printf 'applied netem on %s/%s: %s\n' "$service" "$device" "$output"
}

fault_netem_clear() {
    local service=$1 state device original current
    state=$(fault_netem_state "$service") || return 1
    [ -f "$state" ] || return 0
    device='' original=''
    while IFS='=' read -r key value; do
        case "$key" in device) device=$value ;; original_qdisc) original=$value ;; esac
    done <"$state"
    [ -n "$device" ] && [ -n "$original" ] || { printf 'invalid netem state %s\n' "$state" >&2; return 1; }
    current=$(fault_root_qdisc "$service" "$device") || return 1
    if [ "$current" != "$original" ]; then
        [[ "$current" == *'netem'* ]] || {
            printf 'unexpected root qdisc before cleanup on %s/%s: got %q, want %q\n' "$service" "$device" "$current" "$original" >&2
            return 1
        }
        compose exec -T "$service" tc qdisc del dev "$device" root || return $?
    fi
    current=$(fault_root_qdisc "$service" "$device") || return 1
    [ "$current" = "$original" ] || {
        printf 'root qdisc restoration mismatch on %s/%s: got %q, want %q\n' "$service" "$device" "$current" "$original" >&2
        return 1
    }
    rm -f "$state" || return $?
    printf 'restored exact original qdisc on %s/%s: %s\n' "$service" "$device" "$current"
}

fault_netem_device() {
    local service=$1 state device=''
    state=$(fault_netem_state "$service") || return 1
    [ -f "$state" ] || { printf 'netem state missing for %s\n' "$service" >&2; return 1; }
    while IFS='=' read -r key value; do [ "$key" = device ] && device=$value; done <"$state"
    [ -n "$device" ] || { printf 'invalid netem state %s\n' "$state" >&2; return 1; }
    printf '%s\n' "$device"
}

fault_netem_absent() {
    local service=$1 device=${2:-} state output rc
    if [ -z "$device" ]; then
        state=$(fault_netem_state "$service") || return 1
        [ -f "$state" ] || { printf 'no recorded netem device for %s\n' "$service" >&2; return 1; }
        while IFS='=' read -r key value; do [ "$key" = device ] && device=$value; done <"$state"
    fi
    output=$(compose exec -T "$service" tc qdisc show dev "$device" 2>&1) || {
        rc=$?
        printf 'qdisc absence query exited %d: %s\n' "$rc" "$output" >&2
        return 1
    }
    [[ "$output" != *'netem'* ]] || { printf 'netem remains on %s/%s: %s\n' "$service" "$device" "$output" >&2; return 1; }
}

fault_restore_all() {
    local dir state service network rc=0
    dir=$(fault_state_dir) || return 1
    [ -d "$dir" ] || return 0
    for state in "$dir"/network-*.state; do
        [ -f "$state" ] || continue
        service='' network=''
        while IFS='=' read -r key value; do
            case "$key" in service) service=$value ;; compose_network) network=$value ;; esac
        done <"$state"
        [ -n "$service" ] && [ -n "$network" ] || { printf 'invalid fault state %s\n' "$state" >&2; rc=1; continue; }
        fault_network_reconnect "$service" "$network" || rc=$?
    done
    for state in "$dir"/netem-*.state; do
        [ -f "$state" ] || continue
        service=${state##*/netem-}; service=${service%.state}
        fault_netem_clear "$service" || rc=$?
    done
    return "$rc"
}
