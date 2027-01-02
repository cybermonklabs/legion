#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
generator=$script_dir/release-pairs-bundle-manifest.sh
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

release=$(printf 'a%.0s' {1..40})
previous=$(printf 'b%.0s' {1..40})
candidate=sha256:$(printf 'c%.0s' {1..64})
compatible=$'compatible\tlegion-envoy-v9.9.8\t'$previous$'\n'

generate() {
  printf '%s%s' "$compatible" "$1" | bash "$generator" "${2:-legion-envoy-v9.9.9}" "${3:-$release}" "${4:-$candidate}" \
    > "$work/manifest.json" 2> "$work/err" || echo "exit $?"
}
tab=$'\t'

echo "Case: a bundle case and a source-only case"
check "it writes a manifest" \
  "$(is "$(generate "transition${tab}TestA${tab}bundle${tab}forward${tab}bin/TestA
transition${tab}TestC${tab}source-only${tab}forward,rollback${tab}it sets DISPATCH_TEST_HOOKS, which the published executable refuses
full${tab}TestA${tab}bundle${tab}rollback${tab}bin/TestA
")" "")"
check "the manifest names the release, its commit and the candidate input alone" \
  "$(is "$(jq -c '[.release, .commit, .inputs]' "$work/manifest.json")" \
    "[\"legion-envoy-v9.9.9\",\"$release\",[{\"role\":\"candidate\",\"media_type\":\"image\",\"index_digest\":\"$candidate\"}]]")"
check "a bundle case gives its directions and binary, and a source-only case its directions and reason" \
  "$(is "$(jq -c '.sets.transition' "$work/manifest.json")" \
    '[{"case":"TestA","kind":"bundle","directions":["forward"],"binary":"bin/TestA"},{"case":"TestC","kind":"source-only","directions":["forward","rollback"],"reason":"it sets DISPATCH_TEST_HOOKS, which the published executable refuses"}]')"
check "each set holds its own cases, with the directions of each row" \
  "$(is "$(jq -c '[.sets | keys, .full[0].directions]' "$work/manifest.json")" '[["full","transition"],["rollback"]]')"
check "a last line with no newline still counts" \
  "$(is "$(generate "transition${tab}TestA${tab}bundle${tab}forward${tab}bin/TestA" && jq -c '.sets.transition | map(.case)' "$work/manifest.json")" '["TestA"]')"
