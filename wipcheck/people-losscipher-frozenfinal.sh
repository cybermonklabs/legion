#!/usr/bin/env bash
# people-losscipher-frozenfinal.sh BASE: Gazelle and the three changed targets ten times, vet, then the proof with a slow client, a dead server and a login that times out
set -uo pipefail
base=$1; snap=$(mktemp -d)/base
git cat-file -e "$base^{commit}" 2>/dev/null || git fetch -q --no-tags origin "$base"
python3 -I - "$PWD/bazel/stage-change-base.py" "$base" "$snap" <<'PY' || { echo "FINAL_STAGE_EXIT 1"; exit 1; }
from pathlib import Path
import runpy, sys
runpy.run_path(sys.argv[1])["stage"](Path.cwd(), sys.argv[2], Path(sys.argv[3]), True, None)
PY
export LEGION_BASE_SHA="$base" LEGION_BASE_SNAPSHOTS="$snap"
if ! command -v bazel >/dev/null; then
  . .github/scripts/ci-tools.sh; tools=$(mktemp -d); ci_tools_fetch bazel "$tools/bazel" || exit "$?"; chmod +x "$tools/bazel"; export PATH="$tools:$PATH"
fi
B=(bazel --output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m)
E=(--repo_env=LEGION_BASE_SHA="$base" --repo_env=LEGION_BASE_SNAPSHOTS="$snap")
"${B[@]}" run --jobs=4 --local_resources=cpu=4 --local_resources=memory=6144 --spawn_strategy=local //:gazelle >/tmp/gz.log 2>&1; echo "FINAL_GAZELLE_EXIT $?"
git diff --quiet; echo "FINAL_BUILD_FILES_CURRENT_EXIT $?"
C=//packages/envoy/cmd/cipherd
"${B[@]}" test --build_tests_only --jobs=8 --local_test_jobs=3 --keep_going --spawn_strategy=local --test_output=errors --test_summary=short --runs_per_test=10 --nocache_test_results "${E[@]}" $C:cipherd_frozen_server_test $C:cipherd_list_look_test $C:cipherd_connection_cut_test >/tmp/bt.log 2>&1; echo "FINAL_TEST_EXIT $?"
grep -aE '^//|Stats over|^Executed|^ERROR|--- FAIL|_test\.go:[0-9]+: .*(ended with|want|timed out)|^panic' /tmp/bt.log | cut -c1-400 | tail -60
echo "FINAL_RUN_LOGS $(find -L "$TMPDIR/bazel" -path '*testlogs*run_*_of_10*' -name test.log 2>/dev/null | wc -l)"
"${B[@]}" shutdown
for tags in '' testhooks 'testhooks multiprocess'; do go -C packages/envoy vet -tags "$tags" ./cmd/cipherd/ >/tmp/v.log 2>&1; echo "FINAL_VET[$tags] $?"; grep -v '^#' /tmp/v.log | head -10; done
git apply wipcheck/people-losscipher-frozenscratch.sh; echo "FINAL_SCRATCH $?"
export GOMAXPROCS=12
one() {
  local name=$1 run=$2; shift 2
  env "$@" go -C packages/envoy test -tags testhooks -count=1 -v -timeout 420s -run "$run" ./cmd/cipherd/ >/tmp/one.log 2>&1; echo "PROOF $name EXIT $?"
  echo "PROOF $name failed writes $(grep -ac SCRATCH_FAILED_WRITE /tmp/one.log)"
  grep -aE '^--- |^(ok|FAIL|panic)|ended with|was refused|timed out waiting|undefined|\.go:[0-9]+:[0-9]+:' /tmp/one.log | grep -av 'SCRATCH_FAILED' | cut -c1-330 | sort -u | head -30
}
one slow '^(TestFrozenListChangeUsesExpiryWithoutAFalseProof|TestPresentOrRenewedFirstListBlocksAReplacement|TestRestartedProgramChangesListAfterAbsentLook|TestTheConnectionsOfAnEndedRightAreCutWithinTenSeconds|TestASignInThatWasJudgedBeforeTheEndIsCut)$' SCRATCH_SLOW=1
one dead-server '^TestFrozenListChangeUsesExpiryWithoutAFalseProof$' SCRATCH_AWAY=1
one timed-out '^TestScratch' SCRATCH_NONE=1
echo FINAL_DONE
