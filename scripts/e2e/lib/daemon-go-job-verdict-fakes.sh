# shellcheck shell=bash
# shellcheck disable=SC2154 # daemon-go-job-fakes.sh, which the test sources first, sets lib, scratch, repo, git_env and origin.

# script_run NAME RUN has the client run a Job of two script steps, guard.sh and proof.sh, with a
# build of $base as DISPATCH_BIN, whose pod leaves RUN as run.json, PASS for guard.sh, FAIL for
# proof.sh, and an evidence archive for guard.sh alone. The client's output is in $scratch/NAME.log
# and its exit status in status.
# shellcheck disable=SC2034 # The caller reads status.
script_run() {
  local name=$1
  daemon_go_pod "$2" $'1\tscripts/e2e/guard.sh\tPASS\tscript' $'2\tscripts/e2e/proof.sh\tFAIL\tscript'
  mkdir -p "$FAKE_POD/artifacts/step-1"
  printf 'evidence\n' >"$FAKE_POD/artifacts/step-1/evidence.tgz"
  status=0
  TMPDIR="$scratch/tmp" client --out "$scratch/$name" --step 'script:scripts/e2e/guard.sh' --step 'script:scripts/e2e/proof.sh' \
    --build-dispatch "DISPATCH_BIN=$base" >"$scratch/$name.log" 2>&1 || status=$?
}

# built ROWS prints the run.json of those two steps, the second failing, with the build rows ROWS.
built() { jq -cn --argjson rows "$1" '{step_exit_codes: [0, 1], build_dispatch: $rows}'; }

# daemon_go_verdict_fixture commits the checkout of daemon_go_script_repo, writes its settings, and
# sets base, the commit the Job is asked to build, server_sha, the SHA-256 the pod reports for it,
# and row, the build row of run.json that names them.
# shellcheck disable=SC2034 # The callers read base, server_sha and row.
daemon_go_verdict_fixture() {
  daemon_go_script_repo
  mkdir -p "$repo/packages/envoy"
  printf 'module example.test/mod\n' >"$repo/packages/envoy/go.mod"
  daemon_go_commit
  daemon_go_settings "$scratch/settings.json"
  base=cd99d1b266d76f2a70d85011d826b839708d2be0
  server_sha=$(printf 'a built server\n' | sha256sum | cut -d ' ' -f1)
  row=$(jq -cn --arg commit "$base" --arg sha "$server_sha" '{name: "DISPATCH_BIN", commit: $commit, sha256: $sha}')
}
