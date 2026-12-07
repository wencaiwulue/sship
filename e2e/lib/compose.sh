#!/usr/bin/env bash

compose_apply_ci_cache() {
    if [ "${GITHUB_ACTIONS:-}" = true ]; then
        case "$COMPOSE_FILE" in
            e2e/docker-compose.yml)
                COMPOSE_FILE="$COMPOSE_FILE:e2e/docker-compose.ci.yml"
                ;;
            e2e/smoke-compose.yml)
                COMPOSE_FILE="$COMPOSE_FILE:e2e/smoke-compose.ci.yml"
                ;;
        esac
    fi
}

compose_init() {
    local group=$1 scenario=$2
    COMPOSE_PROJECT_NAME="sship-${group}-${scenario}-$$-$(date +%s)"
    COMPOSE_FILE=${COMPOSE_FILE:-e2e/docker-compose.yml}
    compose_apply_ci_cache
    E2E_COMPOSE_ACTIVE=1
    export COMPOSE_PROJECT_NAME COMPOSE_FILE E2E_COMPOSE_ACTIVE
    : >>"$E2E_CURRENT_RESULT_DIR/docker.log"
    trap compose_teardown EXIT
}

compose() {
    # A scenario may select its base Compose file after compose_init. Apply the
    # matching CI cache override at first use as well as during initialization.
    compose_apply_ci_cache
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

    # Compose v2.34 can resolve a digest reference over the registry even with
    # --policy missing. Avoid that network dependency when every digest-pinned
    # external image is already present. Buildable images are not in this set.
    local images image pinned=0 missing=0
    if ! images=$(compose config --images 2>&1); then
        printf 'could not query Compose images: %s\n' "$images" >&2
        return 1
    fi
    while IFS= read -r image; do
        case "$image" in
            *@sha256:*)
                pinned=$((pinned + 1))
                if ! docker image inspect "$image" >/dev/null 2>&1; then
                    missing=$((missing + 1))
                fi
                ;;
        esac
    done <<<"$images"
    if [ "$pinned" -gt 0 ] && [ "$missing" -eq 0 ]; then
        printf 'all %d digest-pinned images are present locally; pull skipped\n' "$pinned"
        return 0
    fi

    # Any absent image (or failed local query) takes the bounded registry path.
    compose_retry_infra compose pull --policy missing --ignore-buildable
}

compose_build() {
    # Base-image pulls and cache resolution happen during build, not during the
    # earlier pull --ignore-buildable phase. Keep all setup retries in the INFRA
    # class and never hide them in a subsequent container-startup failure.
    compose_retry_infra compose build "$@"
}

compose_up() {
    compose_pull || return $?
    compose_build "$@" || return $?
    # Startup/configuration/product failures deliberately retain Compose's own
    # nonzero status so the runner reports FAIL rather than INFRA.
    compose up -d --no-build "$@"
}

compose_teardown() {
    if [ "${E2E_COMPOSE_ACTIVE:-0}" != 1 ]; then
        return 0
    fi
    E2E_COMPOSE_ACTIVE=0
    compose down -v --remove-orphans
}
