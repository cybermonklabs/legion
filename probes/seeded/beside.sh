# The five medium tests #14767 reaches, side by side as one run starts them, at its parent on main and at its head, in turn.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --test_size_filters= --local_resources=cpu=4 --local_resources=memory=7992)
tests=(//packages/daemon/internal/daemon:daemon_plugin_pack_test //packages/daemon/internal/daemon:daemon_step_models_chain_test
  //packages/envoy/internal/dispatch/pmdoc:pmdoc_counted_test //packages/pi-legion:bun_test //tools/models/internal/runner:runner_buildgo_test)
head=$(git -C "$root" rev-parse HEAD^)
declare -A at=([head]=$head [parent]=$(git -C "$root" merge-base "$head" "$(< "$here/base.txt")"))
[[ ${at[head]} != "${at[parent]}" ]] || fail "the head is its own parent"
for which in parent head; do
  git -C "$root" worktree add --quiet --detach "$work/$which" "${at[$which]}" || fail "no tree of $which"
  root=$work/$which bz 7200 build "${flags[@]}" "${tests[@]}" > "$out/build-$which.log" 2>&1 || fail "$which does not build: $(tail -5 "$out/build-$which.log")"
  root=$work/$which bz 120 shutdown > /dev/null 2>&1
  say "BESIDE built $which ${at[$which]}"
done
say "BESIDE chain test's inputs at head and parent: $(git -C "$root" diff --stat "${at[parent]}" "${at[head]}" -- packages/daemon packages/envoy/testwait | tail -1)."
for round in 1 2 3; do
  for which in parent head; do
    log=$out/test-$which-$round.log code=0
    root=$work/$which bz 3600 test "${flags[@]}" --keep_going --nocache_test_results --test_output=errors "${tests[@]}" > "$log" 2>&1 || code=$?
    say "BESIDE round $round $which: exit $code; load $(cut -d' ' -f1-3 /proc/loadavg)"
    grep -E '^//' "$log" | grep -E 'PASSED|FAILED|TIMEOUT|FLAKY|NO STATUS' | grep -v 'test\.log' | tr -s ' ' | sort -u | while IFS= read -r line; do say "    $line"; done
    grep -hE '_test\.go:[0-9]+: .*(context deadline exceeded|gave up)' "$log" | cut -c1-260 | sed -n '1,3p' | while IFS= read -r line; do say "    ${line#"${line%%[![:space:]]*}"}"; done
    root=$work/$which bz 120 shutdown > /dev/null 2>&1
  done
done
