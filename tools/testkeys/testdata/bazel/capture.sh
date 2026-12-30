#!/usr/bin/env bash
# Captures what Bazel says of this repository's own Go test targets, which the tests of testkeys read:
#
#   tools/testkeys/testdata/bazel/capture.sh [<directory>]
#
# For each target it runs the test, then cquery with the same options, and writes <name>.bep.json and
# <name>.cquery.json into the directory, by default the one this script is in. It takes bazel from
# PATH, or else fetches the one that .github/ci-tools.yaml pins. Run it again, and commit what it
# writes, when .bazelversion or rules_go moves, when a macro under bazel/go changes how it declares a
# library or a test, or when .bazelrc changes an option of every build: the tests read the captures
# and not Bazel, so until then they hold the build as it was.
#
# The files hold Bazel's own words, less what testkeys does not read. Of the events: all but the
# options of the command, the directory that Bazel ran in and how each test ended, since the rest holds
# the machine's environment, and the file the events went to. Of the graph: the build options that are
# alike in every configuration, the checksum that repeats an edge's configuration ID, and the order of a
# rule's edges, which are by label here. Of the list of what the test gets, and of a group of files, all but
# four of the files of each repository that Bazel fetches, since PostgreSQL has two thousand. A second run
# writes the same files, but for three things that are of the run and not of the build: the order in which
# shards ended, whether Bazel found a result in its cache, and the number that it gives each configuration,
# which the files use in place of its checksum. The number stands for the same configuration within a file.
set -euo pipefail

cd "$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --show-toplevel)"
out=${1:-tools/testkeys/testdata/bazel}
mkdir -p "$out"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
if ! command -v bazel >/dev/null; then
  # shellcheck source=/dev/null
  source .github/scripts/ci-tools.sh
  mkdir "$work/bin"
  ci_tools_fetch bazel "$work/bin/bazel"
  chmod +x "$work/bin/bazel"
  PATH=$work/bin:$PATH
fi

events='
  if .optionsParsed then {id, optionsParsed: {cmdLine: [.optionsParsed.cmdLine[] | select(startswith("--build_event_json_file=") | not)]}}
  elif .structuredCommandLine.commandLineLabel == "canonical" then {id, structuredCommandLine: {commandLineLabel: "canonical",
    sections: [.structuredCommandLine.sections[] | select(.sectionLabel == "command options")
      | .optionList.option |= map(select(.optionName != "build_event_json_file"))]}}
  elif .workspaceInfo then {id, workspaceInfo: {localExecRoot: .workspaceInfo.localExecRoot}}
  elif .testResult then {id, testResult: (.testResult | {status, cachedLocally, executionInfo: {cachedRemotely: .executionInfo.cachedRemotely}}
    | del(.. | nulls))}
  else empty end'

# shellcheck disable=SC2016 # awk's fields
list='FNR == NR {compared[$0]; next}
  $1 == "option" {if ($2 == "define" || $2 in compared) print; next}
  {split($3, repo, "//")} $1 != "source" || repo[1] == "@@" || ++held[repo[1]] <= 4'

