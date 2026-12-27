#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=../v36-acceptance.sh
. "$lib/../v36-acceptance.sh"
set +e
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/v36-acceptance-verdicts.XXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
wrong=0

expect() {
  if [ "$2" = "$3" ]; then
    printf 'ok    %s\n' "$1"
  else
    printf 'WRONG %s: got %s, want %s\n' "$1" "$2" "$3"
    wrong=$((wrong + 1))
  fi
}
field() { jq -r "$1" <<<"$2"; }

mkdir -p "$scratch/driver/cases" "$scratch/rig/cases" "$scratch/go" "$scratch/shared" "$scratch/fixtures"
dleg='{"kind":"driver","target":"preserve","owner":"slice 3"}'
rleg='{"kind":"rig","target":"clean","owner":"slice 1"}'
gleg='{"kind":"go","target":"./internal/store TestA","package":"./internal/store","test":"TestA","owner":"slice 5"}'
sleg='{"kind":"shared","target":"rollback-old","owner":"slice 6"}'
nleg='{"kind":"none","target":"not run","owner":"slice 6","why":"no case"}'

jq -n '{case: "preserve", verdict: "PASS", reason: "9 checks hold", rigFailure: null, checks: [{check: "a", holds: true, detail: "x"}]}' >"$scratch/driver/cases/preserve.json"
out=$(driver_leg "$dleg" "$scratch/driver" "$scratch/driver.log" 1)
expect 'a driver receipt that passes is a passing leg' "$(field .verdict "$out")" PASS
expect 'a passing driver leg names no failing line' "$(field .firstFailingLine "$out")" null

jq -n '{case: "preserve", verdict: "FAIL", reason: "the published loss", rigFailure: null, checks: [{check: "a", holds: null, detail: "u"}, {check: "kept", holds: false, detail: "restarted"}]}' >"$scratch/driver/cases/preserve.json"
out=$(driver_leg "$dleg" "$scratch/driver" "$scratch/driver.log" 1)
expect 'a driver receipt that fails is a failing leg' "$(field .verdict "$out")" FAIL
expect 'a failing driver leg names its first false check, not an unknown one' "$(field .firstFailingLine "$out")" 'kept: restarted'

jq -n '{case: "preserve", verdict: "UNKNOWN", reason: "no check ran", rigFailure: "pg did not start", checks: []}' >"$scratch/driver/cases/preserve.json"
out=$(driver_leg "$dleg" "$scratch/driver" "$scratch/driver.log" 1)
expect 'a driver receipt that is UNKNOWN stays UNKNOWN' "$(field .verdict "$out")" UNKNOWN
expect 'an UNKNOWN driver leg names its rig failure' "$(field .firstFailingLine "$out")" 'pg did not start'

jq -n '{case: "preserve", verdict: "PASSED", checks: []}' >"$scratch/driver/cases/preserve.json"
expect 'a driver verdict word that is not PASS or FAIL is UNKNOWN' "$(field .verdict "$(driver_leg "$dleg" "$scratch/driver" "$scratch/driver.log" 0)")" UNKNOWN

rm "$scratch/driver/cases/preserve.json"
out=$(driver_leg "$dleg" "$scratch/driver" "$scratch/driver.log" 0)
expect 'a driver that wrote no receipt is UNKNOWN even when it exited 0' "$(field .verdict "$out")" UNKNOWN
expect 'a missing receipt names the exit' "$(field .reason "$out")" 'the driver wrote no receipt for this case: it exited 0'
expect 'a driver that never ran is UNKNOWN' "$(field .verdict "$(driver_leg "$dleg" "$scratch/driver" "$scratch/driver.log" not-run)")" UNKNOWN
printf 'not json' >"$scratch/driver/cases/preserve.json"
expect 'a driver receipt that does not parse is UNKNOWN' "$(field .verdict "$(driver_leg "$dleg" "$scratch/driver" "$scratch/driver.log" 0)")" UNKNOWN

