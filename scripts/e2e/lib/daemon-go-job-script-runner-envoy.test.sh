#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-runner-envoy
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-runner-fakes.sh
. "$lib/daemon-go-job-runner-fakes.sh"
root=$(cd -- "$e2e/../.." && pwd -P)
daemon_go_psql
daemon_go_origin
daemon_go_go_faults
daemon_go_runner_fixture
mkdir -p "$tools/bazel/go" "$tools/packages/envoy/scripts" "$runner_tree/packages/envoy/scripts"
cp "$lib/daemon-go-job-envoy.py" "$tools/scripts/e2e/lib/"
cp "$root/bazel/bazel_patterns.py" "$tools/bazel/"
cp "$root/bazel/go/go_name_lists.py" "$root/bazel/go/go_build_tags.py" "$tools/bazel/go/"
cp "$root/packages/envoy/scripts/database-skips.sh" "$tools/packages/envoy/scripts/"
cp "$root/packages/envoy/scripts/database-skips.sh" "$runner_tree/packages/envoy/scripts/"

runner_config '{"dir": "packages/envoy", "packages": ["."], "whole_package": true, "tests": [], "pg_stat_tests": [],
  "product": "envoy", "package_metadata": {".": {"dir": "packages/envoy", "import_path": "example.test/mod"}}}' \
  >"$scratch/envoy.json"
FAKE_GO_TESTS=TestWhole runner valid "$scratch/envoy.json"
expect 'packages/envoy, Go output that parses: the runner finishes' "$runner_status" 0
[ "$runner_status" = 0 ] || cat "$scratch/valid.log" >&2
expect 'packages/envoy, Go output that parses: the verdict names the test' \
  "$(cut -f 2,3 "$scratch/valid-dest/verdict.tsv" 2>/dev/null)" $'TestWhole\tPASS'
FAKE_GO_TESTS=TestWhole MALFORMED_GO=1 runner malformed "$scratch/envoy.json"
dest=$scratch/malformed-dest
expect 'packages/envoy, Go output that does not parse: the runner has no verdict' "$runner_status" 3
expect 'packages/envoy, Go output that does not parse: no verdict is published' \
  "$(test -e "$dest/verdict.tsv" && echo published || echo none)" none
expect 'packages/envoy, Go output that does not parse: its log, with that output, is at the destination' \
  "$(grep -cx NOT_A_GO_EVENT "$dest/step-1.log" 2>/dev/null || true)" 1
expect "packages/envoy, Go output that does not parse: its error log, with Go's stderr, is at the destination" \
  "$(grep -cx GO_STDERR_MARK "$dest/step-1.stderr.log" 2>/dev/null || true)" 1
expect "packages/envoy, Go output that does not parse: the error log at the destination is all of the runner's own, which the Envoy check wrote to" \
  "$(cmp -s "$scratch/malformed-out/step-1.stderr.log" "$dest/step-1.stderr.log" && echo the-same || echo differs)" the-same
expect "packages/envoy, Go output that does not parse: the error log at the destination holds more than Go's own stderr" \
  "$(grep -cvx GO_STDERR_MARK "$dest/step-1.stderr.log" 2>/dev/null || true)" 1

mkdir -p "$runner_tree/packages/envoy/internal/jobfixture"
runner_config '{"dir": "packages/envoy/internal/jobfixture", "packages": ["."], "tests": ["TestWhole"], "product": "envoy",
  "package_metadata": {".": {"dir": "packages/envoy/internal/jobfixture", "import_path": "example.test/mod/internal/jobfixture"}}}' \
  >"$scratch/envoy-subdirectory.json"
FAKE_GO_PACKAGE=example.test/mod/internal/jobfixture runner subdirectory-valid "$scratch/envoy-subdirectory.json"
expect 'an Envoy subdirectory, valid Go output: the runner finishes' "$runner_status" 0
expect 'an Envoy subdirectory, valid Go output: the runner records its skip check' \
  "$(jq -c '.database_skip_checks[0]' "$scratch/subdirectory-valid-dest/run.json" 2>/dev/null)" \
  '{"status":0,"tests":[]}'
