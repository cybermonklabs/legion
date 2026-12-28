# How long does daemon_step_models_chain_test need beside the four other medium tests, when only its deadline is raised? On HEAD^'s merge base with main.
flags=(--config=ci --remote_download_outputs=toplevel --noshow_progress --test_size_filters= --local_resources=cpu=4 --local_resources=memory=7992)
chain=//packages/daemon/internal/daemon:daemon_step_models_chain_test
tests=(//packages/daemon/internal/daemon:daemon_plugin_pack_test "$chain" //packages/envoy/internal/dispatch/pmdoc:pmdoc_counted_test //packages/pi-legion:bun_test //tools/models/internal/runner:runner_buildgo_test)
parent=$(git -C "$root" merge-base "$(git -C "$root" rev-parse HEAD^)" "$(< "$here/base.txt")")
tree=$work/parent
git -C "$root" worktree add --quiet --detach "$tree" "$parent" || fail "no tree of the parent"
python3 - "$tree/packages/daemon/internal/daemon/test_parts.bzl" << 'PYTHON' || fail "the deadline is not raised"
import sys
path = sys.argv[1]
text = open(path).read()
at = text.index('name = "daemon_step_models_chain_test",\n        size')
old = "deadline = 120,"
where = text.index(old, at)
assert text.count(old, at) == 1, text.count(old, at)
open(path, "w").write(text[:where] + "deadline = 280," + text[where + len(old):])
PYTHON
say "LIMIT parent $parent; $(git -C "$tree" diff | grep -E '^[-+] ' | tr -s ' ' | tr '\n' ' ')"
root=$tree bz 7200 build "${flags[@]}" "${tests[@]}" > "$out/build-limit.log" 2>&1 || fail "it does not build: $(tail -5 "$out/build-limit.log")"
testlogs=$(root=$tree bz 300 info --config=ci bazel-testlogs 2> /dev/null)
[[ -n $testlogs ]] || fail "UNKNOWN: Bazel names no test logs directory"
for round in 1 2 3 4 5; do
  log=$out/limit-$round.log code=0
  root=$tree bz 3600 test "${flags[@]}" --keep_going --nocache_test_results --test_output=errors "${tests[@]}" > "$log" 2>&1 || code=$?
  say "LIMIT round $round: exit $code; load $(cut -d' ' -f1-3 /proc/loadavg)"
  grep -E '^//' "$log" | grep -E 'PASSED|FAILED|TIMEOUT|FLAKY|NO STATUS' | grep -v 'test\.log' | tr -s ' ' | sort -u | while IFS= read -r line; do say "    $line"; done
  own=$testlogs/${chain#//}
  own=${own/://}/test.log
  if [[ -f $own ]]; then
    cp "$own" "$out/limit-chain-$round.log"
    grep -E '^--- (PASS|FAIL): ' "$own" | while IFS= read -r line; do say "    case $line"; done
    grep -E 'case.?cap|over its|cap of|gave up|context deadline exceeded' "$own" | cut -c1-260 | sort -u | sed -n '1,4p' | while IFS= read -r line; do say "    ${line#"${line%%[![:space:]]*}"}"; done
  else
    say "    UNKNOWN: no log of the chain test at $own"
  fi
done
