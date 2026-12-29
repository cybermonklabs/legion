#!/bin/bash

bootstrap_log=/scratch/copy-run-bootstrap.log

bootstrap_error() {
    local step=$1 status=$2 payload checksum digest tail
    if [[ ${protected:-0} == 1 ]]; then
        case "$step" in
            run-plan|image|tool-checkout|scratch|harness) ;;
            *) step=bootstrap ;;
        esac
        if ! [[ $status =~ ^[1-9][0-9]{0,2}$ ]] || (( status > 255 )); then
            status=1
        fi
        payload=$(printf '{"kind":"error","message":"Bootstrap failed","step":"%s","exit_status":%d}' \
            "$step" "$status" | gzip -n | base64 -w0)
    else
        tail=$({ tail -n 20 "$bootstrap_log" 2>/dev/null || true; } | cut -c1-200 | base64 -w0)
        payload=$(printf '{"kind":"error","message":"Bootstrap failed","step":"%s","exit_status":%d,"log_tail_b64":"%s"}' \
            "$step" "$status" "$tail" | gzip -n | base64 -w0)
    fi
    checksum=$(printf '%s' "$payload" | sha256sum)
    checksum=${checksum:0:16}
    digest=$(printf '%s' "$checksum" | sha256sum)
    printf 'CRF1 1 %s %s\nCRF1 END 1 %s\n' "$checksum" "$payload" "${digest%% *}"
}

bootstrap() {
    exec 3>&1 2>/dev/null
    set -euo pipefail
    protected=1
    step=bootstrap-log
    trap 'status=$?; if (( status != 0 )); then bootstrap_error "$step" "$status" >&3; fi' EXIT
    exec >/dev/null 2>&1


    step=run-plan
    plan=$1
    json=$(printf '%s' "$plan" | base64 -d | gzip -d)
    tool_commit=$(jq -er '.tool_commit | strings | select(test("^[0-9a-fA-F]{40}$"))' <<< "$json")
    if jq -e '(.blind_gate == null or .blind_gate == false) and
              (.set == null or (.set.version == 1 or .set.version == 2))' <<< "$json" >/dev/null; then
        protected=0
        exec >"$bootstrap_log" 2>&1
    fi
    unset json

    step=image
    test "$(id -u)" = 1000
    test -x /usr/lib/postgresql/18/bin/initdb
    test -x /usr/lib/postgresql/18/bin/pg_config
    grep -Eq "^default_version[[:space:]]*=[[:space:]]*'1[.]5[.]1'[[:space:]]*$" \
        "$(/usr/lib/postgresql/18/bin/pg_config --sharedir)/extension/pg_textsearch.control"

    step=tool-checkout
    tree=/scratch/tool
    git init "$tree"
    git -C "$tree" fetch --depth=1 --no-tags https://github.com/cybermonklabs/legion.git "$tool_commit"
    git -C "$tree" checkout --detach "$tool_commit"

    step=scratch
    mkdir -p /scratch/home /scratch/tmp

    step=harness
    exec env HOME=/scratch/home USER=legion LOGNAME=legion TMPDIR=/scratch/tmp \
        GOPATH=/scratch/go GOCACHE=/scratch/go-cache GOTOOLCHAIN=auto \
        python3 "$tree/scripts/search-measure/copy_run_job.py" "$plan" >&3 3>&-
}

if [[ ${BASH_SOURCE[0]-$0} == "$0" ]]; then
    bootstrap "$@"
fi
