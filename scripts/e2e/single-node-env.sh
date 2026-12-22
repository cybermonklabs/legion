#!/usr/bin/env bash
# The environment the single-node live proofs run in on one machine: a private PostgreSQL, the
# compiled tools the daemon's tmux runtime runs, the Oh My Pi `.omp-pin` names, and directories of
# the run's own for TMPDIR, the Go build cache and the daemon's private tmux servers. Each proof
# then runs on the daemon's rig (packages/daemon/internal/daemon/RIG.md), which starts its own
# nats-server, Envoy listener, scratch Dispatch and daemon inside it; nothing here is shared with
# production or staging.
#
#   bash scripts/e2e/single-node-env.sh up STATE_DIR       # starts it and writes STATE_DIR/env.sh
#   . STATE_DIR/env.sh                                       # the exports a proof's script reads
#   bash scripts/e2e/single-node-env.sh down STATE_DIR     # stops what up started, by pid
#   bash scripts/e2e/single-node-env.sh status STATE_DIR   # what runs, by pid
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
usage() { echo "usage: single-node-env.sh up|down|status STATE_DIR" >&2; exit 2; }
fail() { echo "single-node-env: $*" >&2; exit 1; }
[ "$#" -eq 2 ] || usage
action=$1
state=$2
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

container_id() { [ -s "$pg/container" ] && head -n 1 "$pg/container" || true; }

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

  {
    printf '# Written by scripts/e2e/single-node-env.sh up %s at %s.\n' "$state" "$(date -u +%FT%TZ)"
    printf 'export SINGLE_NODE_STATE=%q\n' "$state"
    printf 'export LEGION_TEST_PG_DSN=%q\n' "postgres://postgres:pw@127.0.0.1:$port/postgres?sslmode=disable"
    printf 'export LEGION_OMP_PATH=%q\n' "$omp"
    [ -z "$nats" ] || printf 'export LEGION_E2E_NATS_BIN=%q\n' "$nats"
    printf 'export LEGION_TMUX_PATH=%q LEGION_GIT_PATH=%q LEGION_JJ_PATH=%q LEGION_GH_PATH=%q\n' "$tmux" "$git" "$jj" "$gh"
    printf 'export TMPDIR=%q GOCACHE=%q\n' "$state/tmp" "$state/go-build"
    printf 'export SINGLE_NODE_TMUX_TMPDIR=%q\n' "$state/t"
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
  exit "$status"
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
  ;;
*) usage ;;
esac
