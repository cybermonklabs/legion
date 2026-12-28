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

mkdir -p "$scratch/driver/cases" "$scratch/rig/cases" "$scratch/go" "$scratch/cited" "$scratch/fixtures"
dleg='{"kind":"driver","target":"preserve","owner":"slice 3"}'
rleg='{"kind":"rig","target":"clean","owner":"slice 1"}'
gleg='{"kind":"go","target":"./internal/store TestA","package":"./internal/store","test":"TestA","owner":"slice 5"}'
cleg='{"kind":"cited","target":"v34-physical-inverse","owner":"the shared run","what":"the worker resumes once"}'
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

out=$(cited_leg "$cleg" '')
expect 'a cited leg nobody cited is UNKNOWN' "$(field .verdict "$out")" UNKNOWN
expect 'an uncited leg says what it would hold' "$(field .firstFailingLine "$out")" 'not cited: the worker resumes once'
cited=$scratch/cited/v34-physical-inverse.json
jq -n '{verdict: "PASS", reason: "worker resumed once", commit: "abc", evidence: ["a/b.json"]}' >"$cited"
out=$(cited_leg "$cleg" "$cited" true)
expect 'a cited PASS on the same daemon tree is a passing leg' "$(field .verdict "$out")" PASS
expect 'a cited leg keeps the evidence it names' "$(field '.evidence | length' "$out")" 2
expect 'a cited leg records the commit it ran on' "$(field .ranOn "$out")" abc
out=$(cited_leg "$cleg" "$cited" false)
expect 'a cited PASS on another daemon tree is UNKNOWN' "$(field .verdict "$out")" UNKNOWN
expect 'a cited run on another tree says what it read there' "$(field '.reason | test("there it read PASS")' "$out")" true
out=$(cited_leg "$cleg" "$cited" false 1111 2222)
expect 'a cited run on another tree names both daemon trees' \
  "$(field .reason "$out")" 'cited, not counted: it ran on abc, whose packages/daemon tree 1111 is not the repair commit'"'"'s 2222 (there it read PASS)'
expect 'a cited PASS whose trees were not compared is UNKNOWN' "$(field .verdict "$(cited_leg "$cleg" "$cited" unknown)")" UNKNOWN
jq -n '{verdict: "FAIL", reason: "two resumes", commit: "abc", evidence: ["a/b.json"], firstFailingLine: "resumed twice"}' >"$cited"
out=$(cited_leg "$cleg" "$cited" true)
expect 'a cited FAIL on the same daemon tree is a failing leg' "$(field .verdict "$out")" FAIL
expect 'a cited FAIL names its first failing line' "$(field .firstFailingLine "$out")" 'resumed twice'
jq -n '{verdict: "PASS", reason: "r", commit: "abc", evidence: []}' >"$cited"
expect 'a cited PASS with no evidence path is UNKNOWN' "$(field .verdict "$(cited_leg "$cleg" "$cited" true)")" UNKNOWN
jq -n '{verdict: "PASS", reason: "r", evidence: ["e"]}' >"$cited"
expect 'a cited PASS that names no commit is UNKNOWN' "$(field .verdict "$(cited_leg "$cleg" "$cited" true)")" UNKNOWN
jq -n '{verdict: "pass", commit: "abc", evidence: ["e"]}' >"$cited"
expect 'a cited verdict word that is not PASS or FAIL is UNKNOWN' "$(field .verdict "$(cited_leg "$cleg" "$cited" true)")" UNKNOWN
printf 'not json' >"$cited"
expect 'a cited file that does not parse is UNKNOWN' "$(field .verdict "$(cited_leg "$cleg" "$cited" true)")" UNKNOWN

repo=$scratch/repo
git init -q "$repo"
mkdir -p "$repo/packages/daemon" "$repo/scripts"
printf 'a\n' >"$repo/packages/daemon/f"
git -C "$repo" add -A
git -C "$repo" -c user.name=t -c user.email=t@example.invalid commit -q -m one
printf 'b\n' >"$repo/scripts/s"
git -C "$repo" add -A
git -C "$repo" -c user.name=t -c user.email=t@example.invalid commit -q -m two
printf 'c\n' >"$repo/packages/daemon/f"
git -C "$repo" add -A
git -C "$repo" -c user.name=t -c user.email=t@example.invalid commit -q -m three
saved_root=$root
root=$repo
expect 'a commit that changed only scripts has the same daemon tree' "$(same_daemon_tree HEAD~2 HEAD~1)" true
expect 'a commit that changed the daemon has another daemon tree' "$(same_daemon_tree HEAD~1 HEAD)" false
expect 'a commit that does not resolve leaves the trees uncompared' "$(same_daemon_tree '' HEAD 2>/dev/null)" unknown
expect 'a commit names its daemon tree' "$(daemon_tree HEAD)" "$(git -C "$repo" rev-parse HEAD:packages/daemon)"
expect 'no commit names no daemon tree' "$(daemon_tree '')" ''
root=$saved_root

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
  "$(case_table | jq -r '.legs[].kind' | sort -u | grep -cvxE 'driver|rig|go|cited|none')" 0
expect 'every driver leg names a case of the driver' \
  "$(case_table | jq -r '.legs[] | select(.kind == "driver") | .target' | grep -cvxE "$(IFS='|'; echo "${driver_cases[*]}")")" 0
expect 'every leg names an owner' "$(case_table | jq -s '[.[].legs[] | select((.owner // "") == "")] | length')" 0

printf '%d wrong\n' "$wrong"
[ "$wrong" = 0 ]
