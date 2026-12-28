#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

old='{"schema_version":{"versions":[1,2]},"daemon_boot":[{"project":"PROOF"}],"claims":[{"token":"a","state":"ready"},{"token":"b","state":"suspended"}]}'
booted='{"schema_version":{"versions":[1,2,3]},"daemon_boot":[{"project":"PROOF"},{"project":"PROOF"}],"claims":[{"token":"a","state":"ready"},{"token":"b","state":"queued"}]}'
expect 'a store holding every version holds' "$(judge_schema_versions "$old" "$booted" '[1,2,3]')" true
expect 'a store missing a repair version fails' "$(judge_schema_versions "$old" "$old" '[1,2,3]')" false
expect 'no migration file read decides nothing' "$(judge_schema_versions "$old" "$booted" '[]')" null
expect 'a new boot row holds' "$(judge_new_boot "$old" "$booted")" true
expect 'no new boot row fails' "$(judge_new_boot "$old" "$old")" false
expect 'every claim still present holds' "$(judge_claims_present "$old" "$booted")" true
expect 'a claim gone after the boot fails' "$(judge_claims_present "$old" '{"claims":[{"token":"a","state":"ready"}]}')" false
expect 'a store that held no claim decides nothing' "$(judge_claims_present '{"claims":[]}' "$booted")" null
expect 'no failed claim holds' "$(judge_none_failed "$booted")" true
expect 'a failed claim fails' "$(judge_none_failed '{"claims":[{"token":"a","state":"failed"}]}')" false
expect 'the instrument control holds when both judges fail on the unbooted copy' "$(judge_instrument_control false false true)" true
expect 'the instrument control decides nothing when schema-versions holds on the unbooted copy of a repair that adds a version' \
  "$(judge_instrument_control true false true)" null
expect 'the instrument control holds on new-boot-row alone when the repair adds no version' "$(judge_instrument_control true false false)" true
expect 'the instrument control decides nothing when new-boot-row holds on the unbooted copy' "$(judge_instrument_control false true true)" null

expect 'an unchanged version set and fingerprint hold' "$(judge_schema_unchanged '[1,2]' '[1,2]' "$fp" "$fp")" true
expect 'the same count with another member fails' "$(judge_schema_unchanged '[1,2]' '[1,3]' "$fp" "$fp")" false
expect 'a changed fingerprint fails' "$(judge_schema_unchanged '[1,2]' '[1,2]' "$fp" '{"md5":"b","counts":{"column":3}}')" false
expect 'nothing read before decides nothing' "$(judge_schema_unchanged '[]' '[]' "$fp" "$fp")" null

