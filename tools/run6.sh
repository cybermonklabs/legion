#!/usr/bin/env bash
# run6.sh <folder>: commit the candidate and its control, push both to scratch branches, and test the candidate.
d=$1 r=/legion/workspaces/cybermonklabs/legion/infra-10507
e=//packages/envoy/internal/dispatch
python3 -I "$d/tools/commit.py" $r "$d/n6" "$(cat "$d/m6.commit")" "$d/n6.message" "$d/n6.commit" | tail -14
python3 -I "$d/tools/commit.py" $r "$d/k6" "$(cat "$d/n6.commit")" "$d/k6.message" "$d/k6.commit" | tail -1
c=$(cat "$d/n6.commit") k=$(cat "$d/k6.commit")
rm -f "$d/n6.log" "$d/n6.out"
for try in 1 2 3 4 5 6; do
  GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=pack.windowMemory GIT_CONFIG_VALUE_1=32m \
    git push origin "$c:refs/heads/scratch/INFRA-10507-journal-answer-2" "$k:refs/heads/scratch/INFRA-10507-journal-answer-2-control" > "$d/push6.out" 2>&1 && break
  echo "push try $try: $(tail -1 "$d/push6.out")"; sleep 20
done
echo "pushed $c and control $k at $(date -u +%H:%MZ)" | tee "$d/push6.done"
for try in 1 2 3; do
  "$LEGION_REMOTE_TEST" --ref "$c" --bazel //packages/envoy:go_vet_linux --bazel $e/mergewindow:mergewindow_test --bazel $e/mergewindow:mergewindow_check_states_test \
    --bazel $e/mergebot/mergebotgithub:mergebotgithub_test --bazel $e/store/advisorystore:advisorystore_test --bazel $e/store:store_test --out "$d/n6.log" > "$d/n6.out" 2>&1
  rc=$?
  [ -s "$d/n6.log" ] && break
  echo "candidate try $try ended $rc without a log: $(tail -1 "$d/n6.out" | cut -c1-200)"
done
echo "candidate exit $rc at $(date -u +%H:%MZ)"; tail -4 "$d/n6.out" | cut -c1-300
