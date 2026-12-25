#!/bin/bash
# run-12513-next.sh <head> [<prev>]: #12513's next head. Extracts the head and <prev> (default
# 03d37dcb), runs every tester attack (cmd/listener and internal/session) at both, the earlier
# rows and every test function the push adds or edits in cmd/listener and internal/session at the
# head, and the bus probe rows. Logs in send/r<head8>/.
set -u
S=/legion/scratch/tmp/infra9352-tester/send
REPO=/legion/workspaces/cybermonklabs/legion/infra-9352
HEAD=$1 PREV=${2:-03d37dcb85a7e60aad86bc7f3aa9a4568d9a9a41}
CB=${3:-$PREV}
R=$S/r${HEAD:0:8}; rm -rf "$R"; mkdir -p "$R"
export GOWORK=off CGO_ENABLED=1 GOFLAGS=-p=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
for c in "$HEAD" "$PREV"; do
  d=$S/t-${c:0:8}; [ -d "$d/packages/envoy" ] && continue
  mkdir -p "$d"; git -C "$REPO" archive "$c" packages/envoy go.work go.work.sum packages/daemon tools | tar -x -C "$d"
done
H=$S/t-${HEAD:0:8}/packages/envoy; P=$S/t-${PREV:0:8}/packages/envoy
for d in "$H" "$P"; do
  for f in tester_reaper_flip_attack_test.go tester_known_covers_attack_test.go tester_record_fields_attack_test.go tester_record_paths_attack_test.go tester_title_guess_attack_test.go tester_scope_writes_attack_test.go tester_expired_dir_attack_test.go tester_chunk_count_attack_test.go tester_expired_writers_attack_test.go tester_held_admin_refresh_attack_test.go tester_c9e3_attack_test.go tester_7c89_attack_test.go; do cp "$S/$f" "$d/cmd/listener/"; done
  if grep -q 'type ListedSession struct' "$d/internal/session/known.go"; then cp "$S/tester_touch_scope_attack_test.go" "$d/internal/session/"
  else cp "$S/tester_touch_scope_attack_listentry_test.go.txt" "$d/internal/session/tester_touch_scope_attack_test.go"; fi
  cp "$S/tester_c9e3_session_attack_test.go" "$S/tester_damaged_key_attack_test.go" "$S/tester_7c89_session_attack_test.go" "$d/internal/session/"
done
EARLIER='TestARecordBuiltAnswerShowsALegacyEntrysHeartbeatOnlyWhereThePrivateRuleShowsIt|TestAStoppedSessionIsJudgedByOneRegistrationsScope|TestAKeyedRetryAfterANarrowingTookTheLookupLaneStoresASecondHandoff|TestAKeyedRetryKeepsAHandoffStoredUnderTheOldID|TestANotFoundAnswerShowsARememberedHeartbeatOnlyWhereThePrivateRuleShowsItsRegistration|TestASendWhosePublishWasNeverAcknowledgedIsReadAsMaybeStored|TestAKeyedLookupFailureDoesNotClaimTheMessageMayBeStored|TestRecordViewsAnswerTheLastSeenOfTheSnapshotTheyAuthorized|TestRecordViewsAuthorizeTheSnapshotTheyExpose|TestAKeyedRepeatShowsOnlyAnAuthorizedStoredHandoffRecipient|TestConcurrentKeyedMarkedSendsKeepTheFirstStoredDestination|TestEveryBusUnavailableAnswerThatMayHaveStoredTheMessageSaysSo|TestRegistryPreservesAProbeLostBeforeItsBound|TestSendAnswersServiceUnavailableWhileTheBusIsUnreachable|TestASendAndAPublishAnswerABusThatStoppedAnsweringInsideTheBudget|TestAReapedEntrysHeartbeatReachesAKnownRecordOnlyWhereTheRecordsScopeCoversIt|TestAnInterestChangeWritesOntoAKnownRecordOnlyARegistrationItsScopeCovers|TestAMachineEntryWithNoRegistrationTimeHidesItsSessionLikeAnyEntry|TestAKeyedRetryThatAnEarlierBuildServesAfterThisBuildHandedTheKeyOffStoresASecondHandoff'
changed() {
  python3 - "$REPO" "$CB" "$HEAD" "$1" <<'PY'
import re, subprocess, sys
repo, prev, head, pkg = sys.argv[1:]
names = set()
files = subprocess.run(["git", "-C", repo, "diff", "--name-only", prev, head, "--", f"packages/envoy/{pkg}"], capture_output=True, text=True).stdout.split()
for f in files:
    if not f.endswith("_test.go") or "/" in f[len(f"packages/envoy/{pkg}/"):]:
        continue
    def funcs(rev):
        out = subprocess.run(["git", "-C", repo, "show", f"{rev}:{f}"], capture_output=True, text=True).stdout
        found, cur = {}, None
        for line in out.splitlines():
            m = re.match(r"^func (Test\w+)\(", line)
            if m:
                cur = m.group(1); found[cur] = []
            elif cur:
                found[cur].append(line)
        return {k: "\n".join(v) for k, v in found.items()}
    a, b = funcs(prev), funcs(head)
    names |= {n for n in b if a.get(n) != b[n]}
print("|".join(sorted(names)))
PY
}
run() {
  local label=$1 dir=$2 pkg=$3 re=$4
  [ -z "$re" ] && { echo "$label skipped (no tests)" >> "$R/results.txt"; return; }
  (cd "$dir" && flock /legion/scratch/tmp/infra9352.build.lock go test -race -count=1 -v -timeout 30m -run "$re" "$pkg") > "$R/$label.log" 2>&1
  echo "$label exit=$? $(date -u +%T)" >> "$R/results.txt"
}
CL=$(python3 $S/changed-e443.py cmd/listener); CS=$(python3 $S/changed-e443.py internal/session)
echo "changed cmd/listener: $CL" >> "$R/results.txt"; echo "changed internal/session: $CS" >> "$R/results.txt"
run attacks-head "$H" ./cmd/listener '^(TestTesterAttack|TestTesterObserve)'
run touch-head "$H" ./internal/session '^(TestTesterAttack|TestTesterObserve)'
run rows-head "$H" ./cmd/listener "^($EARLIER${CL:+|$CL})\$"
run session-rows-head "$H" ./internal/session "${CS:+^($CS)\$}"
run bus-head "$H" ./internal/bus '^(TestCoreProbeKeepsConnectionLossAfterItsDeadline|TestCoreProbeReturnsAQueuedReplyAfterItsDeadline)$'
run attacks-prev "$P" ./cmd/listener '^(TestTesterAttack|TestTesterObserve)'
run touch-prev "$P" ./internal/session '^(TestTesterAttack|TestTesterObserve)'
echo "all ended $(date -u +%T)" >> "$R/results.txt"
