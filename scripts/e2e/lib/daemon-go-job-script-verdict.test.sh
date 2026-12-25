#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-verdict
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-verdict-fakes.sh
. "$lib/daemon-go-job-verdict-fakes.sh"
daemon_go_verdict_fixture

script_run ran "$(built "[$row]")"
expect 'two script steps, the second failing: the client exits 1' "$status" 1
[ "$status" = 1 ] || cat "$scratch/ran.log" >&2
expect 'two script steps: the client passes the first' "$(grep -cx 'PASS script:scripts/e2e/guard.sh' "$scratch/ran.log" || true)" 1
expect 'two script steps: the client fails the second, with its status and log' \
  "$(grep -cxF "FAIL script:scripts/e2e/proof.sh exit 1, its output in $scratch/ran/step-2.log" "$scratch/ran.log" || true)" 1
expect 'two script steps: the client names the server the Job built' \
  "$(grep -cxF "BUILD-DISPATCH DISPATCH_BIN commit $base sha256 $server_sha" "$scratch/ran.log" || true)" 1
missing=$(grep -F "$scratch/ran/artifacts/step-2/evidence.tgz" "$scratch/ran.log" || true)
expect 'a script step that left no evidence archive: one line names the archive' "$(grep -c . <<<"$missing" || true)" 1
expect "a script step that left no evidence archive: that line names the step's log" \
  "$(grep -qF "$scratch/ran/step-2.log" <<<"$missing" && echo named || echo 'not named')" named
expect 'a script step that left its evidence archive: the client names none missing' \
  "$(grep -cF "$scratch/ran/artifacts/step-1/evidence.tgz" "$scratch/ran.log" || true)" 0

script_run unbuilt "$(built '[]')"
expect 'a run.json that records no build the Job was asked for: the client has no verdict' "$status" 3

exit "$failed"