# shellcheck disable=SC2016 # jq's variables
graph='
  def few: if (.name | startswith("@")) and .ruleClass == "filegroup"
    then .configuredRuleInput |= .[0:4] | [.configuredRuleInput[].label] as $kept
      | (.attribute[] | select(.name == "srcs") | .stringListValue) |= map(select(IN($kept[]))) else . end;
  ([.results[] | select(.target.rule.name | test($held)) | del(.target.rule.configuredRuleInput[]?.configurationChecksum)
      | (.target.rule.configuredRuleInput // empty) |= sort_by(.label, .configurationId) | .target.rule |= few]
    | sort_by(.target.rule.name, .configurationId)) as $results
  | ($results | map(.configurationId)) as $used
  | [.configurations[] | select(.id | IN($used[]))] as $built
  | ([$built[].fragmentOptions[] | .name as $of | .options[]? | {name: "\($of) \(.name)", value}] | group_by(.name)
    | map(select(length < ($built | length) or (map(.value) | unique | length) > 1) | {key: .[0].name, value: true}) | from_entries) as $told
  | [$built[] | {id, checksum, mnemonic, fragmentOptions: [.fragmentOptions[] | .name as $of
    | .options = [.options[]? | select($told["\($of) \(.name)"] or $of == "user-defined")] | select(.options | length > 0)]}] as $configurations
  | def lines: to_entries[] | (if .key > 0 then "," else "" end) + (.value | tojson);
    "{\"results\":[", ($results | lines), "],\"configurations\":[", ($configurations | lines), "]}"'

options=(--config=ci)
# capture <a pattern of the rules to keep> <target> [<shard>...]
capture() {
  local held=$1 target=$2 name=${2##*:}
  shift
  bazel test "${options[@]}" --build_event_json_file="$work/bep" "$@"
  bazel cquery "${options[@]}" --transitions=lite --notool_deps --noimplicit_deps --noproto:default_values \
    --noproto:locations --noproto:rule_inputs_and_outputs --output=jsonproto "kind(rule, deps($target))" > "$work/cquery"
  bazel cquery "${options[@]}" --output=starlark --starlark:file=tools/testkeys/runfiles.bzl "$target" > "$work/runfiles"
  jq -c "$events" "$work/bep" > "$out/$name.bep.json"
  jq -r --arg held "$held" "$graph" "$work/cquery" > "$out/$name.cquery.json"
  jq -r '[.configurations[].fragmentOptions[].options[].name] | unique[]' "$out/$name.cquery.json" > "$work/compared"
  awk -F'\t' "$list" "$work/compared" "$work/runfiles" > "$out/$name.runfiles.txt"
}

# Neither embed nor importpath, and libraries of this repository.
capture '' //packages/envoy/clock:clock_test
# The race detector, a deadline, Bazel's own shards, and libraries of other modules.
capture '' //packages/envoy/internal/oidc:oidc_test
# No size and no timeout, case caps of its own, and a library that embeds a file.
capture '' //packages/envoy/internal/dispatch/specform/ste:ste_test
# A program of this repository that the test starts.
capture '' //tools/quality/cmd/quality:quality_test
# A shell program that checks the test's output, and calls a script of its own.
capture '' //packages/envoy/internal/cipher/jws:jws_test
# The graphs of the rest hold hundreds of libraries, so these keep the rules of the target's own package
# and those that make what the test gets beside its binary: the checker of each test's cases, and servers.
made='//bazel/(casecap|control|postgres):|@postgresql_x86_64//'
# Four public tests of one binary, with their runfiles written only as a test needs them.
options+=(--nobuild_runfile_links)
cistore=//packages/envoy/internal/cistore:cistore_test
capture "^(${cistore%:*}:|$made)" "$cistore" "${cistore}"_shard_{2,3,4}
# A server, and tools that Bazel fetches: the service rule runs the rule that sets the tools up.
token=//packages/envoy/internal/ciphertoken:ciphertoken_test
capture "^(${token%:*}:|$made)" "$token"
# A server under a deadline, which is one rule more.
cold=//packages/envoy/internal/dispatch/store/cmd/coldmigration:coldmigration_test
capture "^(${cold%:*}:|$made)" "$cold"
# A second target that is named like a shard of the first and is none. The test starts programs of a
# thousand libraries, so this keeps the target's own rules alone and no list, for the test that reads
# which results are its own.
margin=//packages/envoy/cmd/dispatch:dispatch_full_margin_memory_other_test
capture "^$margin" "$margin" "${margin}_shard_2"
rm "$out/${margin##*:}.runfiles.txt"
# The names of all repositories, once.
bazel mod dump_repo_mapping "" > "$out/repos.json"
