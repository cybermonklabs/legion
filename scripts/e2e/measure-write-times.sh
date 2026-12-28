#!/usr/bin/env bash
# Times the writes that this tree's triggers and keys reach, in turns with main, on production's counts and the Job's
# PostgreSQL. It runs small first, which also shows that the check of the paused key fill can fail, and in full only if
# that measured every write. A broken bound of the small run does not stop it.
# usage: measure-write-times.sh [events|api [all [<family> [<part>/<parts>]]]]
# Without "all" it measures the writes that the check names, with "all" every GitHub event or every write route. The routes
# take several jobs: a family is one of issues, artifacts, asks, comments, messages, projects, agents, me and other.
# measure-write-times.sh compile builds the API part of both trees and measures nothing. measure-write-times.sh small sends
# every event and every write route a few times on small databases, and ends there: it shows that each can be measured.
# WRITE_TIMES_ROLE names the role that a request has to run as: dispatch_app (the default), with the policies on, or
# dispatch_open, with them off. A run whose requests have another role fails.
# The script starts no write after WRITE_TIMES_SECONDS, by default 10200, builds included. The last write and the report can
# take up to half an hour more, so the job needs a limit of 12,600 seconds. The small one ends after 9,600 at the latest.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
parts=${1:-events api} only_small=
[ "$parts" != small ] || { parts="events api"; only_small=1; set -- "$parts"; }
export WRITE_TIMES_LIST=${2:-${WRITE_TIMES_LIST:-}} WRITE_TIMES_FAMILY=${3:-${WRITE_TIMES_FAMILY:-}}${4:+ $4}
export WRITE_TIMES_PACKAGES=${parts// /;}
base=53ab665b07f374d5a33b1f8710e45983bddced9c
pack=$root/.measure/write-times
receipts=${LEGION_E2E_CASE_RECEIPTS:-/dev/null}
work=$(mktemp -d "$TMPDIR/write-times.XXXXXX")
main=$work/main
trap 'git -C "$root" worktree remove --force "$main" 2>/dev/null; rm -rf "$work"' EXIT

version=$(psql "$DATABASE_URL" -Atc 'select version()') || exit 1
echo "SERVER $version"
case $version in "PostgreSQL 18.7 "*) echo version >>"$receipts" ;; *) echo "this is not PostgreSQL 18.7"; exit 1 ;; esac
psql "$DATABASE_URL" -At -F= -c "select name, current_setting(name) from pg_settings where name in ('fsync','full_page_writes','synchronous_commit','shared_buffers','autovacuum','max_connections') order by 1" | paste -sd' ' | sed 's/^/SETTINGS /'
git -C "$root" fetch -q --depth 1 origin "$base" && git -C "$root" worktree add -q --detach "$main" "$base" || exit 1
echo "OURS $(git -C "$root" rev-parse HEAD) MAIN $base CPUS $(nproc)"
export GOFLAGS=${GOFLAGS:--p=8} GOMEMLIMIT=${GOMEMLIMIT:-12GiB} WRITE_TIMES_MAIN=$main WRITE_TIMES_OURS=$root

# build <side> <tree> <events or api> <package>: the package's tests with the files of the pack laid over them. The route
# tour of the API gets its projects from the pack, and main also gets this tree's drives of the write routes.
build() {
  local directory=$2/packages/envoy/internal/dispatch/$4 name=$1-$3 extra=
  sed "s/^package PACKAGE\$/package $4/" "$pack/protocol.go.txt" >"$work/$name-protocol.go"
  cp "$pack/$3.go.txt" "$work/$name.go"
  if [ "$3" = api ]; then
    cp "$pack/routes.go.txt" "$work/$name-routes.go"
    python3 "$pack/fixtures.py" "$directory/routes_v2_tour_fixtures_test.go" "$work/$name-fixtures.go" || return 1
    extra=$(printf ',"%s":"%s","%s":"%s"' "$directory/write_times_routes_test.go" "$work/$name-routes.go" "$directory/routes_v2_tour_fixtures_test.go" "$work/$name-fixtures.go")
    if [ "$1" = main ]; then
      cp "$pack/drives-main.go.txt" "$work/$name-drives.go"
      extra+=$(printf ',"%s":"%s"' "$directory/write_times_drives_test.go" "$work/$name-drives.go")
    fi
  fi
  printf '{"Replace":{"%s":"%s","%s":"%s"%s}}\n' "$directory/write_times_test.go" "$work/$name.go" "$directory/write_times_protocol_test.go" "$work/$name-protocol.go" "$extra" >"$work/$name.json"
  go -C "$2/packages/envoy" test -c -vet=off -overlay "$work/$name.json" -o "$work/$name.test" "./internal/dispatch/$4/" || { echo "FAILED the build of $name"; return 1; }
  echo "BUILT $name after ${SECONDS}s"
}
if [ "$parts" = compile ]; then
  build ours "$root" api api && echo ours >>"$receipts"
  build main "$main" api api && echo main >>"$receipts"
  exit
fi
go -C "$root/packages/envoy" build -o "$work/dispatch-ours" ./cmd/dispatch && go -C "$main/packages/envoy" build -o "$work/dispatch-main" ./cmd/dispatch || exit 1
# The seed and the check of the paused fill are in the event tests, so both parts build them.
build ours "$root" events delivery && build main "$main" events delivery || exit 1
case " $parts " in *" api "*) build ours "$root" api api && build main "$main" api api || exit 1 ;; esac

if [ -n "$only_small" ]; then
  # The list "all" holds the writes that the check does not name. Each part runs, whatever the other finds.
  named=0 others=0
  WRITE_TIMES_LIST= python3 "$pack/drive.py" "$work" 2 2 1 4500 || named=1
  WRITE_TIMES_LIST=all python3 "$pack/drive.py" "$work" 2 2 1 4500 || others=1
  [ "$named" = 1 ] || echo named >>"$receipts"
  [ "$others" = 1 ] || echo others >>"$receipts"
  exit $((named | others))
fi
python3 "$pack/drive.py" "$work" 2 22 2 3600
small=$?
[ "$small" = 0 ] || [ -n "${WRITE_TIMES_GO_ON:-}" ] || { echo "the small run did not measure every write, so the full one does not start"; exit 1; }
echo small >>"$receipts"
python3 "$pack/drive.py" "$work" 100 300 20 "$((${WRITE_TIMES_SECONDS:-10200} - SECONDS))"
