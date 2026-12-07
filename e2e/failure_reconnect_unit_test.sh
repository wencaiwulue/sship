#!/usr/bin/env bash
set -euo pipefail

root=$(mktemp -d /tmp/sship-failure-unit.XXXXXX)
trap 'rm -rf "$root"' EXIT
export E2E_CURRENT_RESULT_DIR="$root/raw"
export COMPOSE_PROJECT_NAME=sship-fault-unit
mkdir -p "$E2E_CURRENT_RESULT_DIR"
source e2e/scenarios/failure-reconnect.sh

expect_failure() {
    if "$@"; then
        printf 'unexpected success: %s\n' "$*" >&2
        return 1
    fi
}

test_auto_probes() {
    compose() {
        case "$MODE" in
            no_listener) printf 'NO_LISTENER_CONFIRMED\n'; return 0 ;;
            listener) printf 'LISTENER_CONFIRMED\n'; return 0 ;;
            generic_refusal) printf 'Connection refused\n'; return 1 ;;
            missing_marker) return 0 ;;
            exec_failure) return 42 ;;
        esac
    }
    MODE=no_listener assert_no_listener sshd
    MODE=listener assert_listener sshd
    MODE=generic_refusal expect_failure assert_no_listener sshd
    MODE=generic_refusal expect_failure assert_listener sshd
    MODE=missing_marker expect_failure assert_no_listener sshd
    MODE=missing_marker expect_failure assert_listener sshd
    MODE=exec_failure expect_failure assert_no_listener sshd
    MODE=exec_failure expect_failure assert_listener sshd
}

write_netem_state() {
    mkdir -p "$(fault_state_dir)"
    printf 'device=eth0\noriginal_qdisc=qdisc noqueue 0: root refcnt 2\n' >"$(fault_netem_state client)"
}

test_netem_restore() {
    compose() {
        if [ "$1" = ps ]; then printf 'abc123\n'; return 0; fi
        case " $* " in
            *' del '*)
                MODE=$AFTER_DELETE
                return 0
                ;;
            *' show '*)
                case "$MODE" in
                    netem) printf 'qdisc netem 8001: root refcnt 5 limit 1000 delay 100ms 20ms loss 5%%\n' ;;
                    original) printf 'qdisc noqueue 0: root refcnt 2\n' ;;
                    changed) printf 'qdisc fq_codel 0: root refcnt 2 limit 10240p flows 1024\n' ;;
                    absent) ;;
                    query_error) return 44 ;;
                esac
                return 0
                ;;
        esac
        return 1
    }
    MODE=netem AFTER_DELETE=original
    write_netem_state
    fault_netem_clear client
    [ ! -f "$(fault_netem_state client)" ]

    MODE=netem AFTER_DELETE=changed
    write_netem_state
    expect_failure fault_netem_clear client
    [ -f "$(fault_netem_state client)" ]

    MODE=netem AFTER_DELETE=absent
    write_netem_state
    expect_failure fault_netem_clear client
    [ -f "$(fault_netem_state client)" ]

    MODE=query_error AFTER_DELETE=original
    write_netem_state
    expect_failure fault_netem_clear client
    [ -f "$(fault_netem_state client)" ]
}

write_network_state() {
    mkdir -p "$(fault_state_dir)"
    cat >"$(fault_network_state sshd tunnelnet)" <<'EOF'
service=sshd
compose_network=tunnelnet
container=abc123
network=sship-fault-unit_tunnelnet
ip=172.28.1.2
aliases=sshd sship-fault-unit-sshd-1 abc123
EOF
}

test_network_aliases() {
    ATTACHED=1 BROKEN=1 CONNECT_CALLED=0
    compose() {
        if [ "$1" = ps ]; then printf 'abc123\n'; return 0; fi
        return 1
    }
    docker() {
        case "$1" in
            inspect)
                if [ "$ATTACHED" = 1 ]; then
                    if [ "$BROKEN" = 1 ]; then
                        printf '{"sship-fault-unit_tunnelnet":{"IPAddress":"172.28.1.2","Aliases":["sshd"]}}\n'
                    else
                        printf '{"sship-fault-unit_tunnelnet":{"IPAddress":"172.28.1.2","Aliases":["sshd","sship-fault-unit-sshd-1","abc123"]}}\n'
                    fi
                else
                    printf '{}\n'
                fi
                return 0
                ;;
            network)
                case "$2" in
                    disconnect) ATTACHED=0; BROKEN=1; return 0 ;;
                    connect)
                        CONNECT_CALLED=1
                        ATTACHED=1
                        if [ "$REPAIR_BROKEN" = 0 ]; then BROKEN=0; fi
                        CONNECT_ARGS="$*"
                        return 0
                        ;;
                esac
                ;;
        esac
        return 1
    }
    REPAIR_BROKEN=0
    write_network_state
    fault_network_reconnect sshd tunnelnet
    [ "$CONNECT_CALLED" = 1 ]
    [[ "$CONNECT_ARGS" == *'--alias sship-fault-unit-sshd-1'* ]]
    [ ! -f "$(fault_network_state sshd tunnelnet)" ]

    ATTACHED=1 BROKEN=1 REPAIR_BROKEN=1 CONNECT_CALLED=0
    write_network_state
    expect_failure fault_network_reconnect sshd tunnelnet
    [ -f "$(fault_network_state sshd tunnelnet)" ]
}

test_oneoff_absent() {
    : >"$E2E_CURRENT_RESULT_DIR/auto-install-oneoff"
    docker() {
        if [ "$1" = ps ]; then
            printf '%s\n' "$*" >"$root/docker-ps-args"
            return 0
        fi
        printf 'unexpected docker call: %s\n' "$*" >&2
        return 1
    }
    cleanup_auto_install_oneoff
    [ ! -f "$E2E_CURRENT_RESULT_DIR/auto-install-oneoff" ]
}

for case_name in auto_probes netem_restore network_aliases oneoff_absent; do
    if [ "${1:-all}" = all ] || [ "${1:-}" = "$case_name" ]; then
        "test_$case_name"
        printf 'UNIT %s PASS\n' "$case_name"
    fi
done
