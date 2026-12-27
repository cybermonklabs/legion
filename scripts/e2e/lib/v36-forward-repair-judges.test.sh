#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=../v36-forward-repair.sh
. "$lib/../v36-forward-repair.sh"
set +e
scratch=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/v36-judges.XXXXXX")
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

refusal='legion claims retry: the daemon answered 409 Conflict: retry refused: the claim is suspended (a suspended agent is resumed, not retried)'
expect 'an answer of exit 0 is an accepted request' "$(answer_of 0 'x starting - 2 411')" accepted
expect 'a 409 answer is a refusal' "$(answer_of 1 "$refusal")" refused
expect 'a transport failure is no answer' "$(answer_of 1 'legion claims retry: dial tcp 127.0.0.1:1: connect: connection refused')" failed
expect 'a 500 answer is no refusal' "$(answer_of 1 'legion claims list: the daemon answered 500 Internal Server Error')" failed
expect 'a 401 answer is no refusal' "$(answer_of 1 'legion claims retry: the daemon answered 401 Unauthorized: bad bearer')" failed
expect 'exit 7 with no text is no answer' "$(answer_of 7 '')" failed

before='{"token":"t","generation":1,"session":"s1","suspended_by":"operator","locator":null,"state":"suspended"}'
unchanged='{"token":"t","state":"suspended","generation":1,"session":"s1","suspended_by":"operator","locator":null}'
migrated='{"token":"t","state":"queued","generation":1,"session":"s1","suspended_by":null,"locator":null}'
restarted='{"token":"t","state":"ready","generation":2,"session":"s1","suspended_by":null,"locator":{"tmux":{}}}'
expect 'a stop kept with its source holds' "$(judge_kept "$before" "$unchanged" '[]' true)" true
expect 'the R20 loss (queued, source dropped) is no kept stop' "$(judge_kept "$before" "$migrated" '[]' false)" false
expect 'a restarted claim is no kept stop' "$(judge_kept "$before" "$restarted" '[{"pid":9}]' false)" false
expect 'a worker registered for an unchanged row is no kept stop' "$(judge_kept "$before" "$unchanged" '[{"pid":9}]' true)" false
expect 'no row read back decides nothing' "$(judge_kept "$before" null '[]' true)" null
expect 'a source not read decides nothing' "$(judge_kept "$before" "$unchanged" '[]' null)" null
expect 'a state that only contains a running state is no running state' \
  "$(judge_kept "$before" '{"state":"read","locator":null,"generation":1,"session":"s1"}' '[]' true)" true
expect 'the running state ready is no kept stop' \
  "$(judge_kept "$before" '{"state":"ready","locator":null,"generation":1,"session":"s1"}' '[]' true)" false

retired='{"token":"t","generation":1,"session":"s1","suspended_by":null,"locator":null,"state":"retired"}'
expect 'a retired claim whose stop is gone names its stop record, not an empty source' \
  "$(hold_story "$retired" "$restarted" '[{"sessionId":"s1"}]' false none | grep -c 'its stop record')" 1
expect 'a suspended claim whose source is gone names that source' \
  "$(hold_story "$before" "$migrated" '[]' false none)" 'its source operator is gone'

expect 'a served repair that keeps the workflow stop holds' \
  "$(judge_workflow_restart '{"bootState":"served","suspended":{"keptAtBoot":true}}' suspended)" true
expect 'a served repair that restarts the workflow stop fails' \
  "$(judge_workflow_restart '{"bootState":"served","stopped":{"keptAtBoot":false}}' stopped)" false
expect 'a served repair not read while serving decides nothing' \
  "$(judge_workflow_restart '{"bootState":"served","stopped":{"keptAtBoot":null}}' stopped)" null
expect 'a refusal before any schema change with the stop kept holds' \
  "$(judge_workflow_restart '{"bootState":"exited","bootExit":1,"schemaUnchanged":true,"uncontestedServes":true,"stopped":{"refusalLine":"refused: claim.retired.start_outlived PROOF-2","stopKept":true}}' stopped)" true
expect 'an exit that names no stop decides nothing' \
  "$(judge_workflow_restart '{"bootState":"exited","bootExit":1,"schemaUnchanged":true,"uncontestedServes":true,"stopped":{"refusalLine":null,"stopKept":true}}' stopped)" null
expect 'an exit after a schema change decides nothing' \
  "$(judge_workflow_restart '{"bootState":"exited","bootExit":1,"schemaUnchanged":false,"uncontestedServes":true,"stopped":{"refusalLine":"x","stopKept":true}}' stopped)" null