jq -n '{case: "clean", verdict: "PASS", checks: [{status: "pass", what: "exit 0"}]}' >"$scratch/rig/cases/clean.json"
expect 'a rig receipt that passes is a passing leg' "$(field .verdict "$(rig_leg "$rleg" "$scratch/rig" "$scratch/rig.log" 0)")" PASS
jq -n '{case: "clean", verdict: "FAIL", checks: [{status: "unknown", what: "u"}, {status: "fail", what: "exit 0", detail: "exit 2"}]}' >"$scratch/rig/cases/clean.json"
out=$(rig_leg "$rleg" "$scratch/rig" "$scratch/rig.log" 1)
expect 'a rig receipt that fails is a failing leg' "$(field .verdict "$out")" FAIL
expect 'a failing rig leg names its first failed check' "$(field .firstFailingLine "$out")" 'exit 0: exit 2'
rm "$scratch/rig/cases/clean.json"
expect 'a rig that wrote no receipt is UNKNOWN' "$(field .verdict "$(rig_leg "$rleg" "$scratch/rig" "$scratch/rig.log" 0)")" UNKNOWN

fleg='{"kind":"rig","target":"fixture-*","owner":"slice 1"}'
expect 'the fixture leg with no fixtures directory is UNKNOWN' "$(field .verdict "$(fixture_legs "$fleg" "$scratch/rig" "$scratch/rig.log" 0 '')")" UNKNOWN
expect 'the fixture leg with an empty fixtures directory is UNKNOWN' "$(field .verdict "$(fixture_legs "$fleg" "$scratch/rig" "$scratch/rig.log" 0 "$scratch/fixtures")")" UNKNOWN
: >"$scratch/fixtures/a.dump"
: >"$scratch/fixtures/b.dump"
jq -n '{case: "fixture-a", verdict: "PASS", checks: [{status: "pass", what: "x"}]}' >"$scratch/rig/cases/fixture-a.json"
out=$(fixture_legs "$fleg" "$scratch/rig" "$scratch/rig.log" 0 "$scratch/fixtures" | jq -sc .)
expect 'each dump is one leg' "$(field 'length' "$out")" 2
expect 'a dump the rig wrote no receipt for is UNKNOWN' "$(field '[.[] | select(.target == "fixture-b") | .verdict] | first' "$out")" UNKNOWN

printf '%s\n' '{"Action":"run","Test":"TestA"}' '{"Action":"output","Test":"TestA","Output":"    a_test.go:12: boom\n"}' \
  '{"Action":"fail","Test":"TestA","Elapsed":1.5}' >"$scratch/go/events.json"
out=$(go_leg "$gleg" "$scratch/go/events.json" "$scratch/go/log")
expect 'a failed Go test is a failing leg' "$(field .verdict "$out")" FAIL
expect 'a failed Go test names its first file line' "$(field .firstFailingLine "$out")" 'a_test.go:12: boom'
printf '%s\n' '{"Action":"run","Test":"TestA"}' '{"Action":"run","Test":"TestA/sub"}' '{"Action":"fail","Test":"TestA/sub"}' \
  '{"Action":"pass","Test":"TestA","Elapsed":2}' >"$scratch/go/events.json"
expect 'only the top-level result decides a Go leg' "$(field .verdict "$(go_leg "$gleg" "$scratch/go/events.json" "$scratch/go/log")")" PASS
printf '%s\n' '{"Action":"output","Test":"TestA","Output":"    a_test.go:9: no fixture\n"}' '{"Action":"skip","Test":"TestA"}' >"$scratch/go/events.json"
out=$(go_leg "$gleg" "$scratch/go/events.json" "$scratch/go/log")
expect 'a skipped Go test is UNKNOWN' "$(field .verdict "$out")" UNKNOWN
expect 'a skipped Go test says why' "$(field .reason "$out")" 'skipped: a_test.go:9: no fixture'
printf '%s\n' '{"Action":"pass","Test":"TestB"}' >"$scratch/go/events.json"
expect 'a Go test with no result of its own is UNKNOWN' "$(field .verdict "$(go_leg "$gleg" "$scratch/go/events.json" "$scratch/go/log")")" UNKNOWN
printf '%s\n' '{"Action":"build-output","Output":"store/x.go:3:1: syntax error\n"}' '{"Action":"fail","Package":"p"}' >"$scratch/go/events.json"
out=$(go_leg "$gleg" "$scratch/go/events.json" "$scratch/go/log")
expect 'a package that failed before the test reported is a failing leg' "$(field .verdict "$out")" FAIL
expect 'a package failure names its first line' "$(field .firstFailingLine "$out")" 'store/x.go:3:1: syntax error'
: >"$scratch/go/events.json"
expect 'a Go run with no events is UNKNOWN' "$(field .verdict "$(go_leg "$gleg" "$scratch/go/events.json" "$scratch/go/log")")" UNKNOWN

