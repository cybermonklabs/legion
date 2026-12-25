#!/usr/bin/env bash
# The team registry makes every in-process server panic, so its boot test must run without other
# named tests in the same shard process.
set -uo pipefail
export LC_ALL=C
head=${1:?usage: extras.sh <head>}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tree=${RT_SECOND_ROOT:?legion-remote-test --second-ref <head> names the head checkout}
cpus=${GOMAXPROCS:?GOMAXPROCS names the CPUs}
out=/work/out/cb-hidden-rows-extras
mkdir -p "$out" || exit 2

bash "$here/../cb-totals/run.sh" "$head" 36864 "$here/u-team/tests-names.txt" "$here/u-team/tests-controls.tsv"
uteam=$?
echo "u-team: run.sh exit $uteam"

# run.sh installed the Bazel of the head's .github/ci-tools.yaml under its work directory, held
# to that row's digest; the access runs reuse it and its output root.
work=/work/tmp/u-team
[[ -x $work/bin/bazel ]] || { echo "run.sh installed no Bazel at $work/bin, so (v) cannot run"; exit 2; }
BAZELISK_VERIFY_SHA256=$(awk '/^  - name: / { name = $3; next } name == "bazel" && $1 == "digest:" { print $2 }' "$tree/.github/ci-tools.yaml")
export BAZELISK_HOME=$work/bazelisk PATH=$work/bin:$PATH BAZELISK_VERIFY_SHA256
test=TestEachItemClausePassesAProjectRowByItsProjectAlone
target=//packages/envoy/internal/dispatch/access:access_test
patch=$here/v-issue-clause-author.patch
command=(bazel --output_user_root="$work/bazel-root" test --config=ci --nocache_test_results "--build_metadata=COMMIT_SHA=$head"
  "--jobs=$cpus" "--local_resources=cpu=$cpus" "--local_resources=memory=36864" --test_output=all
  "--test_arg=-test.run=^$test\$" "$target")
printf '%q ' "${command[@]}" >"$out/command.txt"
echo >>"$out/command.txt"

(cd "$tree" && "${command[@]}") >"$out/v-positive.log" 2>&1
positive=$?
bash "$here/../cb-totals/local-mutation.sh" "$tree" "$head" "$patch" "$out/v-control" -- "${command[@]}" >"$out/v-control.log" 2>&1
control=$?
restored=$(cat "$out/v-control/restore.exit" 2>/dev/null || echo 2)
(cd "$tree" && bazel --output_user_root="$work/bazel-root" shutdown) >/dev/null 2>&1
((restored == 0)) || { echo "${patch##*/} did not come off"; exit 2; }

verdict=0
passed=$(tr -d '\026\r' <"$out/v-positive.log" | grep -m1 -E "^[[:space:]]*--- PASS: $test \(")
echo "(v) at the head: bazel exit $positive; ${passed:-no --- PASS line of $test}"
((positive == 0)) && [[ -n $passed ]] || verdict=1
failed=$(tr -d '\026\r' <"$out/v-control.log" | grep -m1 -E "^[[:space:]]*--- FAIL: $test \(")
named=$(tr -d '\026\r' <"$out/v-control.log" | grep -m3 -E '_test[.]go:[0-9]+: IssueProjectClause answers .* where the project rule answers')
echo "(v) under ${patch##*/}: bazel exit $control; ${failed:-no --- FAIL line of $test}"
[[ -z $named ]] || printf '%s\n' "$named"
((control != 0)) && [[ -n $failed && -n $named ]] || verdict=1
((uteam == 0)) || verdict=1
echo "verdict: $( ((verdict == 0)) && echo pass || echo FAIL)"
exit "$verdict"
