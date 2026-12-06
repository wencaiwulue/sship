#!/usr/bin/env bash

compose_init() {
    local group=$1 scenario=$2
    COMPOSE_PROJECT_NAME="sship-${group}-${scenario}-$$-$(date +%s)"
    COMPOSE_FILE=${COMPOSE_FILE:-e2e/docker-compose.yml}
    E2E_COMPOSE_ACTIVE=1
    export COMPOSE_PROJECT_NAME COMPOSE_FILE E2E_COMPOSE_ACTIVE
    : >>"$E2E_CURRENT_RESULT_DIR/docker.log"
    trap compose_teardown EXIT
}

compose() {
    docker compose -p "$COMPOSE_PROJECT_NAME" "$@" 2>&1 | tee -a "$E2E_CURRENT_RESULT_DIR/docker.log"
    return "${PIPESTATUS[0]}"
}

compose_retry_infra() {
    local attempt rc delay=2
    for attempt in 1 2 3; do
        if "$@"; then
            return 0
        else
            rc=$?
        fi
        printf 'infrastructure command exited %d (attempt %d/3)\n' "$rc" "$attempt" >>"$E2E_CURRENT_RESULT_DIR/docker.log"
        if [ "$attempt" -lt 3 ]; then
            sleep "$delay"
            delay=4
        fi
    done
    return 90
}

compose_require_daemon() {
    compose_retry_infra docker version --format '{{.Server.Arch}}' >/dev/null
}

compose_pull() {
    compose_require_daemon || return $?
    compose_retry_infra compose pull --ignore-buildable
}

compose_up() {
    compose_require_daemon || return $?
    compose_retry_infra compose pull --ignore-buildable || return $?
    compose up -d --build
}

compose_teardown() {
    if [ "${E2E_COMPOSE_ACTIVE:-0}" != 1 ]; then
        return 0
    fi
    E2E_COMPOSE_ACTIVE=0
    compose down -v --remove-orphans
}