expect 'a shared case nobody cited is UNKNOWN' "$(field .verdict "$(shared_leg "$sleg" '')")" UNKNOWN
jq -n '{verdict: "PASS", reason: "worker resumed once", evidence: ["a/b.json"]}' >"$scratch/shared/rollback-old.json"
out=$(shared_leg "$sleg" "$scratch/shared/rollback-old.json")
expect 'a cited PASS is a passing leg' "$(field .verdict "$out")" PASS
expect 'a cited leg keeps the evidence it names' "$(field '.evidence | length' "$out")" 2
jq -n '{verdict: "pass"}' >"$scratch/shared/rollback-old.json"
expect 'a cited verdict word that is not PASS or FAIL is UNKNOWN' "$(field .verdict "$(shared_leg "$sleg" "$scratch/shared/rollback-old.json")")" UNKNOWN

out=$(none_leg "$nleg")
expect 'a leg nobody runs is UNKNOWN' "$(field .verdict "$out")" UNKNOWN
expect 'a leg nobody runs says why' "$(field .reason "$out")" 'no case'

row='{"case":"c","owner":"slice 6"}'
pass='{"kind":"driver","target":"a","owner":"o","verdict":"PASS","reason":"r","firstFailingLine":null,"evidence":["/ev/a.json"]}'
fail='{"kind":"go","target":"b","owner":"o5","verdict":"FAIL","reason":"boom","firstFailingLine":"b_test.go:1: x","evidence":[]}'
unk='{"kind":"none","target":"not run","owner":"o6","verdict":"UNKNOWN","reason":"no case","firstFailingLine":"not run: no case","evidence":[]}'
expect 'a case whose legs all pass passes' "$(field .verdict "$(fold_case "$row" "[$pass]" '{}' yes)")" PASS
expect 'one failing leg fails the case' "$(field .verdict "$(fold_case "$row" "[$pass,$unk,$fail]" '{}' yes)")" FAIL
expect 'a failing case names the failing leg first' "$(field .firstFailingLine "$(fold_case "$row" "[$pass,$unk,$fail]" '{}' yes)")" 'go b (owner o5): b_test.go:1: x'
expect 'one leg nobody ran keeps a passing case UNKNOWN' "$(field .verdict "$(fold_case "$row" "[$pass,$unk]" '{}' yes)")" UNKNOWN
expect 'a case with no leg is UNKNOWN' "$(field .verdict "$(fold_case "$row" '[]' '{}' yes)")" UNKNOWN
expect 'a case this run did not select is UNKNOWN even with passing legs' "$(field .verdict "$(fold_case "$row" "[$pass]" '{}' no)")" UNKNOWN
expect 'evidence paths are written under the evidence directory' "$(field '.legs[0].evidence[0]' "$(fold_case "$row" "[$pass]" '{}' yes /ev)")" a.json

expect 'every case of the table is a case of the entry' "$(case_table | jq -r .case | paste -sd ' ')" "${case_names[*]}"
expect 'every leg of the table has a kind the entry judges' \
  "$(case_table | jq -r '.legs[].kind' | sort -u | grep -cvxE 'driver|rig|go|shared|none')" 0
expect 'every driver leg names a case of the driver' \
  "$(case_table | jq -r '.legs[] | select(.kind == "driver") | .target' | grep -cvxE "$(IFS='|'; echo "${driver_cases[*]}")")" 0
expect 'every leg names an owner' "$(case_table | jq -s '[.[].legs[] | select((.owner // "") == "")] | length')" 0

printf '%d wrong\n' "$wrong"
[ "$wrong" = 0 ]