expect 'a repair never booted decides nothing' "$(judge_workflow_restart null stopped)" null

expect 'a refused request on a kept claim of a serving daemon holds' "$(judge_under_request refused true true)" true
expect 'a request that never reached the daemon decides nothing' "$(judge_under_request failed true true)" null
expect 'an accepted request fails' "$(judge_under_request accepted true true)" false
expect 'a refusal by a daemon gone afterwards decides nothing' "$(judge_under_request refused true false)" null
expect 'a refusal while the claim moved fails' "$(judge_under_request refused false true)" false
expect 'no answer while the claim moved fails' "$(judge_under_request failed false true)" false

expect 'a refused deliver with nothing owed holds' "$(judge_no_new_work refused 0 true)" true
expect 'a deliver that never reached the daemon decides nothing' "$(judge_no_new_work "$(answer_of 7 '')" 0 true)" null
expect 'an accepted deliver fails' "$(judge_no_new_work accepted 0 true)" false
expect 'an owed task fails whatever the answer' "$(judge_no_new_work failed 1 true)" false
expect 'a refusal by a daemon gone afterwards decides nothing' "$(judge_no_new_work refused 0 false)" null
expect 'an owed count that is no number decides nothing' "$(judge_no_new_work refused x true)" null

live='[{"token":"t1","session":"s1"}]'
after='{"claims":[{"token":"t1","session":"s1"}]}'
expect 'a live claim resumed in its session holds' \
  "$(judge_live_sessions "$live" "$after" '[{"claimToken":"t1","sessionId":"s1","resumed":true}]')" true
expect 'a live claim no worker registered for decides nothing' "$(judge_live_sessions "$live" "$after" '[]')" null
expect 'a worker in another session fails' \
  "$(judge_live_sessions "$live" "$after" '[{"claimToken":"t1","sessionId":"s2","resumed":true}]')" false
expect 'a fresh worker that did not resume fails' \
  "$(judge_live_sessions "$live" "$after" '[{"claimToken":"t1","sessionId":"s1","resumed":false}]')" false
expect 'no live claim decides nothing' "$(judge_live_sessions '[]' "$after" '[]')" null

old='{"schema_version":{"versions":[1,2]},"daemon_boot":[{"project":"PROOF"}]}'
booted='{"schema_version":{"versions":[1,2,3]},"daemon_boot":[{"project":"PROOF"},{"project":"PROOF"}]}'
expect 'a store holding every version holds' "$(judge_schema_versions "$old" "$booted" '[1,2,3]')" true
expect 'a store missing a repair version fails' "$(judge_schema_versions "$old" "$old" '[1,2,3]')" false
expect 'no migration file read decides nothing' "$(judge_schema_versions "$old" "$booted" '[]')" null
expect 'a new boot row holds' "$(judge_new_boot "$old" "$booted")" true
expect 'no new boot row fails' "$(judge_new_boot "$old" "$old")" false

fp='{"md5":"a","counts":{"column":3}}'
expect 'an unchanged version set and fingerprint hold' "$(judge_schema_unchanged '[1,2]' '[1,2]' "$fp" "$fp")" true
expect 'the same count with another member fails' "$(judge_schema_unchanged '[1,2]' '[1,3]' "$fp" "$fp")" false
expect 'a changed fingerprint fails' "$(judge_schema_unchanged '[1,2]' '[1,2]' "$fp" '{"md5":"b","counts":{"column":3}}')" false
expect 'nothing read before decides nothing' "$(judge_schema_unchanged '[]' '[]' "$fp" "$fp")" null

