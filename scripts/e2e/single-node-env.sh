#!/usr/bin/env bash
# The environment the single-node live proofs run in on one machine: a private PostgreSQL, the
# compose file's NATS and Envoy listener (packages/envoy/deploy/compose/single-node.compose.yml),
# the compiled tools the daemon's tmux runtime runs, the Oh My Pi `.omp-pin` names, and
# directories of the run's own for TMPDIR, the Go build cache and the daemon's private tmux
# servers. Each proof then runs on the daemon's rig (packages/daemon/internal/daemon/RIG.md), which
# reaches that NATS and listener (LEGION_E2E_RIG_NATS_URL, LEGION_E2E_RIG_LISTENER_URL) and starts
# its own scratch Dispatch and daemon; nothing here is shared with production or staging.
#
#   bash scripts/e2e/single-node-env.sh up STATE_DIR       # starts PostgreSQL, writes STATE_DIR/env.sh
#   bash scripts/e2e/single-node-env.sh envoy-image STATE_DIR REV  # the listener image of commit REV
#   bash scripts/e2e/single-node-env.sh compose STATE_DIR  # runs NATS and Envoy until stopped: a service
#   . STATE_DIR/env.sh                                       # the exports a proof's script reads
#   bash scripts/e2e/single-node-env.sh down STATE_DIR     # stops what up and compose started
#   bash scripts/e2e/single-node-env.sh status STATE_DIR   # what runs
#
# compose runs in the foreground: start it as a persistent service of the caller's (an omp `bash`
# with a name, ready on the line `single-node-env: compose ready`), never detached. It brings the
# stack up (`docker compose up -d --wait`), writes STATE_DIR/compose/images.txt (the compose file's
# commit and blob, and each service's image and digest), prints that line, and follows the
# services' logs into STATE_DIR/compose/compose.log; a TERM or INT stops the services, keeping
# their NATS volume.
#
# envoy-image builds the listener of commit REV of this checkout, as live-rig.sh builds a pinned one
# (packages/envoy taken with `git archive`, CGO_ENABLED=0, its commit stamped), lays it over the
# image production runs, in place of that image's /usr/local/bin/envoy-listener, tags the result
# ghcr.io/cybermonklabs/legion/envoy:candidate-<12 hex> on this machine alone, and names that tag in
# the compose file's ENVOY_IMAGE_TAG. The candidate daemon's wakes need its own listener: a
# released listener may not carry the wake copies the candidate reads. Restart compose after it.
#
# STATE_DIR must exist (mktemp -d makes one) and is kept: down stops processes and removes nothing,
# so the evidence under it stays. scripts/e2e/docs/single-node-env.md says what each export is.
#
# up starts PostgreSQL in a docker container of the repository's CI image, which carries the
# pgvector and pg_textsearch extensions Dispatch's migrations create (SINGLE_NODE_PG_IMAGE names
# another), published on a loopback port the kernel picked; the container's id is in
# STATE_DIR/pg/container. It resolves each tool to a compiled executable: a machine's PATH may lead
# with a wrapper script of tmux, git, jj or gh, which the daemon refuses or should not run. It exits
# 2 on a missing input and 1 on a failure.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
usage() { echo "usage: single-node-env.sh up|compose|down|status STATE_DIR, or envoy-image STATE_DIR REV" >&2; exit 2; }
fail() { echo "single-node-env: $*" >&2; exit 1; }
[ "$#" -eq 2 ] || { [ "$#" -eq 3 ] && [ "$1" = envoy-image ]; } || usage
action=$1
state=$2
rev=${3:-}
[ -d "$state" ] || { echo "single-node-env: STATE_DIR $state is no directory (make one with mktemp -d)" >&2; exit 2; }
state=$(cd "$state" && pwd)
pg=$state/pg

