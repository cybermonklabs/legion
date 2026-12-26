#!/usr/bin/env bash
# Captures what Bazel says of this repository's own Go test targets, which testkeys' tests read:
#
#   tools/testkeys/testdata/bazel/capture.sh [<directory>]
#
# For each target it runs the test, then cquery with the same options, and writes
# <name>.cquery.json and <name>.bep.json into the directory, by default the one this script is in. It
# needs bazel on PATH. Run it again, and commit what it writes, when a rule or macro under bazel/go
# changes how a Go library or test is declared, or when .bazelrc changes an option of every build: the
# tests read the captures and not Bazel, so until then they hold the build as it was.
#
# The files are Bazel's own output, less what testkeys does not read: a rule's attributes that nobody
# set, and the events that are neither the command line nor a test's result.
set -euo pipefail

cd "$(git -C "$(dirname "${BASH_SOURCE[0]}")" rev-parse --show-toplevel)"
out=${1:-tools/testkeys/testdata/bazel}
mkdir -p "$out"

# clock_test names neither embed nor importpath, and links libraries of this repository. The other
# runs under the race detector, so its libraries are built in a configuration of their own.
targets=(//packages/envoy/clock:clock_test //packages/envoy/infra/host/heldportwrapper:heldportwrapper_test)

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
for target in "${targets[@]}"; do
  name=${target##*:}
  bazel test --config=ci --build_event_json_file="$work/bep" "$target"
  # The kinds are those that stand between a test target and its files, and the libraries it links.
  bazel cquery --config=ci --output=jsonproto \
    "kind('(go_.*|filegroup|alias|sh_test|control_sources) rule', deps($target))" > "$work/cquery"
  jq -c '{results: [.results[] | {configurationId, target: {type: .target.type, rule: (.target.rule |
      {name, ruleClass, attribute: [.attribute[] | select(.explicitlySpecified)], configuredRuleInput})}}]}' \
    "$work/cquery" > "$out/$name.cquery.json"
  jq -c 'select(.id.optionsParsed or .id.testResult or .structuredCommandLine.commandLineLabel == "canonical")
      | del(.testResult.testActionOutput)' "$work/bep" > "$out/$name.bep.json"
done
