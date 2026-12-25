#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-out
daemon_go_script_repo
daemon_go_commit
daemon_go_settings "$scratch/settings.json"

placed() {
  local where=$1 name=$2 tmp=$3
  shift 3
  status=0
  (
    cd "$where"
    if [ -n "$tmp" ]; then export TMPDIR=$tmp; else unset TMPDIR; fi
    client --dry-run --step 'script:scripts/e2e/guard.sh' "$@"
  ) >"$scratch/$name.log" 2>&1 || status=$?
  [ "$status" = 0 ] || [ "$status" = 2 ] || cat "$scratch/$name.log" >&2
}
leftovers() { find "$1" -mindepth 1 -maxdepth 1 -name 'daemon-go-job.*' | wc -l; }

for tmp in "$scratch/tmp" ''; do
  mode=${tmp:+explicit-tmp}
  mode=${mode:-fallback}
  placed "$scratch" "$mode" "$tmp" --out "$mode/out"
  expect "a relative output away from the checkout ($mode): the client renders the Job" "$status" 0
  expect "a relative output away from the checkout ($mode): the manifest is in the caller's directory" \
    "$(test -s "$scratch/$mode/out/job.yaml" && echo present || echo absent)" present
  expect "a relative output away from the checkout ($mode): the client leaves no work directory beside the output" \
    "$(leftovers "$scratch/$mode")" 0
done

mkdir -p "$scratch/dot/out"
placed "$scratch/dot/out" dot '' --out .
expect '--out . without TMPDIR: the client renders the Job' "$status" 0
expect '--out . without TMPDIR: the manifest is in it' "$(test -s "$scratch/dot/out/job.yaml" && echo present || echo absent)" present
expect '--out . without TMPDIR: the client leaves no work directory beside it' "$(leftovers "$scratch/dot")" 0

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

mkdir -p "$scratch/actual/child" "$scratch/caller"
ln -s "$scratch/actual/child" "$scratch/caller/link"
placed "$scratch/caller" plain-relative "$scratch/tmp" --out ../actual/control
expect '--out ../actual/control from the caller: the manifest is there' \
  "$(test -s "$scratch/actual/control/job.yaml" && echo there || echo elsewhere)" there
placed "$scratch/caller" through-a-link "$scratch/tmp" --out link/../requested
expect '--out link/../requested, link naming actual/child: the client renders the Job' "$status" 0
expect '--out link/../requested: the manifest is in actual/requested, where the filesystem resolves the path' \
  "$(test -s "$scratch/actual/requested/job.yaml" && echo there || echo elsewhere)" there
expect '--out link/../requested: nothing is written in caller/requested' \
  "$(test -e "$scratch/caller/requested" && echo written || echo none)" none
placed "$scratch/caller" link-without-tmp '' --out link/../untemporary
expect '--out link/../untemporary without TMPDIR: the manifest is in actual/untemporary' \
  "$(test -s "$scratch/actual/untemporary/job.yaml" && echo there || echo elsewhere)" there
expect '--out link/../untemporary without TMPDIR: the client leaves no work directory beside it' "$(leftovers "$scratch/actual")" 0

exit "$failed"
