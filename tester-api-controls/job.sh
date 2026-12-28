#!/usr/bin/env bash
# Plants each API fault alone at HEAD^1 and runs the one test that must catch it. Never for merge.
set -uo pipefail
say() { printf 'TESTER-JOB %s %s\n' "$(date -u +%FT%TZ)" "$*"; }
F=${1:?head}; root=$PWD; K=$(mktemp -d); O=/work/pkgs; mkdir -p "$O"
cp -a "$(dirname "$0")/." "$K/"
[ "$(git rev-parse 'HEAD^1')" = "$F" ] || { say "SETUP: parent $(git rev-parse 'HEAD^1')"; exit 3; }
[ -n "${DISPATCH_TEST_DATABASE_URL:-}" ] || { say "SETUP: no database"; exit 3; }
git checkout -q --detach "$F" && [ -z "$(git status --porcelain)" ] || { say "SETUP: not clean at $F"; exit 3; }
say "at $(git rev-parse HEAD)"
rc=0; declare -A clean
run() { # NAME TEST DIR
  (cd packages/envoy && go test -c -o "/tmp/$1.test" "./${3#packages/envoy/}") > "$O/$1.build.log" 2>&1 || { say "BUILD FAILED $1"; tail -5 "$O/$1.build.log"; return 90; }
  (cd "$3" && "/tmp/$1.test" -test.count=1 -test.v -test.timeout 15m -test.run "^$2\$") > "$O/$1.log" 2>&1; local c=$?; rm -f "/tmp/$1.test"; return $c
}
while read -r name test dir; do
  key="$dir $test"
  if [ -z "${clean[$key]:-}" ]; then
    run "unchanged-$test" "$test" "$dir"; c=$?; p=$(grep -c "^--- PASS: $test " "$O/unchanged-$test.log"); clean[$key]="$c/$p"
    say "UNCHANGED $test exit=$c pass=$p"; [ "$c" = 0 ] && [ "$p" = 1 ] || rc=1
  fi
  git apply --check "$K/$name.patch" && git apply "$K/$name.patch" || { say "NOT APPLIED $name"; rc=1; continue; }
  run "$name" "$test" "$dir"; c=$?
  if [ "$c" != 90 ] && [ "$c" != 0 ] && grep -q "^--- FAIL: $test " "$O/$name.log"; then say "CAUGHT $name by $test exit=$c"; else say "NOT CAUGHT $name by $test exit=$c"; rc=1; fi
  grep -E '_test\.go:[0-9]+: ' "$O/$name.log" | cut -c1-330 | head -4
  git checkout -q -- . && [ -z "$(git status --porcelain)" ] || { say "SETUP: not restored after $name"; exit 3; }
done < "$K/list"
say "END rc=$rc"; exit $rc
