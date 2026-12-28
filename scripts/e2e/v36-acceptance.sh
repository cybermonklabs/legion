#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
case_names=(contracts normal-start released-control preserve stopped-claim census precheck precheck-late-old-write
  already-applied old-writer interrupt downgrade-refused rollback-compat rollback-old reports old-clients plans
  snapshot-recovery)
driver_cases=(contracts normal-start released-control preserve stopped-claim census)
pinned_old=6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865
pinned_release=6f5b53e5f8139697421cbaee3fdd6047d515b40d
pinned_bare=8b17ae04bc26dd2fb7f555279bec895e78a88def
pinned_contracts=(
  2f32bb827b3b2fb5e24eedeca618163c37b103e3=396
  6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865=411
  8b17ae04bc26dd2fb7f555279bec895e78a88def=428
  16bde522c8a63ec955e8437626fe0f03c2b17141=428
)

usage() {
  cat <<'EOF'
usage: scripts/e2e/v36-acceptance.sh --repair-commit REV --compat-commit REV
         [--old-commit REV] [--release-commit REV] [--fixtures DIR] [--cite NAME=FILE]... [--lineage NAME=REV]...
         [--pg-bin DIR] [--gh PATH] [--evidence DIR] [--cases CASE,...]

Each value can come from the environment instead, as a daemon-go-job.sh script step passes no argument:
V36_ACCEPTANCE_REPAIR, V36_ACCEPTANCE_COMPAT, V36_ACCEPTANCE_OLD, V36_ACCEPTANCE_RELEASE,
V36_ACCEPTANCE_FIXTURES, V36_ACCEPTANCE_CITE and V36_ACCEPTANCE_LINEAGE (entries separated by ;),
V36_ACCEPTANCE_PG_BIN, V36_ACCEPTANCE_GH, V36_ACCEPTANCE_EVIDENCE and V36_ACCEPTANCE_CASES.

cited legs: v34-physical-inverse, v35-compat-boot, v35-downgrade-refused

cases: contracts, normal-start, released-control, preserve, stopped-claim, census, precheck,
  precheck-late-old-write, already-applied, old-writer, interrupt, downgrade-refused, rollback-compat,
  rollback-old, reports, old-clients, plans, snapshot-recovery (default: all of them)
exit: 0 when every selected case is PASS, 1 when any case is FAIL or UNKNOWN, 2 for a usage error
EOF
}
usage_error() {
  printf 'v36-acceptance: %s\n' "$1" >&2
  usage >&2
  exit 2
}
note() { printf '[%s] %s\n' "$(date -u +%H:%M:%SZ)" "$*" >&2; }
now() { date -u +%Y-%m-%dT%H:%M:%SZ; }
sha() { sha256sum "$1" | cut -d' ' -f1; }

