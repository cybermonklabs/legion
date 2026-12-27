#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-runner-unread
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-runner-fakes.sh
. "$lib/daemon-go-job-runner-fakes.sh"
daemon_go_psql
daemon_go_origin
daemon_go_go_faults
daemon_go_runner_fixture

runner_config '{"dir": "mod", "packages": ["."], "whole_package": true, "tests": [], "pg_stat_tests": [],
  "product": "ordinary", "package_metadata": {".": {"dir": "mod", "import_path": "example.test/mod"}}}' >"$scratch/whole.json"
FAKE_GO_TESTS=TestWhole MALFORMED_GO=1 runner malformed "$scratch/whole.json"
dest=$scratch/malformed-dest
expect 'a whole-package Go step whose output does not parse: the runner has no verdict' "$runner_status" 3
expect 'a whole-package Go step whose output does not parse: no verdict is published' \
  "$(test -e "$dest/verdict.tsv" && echo published || echo none)" none
expect 'a whole-package Go step whose output does not parse: its log, with that output, is at the destination' \
  "$(grep -cx NOT_A_GO_EVENT "$dest/step-1.log" 2>/dev/null || true)" 1
expect "a whole-package Go step whose output does not parse: its error log, with Go's stderr, is at the destination" \
  "$(grep -cx GO_STDERR_MARK "$dest/step-1.stderr.log" 2>/dev/null || true)" 1
GO_LIST_FAILS=1 runner unlisted "$scratch/whole.json"
dest=$scratch/unlisted-dest
expect 'a whole-package Go step whose tests Go cannot list: the runner has no verdict' "$runner_status" 3
expect 'a whole-package Go step whose tests Go cannot list: its error log, with what Go said, is at the destination' \
  "$(grep -cx GO_LIST_STDERR "$dest/step-1.stderr.log" 2>/dev/null || true)" 1
expect 'a whole-package Go step whose tests Go cannot list: its log is at the destination' \
  "$(test -e "$dest/step-1.log" && echo there || echo missing)" there

exit "$failed"