stop_finding='migration 20261225235303 condition claim.retired.stop_marked rows 1 issues PROOF-1'
census_finding='migration 0 condition another project'"'"'s daemon holds its hold key on this database rows 1 projects OTHER'
refused_json() { jq -cn --arg finding "$1" '{level: "ERROR", msg: "legion daemon: the upgrade precheck stopped the boot before any schema change", status: "refused", findings: [$finding]}'; }
stop_line="legion daemon: the upgrade precheck stopped the boot before any schema change: $stop_finding"
evidence=$scratch/evidence
mkdir -p "$evidence/logs"
printf '{"msg":"legion daemon starting"}\n%s\n' "$(refused_json "$stop_finding")" >"$evidence/logs/refused.log"
printf '{"msg":"legion start: open config: no such file"}\n' >"$evidence/logs/crashed.log"
refused_json "$census_finding" >"$evidence/logs/census.log"
printf 'panic: assignment to entry in nil map (OTHER)\n' >"$evidence/logs/panicked.log"
jq -cn --arg finding "$census_finding" '{level: "WARN", msg: "legion daemon: the upgrade precheck reports", status: "ok", findings: [$finding]}' >"$evidence/logs/mentioned.log"
printf 'legion start: refused: %s\n' "$stop_finding" >"$evidence/logs/plain.log"
expect 'a refusal names the stop class and the issue' "$(refusal_line refused PROOF-1 'claim\.retired|retired')" "$stop_line"
expect 'a crash log names no stop' "$(refusal_line crashed PROOF-1 'claim\.retired|retired')" ''
expect 'a refusal of another class names no stop' "$(refusal_line census PROOF-1 'claim\.retired|retired')" ''
expect 'a plain line that only mentions the stop is no refusal' "$(refusal_line plain PROOF-1 'claim\.retired|retired')" ''
census_reason=$(refusal_line census OTHER 'another project|writer_census')
panic_reason=$(refusal_line panicked OTHER 'another project|writer_census')
expect 'a census refusal names another project and OTHER' "$([ -n "$census_reason" ] && echo named || echo none)" named
expect 'a panic that mentions OTHER names no census refusal' "$panic_reason" ''
expect 'a report that is no refusal but mentions OTHER names no census refusal' "$(refusal_line mentioned OTHER 'another project|writer_census')" ''
expect 'an unreadable log is no "named nothing"' "$( (rig_failure_file=$scratch/rig-failure; refusal_line missing PROOF-1 retired) >/dev/null 2>&1 && echo read || echo refused)" refused

expect 'a refused boot: exit 1, no schema change, the stop named' "$(judge_boot_outcome exited 1 true "$stop_line")" refused
expect 'an exit naming nothing is no refusal' "$(judge_boot_outcome exited 1 true '')" exited-before-any-schema-change-naming-nothing
expect 'an exit after migrating is no refusal' "$(judge_boot_outcome exited 1 false "$stop_line")" exited-after-a-schema-change
expect 'an exit 0 without serving is no refusal' "$(judge_boot_outcome exited 0 true "$stop_line")" exited-without-serving
expect 'a served boot is served' "$(judge_boot_outcome served '' false '')" served
expect 'a boot that neither served nor exited decides nothing' "$(judge_boot_outcome timeout '' true '')" undecided
expect 'boot-refused holds on a refusal' "$(judge_boot_refused refused)" true
expect 'boot-refused fails on an exit naming nothing' "$(judge_boot_refused exited-before-any-schema-change-naming-nothing)" false
expect 'boot-refused fails on a served boot' "$(judge_boot_refused served)" false
expect 'boot-refused decides nothing when undecided' "$(judge_boot_refused undecided)" null

expect 'a refusal counts when the copy of clean served' "$(arm_of refused null true)" refuse
expect 'a refusal is undecided when the copy of clean did not serve' "$(arm_of refused null false)" undecided
expect 'a served boot that kept every stop converts' "$(arm_of served true '')" convert
expect 'a served boot that lost a stop is the loss' "$(arm_of served false '')" loss
expect 'a served boot with no stop judged is undecided' "$(arm_of served null '')" undecided
for e in refuse convert loss; do
  for a in refuse convert loss; do
    want=false
    [ "$e" != "$a" ] || want=true
    expect "expecting $e, observing $a" "$(judge_expected_arm "$e" "$a" true)" "$want"
  done
  expect "expecting $e, an undecided arm decides nothing" "$(judge_expected_arm "$e" undecided true)" null
  expect "expecting $e, an exit naming nothing fails once clean served" \
    "$(judge_expected_arm "$e" exited-before-any-schema-change-naming-nothing true)" false
  expect "expecting $e, an exit naming nothing decides nothing when clean did not serve" \
    "$(judge_expected_arm "$e" exited-before-any-schema-change-naming-nothing false)" null
done
expect 'the census check holds on a census refusal' \
  "$(judge_expected_arm refuse "$(arm_of "$(judge_boot_outcome exited 1 true "$census_reason")" null true)" true)" true
expect 'the census check fails on a panic once the uncontested copy served' \
  "$(judge_expected_arm refuse "$(arm_of "$(judge_boot_outcome exited 2 true "$panic_reason")" null true)" true)" false
expect 'the census check decides nothing on a panic when the uncontested copy did not serve' \
  "$(judge_expected_arm refuse "$(arm_of "$(judge_boot_outcome exited 2 true "$panic_reason")" null false)" false)" null
