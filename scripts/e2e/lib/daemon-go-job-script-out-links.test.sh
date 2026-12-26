#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-fakes.sh
. "$lib/daemon-go-job-fakes.sh"
daemon_go_fakes daemon-go-job-script-out-links
# shellcheck source-path=SCRIPTDIR source=daemon-go-job-out-fakes.sh
. "$lib/daemon-go-job-out-fakes.sh"
daemon_go_out_fixture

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
before=$(census "$scratch/actual")
placed "$scratch/caller" link-with-copy "$scratch/tmp" --ref HEAD~1 --out link/../copied
expect '--out link/../copied and an older ref: the client renders the Job' "$status" 0
expect '--out link/../copied and an older ref: the manifest is in actual/copied' \
  "$(test -s "$scratch/actual/copied/job.yaml" && echo there || echo elsewhere)" there
expect '--out link/../copied and an older ref: the client makes its checkout under TMPDIR' \
  "$(worked_in "$scratch/tmp")" there
expect '--out link/../copied and an older ref: the client leaves nothing new beside the output' \
  "$(leaks "$scratch/actual" "$before" copied)" ''

exit "$failed"
