#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-client-script
daemon_go_script_repo
daemon_go_commit
daemon_go_settings "$scratch/settings.json"
base=cd99d1b266d76f2a70d85011d826b839708d2be0

# same LABEL FILE FILTER WANT expects jq's FILTER of FILE to equal the JSON WANT as values, whatever the
# order of their keys, and prints what it read when it does not.
same() {
  local label=$1 file=$2 filter=$3 want=$4 got equal
  got=$(jq -c "$filter" "$file" 2>&1) || got="unreadable: $got"
  equal=$(jq -n --argjson got "$got" --argjson want "$want" '$got == $want' 2>/dev/null) || equal=false
  expect "$label" "$equal" true
  [ "$equal" = true ] || printf '  read %s\n' "$got" >&2
}

submit script-only --step 'script:scripts/e2e/guard.sh' --env RESULTS_MANY_HEADS_BASELINE=abc --build-dispatch "DISPATCH_BIN=$base"
expect 'a script step: the client renders the Job' "$status" 0
same "a script step: the step names the script, the script as its one result, and each tool of its doc's Tools: line and each case of its Cases: line once" \
  "$scratch/script-only/config.json" '.steps | map(.tools |= sort)' \
  '[{"script": "scripts/e2e/guard.sh", "tests": ["scripts/e2e/guard.sh"], "tools": ["bun", "curl", "go", "pg_dump"], "cases": ["the-first-case", "the-second-case"]}]'
same 'a script step: the configuration names each server the Job builds' \
  "$scratch/script-only/config.json" '.build_dispatch' "[{\"name\": \"DISPATCH_BIN\", \"commit\": \"$base\"}]"
expect 'a script step: Bazel is asked about no Go package' "$(grep -c '//mod:' "$FAKE_CALLS/bazel-query" || true)" 0
expect '--env takes a name without the LEGION_ prefix' "$(jq -r .env.RESULTS_MANY_HEADS_BASELINE "$scratch/script-only/config.json")" abc
expect "--env's name is not in the container's environment, which the Job's bootstrap reads" \
  "$(grep -c 'RESULTS_MANY_HEADS_BASELINE' "$scratch/script-only/job.yaml" || true)" 0

exit "$failed"
