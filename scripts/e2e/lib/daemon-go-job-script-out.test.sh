#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-out
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-out-fakes.sh
. "$lib/daemon-go-job-out-fakes.sh"
daemon_go_out_fixture

tmp="$scratch/a tmp"
mkdir -p "$tmp"
before=$(census "$tmp")
placed "$scratch" explicit-tmp "$tmp" --ref HEAD~1 --out explicit-tmp/out
expect 'a relative output away from the checkout, with TMPDIR: the client renders the Job' "$status" 0
expect "a relative output away from the checkout, with TMPDIR: the manifest is in the caller's directory" \
  "$(test -s "$scratch/explicit-tmp/out/job.yaml" && echo present || echo absent)" present
expect 'a relative output away from the checkout, with a TMPDIR whose path holds a space: the client works under it' \
  "$(worked_in "$tmp")" there
expect 'a relative output away from the checkout, with TMPDIR: the client leaves nothing new in TMPDIR' \
  "$(leaks "$tmp" "$before")" ''
expect "a relative output away from the checkout, with TMPDIR: the output's parent holds only the output" \
  "$(leaks "$scratch/explicit-tmp" '' out)" ''

placed "$scratch" missing-tmp '' --ref HEAD~1 --out missing-tmp/out
expect 'a relative output away from the checkout, without TMPDIR: the client refuses' "$status" 2
expect 'a relative output away from the checkout, without TMPDIR: the refusal names TMPDIR' \
  "$(grep -cw TMPDIR "$scratch/missing-tmp.log" || true)" 1
expect "a relative output away from the checkout, without TMPDIR: the output's parent stays absent" \
  "$(test ! -e "$scratch/missing-tmp" && echo absent || echo present)" absent

mkdir -p "$scratch/dot/out"
before=$(census "$scratch/dot")
placed "$scratch/dot/out" dot "$scratch/dot" --ref HEAD~1 --out .
expect '--out . with TMPDIR: the client renders the Job' "$status" 0
expect '--out . with TMPDIR: the manifest is in it' "$(test -s "$scratch/dot/out/job.yaml" && echo present || echo absent)" present
expect '--out . with TMPDIR: the client works under TMPDIR, outside the output' "$(worked_in "$scratch/dot" "$scratch/dot/out")" there
expect '--out . with TMPDIR: the client leaves nothing new beside it' "$(leaks "$scratch/dot" "$before")" ''

exit "$failed"