census_finding='migration 0 condition another project'"'"'s daemon holds its hold key on this database rows 1 projects OTHER'
refused_json() { jq -cn --arg finding "$1" '{level: "ERROR", msg: "legion daemon: the upgrade precheck stopped the boot before any schema change", status: "refused", findings: [$finding]}'; }
evidence=$scratch/evidence
mkdir -p "$evidence/logs"
printf '{"msg":"legion daemon starting"}\n%s\n' "$(refused_json "$stop_finding")" >"$evidence/logs/refused.log"
printf '{"msg":"legion start: open config: no such file"}\n' >"$evidence/logs/crashed.log"
refused_json "$census_finding" >"$evidence/logs/census.log"
refused_json "${census_finding}S" >"$evidence/logs/census-others.log"
printf 'panic: assignment to entry in nil map (OTHER)\n' >"$evidence/logs/panicked.log"
jq -cn --arg finding "$census_finding" '{level: "WARN", msg: "legion daemon: the upgrade precheck reports", status: "ok", findings: [$finding]}' >"$evidence/logs/mentioned.log"
printf 'legion start: refused: %s\n' "$stop_finding" >"$evidence/logs/plain.log"
refused_json 'migration 20261225235259 condition claim.suspended.operator rows 1 issues PROOF-11' >"$evidence/logs/prefix.log"
refused_json 'migration 20261225235259 condition claim.suspended.project_release rows 1 issues PROOF-1' >"$evidence/logs/release.log"
refused_json 'migration 20261225235259 condition claim.suspended.controller rows 2 issues PROOF-11 PROOF-1' >"$evidence/logs/two.log"
refused_json 'migration 20261225235303 condition claim.retired.start_outlived rows 1 issues PROOF-4' >"$evidence/logs/outlived.log"
expect 'a refusal names the stop class and the issue' "$(refusal_line refused PROOF-1 "$stop_class")" "$stop_line"
expect 'a refusal names the issue among the keys given' "$([ -n "$(refusal_line refused 'PROOF-7 PROOF-1' "$stop_class")" ] && echo named || echo none)" named
expect 'a class that only begins the condition names no stop' "$(refusal_line refused PROOF-1 'claim\.retired')" ''
expect 'a crash log names no stop' "$(refusal_line crashed PROOF-1 "$stop_class")" ''
expect 'a refusal of another class names no stop' "$(refusal_line census PROOF-1 "$stop_class")" ''
expect 'a plain line that only mentions the stop is no refusal' "$(refusal_line plain PROOF-1 "$stop_class")" ''
expect 'an issue key inside a longer key is not that issue' "$(refusal_line prefix PROOF-1 "$deliberate_class")" ''
expect 'a project release refusal is no refusal of a deliberate stop' "$(refusal_line release PROOF-1 "$deliberate_class")" ''
expect 'the workflow judges the suspended owner with the deliberate class' "$(workflow_refusal_class suspended)" "$deliberate_class"
expect 'the issue is a whole token among several' "$([ -n "$(refusal_line two PROOF-1 "$deliberate_class")" ] && echo named || echo none)" named
expect 'an outlived start refusal names the start class and its issue' "$([ -n "$(refusal_line outlived PROOF-4 "$outlived_class")" ] && echo named || echo none)" named
expect 'an outlived start refusal is no refusal of the stop mark of another issue' "$(refusal_line outlived PROOF-1 "$outlived_class")" ''
census_reason=$(refusal_line census OTHER "$census_class")
panic_reason=$(refusal_line panicked OTHER "$census_class")
expect 'a census refusal names another project and OTHER' "$([ -n "$census_reason" ] && echo named || echo none)" named
expect 'a census refusal of a project only beginning with OTHER names no OTHER' "$(refusal_line census-others OTHER "$census_class")" ''
expect 'a panic that mentions OTHER names no census refusal' "$panic_reason" ''
expect 'a report that is no refusal but mentions OTHER names no census refusal' "$(refusal_line mentioned OTHER "$census_class")" ''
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
expect 'refusal-names-stop holds on a named refusal' "$(judge_refusal_names "$stop_line" exited)" true
expect 'refusal-names-stop fails on an exit that names nothing' "$(judge_refusal_names '' exited)" false
expect 'refusal-names-stop decides nothing on a boot that did not exit' "$(judge_refusal_names '' timeout)" null

expect 'the census check holds on a census refusal' \
  "$(judge_expected_arm refuse "$(arm_of "$(judge_boot_outcome exited 1 true "$census_reason")" null true)" true)" true
expect 'the census check fails on a panic once the uncontested copy served' \
  "$(judge_expected_arm refuse "$(arm_of "$(judge_boot_outcome exited 2 true "$panic_reason")" null true)" true)" false
expect 'the census check decides nothing on a panic when the uncontested copy did not serve' \
  "$(judge_expected_arm refuse "$(arm_of "$(judge_boot_outcome exited 2 true "$panic_reason")" null false)" false)" null

census_report='{"status":"refused","findings":[{"migration":0,"projects":["OTHER"]}]}'
expect 'a refused precheck naming OTHER at exit 2 holds' \
  "$(judge_precheck_refuses 2 "$(precheck_report "$census_report")" "$census_report" OTHER)" true
expect 'a refused precheck that names no OTHER fails' \
  "$(judge_precheck_refuses 2 "$(precheck_report '{"status":"refused","findings":[{"projects":["OTHERS"]}]}')" '{"status":"refused","findings":[{"projects":["OTHERS"]}]}' OTHER)" false
expect 'a refused precheck that names OTHER only outside its findings fails' \
  "$(judge_precheck_refuses 2 "$(precheck_report '{"status":"refused","project":"OTHER","findings":[{"projects":["PROOF"]}]}')" '{"status":"refused","project":"OTHER","findings":[{"projects":["PROOF"]}]}' OTHER)" false
expect 'a clean precheck at exit 0 fails' \
  "$(judge_precheck_refuses 0 "$(precheck_report '{"status":"clean","findings":[]}')" '{"status":"clean","findings":[]}' OTHER)" false
expect 'a precheck output that is no report decides nothing' \
  "$(judge_precheck_refuses 2 "$(precheck_report 'Usage: legion store precheck [flags]')" 'Usage: legion store precheck [flags]' OTHER)" null

judges_wrong
