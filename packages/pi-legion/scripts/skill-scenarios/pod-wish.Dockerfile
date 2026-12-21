# Build with pod-wish-image.sh's context, not the checkout directory.
# Bun, Go, GNU tar and Postgres are the digest pins in .github/ci-images.yaml.
FROM ghcr.io/cybermonklabs/legion/ci@sha256:1846adf22496bd711036aae8be147e57bdebbaea2e5264e3e0b5af1db187d9a4 AS bun
FROM ghcr.io/cybermonklabs/legion/ci@sha256:d200d2dd76b03a99b52651fd1325aff7dcd35422c35c01bac56571b0507f3deb AS go-toolchain
FROM ghcr.io/cybermonklabs/legion/ci@sha256:4766722817b3ff0481853feed2bfd20d4275cfd114313013105d6e54b26d7700 AS tar
FROM ghcr.io/cybermonklabs/legion/ci@sha256:62290c152baede4ad93807440b93898a358586f5bf1aec0a9e5f1927522c006a AS base

SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
# The base supplies PostgreSQL 18, vector and pg_textsearch. The Job uses TCP loopback, not a
# socket in the base image's postgres-owned /var/run/postgresql.
# hadolint ignore=DL3008
RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl git jq openssl procps python3 tmux util-linux \
    && rm -rf /var/lib/apt/lists/* \
    && groupadd --gid 1000 replay \
    && useradd --uid 1000 --gid 1000 --create-home --shell /bin/bash replay \
    && install -d -o 1000 -g 1000 /opt/pod-wish \
    && printf "\nunix_socket_directories = ''\n" >> /usr/share/postgresql/18/postgresql.conf.sample
COPY --from=tar /out/tar /usr/local/bin/tar
COPY --from=bun /usr/local/bin/bun /usr/local/bin/bun
ENV HOME=/home/replay USER=replay \
    PATH=/opt/pod-wish/bin:/opt/omp/bin:/usr/lib/postgresql/18/bin:/usr/local/bin:/usr/bin:/bin \
    DO_NOT_TRACK=1 \
    SKILL_SCENARIOS_OMP=/opt/omp/bin/omp \
    LEGION_TEST_OMP=/opt/omp/bin/omp \
    LEGION_TEST_OMP_ROW=/opt/omp/release-row \
    SKILL_SCENARIOS_POD_WISH_CONTROL_CHECKOUT=/opt/pod-wish/control/label-trees/ctl-pod-line/tree \
    SKILL_SCENARIOS_TEXTS_BIN=/opt/pod-wish/texts

FROM base AS inputs
ARG TARGETARCH
ARG RELEASE_COMMIT
RUN --network=none --mount=type=bind,source=source.git,target=/input/source.git <<'SH'
[[ $TARGETARCH = amd64 ]] || { echo 'pod-wish: the pinned Oh My Pi archive requires linux/amd64' >&2; exit 1; }
[[ ${RELEASE_COMMIT:-} =~ ^[0-9a-f]{40}$ ]] || { echo 'pod-wish: set RELEASE_COMMIT to the full release commit' >&2; exit 1; }
git -c safe.directory=/input/source.git clone --no-local --depth=1 --no-tags --branch release \
  /input/source.git /opt/pod-wish/legion
git -C /opt/pod-wish/legion checkout --detach "$RELEASE_COMMIT"
[[ $(git -C /opt/pod-wish/legion rev-parse HEAD) = "$RELEASE_COMMIT" ]]
[[ $(git -C /opt/pod-wish/legion rev-list --count HEAD) = 1 ]]
git -C /opt/pod-wish/legion remote remove origin
seed=/opt/pod-wish/release.git
git init --quiet --bare --template= --initial-branch=release "$seed"
printf '%s\n' /opt/pod-wish/legion/.git/objects >"$seed/objects/info/alternates"
printf '%s\n' "$RELEASE_COMMIT" >"$seed/shallow"
git --git-dir="$seed" update-ref refs/heads/release "$RELEASE_COMMIT"
[[ $(git --git-dir="$seed" rev-parse HEAD) = "$RELEASE_COMMIT" ]]
chown -R 1000:1000 /opt/pod-wish/legion
SH
WORKDIR /opt/pod-wish/legion

# Install from the release's existing archive pin. The rig's install-omp/Bazel handoff reads the
# matching row instead of downloading this archive on every new Job.
RUN --mount=type=tmpfs,target=/tmp <<'SH'
pin=$(<.omp-pin)
part='[A-Za-z0-9._-]+'
[[ $pin =~ ^github:($part)/($part)@($part)$ && $pin != *..* ]]
owner=${BASH_REMATCH[1]} repo=${BASH_REMATCH[2]} version=${BASH_REMATCH[3]}
digest=$(sed -n 's/^ARG OMP_SHA256=//p' packages/daemon/docker/worker.Dockerfile)
[[ $digest =~ ^[0-9a-f]{64}$ ]]
archive=/tmp/omp.tar.gz
curl --retry 1 --retry-all-errors --max-time 300 -fsSLo "$archive" \
  "https://github.com/$owner/$repo/releases/download/v$version/omp-v$version-linux-x64.tar.gz"
printf '%s  %s\n' "$digest" "$archive" | sha256sum --strict --check
install -d /opt/omp
tar -xzf "$archive" --no-same-owner --strip-components=1 -C /opt/omp
printf '%s %s %s\n' "$pin" "$version" "$digest" >/opt/omp/release-row
/opt/omp/bin/omp --version
SH

USER 1000:1000
# Generate the ignored contracts explicitly: --ignore-scripts keeps unpinned lifecycle downloads
# out of the build. The control has its own checkout, lockfile install and generated contracts.
RUN --mount=type=cache,target=/home/replay/.bun/install/cache,uid=1000,gid=1000 <<'SH'
[[ $(bun --version) = "$(<.bun-version)" ]]
bun install --frozen-lockfile --ignore-scripts
bun packages/contracts/scripts/gen-api.ts
SKILL_SCENARIOS_WORK=/opt/pod-wish/control \
  bash packages/pi-legion/scripts/skill-scenarios/separate-pod-line-tree.sh HEAD
cd "$SKILL_SCENARIOS_POD_WISH_CONTROL_CHECKOUT"
bun install --frozen-lockfile --ignore-scripts
bun packages/contracts/scripts/gen-api.ts
SH

FROM inputs AS programs
COPY --from=go-toolchain /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:$PATH GOTOOLCHAIN=local CGO_ENABLED=0 GOFLAGS=-mod=readonly
RUN --mount=type=cache,target=/home/replay/go/pkg/mod,uid=1000,gid=1000 \
    --mount=type=cache,target=/home/replay/.cache/go-build,uid=1000,gid=1000 <<'SH'
out=/opt/pod-wish/bin
mkdir "$out"
go -C packages/daemon build -trimpath -o "$out/legion" ./cmd/legion
go -C packages/envoy build -trimpath -o "$out/" ./cmd/dispatch ./cmd/listener \
  ./internal/dispatch/store/cmd/connections ./internal/testnats/cmd/fixturebuckets \
  ./internal/testnats/cmd/loopbackhost
GOWORK=off go -C packages/envoy build -trimpath -o "$out/nats-server" github.com/nats-io/nats-server/v2
texts=packages/pi-legion/scripts/skill-scenarios/label-texts.sh
for checkout in "$PWD" "$SKILL_SCENARIOS_POD_WISH_CONTROL_CHECKOUT"; do
  RIG_TEXTS_BIN=$SKILL_SCENARIOS_TEXTS_BIN bash "$checkout/$texts" build --compile
done
SH

FROM base AS replay
ARG RELEASE_COMMIT
LABEL org.opencontainers.image.revision=$RELEASE_COMMIT
COPY --from=inputs --chown=1000:1000 /opt/pod-wish/ /opt/pod-wish/
COPY --from=inputs /opt/omp/ /opt/omp/
COPY --from=programs /opt/pod-wish/bin/ /opt/pod-wish/bin/
COPY --from=programs --chown=1000:1000 /opt/pod-wish/texts/ /opt/pod-wish/texts/
ENV SKILL_REBUILD_LEGION=/opt/pod-wish/bin/legion \
    SKILL_SCENARIOS_PREBUILT_TEXTS=/opt/pod-wish/texts/$RELEASE_COMMIT \
    SKILL_SCENARIOS_PREBUILT_DISPATCH=/opt/pod-wish/bin/dispatch \
    SKILL_SCENARIOS_PREBUILT_LISTENER=/opt/pod-wish/bin/listener \
    SKILL_SCENARIOS_PREBUILT_CONNECTIONS=/opt/pod-wish/bin/connections \
    SKILL_SCENARIOS_PREBUILT_FIXTUREBUCKETS=/opt/pod-wish/bin/fixturebuckets \
    SKILL_SCENARIOS_PREBUILT_LOOPBACKHOST=/opt/pod-wish/bin/loopbackhost \
    SKILL_SCENARIOS_REQUIRE_PREBUILT=1
USER 1000:1000
WORKDIR /opt/pod-wish/legion

# No case, credentials or relay needed: exercise the real profile install and composers for
# both label trees under the runtime UID, with neither the compiler nor a network present.
RUN --network=none --mount=type=tmpfs,target=/tmp <<'SH'
[[ $(id -u) = 1000 ]]
if command -v go; then echo 'pod-wish: the runtime must not carry the Go toolchain' >&2; exit 1; fi
nats-server -v
legion leak-check credentials 'image preflight' <<<'public image preflight'
[[ $("$SKILL_SCENARIOS_PREBUILT_CONNECTIONS" -process) =~ ^[1-9][0-9]*$ ]]
export SKILL_SCENARIOS_WORK=/tmp/profile-check SKILL_SCENARIOS_MODEL=standin
export SKILL_SCENARIOS_PREBUILT_KEY=$RELEASE_COMMIT
rig=packages/pi-legion/scripts/skill-scenarios/rig.sh
texts=packages/pi-legion/scripts/skill-scenarios/label-texts.sh
head=$(bash "$texts" key "$PWD")
control=$(bash "$texts" key "$SKILL_SCENARIOS_POD_WISH_CONTROL_CHECKOUT")
[[ $head = "$SKILL_SCENARIOS_PREBUILT_KEY" && $control = "$head-"* ]]
initdb -D /tmp/postgres -U replay -A trust
pg_ctl -D /tmp/postgres -o '-h 127.0.0.1 -p 55432 -c max_connections=200' -l /tmp/postgres.log -w start
trap 'pg_ctl -D /tmp/postgres stop -m fast >/dev/null' EXIT
export LEGION_TEST_PG_DSN='postgres://replay@127.0.0.1:55432/postgres?sslmode=disable'
psql "$LEGION_TEST_PG_DSN" -X -v ON_ERROR_STOP=1 -c 'CREATE EXTENSION vector'
bash "$rig" profile head "$PWD"
bash "$rig" profile ctl-pod-line "$SKILL_SCENARIOS_POD_WISH_CONTROL_CHECKOUT"
for checkout in "$PWD" "$SKILL_SCENARIOS_POD_WISH_CONTROL_CHECKOUT"; do
  RIG_TEXTS_BIN=$SKILL_SCENARIOS_TEXTS_BIN bash "$checkout/$texts" build
done
SH

# Replace the Postgres base's entrypoint; the Job starts both local services itself.
ENTRYPOINT []
CMD ["bash", "/opt/pod-wish/legion/packages/pi-legion/scripts/skill-scenarios/pod-wish-job.sh"]
