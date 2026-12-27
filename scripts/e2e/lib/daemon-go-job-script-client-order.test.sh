#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-client-order
daemon_go_script_repo
daemon_go_commit
daemon_go_settings "$scratch/settings.json"

submit go-then-script --step 'mod:.:TestA' --step 'script:scripts/e2e/proof.sh'
expect 'a Go step, then a script step: the client renders the Job' "$status" 0
expect 'a Go step, then a script step: the Job keeps their order' \
  "$(jq -c '[.steps[] | .dir // .script]' "$scratch/go-then-script/config.json")" '["mod","scripts/e2e/proof.sh"]'
expect 'a Go step beside a script step: Bazel is asked about its package' \
  "$(grep -qF '//mod:*' "$FAKE_CALLS/bazel-query" && echo asked || echo 'not asked')" asked
expect "a script step: the tools of its doc's Tools: line" "$(jq -c '.steps[1].tools' "$scratch/go-then-script/config.json")" '["git","tar"]'
expect 'a Go step: the configuration names no server to build' "$(jq -c .build_dispatch "$scratch/go-then-script/config.json")" '[]'

submit script-then-go --step 'script:scripts/e2e/proof.sh' --step 'mod:.:TestA'
expect 'a script step, then a Go step: the client renders the Job' "$status" 0
expect 'a script step, then a Go step: the Job keeps their order' \
  "$(jq -c '[.steps[] | .dir // .script]' "$scratch/script-then-go/config.json")" '["scripts/e2e/proof.sh","mod"]'

exit "$failed"
