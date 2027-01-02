#!/usr/bin/env bash
set -euo pipefail
usage() { echo "usage: upgrade-and-back.sh <file of rows> <commit of the build that wrote them> <commit of the way-back build> [--controls]" >&2; exit 2; }
[ $# -ge 3 ] && [ $# -le 4 ] && [ -f "$1" ] && [[ $2 =~ ^[0-9a-f]{40}$ ]] && [[ $3 =~ ^[0-9a-f]{40}$ ]] && [[ ${4:---controls} = --controls ]] || usage
rows=$(realpath "$1") origin=$2 way_back=$3 controls=${4:-}
root=$(cd "$(dirname "$0")/../.." && pwd)
: "${DISPATCH_TEST_DATABASE_URL:=${LEGION_TEST_PG_DSN:?names the PostgreSQL server}}"
export DISPATCH_TEST_DATABASE_URL DISPATCH_TEST_LAZY_TEMPLATES=1 DISPATCH_RECORDED_ROWS=$rows
out=${WAY_BACK_OUT:-$(mktemp -d "${TMPDIR:-/tmp}/way-back.XXXXXXXX")}; mkdir -p "$out"
say() { printf '== %s %s\n' "$(date -u +%T)" "$*"; }
for commit in "$origin" "$way_back"; do
  dir=$out/build-$commit
  [ ! -f "$dir/COMMIT" ] || continue
  say "the build of $commit"
  cache=(); [ ! -x /work/bin/rt-npm-cache ] || cache=(/work/bin/rt-npm-cache)
  ${cache[@]+"${cache[@]}"} bash "$root/packages/envoy/scripts/build-dispatch-build.sh" --commit "$commit" --out "$dir" > "$out/build-$commit.log" 2>&1 || { tail -30 "$out/build-$commit.log"; exit 1; }
  [ "$(cat "$dir/COMMIT")" = "$commit" ]
done
export DISPATCH_RECORDED_BUILD=$out/build-$origin DISPATCH_PREVIOUS_BUILD=$out/build-$way_back
say "the test and the new build"
cd "$root/packages/envoy"
mapfile -t stamp < <(bash scripts/nats-server-stamp.sh)
[ -f "$out/dispatch.test" ] || go test -c "${stamp[@]}" -tags testhooks,twobuild,upkeepbuild -o "$out/dispatch.test" ./cmd/dispatch
run() {
  local control=$1 code=0
  (cd cmd/dispatch && WAY_BACK_CONTROL=$control "$out/dispatch.test" -test.v -test.timeout 20m -test.run '^TestABuildWithANewBaselineGoesOverRecordedRowsAndBack$') > "$out/${way_back:0:8}-${control:-pass}.log" 2>&1 || code=$?
  return "$code"
}
say "rows of $origin, way back to $way_back"
run '' || { grep -vE '^(time=|\{)' "$out/${way_back:0:8}-pass.log" | tail -60 | cut -c1-600; echo "FAIL upgrade-and-back"; exit 1; }
grep -q '^--- PASS: TestABuildWithANewBaselineGoesOverRecordedRowsAndBack' "$out/${way_back:0:8}-pass.log" || { echo "FAIL the test did not run"; exit 1; }
grep -E 'STEP [123]b?:|ROWS:' "$out/${way_back:0:8}-pass.log" | sed 's/^ *[a-z_]*_test.go:[0-9]*: //' | cut -c1-900
[ -z "$controls" ] || for control in text row schema; do
  say "control: $control"
  if run "$control"; then echo "FAIL the control $control passes"; exit 1; fi
  grep -q '^--- FAIL: TestABuildWithANewBaselineGoesOverRecordedRowsAndBack' "$out/${way_back:0:8}-$control.log" || { tail -20 "$out/${way_back:0:8}-$control.log"; echo "FAIL the control $control did not reach the test"; exit 1; }
  grep -hoE '(STEP [12]:.{0,60}|migrate: .{0,300}|title.{0,160}does not exist)' "$out/${way_back:0:8}-$control.log" | sort -u | head -8 | cut -c1-330
  echo "ok control $control fails"
done
if [ -n "$controls" ]; then
  refuse() {
    say "control: $1"
    if DISPATCH_RECORDED_ROWS=$2 run "$1"; then echo "FAIL the control $1 passes"; exit 1; fi
    grep -o 'the rows are not those of a database of.*' "$out/${way_back:0:8}-$1.log" | cut -c1-330 || { tail -20 "$out/${way_back:0:8}-$1.log"; echo "FAIL the control $1 did not reach the comparison"; exit 1; }
    echo "ok control $1 fails"
  }
  { cat "$rows"; printf '20261230000001\t20261230000001_made_up.up.sql\t%064d\t%064d\n' 0 0; } > "$out/one-more.tsv"
  grep -v '_init.up.sql' "$rows" > "$out/one-less.tsv"
  refuse one-more "$out/one-more.tsv"; refuse one-less "$out/one-less.tsv"
fi
echo "PASS upgrade-and-back: $(git -C "$root" rev-parse HEAD) over rows of $origin, way back to $way_back"
