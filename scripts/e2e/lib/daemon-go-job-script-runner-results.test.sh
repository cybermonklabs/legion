#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-runner-results
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-runner-fakes.sh
. "$lib/daemon-go-job-runner-fakes.sh"
daemon_go_psql
daemon_go_origin
daemon_go_runner_fixture

runner_config '{"dir": "mod", "packages": ["."], "whole_package": true, "tests": [], "pg_stat_tests": [],
  "product": "ordinary", "package_metadata": {".": {"dir": "mod", "import_path": "example.test/mod"}}}' >"$scratch/whole.json"
FAKE_GO_TESTS=TestWhole runner whole "$scratch/whole.json"
expect 'a whole-package Go step whose test passes in its package: the runner finishes' "$runner_status" 0
expect 'a whole-package Go step whose test passes in its package: the verdict names the test' \
  "$(cut -f 2,3 "$scratch/whole-dest/verdict.tsv" 2>/dev/null)" $'TestWhole\tPASS'
FAKE_GO_TESTS=TestWhole FAKE_GO_PACKAGE=example.test/elsewhere runner elsewhere "$scratch/whole.json"
dest=$scratch/elsewhere-dest
expect 'a Go step whose result names another package: the runner has no verdict' "$runner_status" 3
expect 'a Go step whose result names another package: no verdict is published' \
  "$(test -e "$dest/verdict.tsv" && echo published || echo none)" none
expect "a Go step whose result names another package: its log, with that result, is at the destination" \
  "$(grep -c '"Package":"example.test/elsewhere"' "$dest/step-1.log" 2>/dev/null || true)" 1
expect "a Go step whose result names another package: its error log is at the destination" \
  "$(test -e "$dest/step-1.stderr.log" && echo there || echo missing)" there

jq '.steps[0].package_metadata["."].import_path = "example.test/recorded"' "$scratch/whole.json" >"$scratch/recorded.json"
FAKE_GO_TESTS=TestWhole runner recorded "$scratch/recorded.json"
dest=$scratch/recorded-dest
expect 'a whole-package Go step whose recorded import path is not the one Go lists: the runner has no verdict' "$runner_status" 3
expect 'a whole-package Go step whose recorded import path is not the one Go lists: no verdict is published' \
  "$(test -e "$dest/verdict.tsv" && echo published || echo none)" none
expect 'a whole-package Go step whose recorded import path is not the one Go lists: the runner names both' \
  "$(grep -cxF 'step 1: Go lists . as example.test/mod, but the client recorded example.test/recorded' "$scratch/recorded.log" || true)" 1
expect 'a whole-package Go step whose recorded import path is not the one Go lists: Go runs none of its tests' \
  "$(grep -c '"Action":"pass"' "$dest/step-1.log" 2>/dev/null || true)" 0

for field in product package_metadata; do
  jq --arg field "$field" '.steps[0] |= del(.[$field])' "$scratch/whole.json" >"$scratch/no-$field.json"
  FAKE_GO_TESTS=TestWhole runner "no-$field" "$scratch/no-$field.json"
  expect "a Go step without $field: the runner stops" "$runner_status" 3
  expect "a Go step without $field: the runner names the step" \
    "$(grep -cxF "Go steps that lack a product or a package's package_metadata: 1" "$scratch/no-$field.log" || true)" 1
  expect "a Go step without $field: no step begins" \
    "$(test -e "$scratch/no-$field-out/step-1.log" && echo began || echo none)" none
done
jq '.steps[0].package_metadata = {}' "$scratch/whole.json" >"$scratch/unrecorded.json"
FAKE_GO_TESTS=TestWhole runner unrecorded "$scratch/unrecorded.json"
expect 'a Go step whose package_metadata does not record its package: the runner stops' "$runner_status" 3
expect 'a Go step whose package_metadata does not record its package: the runner names the step' \
  "$(grep -cxF "Go steps that lack a product or a package's package_metadata: 1" "$scratch/unrecorded.log" || true)" 1
expect 'a Go step whose package_metadata does not record its package: no step begins' \
  "$(test -e "$scratch/unrecorded-out/step-1.log" && echo began || echo none)" none

exit "$failed"
