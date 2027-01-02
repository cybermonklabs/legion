#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
: "${IMAGE_DRIFT_EVIDENCE_DIR:?}" "${LEGION_E2E_IMAGE:?}"

verify_live() {
  local name=$1 case
  shift
  local log="$IMAGE_DRIFT_EVIDENCE_DIR/live/$name/proof.log"
  for case in "$name" "$@"; do
    if ! awk -v want="--- PASS: $case (" '
      { gsub(/\026/, ""); sub(/^[[:space:]]+/, "") }
      index($0, want) == 1 { passes++ }
      END { exit passes != 1 }
    ' "$log"; then
      printf 'FAIL kind %s: no complete observation for %s\n' "$name" "$case" >&2
      return 1
    fi
  done
}

verify_only=false
if [[ ${1:-} == --verify ]]; then
  verify_only=true
  shift
fi
part=${1:-replacement}
if (( $# > 1 )); then
  printf 'usage: %s [--verify] [replacement|native|converted-{activity,reports,release,mixed}|admission|--admission-only]\n' "$0" >&2
  exit 2
fi
selection=()
case "$part" in
  replacement)
    test_name=TestImageDriftKind
    cases=(published dirty unpushed issue-completion project-release)
    ;;
  native)
    test_name=TestImageDriftNativeKind
    cases=(task-report-accepted task-removed-from-owner-plan kept-volume-report)
    ;;
  converted-activity)
    test_name=TestImageDriftConvertedKind
    cases=(active-turn unfinished-between-turns waiting-for-checks waiting-for-own-job launcher-state-unknown-after-restart)
    selection=("${cases[@]}")
    ;;
  converted-reports)
    test_name=TestImageDriftConvertedKind
    cases=(unanswered-saved-report process-exit-with-pending-report revoked-report-authority another-run-after-not-yet unreadable-report)
    selection=("${cases[@]}")
    ;;
  converted-release)
    test_name=TestImageDriftConvertedKind
    cases=(accepted-work replaced-attempt removed-task process-exit backlog-stops-with-report-pending undeclared-job)
    selection=("${cases[@]}")
    ;;
  converted-mixed)
    test_name=TestImageDriftConvertedKind
    cases=(report-clears-first writer-clears-first)
    selection=("${cases[@]}")
    ;;
  admission)
    test_name=TestImageDriftRefusalKind
    cases=(admission same-uid successor-uid failed-read)
    ;;
  --admission-only)
    test_name=TestInstalledEvictionAdmissionKind
    cases=()
    ;;
  *)
    printf 'Unknown image drift kind part: %s\n' "$part" >&2
    exit 2
    ;;
esac

if ! "$verify_only"; then
  out="$IMAGE_DRIFT_EVIDENCE_DIR/live"
  if ! AUTOMATIC_UPGRADE_KIND_EVIDENCE_DIR="$out" bash "$root/scripts/e2e/automatic-upgrade-kind.sh" --test "$test_name" "${selection[@]}"; then
    printf 'FAIL kind %s: the installed run did not finish successfully\n' "$test_name" >&2
    exit 1
  fi
fi
required=()
for case in "${cases[@]}"; do
  required+=("$test_name/$case")
done
verify_live "$test_name" "${required[@]}"
for case in "${cases[@]}"; do
  evidence="$IMAGE_DRIFT_EVIDENCE_DIR/live/$test_name/$case"
  jq -e '.steps | length > 0 and all(.[]; .ok == true)' "$evidence/report.json" >/dev/null ||
    { printf 'FAIL kind %s: no successful lifecycle steps for %s\n' "$test_name" "$case" >&2; exit 1; }
  jq -e 'type == "array" and length > 0' "$evidence/kubernetes.json" >/dev/null ||
    { printf 'FAIL kind %s: no Kubernetes requests for %s\n' "$test_name" "$case" >&2; exit 1; }
  if [[ $part == native ]]; then
    jq -e '.originalUid and .originalProcess.pid > 0 and .round.round and .attempt and .launch > 0 and .binding and .eviction.UID == .originalUid' \
      "$evidence/native-image-drift.json" >/dev/null ||
      { printf 'FAIL native: no original launch and eviction receipt for %s\n' "$case" >&2; exit 1; }
  fi
  if [[ $part == admission && $case != admission ]]; then
    jq -e '.Original and (.Calls | length > 0)' "$evidence/eviction-refusal.json" >/dev/null ||
      { printf 'FAIL admission: no eviction refusal receipt for %s\n' "$case" >&2; exit 1; }
  fi
done
if [[ $part == native ]]; then
  evidence="$IMAGE_DRIFT_EVIDENCE_DIR/live/$test_name/kept-volume-report"
  jq -e '.successorUid and .successorUid != .originalUid and .originalDisk.pvcUid and .originalDisk.pvUid
         and .successorDisk == .originalDisk and .savedBytes and .savedBytes == .readBytes and .quietUntil and .reportKey
         and any(.reportCalls[]; .status == 403 and .key != "")' \
    "$evidence/native-image-drift.json" >/dev/null ||
    { printf 'FAIL native: no saved report observed on the remounted volume\n' >&2; exit 1; }
fi
if [[ $part == admission || $part == --admission-only ]]; then
  log="$IMAGE_DRIFT_EVIDENCE_DIR/live/$test_name/proof.log"
  for observation in \
    'matching-owner-and-uid 201' \
    'foreign-owner-with-correct-uid 403' \
    'unknown-owner-with-correct-uid 403' \
    'missing-uid 403' \
    'wrong-uid 403' \
    'other-namespace 403' \
    'absent-target 404' \
    'same-name-successor-with-original-uid 403' \
    'empty-namespace 422' \
    'no-binding-control-allows-foreign-uid 201' \
    'policy-fault-6.1 201' \
    'policy-fault-6.2 201' \
    'policy-fault-6.3 404' \
    'policy-fault-6.4 201' \
    'policy-fault-6.5 409' \
    'policy-fault-6.6 409' \
    'policy-fault-7 201'; do
    read -r case code <<< "$observation"
    if ! awk -v case="$case:" -v status=" HTTP=$code " '
      { gsub(/\026/, ""); sub(/^[[:space:]]+/, "") }
      index($0, case) == 1 && index($0, status) { found++ }
      END { exit found != 1 }
    ' "$log"; then
      printf 'FAIL admission: need one recorded response for %s (HTTP %s)\n' "$case" "$code" >&2
      exit 1
    fi
  done
fi
if [[ $part == admission ]]; then
  control_log="$IMAGE_DRIFT_EVIDENCE_DIR/live/accept-forbidden-eviction/proof.log"
  awk '
    { gsub(/\026/, ""); sub(/^[[:space:]]+/, "") }
    /^--- FAIL: TestImageDriftRefusalKind\/same-uid \(/ { same++ }
    /^--- FAIL: TestImageDriftRefusalKind\/failed-read \(/ { unread++ }
    /accepted a refused eviction without proof:/ { assertions++ }
    /^FAIL$/ { terminal++ }
    END { exit !(same == 1 && unread == 1 && assertions == 2 && terminal == 1) }
  ' "$control_log" || { printf 'FAIL admission: the accept-all control lacks both failures\n' >&2; exit 1; }
fi
