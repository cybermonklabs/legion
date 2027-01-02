#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
: "${CHECK_PROOFS_DRIVER_HEAD:?}" "${CHECK_PROOFS_MAP_HEAD:?}" "${CHECK_PROOFS_BAZEL_STARTUP:?}"
: "${IMAGE_DRIFT_EVIDENCE_DIR:?}" "${RUNNER_TEMP:?}"
source_dir=$(mktemp -d "$RUNNER_TEMP/image-drift-proof-inputs.XXXXXXXX")
mkdir -p "$IMAGE_DRIFT_EVIDENCE_DIR" "$source_dir/map"
for pin in "$CHECK_PROOFS_DRIVER_HEAD" "$CHECK_PROOFS_MAP_HEAD"; do
  [[ $pin =~ ^[a-f0-9]{40}$ ]]
  git cat-file -e "$pin^{commit}" 2>/dev/null || git fetch --depth=1 --no-tags origin "$pin"
done

git show "$CHECK_PROOFS_DRIVER_HEAD:scripts/check-proofs/check_proofs.py" > "$source_dir/check_proofs.py"
census=tests/census/infra-3570
git archive "$CHECK_PROOFS_MAP_HEAD" "$census/v-image-drift.tsv" "$census/faults/v-image-drift" |
  tar -x -C "$source_dir"
if [[ $CHECK_PROOFS_MAP_HEAD == 77c6d4c33d74cad8beeb06b8140e4faab5ee26db ]]; then
  printf 'Read ported image drift faults from checkout %s\n' "$(git rev-parse HEAD)"
  for id in 1 2 12 12.3 13; do
    patch=$census/faults/v-image-drift/$id.patch
    git show "HEAD:$patch" > "$source_dir/$patch"
  done
fi

map=$source_dir/$census/v-image-drift.tsv
status=0
if ! awk -F '\t' 'BEGIN { OFS = FS }
  $4 == "TestWhatAnAnswerMeansForTheReportAndForTheNextStart" { sub(/launcher_test_shard_1$/, "launcher_test_shard_4", $3) }
  NR == 1 || $2 == "bazel" { print; next }
  $2 == "script" { next }
  { print "UNMAPPED " $4 " (" $3 ")" > "/dev/stderr"; missing = 1 }
  END { exit missing }' "$map" > "$source_dir/map/v-image-drift.tsv"; then
  status=1
fi
if [[ $CHECK_PROOFS_MAP_HEAD == 77c6d4c33d74cad8beeb06b8140e4faab5ee26db ]]; then
  map_out=$source_dir/map/v-image-drift.tsv
  read -r check_hash _ < <(sed -n '2p' "$map_out")
  daemon=//packages/daemon/internal/daemon:daemon_test_shard_110
  launcher=//packages/daemon/internal/launcher:launcher_test_shard
  retirement=TestAPodUpdateKeepsAnAuthorityRefusalUntilItsLaunchEndsOrReports
  printf '%s\tbazel\t%s\t%s\t-\ttreatment\t-\t-\n' \
    "$check_hash" "$daemon" "$retirement" \
    "$check_hash" "$daemon" TestConvertedPodUpdateObsoleteReports \
    "$check_hash" "$daemon" TestConvertedPodUpdateDeliversReportAfterProcessExit \
    "$check_hash" "${launcher}_2" TestANewRunAfterNotYetKeepsTheOldReportWithoutAHold \
    "$check_hash" "${launcher}_7" TestTheReplacementPodReadsTheSavedReportWithoutResendingIt >> "$map_out"
  printf '%s\tbazel\t%s\t%s\t%s\tcontrol\t12.3\t%s\n' \
    "$check_hash" "$daemon" "$retirement" another_daemon_retires_the_launch,retirement_survives_a_daemon_restart,successor_binds,the_task_pass_retires_the_launch \
    "$census/faults/v-image-drift/12.3.patch" >> "$map_out"
fi
cp "$source_dir/map/v-image-drift.tsv" "$IMAGE_DRIFT_EVIDENCE_DIR/bazel-map.tsv"
if ! python3 "$source_dir/check_proofs.py" run v-image-drift \
  --map "$source_dir/map" --patch-root "$source_dir" --out "$IMAGE_DRIFT_EVIDENCE_DIR/bazel"; then
  status=1
fi
jq -r '(.cases[] | "\(.phase) \(.end) \(.case)\(if .fault_id == "" then "" else " [fault " + .fault_id + "]" end)"),
       (.faults[]? | "fault \(.id) applied=\(.applied) \(.expect_line // .first_failing_line // "")")' \
  "$IMAGE_DRIFT_EVIDENCE_DIR/bazel/v-image-drift.json"
exit "$status"