check "the manifest lists each compatible older release with its commit" \
  "$(is "$(jq -c .compatible "$work/manifest.json")" "[{\"release\":\"legion-envoy-v9.9.8\",\"commit\":\"$previous\"}]")"

echo "Case: the direction of each row"
check "a row with no direction column is refused" \
  "$(is "$(generate "transition${tab}TestA${tab}bundle${tab}bin/TestA
")" "exit 1")"
check "it names the line and the case" \
  "$(contains "$(< "$work/err")" "line 2 gives TestA no direction: its fourth column is 'bin/TestA', and a case lists forward, rollback or forward,rollback")"
check "a row with an empty direction column is refused" \
  "$(is "$(generate "transition${tab}TestA${tab}bundle${tab}${tab}bin/TestA
")" "exit 1")"
check "it says the case has no direction" "$(contains "$(< "$work/err")" "line 2 gives TestA no direction")"
check "a source-only row with no direction is refused" \
  "$(is "$(generate "transition${tab}TestA${tab}bundle${tab}forward${tab}bin/TestA
transition${tab}TestC${tab}source-only${tab}it builds from source
")" "exit 1")"
check "it names that row" "$(contains "$(< "$work/err")" "line 3 gives TestC no direction: its fourth column is 'it builds from source'")"
check "a direction other than forward or rollback is refused" \
  "$(is "$(generate "transition${tab}TestA${tab}bundle${tab}sideways${tab}bin/TestA
")" "exit 1")"
check "the word both is no direction: a row lists forward,rollback" \
  "$(is "$(generate "transition${tab}TestA${tab}bundle${tab}both${tab}bin/TestA
")" "exit 1")"

echo "Case: the compatible older releases"
check "an input with no compatible release is refused" \
  "$(is "$(compatible='' generate "transition${tab}TestA${tab}bundle${tab}forward${tab}bin/TestA
")" "exit 1")"
check "it says the driver could test no previous build" "$(contains "$(< "$work/err")" "names no compatible older release")"
check "a compatible line with a short commit is refused" \
  "$(is "$(compatible=$'compatible\tlegion-envoy-v9.9.8\tabc\n' generate "transition${tab}TestA${tab}bundle${tab}forward${tab}bin/TestA
")" "exit 1")"
check "a compatible line that names no release tag is refused" \
  "$(is "$(compatible=$'compatible\tv9.9.8\t'$previous$'\n' generate "transition${tab}TestA${tab}bundle${tab}forward${tab}bin/TestA
")" "exit 1")"
check "a compatible line with a direction is refused" \
  "$(is "$(compatible=$'compatible\tlegion-envoy-v9.9.8\t'$previous$'\tforward\n' generate "transition${tab}TestA${tab}bundle${tab}forward${tab}bin/TestA
")" "exit 1")"

echo "Case: lines the generator refuses"
check "a source-only case with no reason is refused" \
  "$(is "$(generate "transition${tab}TestA${tab}bundle${tab}forward${tab}bin/TestA
transition${tab}TestC${tab}source-only${tab}rollback${tab}
")" "exit 1")"
check "it names the case and the line" "$(contains "$(< "$work/err")" "line 3 gives TestC no binary and no reason")"
check "a kind other than bundle or source-only is refused" \
  "$(is "$(generate "transition${tab}TestA${tab}skipped${tab}forward${tab}bin/TestA
")" "exit 1")"
check "it names the kind" "$(contains "$(< "$work/err")" "gives TestA the kind 'skipped', not bundle or source-only")"
check "a set other than full or transition is refused" \
  "$(is "$(generate "brokers${tab}TestA${tab}bundle${tab}forward${tab}bin/TestA
")" "exit 1")"
check "a name that is no Go test is refused" \
  "$(is "$(generate "transition${tab}rollback-floor${tab}bundle${tab}forward${tab}bin/TestA
")" "exit 1")"
check "a bundle binary that is no path is refused" \
  "$(is "$(generate "transition${tab}TestA${tab}bundle${tab}forward${tab}bin/Test A
")" "exit 1")"
check "an input with no case is refused" "$(is "$(generate "")" "exit 1")"
check "it says the bundle would test nothing" "$(contains "$(< "$work/err")" "so this bundle would test nothing")"
check "an input of source-only cases alone is refused" \
  "$(is "$(generate "transition${tab}TestC${tab}source-only${tab}forward${tab}it sets DISPATCH_TEST_HOOKS
")" "exit 1")"
check "it says the bundle would run nothing" "$(contains "$(< "$work/err")" "so this bundle would run nothing")"

echo "Case: arguments the generator refuses"
one="transition${tab}TestA${tab}bundle${tab}forward${tab}bin/TestA
"
check "a tag that is no release tag is refused" "$(is "$(generate "$one" v9.9.9)" "exit 1")"
check "a short commit is refused" "$(is "$(generate "$one" legion-envoy-v9.9.9 abc123)" "exit 1")"
check "a candidate by tag is refused" "$(is "$(generate "$one" legion-envoy-v9.9.9 "$release" latest)" "exit 1")"
check "it names the candidate digest" "$(contains "$(< "$work/err")" "give the candidate digest as sha256:<64 hex>")"

approved_bundle='["TestTheCandidatesStepMigratesBesideThePreviousBuildAndBothServe",
  "TestThePreviousBuildServesOverTheDatabaseTheCandidatesStepMigrated"]'
approved_source_only='["TestAPlantedMigrationThePreviousBuildCannotReadFailsThePair",
  "TestTheLaneRecordsThePreviousBuildThenTheCandidatesStep",
  "TestForwardRepairTransitionThroughBrokerCallout",
  "TestForwardRepairDeniesDispatchPublishWithListenerGrant",
  "TestTheReleaseBeforeBootsOverADatabaseTheNextReleaseBootedWithAReplacedFile",
  "TestTheReleaseBeforeBootsOverTheLaneDatabaseOfAPullRequestThatEditsAShippedMigration",
  "TestLaneSeedCensusCountsLogicalTablesAcrossPartitionRetirement"]'