expect 'never-serves holds on a refusal when the uncontested copy served' "$(judge_never_serves true no)" true
expect 'never-serves decides nothing when the uncontested copy did not serve' "$(judge_never_serves false no)" null
expect 'never-serves fails on a served boot' "$(judge_never_serves true served)" false
expect 'exits-non-zero fails on a daemon still running' "$(judge_exits_non_zero true running)" false
expect 'exits-non-zero fails on exit 0' "$(judge_exits_non_zero true 0)" false

expect 'a refused precheck report with a finding, exit 2, expects a refusal' \
  "$(judge_precheck 2 "$(precheck_report '{"status":"refused","findings":["x"]}')")" refuse
expect 'a clean precheck report, exit 0, expects a conversion' \
  "$(judge_precheck 0 "$(precheck_report '{"status":"clean","findings":[]}')")" convert
expect 'a usage error, exit 2, decides no expectation' "$(judge_precheck 2 "$(precheck_report 'Usage: legion store precheck [flags]')")" undecided
expect 'no output, exit 2, decides no expectation' "$(judge_precheck 2 "$(precheck_report '')")" undecided
expect 'a refused report with no finding decides no expectation' \
  "$(judge_precheck 2 "$(precheck_report '{"status":"refused","findings":[]}')")" undecided

tok=legion-other-other-1-architect
expect 'a claims list naming the token holds' "$(judge_claims_list 0 "{\"claims\":[{\"token\":\"$tok\"}]}" "$tok")" true
expect 'an error text holding the token fails' "$(judge_claims_list 0 "the daemon could not read $tok" "$tok")" false
expect 'a non-zero exit fails' "$(judge_claims_list 1 "{\"claims\":[{\"token\":\"$tok\"}]}" "$tok")" false
expect 'a list without the token fails' "$(judge_claims_list 0 '{"claims":[{"token":"other"}]}' "$tok")" false

sql() { return 1; }
expect 'a failed read of the source decides nothing' "$(source_kept db t operator)" null
expect 'a failed read of the stop decides nothing' "$(stop_kept db t)" null
source_store() {
  sql() {
    case $2 in
      *information_schema.columns*) echo "$store_column" ;;
      *suspended_by*) echo "$store_by" ;;
      *to_regclass*) echo "$store_holds_table" ;;
      *release_stopped*) echo "$store_release_stopped" ;;
      *"'class' = '"[a-z]*) echo "$store_class_rows" ;;
      *count*) echo "$store_any_rows" ;;
    esac
  }
}
source_store
store_column=t store_by=operator store_holds_table=f store_release_stopped=f store_class_rows=0 store_any_rows=0
expect 'a source still read as operator is kept' "$(source_kept db t operator)" true
store_by=daemon
expect 'a source rewritten to daemon is gone' "$(source_kept db t operator)" false
store_column=f store_by='' store_holds_table=t store_class_rows=1 store_any_rows=1
expect 'a dropped column with a hold of the same class keeps the stop' "$(source_kept db t controller)" true
store_class_rows=0
expect 'a dropped column with a hold of another class decides nothing' "$(source_kept db t controller)" null
store_any_rows=0 store_holds_table=f
expect 'an operator stop with no column and no hold is gone' "$(source_kept db t operator)" false
store_release_stopped=t
expect 'a project release stop converted to release_stopped is kept' "$(source_kept db t project_release)" true
store_release_stopped=f
expect 'a project release stop with no form the driver reads decides nothing' "$(source_kept db t project_release)" null
expect 'a released stop with no form the driver reads decides nothing' "$(source_kept db t released)" null
unset -f sql
expect 'a quote in SQL text is doubled' "$(sql_text "a'b")" "a''b"

claims_json() {
  printf '%s\n' '[{"token":"a","state":"suspended","suspended_by":"operator"},{"token":"b","state":"suspended","suspended_by":"controller"},
    {"token":"c","state":"suspended","suspended_by":"project_release"},{"token":"d","state":"suspended","suspended_by":"released"},
    {"token":"e","state":"suspended","suspended_by":"exit"},{"token":"f","state":"suspended","suspended_by":"daemon"},
    {"token":"g","state":"suspended","suspended_by":"oper"},{"token":"h","state":"ready","suspended_by":"operator"}]'
}
expect 'operator and controller are the deliberate stops' "$(stopped_claims db | jq -r '[.[].token] | join(",")')" a,b
expect 'project_release, released, exit, daemon and an unknown source are not' "$(automatic_claims db | jq -r '[.[].token] | join(",")')" c,d,e,f,g
expect 'false and then undecided stays false' "$(all_held "$(all_held true false)" null)" false
expect 'undecided and then true stays undecided' "$(all_held "$(all_held true null)" true)" null
expect 'every stop kept is kept' "$(all_held true true)" true
unset -f claims_json

