#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
cd "$root"
: "${CHECK_PROOFS_DRIVER_HEAD:?}" "${CHECK_PROOFS_MAP_HEAD:?}"
if [[ ${1:-} == --prepare && ( $# == 2 || $# == 3 ) ]]; then
  prepare_only=true
  source_dir=$2
  part=${3:-all}
else
  prepare_only=false
  : "${IMAGE_DRIFT_EVIDENCE_DIR:?}" "${RUNNER_TEMP:?}" "${CHECK_PROOFS_BAZEL_STARTUP:?}"
  part=${1:-all}
  (( $# <= 1 )) || exit 2
  source_dir=$(mktemp -d "$RUNNER_TEMP/image-drift-proof-inputs.XXXXXXXX")
  mkdir -p "$IMAGE_DRIFT_EVIDENCE_DIR"
fi
case "$part" in
  all|daemon|daemon-converted|daemon-converted-activity|daemon-converted-waits|agentrun|launcher|sandbox) ;;
  *) printf 'Unknown image drift Bazel part: %s\n' "$part" >&2; exit 2 ;;
esac
mkdir -p "$source_dir/map"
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
awk -F '\t' 'BEGIN { OFS = FS }
  $4 == "TestWhatAnAnswerMeansForTheReportAndForTheNextStart" { sub(/launcher_test_shard_1$/, "launcher_test_shard_4", $3) }
  $3 ~ /\/internal\/runtime\/sandbox:/ { sub(/:sandbox_test_shard_[0-9]+$/, ":sandbox_image_drift_test", $3) }
  NR == 1 || $2 == "bazel" { print; next }
  { print "UNMAPPED " $4 " (" $3 ")" > "/dev/stderr"; missing = 1 }
  END { exit missing }' "$map" > "$source_dir/map/v-image-drift.tsv"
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
if [[ $part != all ]]; then
  awk -F '\t' -v part="$part" '
    NR == 1 { print; next }
    {
      if ($3 ~ /\/internal\/runtime\/sandbox:/) group = "sandbox"
      else if ($3 ~ /\/internal\/agentrun:/) group = "agentrun"
      else if ($3 ~ /\/internal\/launcher:/) group = "launcher"
      else if ($3 ~ /\/internal\/daemon:/) {
        if ($4 ~ /EachHoldOfAConvertedWorker/) {
          group = $7 ~ /^10\.[345]$/ ? "daemon-converted-waits" : "daemon-converted-activity"
        } else if ($4 ~ /RoundSearchesForNoProcessOrJob/) {
          group = "daemon-converted-waits"
        } else {
          group = $4 ~ /Converted|BothThePluginWriter|ReportOfADeadAgent|AuthorityRefusal/ ? "daemon-converted" : "daemon"
        }
      } else {
        print "Unknown image drift Bazel target: " $3 > "/dev/stderr"
        unknown = 1
        next
      }
      if (group == part) { print; counts[$6]++ }
    }
    END {
      if (unknown || !counts["treatment"] || !counts["control"]) exit 1
    }' "$source_dir/map/v-image-drift.tsv" > "$source_dir/part.tsv"
  mv "$source_dir/part.tsv" "$source_dir/map/v-image-drift.tsv"
fi
if "$prepare_only"; then
  exit
fi

status=0
cp "$source_dir/map/v-image-drift.tsv" "$IMAGE_DRIFT_EVIDENCE_DIR/bazel-map.tsv"
if ! python3 "$source_dir/check_proofs.py" run v-image-drift \
  --map "$source_dir/map" --patch-root "$source_dir" --out "$IMAGE_DRIFT_EVIDENCE_DIR/bazel"; then
  status=1
fi
jq -r '(.cases[] | "\(.phase) \(.end) \(.case)\(if .fault_id == "" then "" else " [fault " + .fault_id + "]" end)"),
       (.faults[]? | "fault \(.id) applied=\(.applied) \(.expect_line // .first_failing_line // "")")' \
  "$IMAGE_DRIFT_EVIDENCE_DIR/bazel/v-image-drift.json"
exit "$status"
