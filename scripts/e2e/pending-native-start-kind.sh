#!/usr/bin/env bash
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
if [ "$#" -ne 0 ] || [[ ! ${LEGION_E2E_IMAGE:-} =~ @sha256:[0-9a-f]{64}$ ]] || [ -z "${PENDING_NATIVE_START_EVIDENCE_DIR:-}" ]; then
  echo 'usage: LEGION_E2E_IMAGE=image@sha256:digest PENDING_NATIVE_START_EVIDENCE_DIR=directory bash scripts/e2e/pending-native-start-kind.sh' >&2
  exit 2
fi
mkdir -p "$PENDING_NATIVE_START_EVIDENCE_DIR"
evidence=$(mktemp -d "$PENDING_NATIVE_START_EVIDENCE_DIR/kind.XXXXXXXX")
printf 'PENDING-NATIVE-START-EVIDENCE %s\n' "$evidence"
result=0
PENDING_NATIVE_START_EVIDENCE_DIR="$evidence" bash "$root/scripts/e2e/first-message-pod-kind.sh" --pending-native-start || result=$?
log=$evidence/proof.log
test=TestInstalledAddedAgentAcrossRestart
cases=(lost-pending-start no-restart restart no-room-restart lost-notification-restart already-issued-restart)
for case_name in "${cases[@]}"; do
  state=MISSING
  if [ -f "$log" ]; then
    state=$(awk -v name="$test/$case_name" '
      $3 == name && $1 == "---" {n++; result = substr($2, 1, length($2)-1)}
      END { if (n == 1) print result; else if (n > 1) print "FAIL"; else print "MISSING" }
    ' "$log")
  fi
  printf 'PENDING-NATIVE-START-CASE %s %s\n' "$case_name" "$state"
  if [ "$state" != PASS ]; then result=1; fi
done
for control in drop-authorized-start changed-binding premature-pod-replacement ineligible-launch publisher-only-repeat repeat-dispatch-wake \
  installed-sibling-report repeat-settled-totals "${cases[@]/#/pre-start-empty-}"; do
  state=MISSING
  if [ -f "$log" ]; then
    state=$(awk -v control="$control" '
      NF >= 3 && $(NF-2) == "PENDING-NATIVE-START-OBSERVED" && $(NF-1) == control {n++; result = $NF}
      END { if (n == 1 && result == "PASS") print result; else if (n > 0) print "FAIL"; else print "MISSING" }
    ' "$log")
  fi
  printf 'PENDING-NATIVE-START-CASE %s %s\n' "$control" "$state"
  if [ "$state" != PASS ]; then result=1; fi
done
exit "$result"