checks_file=$scratch/checks.jsonl
case_work=$scratch/case
mkdir -p "$case_work"
: >"$checks_file"
work=$scratch/work
mkdir -p "$work"
: >"$work/calibration.jsonl"
expect 'with no stop window used, the window reads as an observation' \
  "$( (unset window; window_basis) >/dev/null 2>&1 && jq -r 'select(.key == "window") | .value' "$case_work/observed.jsonl")" 'no stop window was used: no judged store served'
expect 'a stop window with no launch measured decides nothing' "$( (window=30; window_basis) >/dev/null 2>&1 && jq -c '[.check, .holds]' "$checks_file")" '["window-measured",null]'
: >"$checks_file"
judged_store_checks s '{"expects":null,"how":"precheck exited 1"}' refuse refused >/dev/null 2>&1
expect 'a store no expectation decides adds an UNKNOWN check' "$(jq -c '[.check, .holds]' "$checks_file")" '["expectation s",null]'

repo=$scratch/repo
migrations=packages/daemon/internal/store/migrations
mkdir -p "$repo/$migrations"
git -C "$repo" init -q
git -C "$repo" -c user.name=test -c user.email=test@example.invalid commit -q --allow-empty -m before
touch "$repo/$migrations/20261225235258_idle_release_removed.up.sql" "$repo/$migrations/20261225235259_suspension_removed.up.sql" \
  "$repo/$migrations/20261225235301_claim_suspension_removed.up.sql" "$repo/$migrations/20261225235303_stop_rule_marks_removed.up.sql" \
  "$repo/$migrations/20261225235306_claims_release_stopped.up.sql" "$repo/$migrations/20261226063429_other.up.sql"
git -C "$repo" add -A
git -C "$repo" -c user.name=test -c user.email=test@example.invalid commit -q -m lossy
lossy_commit=$(git -C "$repo" rev-parse HEAD)
plain_commit=$(git -C "$repo" rev-parse HEAD~1)
expect 'a tree with the released migrations names the four that lose a stop' "$(root=$repo repair_commit=$lossy_commit lossy_migrations | paste -sd ' ')" \
  '20261225235258_idle_release_removed.up.sql 20261225235259_suspension_removed.up.sql 20261225235301_claim_suspension_removed.up.sql 20261225235303_stop_rule_marks_removed.up.sql'
expect 'a tree without them names none' "$(root=$repo repair_commit=$plain_commit lossy_migrations | paste -sd ' ')" ''

work=$scratch/recorded-run
mkdir -p "$work/recorded" "$scratch/fx-third-party" "$scratch/fx-empty"
printf 'not the recorded bytes\n' >"$scratch/fx-third-party/c.dump"
jq -n '{cases: [{case: "c", file: "c.dump", sha256: "0000", project: "PROOF", producers: [{commit: "abc"}]}]}' >"$scratch/fx-third-party/manifest.json"
fixture_dirs=("$scratch/fx-third-party" "$scratch/fx-empty")
old_commit=abc
: >"$checks_file"
recorded_loaded=''
load_recorded
verify_recorded 0
verify_recorded 1
expect 'a manifest with no read-back says nothing of its suspended claims' "$(sed -n 1p "$work/recorded/list.jsonl" | jq -c .manifest_suspended)" null
expect 'a dump whose SHA-256 differs is UNKNOWN' "$(jq -r .status "$work/recorded/0.json")" UNKNOWN
expect 'a directory with no manifest is UNKNOWN' "$(jq -r .status "$work/recorded/1.json")" UNKNOWN
recorded_checks >/dev/null 2>&1
expect 'each unusable entry adds an UNKNOWN check' "$(jq -s '[.[] | select(.holds == null)] | length' "$checks_file")" 2

usage_status=0
usage_said=$(bash "$lib/../v36-forward-repair.sh" --contract not-a-pair-s3cr3t 2>&1) || usage_status=$?
expect 'a malformed flag is a usage error' "$usage_status" 2
expect 'a usage error does not repeat the value it was given' "$([[ $usage_said == *s3cr3t* ]] && echo repeated || echo withheld)" withheld

printf '%s wrong\n' "$wrong"
[ "$wrong" = 0 ]
