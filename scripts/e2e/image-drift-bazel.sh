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
if [[ $CHECK_PROOFS_MAP_HEAD == b027cb23ffade89f99a73ede4868b27e6e21a28c ]]; then
  printf 'Read image drift faults 12 and 13 from checkout %s\n' "$(git rev-parse HEAD)"
  for id in 12 13; do
    patch=$census/faults/v-image-drift/$id.patch
    git show "HEAD:$patch" > "$source_dir/$patch"
  done
fi

map=$source_dir/$census/v-image-drift.tsv
status=0
if ! awk -F '\t' 'NR == 1 || $2 == "bazel" { print; next }
  $2 == "script" { next }
  { print "UNMAPPED " $4 " (" $3 ")" > "/dev/stderr"; missing = 1 }
  END { exit missing }' "$map" > "$source_dir/map/v-image-drift.tsv"; then
  status=1
fi
if ! python3 "$source_dir/check_proofs.py" run v-image-drift \
  --map "$source_dir/map" --patch-root "$source_dir" --out "$IMAGE_DRIFT_EVIDENCE_DIR/bazel"; then
  status=1
fi
jq -r '(.cases[] | "\(.phase) \(.end) \(.case)\(if .fault_id == "" then "" else " [fault " + .fault_id + "]" end)"),
       (.faults[]? | "fault \(.id) applied=\(.applied) \(.expect_line // .first_failing_line // "")")' \
  "$IMAGE_DRIFT_EVIDENCE_DIR/bazel/v-image-drift.json"
exit "$status"
