#!/usr/bin/env bash
# 2.10 labels + S3 control on legacycap_test + fixed scripts/legionfacts/api/dispatch_test at 8df3c00b.
set -Eeuo pipefail
head=${1:?} tree=${2:?} base=${3:?}
proof=/work/tester-proof work=${TMPDIR:-/work/tmp}/tester
mkdir -p "$proof/bin" "$work"
cd "${RT_ROOT:?}"
[[ $(git rev-parse HEAD) == "$head" && $(git rev-parse 'HEAD^{tree}') == "$tree" ]] || { echo 'checkout is not the pinned head' >&2; exit 65; }
git diff --exit-code HEAD --
printf '%s\n' "$head" "$tree" "$base" > "$proof/source"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$proof/bin/bazel"
chmod +x "$proof/bin/bazel"
export LEGION_BASE_SHA=$base LEGION_BASE_SNAPSHOTS=$work/base-snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$LEGION_BASE_SHA" "$LEGION_BASE_SNAPSHOTS"
bazel=("$proof/bin/bazel" --output_user_root="$work/bazel" --host_jvm_args=-Xmx2048m)
flags=(--config=ci --nocache_test_results --jobs=8 --local_test_jobs=1 --local_resources=memory=14000
  "--repo_env=LEGION_BASE_SHA=$LEGION_BASE_SHA" "--repo_env=LEGION_BASE_SNAPSHOTS=$LEGION_BASE_SNAPSHOTS"
  --test_output=all --nobuild_event_json_file_path_conversion)
logs=$("${bazel[@]}" info --config=ci bazel-testlogs 2> "$proof/bazel-info.log")

run_label() { # name wanted-exit label [extra bazel args...]
  local name=$1 want=$2 label=$3; shift 3
  local exit=0
  "${bazel[@]}" test "${flags[@]}" "$@" --build_event_json_file="$proof/$name-bep.json" "$label" > "$proof/$name.log" 2>&1 || exit=$?
  printf '%s\n' "$exit" > "$proof/$name-exit"
  local rel=${label#//}; rel=${rel/:/\/}
  mkdir -p "$proof/$name"
  cp -L "$logs/$rel/"test.{log,xml} "$proof/$name/" 2>/dev/null || true
  printf 'tester: %s exit=%s want=%s\n' "$name" "$exit" "$want"
  grep -hE '^=== RUN|--- (PASS|FAIL|SKIP)|database_skips|(PASSED|FAILED|TIMEOUT|NO STATUS) ' "$proof/$name.log" | tr -d '\026' | tail -n 30 || true
  [[ $exit == "$want" ]] || bad=1
}

bad=0
# 1. Clean 2.10 labels (c-stream and c-order 2.10 rows)
run_label legacycap-head 0 //packages/envoy/internal/bus/legacycap:legacycap_test
run_label outbox-natslive-head 0 //packages/envoy/internal/dispatch/outbox:outbox_natslive_test

# 2. Fixed script + restored legionfacts + API privacy + cmd/dispatch c-order roots
run_label compose-nats-token 0 //packages/envoy/deploy/scripts:compose_nats_token_test
run_label legionfacts 0 //packages/envoy/internal/dispatch/legionfacts:legionfacts_test
run_label api-privacy 0 //packages/envoy/internal/dispatch/api:api_test '--test_arg=-test.run=^TestTheValueIsInNoReadOfTheEvent$'
run_label cmd-dispatch-reply 0 //packages/envoy/cmd/dispatch:dispatch_test '--test_arg=-test.run=^(TestTheOutboxSendsNothingWhileItsInboxIsRefused|TestALostOutboxConnectionLeavesDispatchReady|TestAStartingDispatchWhoseInboxIsRefusedNeverAnswersReady|TestADispatchStartedWhileNATSIsDownServesAndItsOutboxSendsOnceConfirmed|TestASessionsForgedCommitAnswerCountsNoOutboxEventPublished|TestAGrantWithdrawnMidScanStopsTheScanUntilTheReplyPathConnectsAgain|TestTheProbesFollowTheReplyPathsSettledOutcome|TestOnlyTheOutboxsConnectionTakesDispatchsInbox|TestAnAcknowledgedSendIsObservedInTheSendHistogram|TestShutdownWaitsForTheOutboxToReleaseThePublisherHold)$'
run_label cmd-dispatch-reads 0 //packages/envoy/cmd/dispatch:dispatch_test '--test_arg=-test.run=^(TestAKeptCopyReachesItsHolderInOrderWhileDispatchsSharedConnectionIsCut|TestAProcessWhoseOutboxConnectionFailsInAPassGivesThePublisherToTheOther|TestAControllersClaimWakesItsPendingFeedOnDispatchsOwnWiring|TestAProcessStartedWhileNATSIsDownServesAndConnectsLater)$'

# 3. S3 negative control on legacycap_test (real 2.10.29 server)
python3 - <<'PY'
p = 'packages/envoy/internal/bus/stream.go'
s = open(p).read()
old = '\treturn serverDefaultsAnUnsetCap(version), nil\n'
new = '\tif major, minor, _, _, ok := natsversion.Parse(version); !ok || major < 2 || (major == 2 && minor < 14) {\n\t\treturn false, fmt.Errorf("bus: the server %s knows no fast batch", version)\n\t}\n\treturn serverDefaultsAnUnsetCap(version), nil\n'
assert s.count(old) == 1
open(p, 'w').write(s.replace(old, new, 1))
PY
run_label legacycap-s3 3 //packages/envoy/internal/bus/legacycap:legacycap_test '--test_arg=-test.run=^TestTheListenerServesTheStreamOnA210ServerAsAtTheBase$'
git checkout -- packages/envoy/internal/bus/stream.go

git status --porcelain | tee "$proof/status-after"
[[ ! -s "$proof/status-after" ]] || bad=1
"${bazel[@]}" shutdown
exit "$bad"
