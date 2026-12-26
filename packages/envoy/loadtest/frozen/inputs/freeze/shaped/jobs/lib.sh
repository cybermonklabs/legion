#!/usr/bin/env bash
# INFRA-7290's count Job library (INFRA-6776's lib.sh, carried), sourced at the top of each
# check's script (make-run.sh concatenates them): Postgres 18 with pgvector and pg_textsearch on
# loopback with CI's settings, the head ($SOURCE) and the base ($BASE, the head's merge base with
# main) checked out, the servers built. Every line a reader acts on starts with the check's prefix
# ($P-).
set -uo pipefail
export GOPATH=/work/go GOCACHE=/work/go-cache GOMODCACHE=/work/go/pkg/mod GOFLAGS=-modcacherw GOTOOLCHAIN=auto
export TMPDIR=/work/tmp
mkdir -p "$TMPDIR"
: "${P:?P names the line prefix of the check}"
BASE=${BASE:-b53a7a8dc62853ee41df9f9dcbaef6381964a919}
export PGBIN=/usr/lib/postgresql/18/bin
export PATH="$PGBIN:$PATH"
say() { echo "$P-$*"; }
fail() { echo "$P-FAILED $*"; exit 1; }

# The run script's sha256 ties the record to the archive's version whose make-run.sh wrote it.
say "JOB pod=${POD_NAME:-?} node=${NODE_NAME:-?} source=${SOURCE:-} base=$BASE run.sh=$(sha256sum /work/run.sh 2> /dev/null | cut -c1-64) nproc=$(nproc) cpu.max=$(cat /sys/fs/cgroup/cpu.max 2> /dev/null) cpu='$(grep -m1 'model name' /proc/cpuinfo | cut -d: -f2- | sed 's/^ *//')'"

start_postgres() {
  "$PGBIN/initdb" -D /work/pg -U postgres --auth=trust -E UTF8 --locale-provider=icu --icu-locale=en-US --locale=C.UTF-8 --no-sync > /work/initdb.log 2>&1 || { cat /work/initdb.log; fail initdb; }
  # CI's settings (.github/scripts/postgres-service-settings.sh at the head: pg_textsearch preloaded,
  # which main's migration 20261208053027 creates, with compress_segments off), and
  # pg_stat_statements for the traces. PG_START_OPTS is exported so cold.sh starts Postgres again
  # on the same options.
  export PG_START_OPTS="-p 5432 -k /work -c listen_addresses=127.0.0.1 -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c max_connections=1071 -c max_prepared_transactions=10 -c shared_preload_libraries=pg_textsearch,pg_stat_statements${PG_PRELOAD_EXTRA:-} -c pg_textsearch.compress_segments=off -c dynamic_shared_memory_type=mmap ${PG_EXTRA_OPTS:-}"
  "$PGBIN/pg_ctl" -D /work/pg -l /work/pg.log -w -t 120 -o "$PG_START_OPTS" start > /dev/null \
    || { cat /work/pg.log; fail postgres; }
  say "POSTGRES $(psql -X -tA -h 127.0.0.1 -U postgres -c 'select version()') preload=$(psql -X -tA -h 127.0.0.1 -U postgres -c 'show shared_preload_libraries')"
  export DISPATCH_TEST_DATABASE_URL="postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable"
  export BROKER_TEST_DATABASE_URL="$DISPATCH_TEST_DATABASE_URL"
}

# checkout <dir> <commit> [overlay]: the public repository at commit (a full id) in dir, with the
# overlay's files over it.
checkout() {
  [[ $2 =~ ^[0-9a-f]{40}$ ]] || fail "checkout: '$2' is no full commit id"
  git init -q "$1" && git -C "$1" fetch -q --depth 1 https://github.com/cybermonklabs/legion "$2" && git -C "$1" checkout -q FETCH_HEAD \
    || fail "clone $2"
  if [ -n "${3:-}" ]; then base64 -d <<< "$3" | tar -C "$1" -xzf - || fail overlay; fi
  say "TREE $1 $(git -C "$1" rev-parse HEAD) $(git -C "$1" add -A && git -C "$1" write-tree)"
}

# A control's worktree is the head's checkout itself, changed for the control's build or test and
# taken back after it: go's build cache keys a package by its directory, so a copy of the tree
# elsewhere would compile every package of the module again. checkout staged the head's tree (its
# overlay included), so what differs from the index is the control's change alone.

# head_diff <name>: the control's change of the head, each changed line and each new file's lines
# printed.
head_diff() {
  local added f
  added=$(git -C /work/head ls-files --others --exclude-standard)
  say "WORKTREE $1 $(git -C /work/head diff --stat | tail -1)${added:+ new: $(paste -sd' ' <<< "$added")}"
  git -C /work/head diff -U0 | grep -E '^[+-][^+-]' | cut -c1-240 | sed "s/^/$P-WORKTREE $1 | /"
  for f in $added; do cut -c1-240 "/work/head/$f" | sed "s/^/$P-WORKTREE $1 | +/"; done
}

# head_restore: the head's checkout as checkout left it.
head_restore() {
  git -C /work/head checkout -q -- . && git -C /work/head clean -fdq || fail "take a control's change back from the head"
  git -C /work/head diff --quiet && [ -z "$(git -C /work/head ls-files --others --exclude-standard)" ] \
    || fail "the head differs from its checkout after a control"
}

# build_server <dir> <out>: that tree's Dispatch server.
build_server() {
  (cd "$1/packages/envoy" && go build -o "$2" ./cmd/dispatch) > "$2.build.log" 2>&1 || { tail -n 40 "$2.build.log"; fail "build $1"; }
  say "BUILT $2 from $1 sha256=$(sha256sum "$2" | cut -c1-64)"
}

# run_go <name> <dir> <pattern> <packages...>: the named cases with -v from the tree's
# packages/envoy; each verdict line printed as $P-<name>, the whole log kept in /work.
run_go() {
  local name=$1 dir=$2 pattern=$3
  shift 3
  local started=$SECONDS
  (cd "$dir/packages/envoy" && go test "$@" -run "$pattern" -count=1 -v -timeout 60m) > "/work/$name.log" 2>&1
  local status=$?
  grep -E '^\s*--- (PASS|FAIL|SKIP)|^(ok |FAIL|panic)' "/work/$name.log" | cut -c1-600 | sed "s/^/$P-$name /"
  echo "$P-$name status=$status seconds=$((SECONDS - started))"
  # Keep the first run's full diagnostic on failure; never rerun a red case just to print it.
  if [ "$status" -ne 0 ]; then
    sed "s/^/$P-$name-why /" "/work/$name.log"
  fi
  return $status
}
