#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-out
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-out-fakes.sh
. "$lib/daemon-go-job-out-fakes.sh"
daemon_go_out_fixture

placed "$scratch" explicit-tmp "$scratch/tmp" --ref HEAD~1 --out explicit-tmp/out
expect 'a relative output away from the checkout, with TMPDIR: the client renders the Job' "$status" 0
expect "a relative output away from the checkout, with TMPDIR: the manifest is in the caller's directory" \
  "$(test -s "$scratch/explicit-tmp/out/job.yaml" && echo present || echo absent)" present
expect 'a relative output away from the checkout, with TMPDIR: the client works under TMPDIR' "$(worked_in "$scratch/tmp")" there
expect 'a relative output away from the checkout, with TMPDIR: the client leaves no work directory there' \
  "$(leftovers "$scratch/tmp")" 0

placed "$scratch" fallback '' --ref HEAD~1 --out fallback/out
expect 'a relative output away from the checkout, without TMPDIR: the client renders the Job' "$status" 0
expect "a relative output away from the checkout, without TMPDIR: the manifest is in the caller's directory" \
  "$(test -s "$scratch/fallback/out/job.yaml" && echo present || echo absent)" present
expect 'a relative output away from the checkout, without TMPDIR: the client works beside the output, not in it' \
  "$(worked_in "$scratch/fallback" "$scratch/fallback/out")" there
expect 'a relative output away from the checkout, without TMPDIR: the client leaves no work directory beside the output' \
  "$(leftovers "$scratch/fallback")" 0

mkdir -p "$scratch/dot/out"
placed "$scratch/dot/out" dot '' --ref HEAD~1 --out .
expect '--out . without TMPDIR: the client renders the Job' "$status" 0
expect '--out . without TMPDIR: the manifest is in it' "$(test -s "$scratch/dot/out/job.yaml" && echo present || echo absent)" present
expect '--out . without TMPDIR: the client works beside it, not in it' "$(worked_in "$scratch/dot" "$scratch/dot/out")" there
expect '--out . without TMPDIR: the client leaves no work directory beside it' "$(leftovers "$scratch/dot")" 0

exit "$failed"