FAKE_GO_PACKAGE=example.test/mod/internal/jobfixture MALFORMED_GO=1 runner subdirectory-malformed "$scratch/envoy-subdirectory.json"
expect 'an Envoy subdirectory, malformed Go output: the runner has no verdict' "$runner_status" 3
expect 'an Envoy subdirectory, malformed Go output: no verdict is published' \
  "$(test -e "$scratch/subdirectory-malformed-dest/verdict.tsv" && echo published || echo none)" none
expect 'an Envoy subdirectory, malformed Go output: both logs reach the destination' \
  "$(grep -cx NOT_A_GO_EVENT "$scratch/subdirectory-malformed-dest/step-1.log" 2>/dev/null || true) $(grep -cx GO_STDERR_MARK "$scratch/subdirectory-malformed-dest/step-1.stderr.log" 2>/dev/null || true)" \
  '1 1'
FAKE_GO_PACKAGE=example.test/mod/internal/elsewhere runner subdirectory-unmapped "$scratch/envoy-subdirectory.json"
expect 'an Envoy step whose Go output names a package it did not resolve: the runner has no verdict' "$runner_status" 3
expect 'an Envoy step whose Go output names a package it did not resolve: the check names that package' \
  "$(grep -qF 'not an Envoy test package: example.test/mod/internal/elsewhere' "$scratch/subdirectory-unmapped.log" && echo named || echo 'not named')" \
  named

runner_config '{"dir": "packages/envoy/internal/jobfixture", "packages": ["../other"], "tests": ["TestWhole"], "product": "envoy",
  "package_metadata": {"../other": {"dir": "packages/envoy/internal/other", "import_path": "example.test/mod/internal/other"}}}' \
  >"$scratch/envoy-parent.json"
FAKE_GO_PACKAGE=example.test/mod/internal/other runner parent-valid "$scratch/envoy-parent.json"
expect 'an Envoy package outside the step directory: the runner finishes' "$runner_status" 0
[ "$runner_status" = 0 ] || cat "$scratch/parent-valid.log" >&2
expect 'an Envoy package outside the step directory: the runner records its skip check' \
  "$(jq -c '.database_skip_checks[0]' "$scratch/parent-valid-dest/run.json" 2>/dev/null)" '{"status":0,"tests":[]}'
expect 'an Envoy package outside the step directory: the result names the package as the step names it' \
  "$(cut -f 2-4 "$scratch/parent-valid-dest/verdict.tsv" 2>/dev/null)" $'TestWhole\tPASS\t../other'

for form in older unread; do
  case $form in
    older) line='example.test/mod TestWhole needs nothing the Job lacks' ;;
    unread) line='example.test/mod [chromium] a pause asks once' ;;
  esac
  printf "EXPECTED_SKIPS='%s'\n" "$line" >"$runner_tree/packages/envoy/scripts/database-skips.sh"
  FAKE_GO_TESTS=TestWhole runner "$form" "$scratch/envoy.json"
done
expect 'packages/envoy, a tested tree whose table holds bare names: its allowance is read' \
  "$(jq '.database_skip_checks[0].status' "$scratch/older-dest/run.json" 2>/dev/null)" 0
expect 'packages/envoy, a tested tree whose table holds a line in no form: the check fails' \
  "$(jq '.database_skip_checks[0].status' "$scratch/unread-dest/run.json" 2>/dev/null)" 1
expect 'packages/envoy, a tested tree whose table holds a line in no form: the error log names the line' \
  "$(grep -cF 'a reason: example.test/mod [chromium] a pause asks once' "$scratch/unread-dest/step-1.stderr.log" 2>/dev/null || true)" 1

exit "$failed"
