#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

work=$scratch/recorded-run
mkdir -p "$work/recorded" "$scratch/fx-third-party" "$scratch/fx-empty" "$scratch/fx-bad" "$scratch/fx-cases"
printf 'not the recorded bytes\n' >"$scratch/fx-third-party/c.dump"
jq -n '{cases: [{case: "c", file: "c.dump", sha256: "0000", project: "PROOF", producers: [{commit: "abc"}]}]}' >"$scratch/fx-third-party/manifest.json"
printf 'not a manifest\n' >"$scratch/fx-bad/x.manifest.json"
jq -n '{cases: ["not a case"]}' >"$scratch/fx-cases/manifest.json"
fixture_dirs=("$scratch/fx-third-party" "$scratch/fx-empty" "$scratch/fx-bad" "$scratch/fx-cases")
old_commit=abc
: >"$checks_file"
recorded_loaded=''
load_recorded
verify_recorded 0
verify_recorded 1
verify_recorded 2
verify_recorded 3
expect 'a manifest with no read-back says nothing of its suspended claims' "$(sed -n 1p "$work/recorded/list.jsonl" | jq -c .manifest_suspended)" null
expect 'a dump whose SHA-256 differs is UNKNOWN' "$(jq -r .status "$work/recorded/0.json")" UNKNOWN
expect 'a directory with no manifest is UNKNOWN' "$(jq -r .status "$work/recorded/1.json")" UNKNOWN
expect 'a manifest that does not read is listed, not skipped' "$(wc -l <"$work/recorded/list.jsonl" | tr -d ' ')" 4
expect 'a manifest that does not read is UNKNOWN with its reason' \
  "$(jq -r '"\(.status): \(.reason)"' "$work/recorded/2.json")" 'UNKNOWN: the manifest does not read as a v36-forward-repair/1 manifest'
expect 'a cases[] entry that does not read is UNKNOWN with its reason' \
  "$(jq -r '"\(.status): \(.reason)"' "$work/recorded/3.json")" 'UNKNOWN: this case of the manifest does not read as {case, file, sha256, project, producers}'
recorded_checks >/dev/null 2>&1
expect 'each unusable entry adds an UNKNOWN check' "$(jq -s '[.[] | select(.holds == null)] | length' "$checks_file")" 4

judges_wrong
