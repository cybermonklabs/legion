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

runner_config '{"dir": "mod", "packages": ["."], "whole_package": true, "tests": [], "pg_stat_tests": []}' >"$scratch/whole.json"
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

exit "$failed"
