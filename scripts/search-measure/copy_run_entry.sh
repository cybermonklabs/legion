#!/bin/bash

bootstrap_log=/scratch/copy-run-bootstrap.log

# Until Python can write frames, report the failed step, its exit status and the last 20 lines of
# the bootstrap log, each cut to 200 characters. The log holds apt, curl, make and git output, run
# before any restore, so no row of a copy. The lines go base64-encoded, so no JSON escaping is
# needed, and the whole frame stays under the reader's 8,000 bytes.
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

    step=packages
    export DEBIAN_FRONTEND=noninteractive
    local packages=(ca-certificates curl postgresql-18 postgresql-18-pgvector
                    postgresql-server-dev-18 python3 openssl jq git util-linux build-essential)
    # The harness starts its own database as uid 1000.
    printf '#!/bin/sh\nexit 101\n' > /usr/sbin/policy-rc.d
    chmod 0755 /usr/sbin/policy-rc.d
    install -d /etc/postgresql-common/createcluster.d /etc/apt/keyrings
    printf 'create_main_cluster = false\n' > /etc/postgresql-common/createcluster.d/no-main-cluster.conf
    apt-get update -q
    apt-get install -y -q --no-install-recommends "${packages[@]:0:2}"
    curl --disable -fsSL --retry 5 --retry-all-errors -o /etc/apt/keyrings/pgdg.asc \
        https://www.postgresql.org/media/keys/ACCC4CF8.asc
    printf '%s\n' '0144068502a1eddd2a0280ede10ef607d1ec592ce819940991203941564e8e76  /etc/apt/keyrings/pgdg.asc' \
        | sha256sum --check --strict
    # shellcheck source=/dev/null
    codename=$(. /etc/os-release && printf '%s' "$VERSION_CODENAME")
    printf 'deb [signed-by=/etc/apt/keyrings/pgdg.asc] https://apt.postgresql.org/pub/repos/apt %s-pgdg main\n' \
        "$codename" > /etc/apt/sources.list.d/pgdg.list
    # The Go image carries Debian's libpq-dev, older than postgresql-server-dev-18 needs, so
    # libpq-dev takes PGDG's archive with the server packages.
    printf '%s\n' 'Package: *' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 100' '' \
        'Package: postgresql* libpq5 libpq-dev' 'Pin: origin apt.postgresql.org' 'Pin-Priority: 600' \
        > /etc/apt/preferences.d/pgdg
    apt-get update -q
    apt-get install -y -q --no-install-recommends "${packages[@]:2}"
    apt-get clean

    step=run-plan
    plan=$1
    # Only these two fields are needed before the tool tree is available.
    json=$(printf '%s' "$plan" | base64 -d | gzip -d)
    tool_commit=$(jq -er '.tool_commit | strings | select(test("^[0-9a-fA-F]{40}$"))' <<< "$json")
    no_textsearch=$(jq -r '.test.no_textsearch == true' <<< "$json")
    unset json

    step=textsearch
    cd /scratch
    if [[ $no_textsearch != true ]]; then
        curl --disable -fsSL --retry 5 --retry-all-errors -o pg_textsearch.tar.gz \
            https://github.com/timescale/pg_textsearch/archive/refs/tags/v1.3.1.tar.gz
        printf '%s\n' '2ef1f8ea3d9bdef638e64cd844d37790ad27dc53e6bebdb2ad36e549fc5e671f  pg_textsearch.tar.gz' \
            | sha256sum --check --strict
        tar -xzf pg_textsearch.tar.gz
        make -j"$(nproc)" -C pg_textsearch-1.3.1 PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config
        make -C pg_textsearch-1.3.1 PG_CONFIG=/usr/lib/postgresql/18/bin/pg_config install
    fi

    step=tool-checkout
    tree=/scratch/tool
    git init "$tree"
    git -C "$tree" fetch --depth=1 --no-tags https://github.com/cybermonklabs/legion.git "$tool_commit"
    git -C "$tree" checkout --detach "$tool_commit"

    step=unprivileged-user
    groupadd --gid 1000 copy-run
    useradd --uid 1000 --gid 1000 --home-dir /scratch/home --no-create-home copy-run
    chown -R 1000:1000 "$tree"
    install -d -o 1000 -g 1000 -m 0700 /scratch/home /scratch/tmp
    if [[ -d /run/copy-run-gateway ]]; then
        chown 1000:1000 /run/copy-run-gateway
        chmod 0700 /run/copy-run-gateway
    fi

    step=harness
    exec setpriv --reuid=1000 --regid=1000 --init-groups env \
        HOME=/scratch/home USER=copy-run LOGNAME=copy-run TMPDIR=/scratch/tmp \
        GOPATH=/scratch/go GOCACHE=/scratch/go-cache GOTOOLCHAIN=auto \
        COPY_RUN_PACKAGES="${packages[*]}" \
        python3 "$tree/scripts/search-measure/copy_run_job.py" "$plan" >&3 3>&-
}

# The manifest runs this with bash -c. Tests can source just the functions.
if [[ ${BASH_SOURCE[0]-$0} == "$0" ]]; then
    bootstrap "$@"
fi
