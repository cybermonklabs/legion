#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-out-checkout
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-out-fakes.sh
. "$lib/daemon-go-job-out-fakes.sh"
daemon_go_out_fixture

placed "$scratch" in-checkout '' --out "$repo/evidence"
expect '--out in a clean checkout without TMPDIR: the client renders the Job' "$status" 0
expect '--out in a clean checkout without TMPDIR: Bazel reads that checkout, not a copy' "$(cut -d ' ' -f1 "$FAKE_CALLS/bazel")" "$repo"
expect '--out in a clean checkout without TMPDIR: the client leaves no work directory in it' "$(leftovers "$repo")" 0
rm -rf "$repo/evidence"

: >"$scratch/a-file"
placed "$scratch" under-a-file '' --out "$scratch/a-file/out"
expect '--out under a file without TMPDIR: the client refuses' "$status" 2
expect '--out under a file without TMPDIR: the refusal names where it could make no work directory' \
  "$(grep -qF -- "$scratch/a-file" "$scratch/under-a-file.log" && echo named || echo 'not named')" named

exit "$failed"