# compiled NAME [CANDIDATE...]: the first candidate, then the first entry of PATH, that is an
# executable ELF file (not a script), or nothing.
compiled() {
  local name=$1 candidate dir
  shift
  for candidate in "$@"; do
    if [ -n "$candidate" ] && [ -x "$candidate" ] && [ "$(head -c4 "$candidate" | od -An -c | tr -d ' ')" = '177ELF' ]; then
      printf '%s\n' "$candidate"
      return 0
    fi
  done
  local IFS=:
  for dir in $PATH; do
    candidate=$dir/$name
    if [ -x "$candidate" ] && [ ! -d "$candidate" ] && [ "$(head -c4 "$candidate" | od -An -c | tr -d ' ')" = '177ELF' ]; then
      printf '%s\n' "$candidate"
      return 0
    fi
  done
  return 1
}

mise_which() { command -v mise >/dev/null && mise which "$1" 2>/dev/null || true; }

# pg_image is the repository's CI image, the PostgreSQL the kind proofs run (backlog-freeze-kind.sh):
# it carries the pgvector and pg_textsearch extensions Dispatch's migrations create.
pg_image=ghcr.io/cybermonklabs/legion/ci@sha256:32a3bcd5aa2eb8c25d0fbe2cf9d65a5a1ed43f38da0e50c09a476d5ba2422037

# envoy_image_tag is the compose file's ENVOY_IMAGE_TAG: the listener production runs, by its
# commit's tag and its digest (testenvoy.PinnedRelease legion-envoy-v36.7.0, PinnedRevision
# 6cece6d2631c, production's image), so `docker compose` pulls exactly that image.
envoy_image_tag=6cece6d2631cdcae657df24b08c873a9acc6e08d@sha256:ac00a0034882625f315cd1339aa8a5cda6fec901fd9fc1b11a3009dbd60402e4
compose_file=$root/packages/envoy/deploy/compose/single-node.compose.yml

container_id() { [ -s "$pg/container" ] && head -n 1 "$pg/container" || true; }
compose_project() { printf 'single-node-%s\n' "$(basename "$state" | tr -c 'a-z0-9\n' '-' | tr -s '-')"; }
compose() { docker compose -p "$(compose_project)" --env-file "$state/compose/.env" -f "$compose_file" "$@"; }

