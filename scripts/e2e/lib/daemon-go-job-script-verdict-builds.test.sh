#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-verdict-builds
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-verdict-fakes.sh
. "$lib/daemon-go-job-verdict-fakes.sh"
daemon_go_verdict_fixture

script_run unhashed "$(built "[$(jq -c '.sha256 = ""' <<<"$row")]")"
expect 'a run.json that records a build without its SHA-256: the client has no verdict' "$status" 3
script_run extra "$(built "[$row, {\"name\": \"OTHER_BIN\", \"commit\": \"$base\"}]")"
expect 'a run.json that records a build the Job was not asked for: the client has no verdict' "$status" 3
expect 'a run.json that records a build the Job was not asked for: the client prints no line for it' \
  "$(grep -c 'BUILD-DISPATCH OTHER_BIN' "$scratch/extra.log" || true)" 0

exit "$failed"
