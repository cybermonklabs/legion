#!/usr/bin/env bash
# remote-case.sh <case> [scaled]: one case of markcheck, TestMarksV<case> (Mail2b for
# TestMarksVMail2b, StorageRepair for TestMarksVStorageRepair), as its record run, or
# with "scaled" as its scaled run (the markcheck_scaled tag), in a legion-remote-test --sh job at the
# repository root, as the job's non-root user. No Bazel target runs the cases, and the --sh launcher
# starts no PostgreSQL at a ref without .github/ci-images.yaml, so for a case that starts a listener
# this script builds //bazel/postgres:server's inputs with the ref's pinned bazelisk, starts that
# server through bazel/postgres/pg_server.sh, as a Bazel test's postgres service does, and gives the
# case LEGION_TEST_PG_DSN, from which cmd/listener's tests make their isolated databases.
set -euo pipefail

usage() {
  echo "usage: packages/envoy/internal/fanout/markcheck/remote-case.sh <case> [scaled]" >&2
  exit 2
}
(($# == 1 || $# == 2)) || usage
case=$1
[[ $case =~ ^[A-Z][A-Za-z0-9]*$ ]] || usage
tags=natslive
# The record settings' longest case waits past twice ENVOY_NOTIFICATIONS' age of 11 minutes; a scaled
# run takes a quarter of each setting.
bound=90m
if (($# == 2)); then
  [[ $2 == scaled ]] || usage
  tags=natslive,markcheck_scaled
  bound=30m
fi
# The cases whose rig starts a listener (Rig.StartListener).
listener_cases=" Mail8 Owner12 Production1 Production2 "

cd "$(dirname "${BASH_SOURCE[0]}")/../../../../.."
work=$(mktemp -d)
server=""
stop() {
  if [[ -n $server ]]; then
    # A fast shutdown: SIGTERM's smart one would wait for every client of the case's listener.
    kill -INT "$server" 2>/dev/null || true
    wait "$server" 2>/dev/null || true
  fi
  rm -rf -- "$work"
}
trap stop EXIT

# rlocation answers the runfiles path of the one file target $1 builds.
rlocation() {
  local file
  file=$("$bazel" cquery --output=files "$1" 2>/dev/null)
  case $file in
    external/*) echo "${file#external/}" ;;
    *) echo "_main/$file" ;;
  esac
}

if [[ $listener_cases == *" $case "* ]]; then
  bazel=$work/bazelisk
  scripts/fetch-ci-tool.sh bazelisk "$bazel"
  "$bazel" build //bazel/postgres:server //bazel/postgres:pg_server
  runfiles=$("$bazel" info bazel-bin)/bazel/postgres/pg_server.runfiles
  postgres=$(rlocation //bazel/postgres:bin_postgres)
  locale_ctype=$(rlocation //bazel/postgres:locale_ctype)
  isready=$(rlocation //bazel/postgres:bin_pg_isready)
  for file in "$postgres" "$locale_ctype" "$isready"; do
    [[ -e $runfiles/$file ]] || { echo "remote-case.sh: $runfiles holds no $file" >&2; exit 1; }
  done
  port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
  PORT=$port POSTGRES=$postgres LOCALE_CTYPE=$locale_ctype TEST_TMPDIR=$work RUNFILES_DIR=$runfiles \
    bazel/postgres/pg_server.sh 2>"$work/postgres.log" &
  server=$!
  deadline=$((SECONDS + 60))
  until RUNFILES_DIR=$runfiles bazel/postgres/pg_ready.sh "$port" "$isready" >/dev/null 2>&1; do
    if ! kill -0 "$server" 2>/dev/null || ((SECONDS >= deadline)); then
      echo "remote-case.sh: PostgreSQL on port $port was not ready within 60 s; its log:" >&2
      cat -- "$work/postgres.log" >&2
      exit 1
    fi
    sleep 0.5
  done
  export LEGION_TEST_PG_DSN="postgres://postgres:ci@127.0.0.1:$port/postgres?sslmode=disable"
  echo "remote-case.sh: PostgreSQL ready on port $port (pg_server.sh, pid $server)" >&2
fi

cd packages/envoy
go test -tags "$tags" -p 1 -parallel 1 -count=1 -v -timeout "$bound" -run "^TestMarksV${case}\$" ./internal/fanout/markcheck