tmux_servers() {
  # Every server socket the proofs' private tmux servers made under the state's TMUX_TMPDIR.
  local dir=$state/t
  [ -d "$dir" ] || return 0
  local sock
  for sock in "$dir"/*/* "$dir"/*/*/*; do
    [ -S "$sock" ] && printf '%s\n' "$sock"
  done
  return 0
}

case "$action" in
up)
  [ ! -e "$state/env.sh" ] || fail "$state already holds an environment (env.sh); run down first or take a new STATE_DIR"
  command -v docker >/dev/null || { echo "single-node-env: docker is not on PATH; the PostgreSQL runs in the CI image's container" >&2; exit 2; }
  mkdir -p "$pg" "$state/tmp" "$state/go-build" "$state/t" "$state/evidence"
  image=${SINGLE_NODE_PG_IMAGE:-$pg_image}
  port=$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
  name=single-node-pg-$(basename "$state" | tr -c 'a-zA-Z0-9_.\n-' '-')
  id=$(docker run -d --init --name "$name" --cpus 4 --memory 4g -p "127.0.0.1:$port:5432" -e POSTGRES_PASSWORD=pw \
    "$image" postgres -c max_connections=400 -c fsync=off -c synchronous_commit=off) ||
    fail "could not start PostgreSQL from $image"
  printf '%s\n' "$id" >"$pg/container"
  for _ in $(seq 1 90); do
    docker exec "$id" pg_isready -U postgres -h 127.0.0.1 >/dev/null 2>&1 && break
    sleep 1
  done
  docker exec "$id" pg_isready -U postgres -h 127.0.0.1 >/dev/null 2>&1 || fail "PostgreSQL in container $id did not come up; see docker logs $id"

  omp=${LEGION_OMP_PATH:-}
  if [ -z "$omp" ]; then
    pin=$(sed -n '1p' "$root/.omp-pin")
    where=$(command -v mise >/dev/null && mise where "$pin" 2>/dev/null || true)
    omp=${where:+$where/bin/omp}
  fi
  [ -n "$omp" ] && [ -x "$omp" ] || fail "no Oh My Pi at the version .omp-pin names ($(sed -n '1p' "$root/.omp-pin")); install it (mise install <that pin>) or set LEGION_OMP_PATH"
  nats_want=$(sed -n 's/^nats_version=//p' "$root/scripts/e2e/lib/live-daemon-proof.sh")
  nats=${LEGION_E2E_NATS_BIN:-}
  if [ -z "$nats" ]; then
    candidate=$(compiled nats-server "$(mise_which nats-server)" || true)
    if [ -n "$candidate" ] && "$candidate" --version 2>/dev/null | grep -q "${nats_want}\$"; then
      nats=$candidate
    fi
  fi
  tmux=$(compiled tmux "${LEGION_TMUX_PATH:-}" /usr/bin/tmux) || fail "no compiled tmux on PATH; install tmux or set LEGION_TMUX_PATH"
  git=$(compiled git "${LEGION_GIT_PATH:-}" "$(mise_which git)" /usr/bin/git) || fail "no compiled git on PATH; set LEGION_GIT_PATH"
  jj=$(compiled jj "${LEGION_JJ_PATH:-}" "$(mise_which jj)") || fail "no compiled jj on PATH; set LEGION_JJ_PATH"
  gh=$(compiled gh "${LEGION_GH_PATH:-}" "$(mise_which gh)") || fail "no compiled gh on PATH; set LEGION_GH_PATH"
  # The compose file's NATS and Envoy listener (packages/envoy/deploy/compose/single-node.compose.yml,
  # the file Verification names for Envoy and NATS on the single-node deployment), configured here
  # and run by `compose` as a service of the caller's: its ports on loopback, each the kernel's
  # pick; the listener's image the one production runs, by tag and digest; a bearer of the run's own
  # for the listener's /v1 API, which every caller sends.
  mkdir -p "$state/compose"
  free_port() { python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()'; }
  nats_port=$(free_port)
  nats_monitor=$(free_port)
  listener_port=$(free_port)
  umask 077
  python3 -c 'import secrets; print(secrets.token_hex(32))' >"$state/compose/envoy-token"
  umask 022
  {
    printf '# Written by scripts/e2e/single-node-env.sh up %s at %s.\n' "$state" "$(date -u +%FT%TZ)"
    printf 'ENVOY_IMAGE_TAG=%s\n' "$envoy_image_tag"
    printf 'ENVOY_MACHINE_ID=%s\n' "$(hostname -s)"
    printf 'ENVOY_LISTENER_PORT=%s\nNATS_PORT=%s\nNATS_MONITOR_PORT=%s\n' "$listener_port" "$nats_port" "$nats_monitor"
    printf 'ENVOY_API_TOKEN=%s\n' "$(cat "$state/compose/envoy-token")"
  } >"$state/compose/.env"
  chmod 600 "$state/compose/.env"

  {
    printf '# Written by scripts/e2e/single-node-env.sh up %s at %s.\n' "$state" "$(date -u +%FT%TZ)"
    printf 'export SINGLE_NODE_STATE=%q\n' "$state"
    printf 'export LEGION_TEST_PG_DSN=%q\n' "postgres://postgres:pw@127.0.0.1:$port/postgres?sslmode=disable"
    printf 'export LEGION_OMP_PATH=%q\n' "$omp"
    [ -z "$nats" ] || printf 'export LEGION_E2E_NATS_BIN=%q\n' "$nats"
    printf 'export LEGION_TMUX_PATH=%q LEGION_GIT_PATH=%q LEGION_JJ_PATH=%q LEGION_GH_PATH=%q\n' "$tmux" "$git" "$jj" "$gh"
    printf 'export TMPDIR=%q GOCACHE=%q\n' "$state/tmp" "$state/go-build"
    printf 'export SINGLE_NODE_TMUX_TMPDIR=%q\n' "$state/t"
    printf 'export LEGION_E2E_RIG_NATS_URL=%q LEGION_E2E_RIG_NATS_MONITOR_URL=%q\n' "nats://127.0.0.1:$nats_port" "http://127.0.0.1:$nats_monitor"
    printf 'export LEGION_E2E_RIG_LISTENER_URL=%q LEGION_E2E_RIG_LISTENER_TOKEN_FILE=%q\n' "http://127.0.0.1:$listener_port" "$state/compose/envoy-token"
    printf 'export SINGLE_NODE_COMPOSE_PROJECT=%q\n' "$(compose_project)"
  } >"$state/env.sh"
  echo "single-node-env: PostgreSQL $(docker exec "$id" postgres --version | awk '{print $3}') in container $id (pid $(docker inspect -f '{{.State.Pid}}' "$id")) on 127.0.0.1:$port"
  echo "single-node-env: Oh My Pi $omp; nats-server ${nats:-built by each run}; tmux $tmux; git $git; jj $jj; gh $gh"
  echo "single-node-env: . $state/env.sh"
  ;;
down)
  status=0
  id=$(container_id)
  if [ -n "$id" ] && docker inspect "$id" >/dev/null 2>&1; then
    if docker rm -f -v "$id" >/dev/null; then
      echo "single-node-env: removed PostgreSQL container $id"
    else
      echo "single-node-env: could not remove PostgreSQL container $id" >&2
      status=1
    fi
  fi
  tmux_bin=$(compiled tmux "${LEGION_TMUX_PATH:-}" /usr/bin/tmux || true)
  while IFS= read -r sock; do
    [ -n "$sock" ] || continue
    spid=$("$tmux_bin" -S "$sock" display-message -p '#{pid}' 2>/dev/null || true)
    if [ -n "$spid" ]; then
      kill -TERM "$spid" 2>/dev/null || true
      for _ in 1 2 3 4 5 6 7 8 9 10; do kill -0 "$spid" 2>/dev/null || break; sleep 0.5; done
      kill -KILL "$spid" 2>/dev/null || true
      echo "single-node-env: ended tmux server pid $spid ($sock)"
    fi
  done < <(tmux_servers)
  if [ -s "$state/compose/.env" ] && [ -n "$(compose ps -a -q 2>/dev/null)" ]; then
    if compose down --timeout 40 >>"$state/compose/compose.log" 2>&1; then
      echo "single-node-env: stopped and removed the compose services of $(compose_project); their NATS volume is kept"
    else
      echo "single-node-env: could not stop the compose services of $(compose_project); see $state/compose/compose.log" >&2
      status=1
    fi
  fi
  exit "$status"
  ;;
envoy-image)
  [ -s "$state/compose/.env" ] || { echo "single-node-env: $state has no compose configuration; run up first" >&2; exit 2; }
  sha=$(git -C "$root" rev-parse --verify "$rev^{commit}" 2>/dev/null) || { echo "single-node-env: $rev names no commit of this checkout" >&2; exit 2; }
  src=$state/envoy-src/$sha
  rm -rf -- "$src"
  mkdir -p "$src"
  git -C "$root" archive "$sha" packages/envoy | tar -x -C "$src" || fail "could not take packages/envoy of $sha"
  (cd "$src/packages/envoy" && env -u GOWORK CGO_ENABLED=0 go build -trimpath \
    -ldflags "-X github.com/sjawhar/envoy/internal/buildversion.commit=$sha" -o "$src/envoy-listener" ./cmd/listener) \
    >"$state/compose/envoy-build.log" 2>&1 || fail "the listener of $sha did not build; see $state/compose/envoy-build.log"
  base=ghcr.io/cybermonklabs/legion/envoy@${envoy_image_tag#*@}
  tag=candidate-${sha:0:12}
  printf 'FROM %s\nCOPY envoy-listener /usr/local/bin/envoy-listener\n' "$base" >"$src/Dockerfile"
  docker build -q -t "ghcr.io/cybermonklabs/legion/envoy:$tag" "$src" >"$state/compose/envoy-image.txt" 2>&1 ||
    fail "could not build the image of $sha's listener; see $state/compose/envoy-image.txt"
  sed -i "s|^ENVOY_IMAGE_TAG=.*|ENVOY_IMAGE_TAG=$tag|" "$state/compose/.env"
  {
    printf 'listener of commit %s, built from packages/envoy of that commit, on %s\n' "$sha" "$base"
    printf 'binary sha256 %s\n' "$(sha256sum "$src/envoy-listener" | awk '{print $1}')"
    printf 'image ghcr.io/cybermonklabs/legion/envoy:%s, id %s (this machine alone)\n' "$tag" "$(docker image inspect -f '{{.Id}}' "ghcr.io/cybermonklabs/legion/envoy:$tag")"
  } >"$state/compose/envoy-candidate.txt"
  cat "$state/compose/envoy-candidate.txt"
  echo "single-node-env: ENVOY_IMAGE_TAG is $tag; restart compose to run it"
  ;;
compose)
  [ -s "$state/compose/.env" ] || { echo "single-node-env: $state has no compose configuration; run up first" >&2; exit 2; }
  log=$state/compose/compose.log
  compose up -d --wait --quiet-pull >>"$log" 2>&1 || fail "the compose services did not come up healthy; see $log"
  {
    printf 'compose file: %s\n' "${compose_file#"$root"/}"
    printf 'checkout commit: %s\n' "$(git -C "$root" rev-parse HEAD)"
    printf 'compose file blob: %s\n' "$(git -C "$root" hash-object "$compose_file")"
    printf 'compose file changed in the checkout: %s\n' "$(git -C "$root" status --short -- "$compose_file" | wc -l)"
    for service in nats buckets listener; do
      cid=$(compose ps -a -q "$service" 2>/dev/null | head -n 1)
      [ -n "$cid" ] || { printf '%s: no container\n' "$service"; continue; }
      image=$(docker inspect -f '{{.Config.Image}}' "$cid")
      iid=$(docker inspect -f '{{.Image}}' "$cid")
      printf '%s: image %s, image id %s, repo digests %s\n' "$service" "$image" "$iid" \
        "$(docker image inspect -f '{{join .RepoDigests " "}}' "$iid" 2>/dev/null)"
    done
    if grep -q '^ENVOY_IMAGE_TAG=candidate-' "$state/compose/.env" && [ -s "$state/compose/envoy-candidate.txt" ]; then
      sed 's/^/listener build: /' "$state/compose/envoy-candidate.txt"
    fi
  } >"$state/compose/images.txt"
  stop() {
    compose stop --timeout 40 >>"$log" 2>&1 || true
    exit 0
  }
  trap stop TERM INT
  echo "single-node-env: compose ready: NATS, buckets and the listener of $(compose_project); images in $state/compose/images.txt"
  compose logs -f --no-color >>"$log" 2>&1 &
  wait $!
  ;;
status)
  id=$(container_id)
  if [ -n "$id" ] && docker inspect "$id" >/dev/null 2>&1; then
    echo "PostgreSQL container $id: $(docker inspect -f '{{.State.Status}} pid {{.State.Pid}}' "$id")"
  else
    echo "PostgreSQL not running"
  fi
  tmux_bin=$(compiled tmux "${LEGION_TMUX_PATH:-}" /usr/bin/tmux || true)
  while IFS= read -r sock; do
    [ -n "$sock" ] || continue
    echo "tmux server $("$tmux_bin" -S "$sock" display-message -p '#{pid}' 2>/dev/null || echo '(not answering)') at $sock"
  done < <(tmux_servers)
  if [ -s "$state/compose/.env" ]; then
    compose ps --format '{{.Service}} {{.State}} {{.Health}}' 2>/dev/null | sed 's/^/compose: /'
  fi
  ;;
*) usage ;;
esac