expected_forward='["TestTheCandidatesStepMigratesBesideThePreviousBuildAndBothServe"]'
expected_rollback='["TestThePreviousBuildServesOverTheDatabaseTheCandidatesStepMigrated"]'
transition_problems() {
  jq -r --argjson bundle "$approved_bundle" --argjson only "$approved_source_only" '
    (.sets.transition // []) as $cases | ($cases | map(.case)) as $named |
    ($bundle + $only)[] as $want | select($named | index($want) | not) | "\($want) of the approved list is not in the transition set"' \
    "$1"
  jq -r --argjson bundle "$approved_bundle" --argjson only "$approved_source_only" '
    .sets.transition[]? | .case as $case |
    if ($bundle + $only | index($case) | not) then "\($case) is in the transition set and not in the approved list"
    elif ($bundle | index($case)) and .kind != "bundle" then "\($case) is \(.kind), and the approved list converts it"
    elif ($only | index($case)) and (.kind != "source-only" or ((.reason // "") | length) < 20) then "\($case) is no source-only case with its reason"
    else empty end' "$1"
  jq -r --argjson lists "{\"forward\": $expected_forward, \"rollback\": $expected_rollback}" '
    (.sets.transition // []) as $cases | $lists | to_entries[] | .key as $direction | .value as $list |
    ([$cases[] | select(.kind == "bundle" and any(.directions[]; . == $direction)) | .case]) as $runs |
    if ($runs | length) == 0 then "a \($direction) run would start no case, and an empty run is a failure" else empty end,
    ($list[] as $case | select($runs | index($case) | not) | "a \($direction) run would not start \($case), which the \($direction) list holds"),
    ($runs[] as $case | select($list | index($case) | not) | "a \($direction) run would start \($case), which the \($direction) list does not hold")' "$1"
}

echo "Case: the committed case list of the Dispatch bundle"
cases_file=$script_dir/release-pairs-bundle-cases.tsv
check "it makes a manifest" "$(is "$(generate "$(< "$cases_file")
")" "")"
cp "$work/manifest.json" "$work/committed.json"
check "its transition set is the approved nine-case list: two converted cases and seven source-only, each with its reason" \
  "$(is "$(jq -c '.sets.transition | [length, ([.[] | select(.kind == "bundle")] | length)]' "$work/committed.json")$(transition_problems "$work/committed.json")" '[9,2]')"
check "the migration-overlap case runs forward alone, and the older-build restart case rollback alone" \
  "$(is "$(jq -c '[.sets.transition[] | select(.kind == "bundle") | [.case, .directions, .binary]]' "$work/committed.json")" \
    '[["TestTheCandidatesStepMigratesBesideThePreviousBuildAndBothServe",["forward"],"tests/dispatch_twobuild"],["TestThePreviousBuildServesOverTheDatabaseTheCandidatesStepMigrated",["rollback"],"tests/dispatch_twobuild"]]')"
check "each case names a direction" \
  "$(is "$(jq -c '[.sets[][] | select((.directions | length) == 0) | .case]' "$work/committed.json")" '[]')"
check "and it names no case twice" \
  "$(is "$(jq -c '[.sets[][] | .case] | length == (unique | length)' "$work/committed.json")" 'true')"
check "with its own lists emptied, the check names each case and passes nothing" \
  "$(contains "$(approved_bundle='[]' approved_source_only='[]' expected_forward='[]' expected_rollback='[]' transition_problems "$work/committed.json")" \
    "TestTheCandidatesStepMigratesBesideThePreviousBuildAndBothServe is in the transition set and not in the approved list")"
check "and a manifest with no transition set passes nothing either" \
  "$(is "$(jq 'del(.sets.transition)' "$work/committed.json" > "$work/none.json" && transition_problems "$work/none.json" | wc -l)" "13")"

echo "Case: controls on the committed case list"
rollback_case=TestThePreviousBuildServesOverTheDatabaseTheCandidatesStepMigrated
check "control: with the rollback case deleted, the generator still makes a manifest" \
  "$(is "$(generate "$(awk -F '\t' -v c="$rollback_case" '$2 != c' "$cases_file")
")" "")"
check "and the check names the deleted case, from the approved list and from the rollback list" \
  "$(is "$(transition_problems "$work/manifest.json")" "$rollback_case of the approved list is not in the transition set
a rollback run would start no case, and an empty run is a failure
a rollback run would not start $rollback_case, which the rollback list holds")"
check "control: with the rollback case labeled forward alone, the generator still makes a manifest" \
  "$(is "$(generate "$(awk -F '\t' -v OFS='\t' -v c="$rollback_case" '$2 == c { $4 = "forward" } { print }' "$cases_file")
")" "")"
check "and the check names it for both directions" \
  "$(is "$(transition_problems "$work/manifest.json")" "a forward run would start $rollback_case, which the forward list does not hold
a rollback run would start no case, and an empty run is a failure
a rollback run would not start $rollback_case, which the rollback list holds")"
check "control: with a converted case made source-only, the check names it" \
  "$(is "$(generate "$(awk -F '\t' -v OFS='\t' -v c="$rollback_case" '$2 == c { $3 = "source-only"; $5 = "a control that leaves this case to source CI" } { print }' "$cases_file")
")$(transition_problems "$work/manifest.json" | head -n 1)" "$rollback_case is source-only, and the approved list converts it")"

summary "release-pairs-bundle-manifest.sh"