case_table() {
  jq -cn '
    def driver($c): {kind: "driver", target: $c, owner: "slice 3"};
    def rig($c): {kind: "rig", target: $c, owner: "slice 1"};
    def go($pkg; $t; $o): {kind: "go", target: "\($pkg) \($t)", package: $pkg, test: $t, owner: $o};
    def store($t): go("./internal/store"; $t; "slice 5");
    def none($why; $o): {kind: "none", target: "not run", owner: $o, why: $why};
    def cited($name; $what): {kind: "cited", target: $name, owner: "the shared real-writer run", what: $what};
    [
      {case: "contracts", owner: "slice 3", legs: [driver("contracts")]},
      {case: "normal-start", owner: "slice 3", legs: [driver("normal-start")]},
      {case: "released-control", owner: "slice 3", legs: [driver("released-control")]},
      {case: "preserve", owner: "slice 5 (the conversion), judged by slice 3", legs: [driver("preserve")]},
      {case: "stopped-claim", owner: "slice 5 (the conversion), judged by slice 3", legs: [driver("stopped-claim")]},
      {case: "census", owner: "slices 1 and 5", legs: [driver("census"), rig("second-project"), rig("boot-late-finding")]},
      {case: "precheck", owner: "slice 1", legs: [
        rig("clean"), rig("loopback-proxy"), rig("iam-proxy"), rig("unreachable-proxy"), rig("wrong-password"),
        rig("missing-file"), rig("invocation"), rig("unknown-before-refusal"), rig("server-error-filter"),
        rig("leak-scan"), rig("fixture-*"),
        none("the obsolete-holds recovery on a real finding, with the old release serving, is run by no case"; "slice 1")]},
      {case: "precheck-late-old-write", owner: "slice 1", legs: [
        rig("boot-late-writer"),
        none("the condition-4 late hold (a joined tester and reviewer, the later run open and unreported) has no producer: the driver lists PROOF-6 among the rows no producer makes, because a joined member past its lead needs an implementer report, which the old daemon accepts only with an open pull request the GitHub fixture does not serve (lib/v36-workflow.sh:329-331)"; "slice 3")]},
      {case: "already-applied", owner: "slices 1 and 5", legs: [
        rig("already-applied"),
        none("no real-binary case boots the repair on an already-applied copy to show that it changes no ambiguous queued or live claim"; "slice 3")]},
      {case: "old-writer", owner: "slice 5", legs: [
        store("TestAWriteBesideAConversionHeldAtEachPointChangesTheDump"),
        store("TestAnOpenGatedWriteOfTheProjectHoldsTheConversionBackUntilItEnds"),
        store("TestAChangeBeforeTheConversionsLocksIsReadAgainUnderThem"),
        store("TestAnUpgradeAgainAfterTheOldDaemonWroteCapturesItsWriteAndConvertsOnce"),
        go("./internal/platform/pg"; "TestAdmitLeaderWritesIsWhatTheLeaderAdmissionTriggerAsksOfAWrite"; "slice 4"),
        none("no real-binary case holds a gated write of the unchanged old binary at the fence and releases it"; "slice 3")]},
      {case: "interrupt", owner: "slice 5", legs: [
        store("TestAConversionKilledWhileItCapturesLeavesTheStoreAsItWasAndTheNextBootConvertsItOnce"),
        store("TestAConversionKilledAfterItsLastFileLeavesTheStoreAsItWasAndTheNextBootConvertsItOnce"),
        store("TestAConversionKilledAfterItsCommitLeavesAStoreTheNextBootServesWithoutCapturingAgain"),
        store("TestALostConversionCommitReplyConvertsOnce"),
        store("TestADowngradeKilledBeforeItsCommitLeavesNothingAndRunsAgain"),
        store("TestALostDowngradeCommitReplyReversesOnce"),
        none("no real-binary case kills the repair binary at each point and then boots the old binary for a real report"; "slice 3")]},
      {case: "downgrade-refused", owner: "slice 5", legs: [
        cited("v35-downgrade-refused"; "a store the real v35.2.2 produced, converted by the repair: legion store downgrade --to 6ca8f1c4 exits 2 naming the three uncaptured lossy versions, with a logical dump, the leader epochs and the version rows unchanged"),
        store("TestTheDowngradeTo6ca8f1c4RefusesAnOpenPauseThatHoldsTheControllerAndWritesNothing"),
        store("TestEachConditionThe6ca8f1c4DaemonCannotKeepRefusesTheDowngrade"),
        store("TestAPendingAdmissionSlotReservationRefusesTheDowngradeBeforeAnyWrite"),
        store("TestAWayBackThatRaisesRefusesTheDowngradeNamingItsVersion"),
        store("TestTheDowngradeToCompatRefusesAVersionTheImageDoesNotEmbedAndWritesNothing"),
        go("./cmd/legion"; "TestStoreDowngradeRefusesAPendingAdmissionSlotReservationNamingItsVersion"; "slice 5"),
        none("no real-binary case runs legion store downgrade on a daemon-produced store with an open operator pause and compares a logical dump, the epochs and the version rows"; "slice 3")]},
      {case: "rollback-compat", owner: "slice 6", legs: [
        cited("v35-compat-boot"; "after legion store downgrade --to compat exits 0 and writes nothing, the compatibility image boots on the converted v35.2.2 store and the live worker resumes once"),
        store("TestTheCompatibilityImageEmbedsTheVersionsThisBuildEmbeds"),
        store("TestARollbackFromAConversionKilledAfterItsCommitReachesEachTarget")]},
      {case: "rollback-old", owner: "slice 6", legs: [
        cited("v34-physical-inverse"; "a store the real 6ca8f1c4 daemon wrote with a worker mid-turn, converted at boot, taken back by legion store downgrade --to 6ca8f1c4; the same old daemon boots and the original worker resumes once, with no duplicate report"),
        store("TestTheDowngradeTo6ca8f1c4RestoresEachFactForTheOldReader"),
        store("TestTheDowngradeTo6ca8f1c4LeavesTheSchemaThe6ca8f1c4DaemonReads"),
        store("TestTheDowngradePutsBackEachStandingHoldAtItsScopeAndNoConsumedOne"),
        store("TestAnUpgradeAgainAfterTheDowngradeCapturesAgain"),
        go("./internal/store"; "TestAConsumptionReplayedAfterAnUpgradeAgainConsumesNoLaterHold"; "slice 4"),
        go("./cmd/legion"; "TestStoreDowngradeTakesAConvertedStoreBack"; "slice 5")]},
      {case: "reports", owner: "slice 3", legs: [
        none("no case and no producer: a report needs a worker that calls handoff_complete, which the stand-in worker does not, and an open pull request the GitHub fixture does not serve (the driver lists PROOF-9 among the rows no producer makes, lib/v36-workflow.sh:332-334)"; "slice 3")]},
      {case: "old-clients", owner: "slice 3", legs: [
        none("no case: the unchanged old daemon reporting to the rollout'"'"'s Dispatch, and the old workers'"'"' Envoy client against the rollout'"'"'s Envoy; the workflow rig builds both services from the old commit"; "slice 3")]},
      {case: "plans", owner: "slice 3", legs: [
        none("no case judges the repair on a plan store: the driver produces two of the four PROOF-10 stores with the old daemon (unstarted work with no implementer, and a one-task plan with unmarked sections: the plans producer of lib/v36-workflow.sh, rows in driver/producers.json), and has no producer for a returned attempt or an active plan that current intake refuses (lib/v36-workflow.sh:335-340)"; "slice 3")]},
      {case: "snapshot-recovery", owner: "slice 2", legs: [
        none("slice 2 is a private snapshot recovery job that this entry cannot reach"; "slice 2")]}
    ] | .[]'
}

no_receipt() {
  jq -cn --argjson leg "$1" --arg who "$2" --arg log "$3" --arg status "$4" '
    (if ($status | test("^[0-9]+$")) then "it exited \($status)" elif $status == "not-run" then "it did not run" else $status end) as $why |
    "the \($who) wrote no receipt for this case: \($why)" as $r |
    $leg + {verdict: "UNKNOWN", reason: $r, firstFailingLine: $r, evidence: (if $status == "not-run" then [] else [$log] end)}'
}

driver_leg() {
  local leg=$1 receipts=$2 log=$3 status=$4 file
  file=$receipts/cases/$(jq -r .target <<<"$leg").json
  if [ ! -s "$file" ] || ! jq -e 'has("verdict")' "$file" >/dev/null 2>&1; then
    no_receipt "$leg" driver "$log" "$status"
    return 0
  fi
  jq -c --argjson leg "$leg" --arg file "$file" --arg log "$log" '
    (if .verdict == "PASS" or .verdict == "FAIL" then .verdict else "UNKNOWN" end) as $v |
    ([.checks[]? | select(.holds == false)] | first) as $f |
    ([.checks[]? | select(.holds == null)] | first) as $u |
    $leg + {verdict: $v, reason: (.reason // ""),
      firstFailingLine: (if $v == "PASS" then null
        elif $f != null then "\($f.check): \($f.detail)"
        elif .rigFailure != null then .rigFailure
        elif $u != null then "\($u.check): \($u.detail)"
        else (.reason // null) end),
      evidence: [$file, $log]}' "$file"
}

rig_leg() {
  local leg=$1 receipts=$2 log=$3 status=$4 target file
  target=$(jq -r .target <<<"$leg")
  file=$receipts/cases/$target.json
  if [ ! -s "$file" ] || ! jq -e 'has("verdict")' "$file" >/dev/null 2>&1; then
    no_receipt "$leg" rig "$log" "$status"
    return 0
  fi
  jq -c --argjson leg "$leg" --arg file "$file" --arg log "$log" '
    def line($c): if $c.detail then "\($c.what): \($c.detail)" else $c.what end;
    (if .verdict == "PASS" or .verdict == "FAIL" then .verdict else "UNKNOWN" end) as $v |
    ([.checks[]? | select(.status == "fail")] | first) as $f |
    ([.checks[]? | select(.status == "unknown")] | first) as $u |
    $leg + {verdict: $v,
      reason: (if $v == "PASS" then "\(.checks | length) checks pass"
        elif $f != null then "\([.checks[] | select(.status == "fail")] | length) checks fail"
        elif (.checks | length) == 0 then "no check ran"
        else "\([.checks[] | select(.status == "unknown")] | length) checks unknown" end),
      firstFailingLine: (if $v == "PASS" then null elif $f != null then line($f) elif $u != null then line($u) else "no check ran" end),
      evidence: [$file, $log]}' "$file"
}

fixture_legs() {
  local leg=$1 receipts=$2 log=$3 status=$4 fixtures=$5 dump name
  if [ -z "$fixtures" ]; then
    jq -cn --argjson leg "$leg" '$leg + {verdict: "UNKNOWN", reason: "no --fixtures directory was given, so no store an old daemon left through its own paths was read", firstFailingLine: null, evidence: []}'
    return 0
  fi
  name=''
  for dump in "$fixtures"/*.dump; do
    [ -f "$dump" ] || continue
    name=$(basename "$dump" .dump)
    rig_leg "$(jq -c --arg t "fixture-$name" '.target = $t' <<<"$leg")" "$receipts" "$log" "$status"
  done
  [ -n "$name" ] ||
    jq -cn --argjson leg "$leg" '$leg + {verdict: "UNKNOWN", reason: "the --fixtures directory holds no .dump file", firstFailingLine: null, evidence: []}'
}

go_leg() {
  local leg=$1 events=$2 log=$3
  if [ ! -s "$events" ]; then
    jq -cn --argjson leg "$leg" --arg log "$log" '$leg + {verdict: "UNKNOWN", reason: "go test wrote no event for this package", firstFailingLine: null, evidence: [$log]}'
    return 0
  fi
  jq -sc --argjson leg "$leg" --arg events "$events" --arg log "$log" '
    $leg.test as $t | . as $all |
    ([$all[] | select(type == "object" and .Test == $t and (.Action == "pass" or .Action == "fail" or .Action == "skip"))] | last) as $end |
    ([$all[] | select(type == "object" and .Action == "output" and .Test != null and (.Test == $t or (.Test | startswith($t + "/"))))
      | .Output | rtrimstr("\n")]) as $out |
    ([$all[] | select(type == "object" and .Action == "fail" and .Test == null)] | length > 0) as $pkgFailed |
    ([$all[] | select(type == "object" and (.Action == "build-output" or (.Action == "output" and .Test == null)))
      | .Output | rtrimstr("\n") | select(test("\\.go:[0-9]+|panic:|FAIL"))] | first) as $pkgLine |
    ([$out[] | select(test("_test\\.go:[0-9]+:|panic:"))] | first) as $first |
    ([$all[] | select(type == "object" and (.Test // "" | startswith($t + "/")) and (.Action == "pass" or .Action == "fail"))]
      | group_by(.Action) | map({(.[0].Action): length}) | add // {}) as $subs |
    (if $end == null then (if $pkgFailed then "FAIL" else "UNKNOWN" end)
     elif $end.Action == "pass" then "PASS" elif $end.Action == "fail" then "FAIL" else "UNKNOWN" end) as $v |
    $leg + {verdict: $v,
      reason: (if $end == null and $pkgFailed then "the package failed before this test reported a result (a build failure, a panic or the binary deadline)"
        elif $end == null then "go test reported no result for the test"
        elif $end.Action == "skip" then "skipped: \([$out[] | select(test("_test\\.go:[0-9]+:"))] | last // "no reason printed" | sub("^\\s+"; ""))"
        else "\($end.Action) in \($end.Elapsed // 0) s\(if ($subs | length) > 0 then ", subtests: \($subs.pass // 0) pass, \($subs.fail // 0) fail" else "" end)" end),
      firstFailingLine: (if $v == "PASS" then null elif $first != null then ($first | sub("^\\s+"; ""))
        elif $end == null then ($pkgLine // "no result line") else "--- \($end.Action | ascii_upcase): \($t)" end),
      evidence: [$events, $log]}' "$events" 2>/dev/null ||
    jq -cn --argjson leg "$leg" --arg log "$log" '$leg + {verdict: "UNKNOWN", reason: "the go test events do not read as JSON lines", firstFailingLine: null, evidence: [$log]}'
}

cited_leg() {
  local leg=$1 file=$2 same_tree=${3:-unknown} there=${4:-} here=${5:-}
  if [ -z "$file" ]; then
    jq -cn --argjson leg "$leg" '$leg + {verdict: "UNKNOWN", reason: "no --cite \($leg.target) names the run that executes it", firstFailingLine: "not cited: \($leg.what)", evidence: []} | del(.what)'
    return 0
  fi
  jq -c --argjson leg "$leg" --arg file "$file" --arg same "$same_tree" --arg there "$there" --arg here "$here" '
    (if .verdict == "PASS" or .verdict == "FAIL" then .verdict else "UNKNOWN" end) as $said |
    ((.evidence // []) | map(tostring) | map(select(. != ""))) as $ev |
    (if ($ev | length) == 0 then "the cited verdict names no evidence path"
     elif (.commit // "") == "" then "the cited verdict names no commit it ran on"
     elif $same == "false" then "it ran on \(.commit), whose packages/daemon tree\(if $there != "" then " \($there)" else "" end) is not the repair commit'"'"'s\(if $here != "" then " \($here)" else "" end) (there it read \($said))"
     elif $same != "true" then "the packages/daemon tree of \(.commit) could not be compared with the repair commit'"'"'s"
     else null end) as $why |
    ($leg | del(.what)) + {verdict: (if $why == null then $said else "UNKNOWN" end), ranOn: (.commit // null),
      reason: (if $why == null then "cited: \(.reason // "no reason given")" else "cited, not counted: \($why)" end),
      firstFailingLine: (if $why == null and $said == "PASS" then null elif $why != null then $why else (.firstFailingLine // .reason // null) end),
      evidence: ([$file] + $ev)}' "$file" 2>/dev/null ||
    jq -cn --argjson leg "$leg" --arg file "$file" '($leg | del(.what)) + {verdict: "UNKNOWN", reason: "the cited verdict file does not read as JSON", firstFailingLine: "the cited verdict file does not read as JSON", evidence: [$file]}'
}

same_daemon_tree() {
  local a b
  a=$(git -C "$root" rev-parse --verify --quiet "$1^{commit}:packages/daemon" 2>/dev/null) || { [ -z "$1" ] || commit_of "$1" >/dev/null 2>&1; a=$(git -C "$root" rev-parse --verify --quiet "$1^{commit}:packages/daemon" 2>/dev/null) || { echo unknown; return 0; }; }
  b=$(git -C "$root" rev-parse --verify --quiet "$2^{commit}:packages/daemon" 2>/dev/null) || { echo unknown; return 0; }
  [ "$a" = "$b" ] && echo true || echo false
}

daemon_tree() {
  [ -n "$1" ] || return 0
  git -C "$root" rev-parse --verify --quiet "$1^{commit}:packages/daemon" 2>/dev/null || true
}

none_leg() {
  jq -c '. + {verdict: "UNKNOWN", reason: .why, firstFailingLine: .why, evidence: []} | del(.why)' <<<"$1"
}

fold_case() {
  local row=$1 legs=$2 pins=$3 selected=$4 under=${5:-}
  jq -cn --argjson row "$row" --argjson legs "$legs" --argjson pins "$pins" --arg selected "$selected" --arg at "$(now)" \
    --arg under "${under:+$under/}" '
    def leg_name: if .kind == "none" then "not run" else "\(.kind) \(.target)" end;
    ($legs | map(.evidence |= map(if $under != "" then ltrimstr($under) else . end))) as $legs |
    ($legs | map(select(.verdict == "FAIL"))) as $fail |
    ($legs | map(select(.verdict != "PASS" and .verdict != "FAIL"))) as $unknown |
    (if $selected != "yes" then "UNKNOWN"
     elif ($fail | length) > 0 then "FAIL"
     elif ($unknown | length) > 0 or ($legs | length) == 0 then "UNKNOWN"
     else "PASS" end) as $v |
    {format: "v36-acceptance/1", case: $row.case, verdict: $v, owner: $row.owner,
     reason: (if $selected != "yes" then "not run: this run did not select the case"
       elif ($legs | length) == 0 then "no leg ran"
       elif $v == "FAIL" then ($fail | map("\(leg_name): \(.reason)") | join("; "))
       elif $v == "UNKNOWN" then ($unknown | map("\(leg_name): \(.reason)") | join("; "))
       else "\($legs | length) legs pass" end),
     firstFailingLine: (if $v == "PASS" then null
       elif $selected != "yes" then null
       else (($fail + $unknown) | first | if . == null then null else "\(leg_name) (owner \(.owner)): \(.firstFailingLine)" end) end),
     legs: $legs, pins: $pins, judgedAt: $at}'
}

repair_ref='' compat_ref='' old_ref='' release_ref='' fixtures='' pg_bin='' gh_bin='' evidence='' cases_arg=''
cite_args=() lineage_args=() selected=()
parse_args() {
  local name each known entry
  local -a asked
  while [ "$#" -gt 0 ]; do
    case $1 in
      -h | --help) usage; exit 0 ;;
      --repair-commit | --compat-commit | --old-commit | --release-commit | --fixtures | --cite | --lineage | --pg-bin | --gh | --evidence | --cases)
        [ "$#" -ge 2 ] && [ -n "$2" ] || usage_error "$1 needs a value" ;;
      -*) usage_error "unknown argument: $1" ;;
      *) usage_error 'the entry takes no positional argument (the value is not shown)' ;;
    esac
    case $1 in
      --repair-commit) repair_ref=$2 ;;
      --compat-commit) compat_ref=$2 ;;
      --old-commit) old_ref=$2 ;;
      --release-commit) release_ref=$2 ;;
      --fixtures) fixtures=$2 ;;
      --cite) cite_args+=("$2") ;;
      --lineage) lineage_args+=("$2") ;;
      --pg-bin) pg_bin=$2 ;;
      --gh) gh_bin=$2 ;;
      --evidence) evidence=$2 ;;
      --cases) cases_arg=$2 ;;
    esac
    shift 2
  done
  : "${repair_ref:=${V36_ACCEPTANCE_REPAIR:-}}" "${compat_ref:=${V36_ACCEPTANCE_COMPAT:-}}"
  : "${old_ref:=${V36_ACCEPTANCE_OLD:-$pinned_old}}" "${release_ref:=${V36_ACCEPTANCE_RELEASE:-$pinned_release}}"
  : "${fixtures:=${V36_ACCEPTANCE_FIXTURES:-}}" "${pg_bin:=${V36_ACCEPTANCE_PG_BIN:-/usr/lib/postgresql/18/bin}}"
  : "${gh_bin:=${V36_ACCEPTANCE_GH:-}}" "${evidence:=${V36_ACCEPTANCE_EVIDENCE:-${TMPDIR:-/tmp}/v36-acceptance-evidence}}"
  : "${cases_arg:=${V36_ACCEPTANCE_CASES:-}}"
  if [ "${#cite_args[@]}" = 0 ] && [ -n "${V36_ACCEPTANCE_CITE:-}" ]; then
    IFS=';' read -r -a cite_args <<<"$V36_ACCEPTANCE_CITE"
  fi
  if [ "${#lineage_args[@]}" = 0 ] && [ -n "${V36_ACCEPTANCE_LINEAGE:-}" ]; then
    IFS=';' read -r -a lineage_args <<<"$V36_ACCEPTANCE_LINEAGE"
  fi
  [ -n "$repair_ref" ] || usage_error '--repair-commit (or V36_ACCEPTANCE_REPAIR) is required'
  [ -n "$compat_ref" ] || usage_error '--compat-commit (or V36_ACCEPTANCE_COMPAT) is required'
  [ -z "$fixtures" ] || [ -d "$fixtures" ] || usage_error '--fixtures names no directory (the value is not shown)'
  [ -z "$fixtures" ] || fixtures=$(cd "$fixtures" && pwd)
  for entry in ${cite_args[@]+"${cite_args[@]}"}; do
    [[ $entry =~ ^(v34-physical-inverse|v35-compat-boot|v35-downgrade-refused)=.+ ]] ||
      usage_error '--cite takes v34-physical-inverse=FILE, v35-compat-boot=FILE or v35-downgrade-refused=FILE'
    [ -f "${entry#*=}" ] || usage_error "--cite ${entry%%=*} names no file (the value is not shown)"
  done
  for entry in ${lineage_args[@]+"${lineage_args[@]}"}; do
    [[ $entry =~ ^[a-z0-9-]+=[^=]+$ ]] || usage_error '--lineage takes NAME=REV, NAME in lower-case letters, digits and -'
  done
  if [ -z "$gh_bin" ]; then
    if [ -x /usr/local/libexec/gh-real ]; then gh_bin=/usr/local/libexec/gh-real; else gh_bin=$(command -v gh || true); fi
  fi
  if [ -z "$cases_arg" ]; then
    selected=("${case_names[@]}")
  else
    IFS=, read -r -a asked <<<"$cases_arg"
    for name in ${asked[@]+"${asked[@]}"}; do
      known=''
      for each in "${case_names[@]}"; do [ "$name" != "$each" ] || known=1; done
      [ -n "$known" ] || usage_error "--cases names an unknown case (cases: ${case_names[*]}; the value is not shown)"
      for each in ${selected[@]+"${selected[@]}"}; do [ "$name" != "$each" ] || usage_error "--cases names case $name twice"; done
      selected+=("$name")
    done
    [ "${#selected[@]}" -gt 0 ] || usage_error '--cases names no case'
  fi
  if [ -e "$evidence" ]; then
    [ -d "$evidence" ] || usage_error '--evidence exists and is no directory (the value is not shown)'
    [ -z "$(find "$evidence" -mindepth 1 -maxdepth 1 -print -quit)" ] || usage_error '--evidence is not empty (the value is not shown)'
  fi
}

is_selected() {
  local each
  for each in "${selected[@]}"; do [ "$each" != "$1" ] || return 0; done
  return 1
}

commit_of() {
  local ref=$1 sha
  if sha=$(git -C "$root" rev-parse --verify --quiet --end-of-options "$ref^{commit}"); then
    printf '%s\n' "$sha"
    return 0
  fi
  note "fetching $ref from origin"
  git -C "$root" fetch --quiet --no-tags origin "$ref" >>"$evidence/fetch.log" 2>&1 || return 1
  git -C "$root" rev-parse --verify --quiet --end-of-options "$ref^{commit}" ||
    git -C "$root" rev-parse --verify --quiet 'FETCH_HEAD^{commit}'
}

work='' short='' tree='' pg_data='' child_pid='' started=''
old_commit='' repair_commit='' compat_commit='' release_commit='' setup_failure=''
driver_status=not-run rig_status=not-run
declare -A go_status=()

run_child() {
  local log=$1 status
  shift
  set +e
  setsid "$@" >"$log" 2>&1 </dev/null &
  child_pid=$!
  wait "$child_pid"
  status=$?
  child_pid=''
  set -e
  return "$status"
}

needs() {
  local kind=$1 target=${2:-} row
  while read -r row; do
    is_selected "$(jq -r .case <<<"$row")" || continue
    jq -e --arg k "$kind" --arg t "$target" 'any(.legs[]; .kind == $k and ($t == "" or .target == $t))' <<<"$row" >/dev/null && return 0
  done < <(case_table)
  return 1
}

pg_up() {
  local port
  pg_data=$short/pg
  mkdir -p "$pg_data"
  "$pg_bin/initdb" -N -D "$pg_data/data" -U legion_test --auth=trust -E UTF8 >"$evidence/go/initdb.log" 2>&1 || return 1
  port=$((20000 + RANDOM % 20000))
  "$pg_bin/pg_ctl" -D "$pg_data/data" -l "$evidence/go/postgres.log" -w -t 600 \
    -o "-c listen_addresses=127.0.0.1 -k $pg_data -p $port -c shared_preload_libraries=pg_textsearch -c pg_textsearch.compress_segments=off -c fsync=off -c synchronous_commit=off -c full_page_writes=off -c max_connections=300" \
    start >/dev/null 2>>"$evidence/go/postgres.log" || return 1
  printf 'postgres://legion_test@127.0.0.1:%s/postgres?sslmode=disable\n' "$port"
}

pg_down() {
  [ -n "$pg_data" ] && [ -f "$pg_data/data/postmaster.pid" ] || return 0
  "$pg_bin/pg_ctl" -D "$pg_data/data" -m fast -w -t 120 stop >/dev/null 2>&1 || true
}

ensure_tree() {
  [ -z "$tree" ] || return 0
  git -C "$root" worktree add --quiet --detach "$short/tree" "$repair_commit" >"$evidence/worktree.log" 2>&1 || return 1
  tree=$short/tree
}

run_go_legs() {
  local dsn pkg tests row name status
  local -A wanted=()
  while read -r row; do
    is_selected "$(jq -r .case <<<"$row")" || continue
    while read -r pkg name; do
      [ -n "$pkg" ] || continue
      wanted[$pkg]+="${wanted[$pkg]:+|}$name"
    done < <(jq -r '.legs[] | select(.kind == "go") | "\(.package) \(.test)"' <<<"$row")
  done < <(case_table)
  [ "${#wanted[@]}" -gt 0 ] || return 0
  mkdir -p "$evidence/go"
  if ! ensure_tree; then
    for pkg in "${!wanted[@]}"; do go_status[$pkg]="no worktree of the repair commit could be made; see worktree.log"; done
    return 0
  fi
  if ! dsn=$(pg_up); then
    for pkg in "${!wanted[@]}"; do go_status[$pkg]="the private PostgreSQL for the Go legs did not start; see go/postgres.log"; done
    return 0
  fi
  for pkg in "${!wanted[@]}"; do
    tests=$(tr '|' '\n' <<<"${wanted[$pkg]}" | sort -u | paste -sd '|')
    name=$(tr '/.' '__' <<<"${pkg#./}")
    note "go test $pkg: $(tr '|' ' ' <<<"$tests")"
    status=0
    run_child "$evidence/go/$name.log" env LEGION_TEST_PG_DSN="$dsn" GOFLAGS= \
      go -C "$tree/packages/daemon" test -count=1 -json -timeout 60m -run "^($tests)\$" "$pkg" || status=$?
    jq -cR 'fromjson? | select(type == "object")' <"$evidence/go/$name.log" >"$evidence/go/$name.json" 2>/dev/null || true
    go_status[$pkg]=$status
  done
  pg_down
}

run_rig() {
  local -a cases=()
  local row target dump ip_dir path=$PATH
  while read -r row; do
    is_selected "$(jq -r .case <<<"$row")" || continue
    while read -r target; do
      if [ "$target" = 'fixture-*' ]; then
        [ -n "$fixtures" ] || continue
        for dump in "$fixtures"/*.dump; do [ -f "$dump" ] && cases+=("fixture-$(basename "$dump" .dump)"); done
      else
        cases+=("$target")
      fi
    done < <(jq -r '.legs[] | select(.kind == "rig") | .target' <<<"$row")
  done < <(case_table)
  [ "${#cases[@]}" -gt 0 ] || return 0
  if ! ensure_tree; then
    rig_status="no worktree of the repair commit could be made; see worktree.log"
    return 0
  fi
  if ! PATH="$PATH:/usr/sbin:/sbin" command -v ip >/dev/null && command -v busybox >/dev/null; then
    ip_dir=$short/ip-bin
    mkdir -p "$ip_dir"
    printf '#!/bin/sh\nexec busybox ip "$@"\n' >"$ip_dir/ip"
    chmod +x "$ip_dir/ip"
    path=$ip_dir:$PATH
    printf 'ip is busybox ip, from %s\n' "$ip_dir/ip" >"$evidence/rig-ip.txt"
  fi
  note "store precheck rig: $(printf '%s\n' "${cases[@]}" | sort -u | paste -sd ' ')"
  rig_status=0
  run_child "$evidence/rig.log" env PATH="$path" TMPDIR="$short" bash "$root/scripts/e2e/store-precheck.sh" \
    --old-commit "$old_commit" --candidate-tree "$tree" --pg-bin "$pg_bin" --evidence "$evidence/rig" \
    --release-commit "$release_commit" ${fixtures:+--fixtures "$fixtures"} \
    --cases "$(printf '%s\n' "${cases[@]}" | sort -u | paste -sd ',')" || rig_status=$?
}

run_driver() {
  local -a cases=() args=()
  local name pair
  for name in "${driver_cases[@]}"; do needs driver "$name" && cases+=("$name"); done
  [ "${#cases[@]}" -gt 0 ] || return 0
  for pair in "${pinned_contracts[@]}"; do args+=(--contract "$pair"); done
  note "v36 forward repair driver: ${cases[*]}"
  driver_status=0
  run_child "$evidence/driver.log" env TMPDIR="$short" bash "$root/scripts/e2e/v36-forward-repair.sh" \
    --old-commit "$old_commit" --repair-commit "$repair_commit" --repair-expects convert \
    --workflow ${gh_bin:+--gh "$gh_bin"} \
    --control-commit "$pinned_bare" --control-commit "$release_commit" "${args[@]}" \
    --pg-bin "$pg_bin" --evidence "$evidence/driver" --cases "$(IFS=,; echo "${cases[*]}")" || driver_status=$?
}

pins_json() {
  local fx='[]' ct lin entry dump commit
  if [ -n "$fixtures" ]; then
    fx=$(for dump in "$fixtures"/*.dump; do [ -f "$dump" ] && jq -cn --arg n "$(basename "$dump")" --arg s "$(sha "$dump")" '{name: $n, sha256: $s}'; done | jq -sc .)
  fi
  ct=$(for entry in ${cite_args[@]+"${cite_args[@]}"}; do
    jq -cn --arg c "${entry%%=*}" --arg f "cited/${entry%%=*}.json" --arg s "$(sha "${entry#*=}")" '{leg: $c, file: $f, sha256: $s}'
  done | jq -sc .)
  lin=$(for entry in ${lineage_args[@]+"${lineage_args[@]}"}; do
    commit=$(git -C "$root" rev-parse --verify --quiet --end-of-options "${entry#*=}^{commit}" 2>/dev/null || true)
    jq -cn --arg n "${entry%%=*}" --arg r "${entry#*=}" --arg c "$commit" \
      --arg a "$([ -n "$commit" ] && git -C "$root" merge-base --is-ancestor "$commit" "$repair_commit" 2>/dev/null && echo true || echo false)" \
      '{name: $n, ref: $r, commit: (if $c == "" then null else $c end), ancestorOfRepair: ($a == "true")}'
  done | jq -sc .)
  jq -cn --arg old "$old_commit" --arg repair "$repair_commit" --arg compat "$compat_commit" --arg release "$release_commit" \
    --arg bare "$pinned_bare" --argjson contracts "$(printf '%s\n' "${pinned_contracts[@]}" | jq -Rsc 'split("\n") | map(select(. != ""))')" \
    --arg entryTree "$(git -C "$root" rev-parse HEAD 2>/dev/null || true)" \
    --arg entryChanged "$(git -C "$root" status --porcelain --untracked-files=no 2>/dev/null | wc -l)" \
    --arg compatInRepair "$(git -C "$root" merge-base --is-ancestor "$compat_commit" "$repair_commit" 2>/dev/null && echo true || echo false)" \
    --arg entry "$(sha "$root/scripts/e2e/v36-acceptance.sh")" --arg driver "$(sha "$root/scripts/e2e/v36-forward-repair.sh")" \
    --arg rig "$(sha "$root/scripts/e2e/store-precheck.sh")" --argjson fixtures "$fx" --argjson cited "$ct" --argjson lineage "$lin" '
    {oldCommit: $old, repairCommit: $repair, compatCommit: $compat, releaseCommit: $release, bareCandidate: $bare,
     contracts: $contracts, compatIsAncestorOfRepair: ($compatInRepair == "true"),
     entryTree: {commit: $entryTree, trackedFilesChanged: ($entryChanged | tonumber)},
     scripts: {"v36-acceptance.sh": $entry, "v36-forward-repair.sh": $driver, "store-precheck.sh": $rig},
     fixtures: $fixtures, citedVerdicts: $cited, lineage: $lineage}'
}

judge_all() {
  local row legs leg kind target pins verdict file entry name receipts_file cited_commit
  pins=$(pins_json)
  printf '%s\n' "$pins" | jq . >"$evidence/pins.json"
  mkdir -p "$evidence/cases"
  : >"$work/verdicts"
  receipts_file=${LEGION_E2E_CASE_RECEIPTS:-}
  while read -r row; do
    name=$(jq -r .case <<<"$row")
    legs=$(
      if [ -n "$setup_failure" ] && is_selected "$name"; then
        jq -c --arg why "$setup_failure" '.legs[] | . + {verdict: "UNKNOWN", reason: "not run: \($why)", firstFailingLine: "not run: \($why)", evidence: []} | del(.why)' <<<"$row"
      elif is_selected "$name"; then
        while read -r leg; do
          kind=$(jq -r .kind <<<"$leg")
          target=$(jq -r .target <<<"$leg")
          case $kind in
            driver) driver_leg "$leg" "$evidence/driver" "$evidence/driver.log" "$driver_status" ;;
            rig)
              if [ "$target" = 'fixture-*' ]; then fixture_legs "$leg" "$evidence/rig" "$evidence/rig.log" "$rig_status" "$fixtures"
              else rig_leg "$leg" "$evidence/rig" "$evidence/rig.log" "$rig_status"; fi
              ;;
            go)
              file=$(tr '/.' '__' <<<"$(jq -r '.package | ltrimstr("./")' <<<"$leg")")
              if [[ ${go_status[$(jq -r .package <<<"$leg")]:-not-run} =~ ^[0-9]+$ ]]; then
                go_leg "$leg" "$evidence/go/$file.json" "$evidence/go/$file.log"
              else
                jq -c --arg why "${go_status[$(jq -r .package <<<"$leg")]:-the Go legs did not run}" \
                  '. + {verdict: "UNKNOWN", reason: $why, firstFailingLine: $why, evidence: []}' <<<"$leg"
              fi
              ;;
            cited)
              file=''
              for entry in ${cite_args[@]+"${cite_args[@]}"}; do
                [ "${entry%%=*}" != "$target" ] || file=$evidence/cited/$target.json
              done
              if [ -n "$file" ]; then
                cited_commit=$(jq -r '.commit // ""' "$file" 2>/dev/null || true)
                cited_leg "$leg" "$file" "$(same_daemon_tree "$cited_commit" "$repair_commit")" \
                  "$(daemon_tree "$cited_commit")" "$(daemon_tree "$repair_commit")"
              else
                cited_leg "$leg" ''
              fi
              ;;
            *) none_leg "$leg" ;;
          esac
        done < <(jq -c '.legs[]' <<<"$row")
      fi | jq -sc .
    )
    fold_case "$row" "$legs" "$pins" "$(is_selected "$name" && echo yes || echo no)" "$evidence" | jq . >"$evidence/cases/$name.json"
    verdict=$(jq -r '"\(.verdict) \(.case): \(.reason)"' "$evidence/cases/$name.json")
    printf '%s\n' "$verdict" | tee -a "$work/verdicts"
    [ -z "$receipts_file" ] || printf '%s\n' "$name" >>"$receipts_file"
  done < <(case_table)
}

finish() {
  local status=$? code=1 name
  trap - EXIT TERM INT
  set +e
  if [ -n "$child_pid" ]; then
    kill -TERM -- "-$child_pid" 2>/dev/null
    for _ in $(seq 1 150); do kill -0 "$child_pid" 2>/dev/null || break; sleep 0.2; done
    kill -KILL -- "-$child_pid" 2>/dev/null
    wait "$child_pid" 2>/dev/null
    setup_failure="the entry was stopped (status $status) while a leg ran; its log is in the evidence"
  fi
  pg_down
  judge_all
  if [ -z "$(for name in "${selected[@]}"; do jq -r 'select(.verdict != "PASS") | .case' "$evidence/cases/$name.json" 2>/dev/null || echo "$name"; done)" ]; then
    code=0
  fi
  jq -n --arg started "$started" --arg ended "$(now)" --rawfile verdicts "$work/verdicts" --argjson exit "$code" \
    --slurpfile pins "$evidence/pins.json" --arg driver "$driver_status" --arg rig "$rig_status" '
    {format: "v36-acceptance/1", started: $started, ended: $ended, exit: $exit, pins: $pins[0],
     runs: {driver: $driver, rig: $rig},
     cases: ($verdicts | split("\n") | map(select(. != "") | capture("^(?<verdict>[A-Z]+) (?<case>[^:]+): (?<reason>.*)$")))}' \
    >"$evidence/summary.json"
  if [ -n "$tree" ] && [ "$tree" != "$root" ]; then git -C "$root" worktree remove --force "$tree" >/dev/null 2>&1; fi
  [ -z "$short" ] || rm -rf -- "$short"
  [ -z "$work" ] || rm -rf -- "$work"
  note "evidence: $evidence"
  exit "$code"
}

main() {
  local entry tool
  parse_args "$@"
  mkdir -p "$evidence"
  evidence=$(cd "$evidence" && pwd)
  started=$(now)
  work=$(mktemp -d "${TMPDIR:-/tmp}/v36-acceptance.XXXXXX")
  short=$(mktemp -d /tmp/v36a.XXXXXX)
  trap finish EXIT
  trap 'exit 143' TERM
  trap 'exit 130' INT
  for tool in git go jq setsid sha256sum; do
    command -v "$tool" >/dev/null || setup_failure+="$tool is not on PATH; "
  done
  [ -z "$setup_failure" ] || exit 1
  old_commit=$(commit_of "$old_ref") || setup_failure+="--old-commit does not resolve, also after a fetch from origin; "
  repair_commit=$(commit_of "$repair_ref") || setup_failure+="--repair-commit does not resolve, also after a fetch from origin; "
  compat_commit=$(commit_of "$compat_ref") || setup_failure+="--compat-commit does not resolve, also after a fetch from origin; "
  release_commit=$(commit_of "$release_ref") || setup_failure+="--release-commit does not resolve, also after a fetch from origin; "
  for entry in "$pinned_bare" "${pinned_contracts[@]%%=*}"; do
    commit_of "$entry" >/dev/null || setup_failure+="the pinned commit $entry does not resolve, also after a fetch from origin; "
  done
  [ -z "$setup_failure" ] || exit 1
  mkdir -p "$evidence/cited"
  for entry in ${cite_args[@]+"${cite_args[@]}"}; do cp -- "${entry#*=}" "$evidence/cited/${entry%%=*}.json"; done
  for entry in ${lineage_args[@]+"${lineage_args[@]}"}; do commit_of "${entry#*=}" >/dev/null 2>&1 || true; done
  run_go_legs
  run_rig
  run_driver
}

[ "${BASH_SOURCE[0]}" != "$0" ] || main "$@"
