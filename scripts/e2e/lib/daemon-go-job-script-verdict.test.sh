#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-verdict
daemon_go_script_repo
daemon_go_commit
daemon_go_settings "$scratch/settings.json"
base=cd99d1b266d76f2a70d85011d826b839708d2be0
server_sha=$(printf 'a built server\n' | sha256sum | cut -d ' ' -f1)

script_run() {
  local name=$1
  daemon_go_pod "$2" $'1\tscripts/e2e/guard.sh\tPASS\tscript' $'2\tscripts/e2e/proof.sh\tFAIL\tscript'
  mkdir -p "$FAKE_POD/artifacts/step-1"
  printf 'evidence\n' >"$FAKE_POD/artifacts/step-1/evidence.tgz"
  status=0
  TMPDIR="$scratch/tmp" client --out "$scratch/$name" --step 'script:scripts/e2e/guard.sh' --step 'script:scripts/e2e/proof.sh' \
    --build-dispatch "DISPATCH_BIN=$base" >"$scratch/$name.log" 2>&1 || status=$?
}
built() { jq -cn --argjson rows "$1" '{step_exit_codes: [0, 1], build_dispatch: $rows}'; }
row=$(jq -cn --arg commit "$base" --arg sha "$server_sha" '{name: "DISPATCH_BIN", commit: $commit, sha256: $sha}')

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
script_run unhashed "$(built "[$(jq -c '.sha256 = ""' <<<"$row")]")"
expect 'a run.json that records a build without its SHA-256: the client has no verdict' "$status" 3
script_run extra "$(built "[$row, {\"name\": \"OTHER_BIN\", \"commit\": \"$base\"}]")"
expect 'a run.json that records a build the Job was not asked for: the client has no verdict' "$status" 3
expect 'a run.json that records a build the Job was not asked for: the client prints no line for it' \
  "$(grep -c 'BUILD-DISPATCH OTHER_BIN' "$scratch/extra.log" || true)" 0

exit "$failed"
