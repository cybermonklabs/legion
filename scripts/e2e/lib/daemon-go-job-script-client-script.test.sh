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

submit script-only --step 'script:scripts/e2e/guard.sh' --env RESULTS_MANY_HEADS_BASELINE=abc --build-dispatch "DISPATCH_BIN=$base"
expect 'a script step: the client renders the Job' "$status" 0
expect "a script step: the step names the script, the script as its one result, and each tool of its doc's Tools: line once" \
  "$(jq -c .steps "$scratch/script-only/config.json")" \
  '[{"script":"scripts/e2e/guard.sh","tests":["scripts/e2e/guard.sh"],"tools":["go","bun","curl","pg_dump"]}]'
expect 'a script step: the configuration names each server the Job builds' \
  "$(jq -c .build_dispatch "$scratch/script-only/config.json")" "[{\"name\":\"DISPATCH_BIN\",\"commit\":\"$base\"}]"
expect 'a script step: Bazel is asked about no Go package' "$(grep -c '//mod:' "$FAKE_CALLS/bazel-query" || true)" 0
expect '--env takes a name without the LEGION_ prefix' "$(jq -r .env.RESULTS_MANY_HEADS_BASELINE "$scratch/script-only/config.json")" abc
expect "--env's name is not in the container's environment, which the Job's bootstrap reads" \
  "$(grep -c 'RESULTS_MANY_HEADS_BASELINE' "$scratch/script-only/job.yaml" || true)" 0

exit "$failed"
