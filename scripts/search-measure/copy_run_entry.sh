#!/bin/bash

bootstrap_log=/scratch/copy-run-bootstrap.log

# Until Python can write frames, report the failed step, its exit status and the last 20 lines of
# the bootstrap log, each cut to 200 characters. The log holds git and tool output from before
# the restore, so it has no row of a copy. The lines are base64-encoded and the frame stays under
# the reader's 8,000 bytes.
bootstrap_error() {
    local step=$1 status=$2 payload checksum digest tail
    tail=$({ tail -n 20 "$bootstrap_log" 2>/dev/null || true; } | cut -c1-200 | base64 -w0)
    payload=$(printf '{"kind":"error","message":"Bootstrap failed","step":"%s","exit_status":%d,"log_tail_b64":"%s"}' \
        "$step" "$status" "$tail" | gzip -n | base64 -w0)
    checksum=$(printf '%s' "$payload" | sha256sum)
    checksum=${checksum:0:16}
    digest=$(printf '%s' "$checksum" | sha256sum)
    printf 'CRF1 1 %s %s\nCRF1 END 1 %s\n' "$checksum" "$payload" "${digest%% *}"
}

bootstrap() {
    # Keep the container's stdout on fd 3. Nothing but frames goes there.
    exec 3>&1 2>/dev/null
    set -euo pipefail
    step=bootstrap-log
    trap 'status=$?; if (( status != 0 )); then bootstrap_error "$step" "$status" >&3; fi' EXIT
    exec >"$bootstrap_log" 2>&1

    # The profile's image already has Go, PostgreSQL 18, pgvector and pg_textsearch.
    # It runs as UID 1000; fsGroup makes its scratch volumes writable by that user.
    local packages=(postgresql-18 postgresql-18-pgvector)

    step=run-plan
    plan=$1
    # Only the tool commit is needed before its tree is available.
    json=$(printf '%s' "$plan" | base64 -d | gzip -d)
    tool_commit=$(jq -er '.tool_commit | strings | select(test("^[0-9a-fA-F]{40}$"))' <<< "$json")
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
        COPY_RUN_PACKAGES="${packages[*]}" \
        python3 "$tree/scripts/search-measure/copy_run_job.py" "$plan" >&3 3>&-
}

# The manifest runs this with bash -c. Tests can source just the functions.
if [[ ${BASH_SOURCE[0]-$0} == "$0" ]]; then
    bootstrap "$@"
fi
