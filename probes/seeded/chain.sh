# One medium test at this head and at its parent on main, in turn, each uncached, alone on the machine.
t=//packages/daemon/internal/daemon:daemon_step_models_chain_test
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --local_resources=cpu=4 --local_resources=memory=7992)
head=$(git -C "$root" rev-parse HEAD^)
declare -A at=([head]=$head [parent]=$(git -C "$root" rev-parse "$head^"))
for which in parent head; do
  git -C "$root" worktree add --quiet --detach "$work/$which" "${at[$which]}" || fail "no tree of $which"
  root=$work/$which bz 7200 build "${flags[@]}" "$t" > "$out/build-$which.log" 2>&1 || fail "$which does not build: $(tail -5 "$out/build-$which.log")"
  root=$work/$which bz 120 shutdown > /dev/null 2>&1
done
for round in 1 2 3; do
  for which in parent head; do
    code=0
    root=$work/$which bz 3000 test "${flags[@]}" --nocache_test_results --test_output=errors "$t" > "$out/test-$which-$round.log" 2>&1 || code=$?
    say "CHAIN round $round $which ${at[$which]}: exit $code, $(grep -E '^//packages/daemon.*(PASSED|FAILED|TIMEOUT)' "$out/test-$which-$round.log" | tail -1 | tr -s ' ' | cut -d' ' -f2-); $(grep -hE 'context deadline exceeded|gave up' "$out/test-$which-$round.log" | sed -n '1p' | cut -c1-200)"
    root=$work/$which bz 120 shutdown > /dev/null 2>&1
  done
done
