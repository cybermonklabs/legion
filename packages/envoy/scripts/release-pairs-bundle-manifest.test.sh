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
  "$(is "$(generate "transition${tab}TestA${tab}bundle${tab}bin/TestA
transition${tab}TestC${tab}source-only${tab}it sets DISPATCH_TEST_HOOKS, which the published executable refuses
full${tab}TestA${tab}bundle${tab}bin/TestA
")" "")"
check "the manifest names the release, its commit and the candidate input alone" \
  "$(is "$(jq -c '[.release, .commit, .inputs]' "$work/manifest.json")" \
    "[\"legion-envoy-v9.9.9\",\"$release\",[{\"role\":\"candidate\",\"media_type\":\"image\",\"index_digest\":\"$candidate\"}]]")"
check "a bundle case gives its binary and a source-only case its reason" \
  "$(is "$(jq -c '.sets.transition' "$work/manifest.json")" \
    '[{"case":"TestA","kind":"bundle","binary":"bin/TestA"},{"case":"TestC","kind":"source-only","reason":"it sets DISPATCH_TEST_HOOKS, which the published executable refuses"}]')"
check "each set holds its own cases" "$(is "$(jq -c '.sets | keys' "$work/manifest.json")" '["full","transition"]')"
check "a last line with no newline still counts" \
  "$(is "$(generate "transition${tab}TestA${tab}bundle${tab}bin/TestA" && jq -c '.sets.transition | map(.case)' "$work/manifest.json")" '["TestA"]')"
check "the manifest lists each compatible older release with its commit" \
  "$(is "$(jq -c .compatible "$work/manifest.json")" "[{\"release\":\"legion-envoy-v9.9.8\",\"commit\":\"$previous\"}]")"

echo "Case: the compatible older releases"
check "an input with no compatible release is refused" \
  "$(is "$(compatible='' generate "transition${tab}TestA${tab}bundle${tab}bin/TestA
")" "exit 1")"
check "it says the driver could test no previous build" "$(contains "$(< "$work/err")" "names no compatible older release")"
check "a compatible line with a short commit is refused" \
  "$(is "$(compatible=$'compatible\tlegion-envoy-v9.9.8\tabc\n' generate "transition${tab}TestA${tab}bundle${tab}bin/TestA
")" "exit 1")"
check "a compatible line that names no release tag is refused" \
  "$(is "$(compatible=$'compatible\tv9.9.8\t'$previous$'\n' generate "transition${tab}TestA${tab}bundle${tab}bin/TestA
")" "exit 1")"

echo "Case: lines the generator refuses"
check "a source-only case with no reason is refused" \
  "$(is "$(generate "transition${tab}TestA${tab}bundle${tab}bin/TestA
transition${tab}TestC${tab}source-only${tab}
")" "exit 1")"
check "it names the case and the line" "$(contains "$(< "$work/err")" "line 3 gives TestC no binary and no reason")"
check "a kind other than bundle or source-only is refused" \
  "$(is "$(generate "transition${tab}TestA${tab}skipped${tab}bin/TestA
")" "exit 1")"
check "it names the kind" "$(contains "$(< "$work/err")" "gives TestA the kind 'skipped', not bundle or source-only")"
check "a set other than full or transition is refused" \
  "$(is "$(generate "brokers${tab}TestA${tab}bundle${tab}bin/TestA
")" "exit 1")"
check "a name that is no Go test is refused" \
  "$(is "$(generate "transition${tab}rollback-floor${tab}bundle${tab}bin/TestA
")" "exit 1")"
check "a bundle binary that is no path is refused" \
  "$(is "$(generate "transition${tab}TestA${tab}bundle${tab}bin/Test A
")" "exit 1")"
check "an input with no case is refused" "$(is "$(generate "")" "exit 1")"
check "it says the bundle would test nothing" "$(contains "$(< "$work/err")" "so this bundle would test nothing")"
check "an input of source-only cases alone is refused" \
  "$(is "$(generate "transition${tab}TestC${tab}source-only${tab}it sets DISPATCH_TEST_HOOKS
")" "exit 1")"
check "it says the bundle would run nothing" "$(contains "$(< "$work/err")" "so this bundle would run nothing")"

echo "Case: arguments the generator refuses"
one="transition${tab}TestA${tab}bundle${tab}bin/TestA
"
check "a tag that is no release tag is refused" "$(is "$(generate "$one" v9.9.9)" "exit 1")"
check "a short commit is refused" "$(is "$(generate "$one" legion-envoy-v9.9.9 abc123)" "exit 1")"
check "a candidate by tag is refused" "$(is "$(generate "$one" legion-envoy-v9.9.9 "$release" latest)" "exit 1")"
check "it names the candidate digest" "$(contains "$(< "$work/err")" "give the candidate digest as sha256:<64 hex>")"

echo "Case: the committed case list of the Dispatch bundle"
cases_file=$script_dir/release-pairs-bundle-cases.tsv
check "it makes a manifest" "$(is "$(generate "$(< "$cases_file")
")" "")"
check "the two converted cases are the bundle cases, and both run from the two-build binary" \
  "$(is "$(jq -c '[.sets[][] | select(.kind == "bundle") | [.case, .binary]]' "$work/manifest.json")" \
    '[["TestTheCandidatesStepMigratesBesideThePreviousBuildAndBothServe","tests/dispatch_twobuild"],["TestThePreviousBuildServesOverTheDatabaseTheCandidatesStepMigrated","tests/dispatch_twobuild"]]')"
check "each other case is source-only and gives its reason" \
  "$(is "$(jq -c '[.sets[][] | select(.kind != "bundle") | select(.kind != "source-only" or (.reason | length) < 20) | .case]' "$work/manifest.json")" '[]')"
check "and it names no case twice" \
  "$(is "$(jq -c '[.sets[][] | .case] | length == (unique | length)' "$work/manifest.json")" 'true')"

summary "release-pairs-bundle-manifest.sh"
