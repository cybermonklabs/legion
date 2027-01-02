#!/usr/bin/env bash
set -euo pipefail

if [[ $# != 2 ]]; then
  echo "usage: $0 CHECK OUTPUT_DIRECTORY" >&2
  exit 2
fi
check=$1
out=$2
case "$check" in
  v-pending-native-start) ;;
  *) printf 'Unknown check %s\n' "$check" >&2; exit 2 ;;
esac
root=$(git rev-parse --show-toplevel)
cd "$root"
mkdir -p "$out"
out=$(realpath "$out")
proofs=29c7331a4eb0046dea8fa19f9c930d5ec916c20e
census=b027cb23ffade89f99a73ede4868b27e6e21a28c
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

for revision in "$proofs" "$census"; do
  if ! git cat-file -e "$revision^{commit}"; then
    git fetch --no-tags --filter=blob:none origin "$revision"
  fi
done
map=tests/census/infra-3570
git archive "$proofs" scripts/check-proofs/check_proofs.py | tar -x -C "$work"
git archive "$census" "$map/$check.tsv" "$map/faults/$check" | tar -x -C "$work"
rows=$work/$map/$check.tsv
printf 'tested=%s\nproof_runner=%s\ncensus=%s\n' "$(git rev-parse HEAD)" "$proofs" "$census" | tee "$out/inputs.txt"
cp scripts/e2e/controls/pending-native-start/premature-pod-replacement.patch "$work/$map/faults/$check/6.patch"

sed 's/^Expect:.*/Expect: the finder miss must hold the unaccounted generation:/' \
  "$work/$map/faults/$check/3.patch" > "$work/$map/faults/$check/finder-miss-live-original.patch"
sed 's/^Expect:.*/Expect: AssertionError: 0 != 1.*\\[filtered\\]/' \
  "$work/$map/faults/$check/7.1.patch" >"$work/$map/faults/$check/7.1.patch.next"
mv "$work/$map/faults/$check/7.1.patch.next" "$work/$map/faults/$check/7.1.patch"
awk -F '\t' '
  $2 == "none" && $4 == "TestTaskBootRecoveryPreservesAnIssuedGenerationWhenTheFinderMisses" {
    target = "//packages/daemon/internal/daemon:daemon_real_task_process_test";
    print $1, "bazel", target, $4, "LocatedOriginal,NeverIssuedReservation,FinderMissWithLiveOriginal", $6, $7, $8;
    print $1, "bazel", target, $4, "FinderMissWithLiveOriginal", "control", "finder-miss-live-original", "tests/census/infra-3570/faults/v-pending-native-start/finder-miss-live-original.patch";
    next;
  }
  $2 == "none" && $4 == "TestInstalledAddedAgentAcrossRestart" { next }
  $3 == "//packages/daemon/internal/runtime/sandbox:sandbox_test_shard_3" &&
    $4 == "TestSandboxFindsTheRecordedTaskGenerationAfterDaemonRestart" {
    # The shard requires its complete inventory. The test part shares its binary and accepts a case filter.
    $3 = "//packages/daemon/internal/runtime/sandbox:sandbox_postgres_test";
  }
  { print }
' OFS='\t' "$rows" > "$rows.next"
mv "$rows.next" "$rows"
cp "$rows" "$out/cases.tsv"
(
  cd "$work/$map/faults/$check"
  sha256sum -- *.patch
) > "$out/faults.sha256"

status=0
CHECK_PROOFS_MAP_HEAD=$census CHECK_PROOFS_DRIVER_HEAD=$proofs \
  python3 "$work/scripts/check-proofs/check_proofs.py" run "$check" \
  --map "$work/$map" --patch-root "$work" --out "$out" || status=$?
jq -r '(.cases[] | ["CASE", .phase, .end, .target, .case, .fault_id] | @tsv),
       (.faults[] | ["FAULT", .id, (.applied|tostring), .first_failing_line] | @tsv),
       (.issues[] | ["FAIL", .reason, .detail] | @tsv)' "$out/$check.json"
exit "$status"
