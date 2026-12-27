# The three medium tests that failed on the train's stage: main alone, the stage's merge and the branch in turn, twice.
stage=$(git -C "$root" rev-parse HEAD^)
declare -A at=([stage]=$stage [main]=$(git -C "$root" rev-parse "$stage^1") [branch]=$(git -C "$root" rev-parse "$stage^2"))
d=//packages/envoy/cmd/dispatch
tests=("$d:dispatch_checkout_builds_test" "$d:dispatch_merge_bot_recovery_test" "$d:dispatch_merge_bot_runtime_test" "$d:dispatch_twobuild_previous_test" "$d:dispatch_twobuild_same_test")
flags=(--config=ci --noshow_progress --remote_download_outputs=toplevel --keep_going)
stalls() { local kind; for kind in io cpu memory; do printf '%s %s ' "$kind" "$(awk '{split($NF, total, "="); printf "%s:%d ", $1, total[2] / 1000000}' "/sys/fs/cgroup/$kind.pressure" 2> /dev/null)"; done; awk '/^(usage_usec|throttled_usec)/ {printf "%s:%d ", $1, $2 / 1000000}' /sys/fs/cgroup/cpu.stat; }
for which in main stage branch; do
  git -C "$root" worktree add --quiet --detach "$work/$which" "${at[$which]}" || fail "no tree of $which"
  start=$(date +%s) code=0
  root=$work/$which bz 7200 build "${flags[@]}" "${tests[@]}" > "$out/build-$which.log" 2>&1 || code=$?
  say "built $which ${at[$which]}: exit $code in $(($(date +%s) - start)) s"
  root=$work/$which bz 120 shutdown > /dev/null 2>&1
done
df -h /work /dev/shm | tail -2
say "node: $(curl -fsS -m 5 -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/name 2> /dev/null || echo 'name UNKNOWN'), host $(hostname), $(nproc) CPUs for this process, $(grep -c ^processor /proc/cpuinfo) on the node, load $(cut -d' ' -f1-3 /proc/loadavg); $(grep -E '^MemTotal|^MemAvailable' /proc/meminfo | tr -s ' ' | tr '\n' ' ')"
python3 "$here/stalls.py" "$out/stalls.jsonl" "$work" & sampler=$!
trap 'kill $sampler 2> /dev/null' EXIT
for round in 1 2; do
  for which in main stage branch; do
    before=$(stalls) start=$(date +%s) code=0
    root=$work/$which bz 7200 test "${flags[@]}" --nocache_test_results --test_output=errors "${tests[@]}" > "$out/test-$which-$round.log" 2>&1 || code=$?
    say "ROUND $round $which: exit $code in $(($(date +%s) - start)) s"
    say "  stalled, seconds before: $before"
    say "  stalled, seconds after:  $(stalls)"
    python3 "$here/stalls.py" report "$out/stalls.jsonl" "$start" "$(date +%s)" | while IFS= read -r line; do say "  $which $round $line"; done
    grep -E '^//' "$out/test-$which-$round.log" | grep -E 'PASSED|FAILED|TIMEOUT' | grep -v 'test\.log' | tr -s ' ' | while IFS= read -r line; do say "  $which $round $line"; done
    logs=$(root=$work/$which bz 300 info --config=ci bazel-testlogs 2> /dev/null)
    tar -czhf "$out/logs-$which-$round.tgz" -C "$logs/packages/envoy/cmd" dispatch
    /work/bin/rt-store put "$out/logs-$which-$round.tgz" "$run_name/logs-$which-$round.tgz" > /dev/null 2>&1
    root=$work/$which bz 120 shutdown > /dev/null 2>&1
  done
done
