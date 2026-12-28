#!/usr/bin/env bash
# Scratch, never merged (INFRA-9656, #14581): the tests that the change reaches; testkeys_test's time at this head
# and at main; the ClickHouse test that timed out in ci, at this head and at main, six runs each; and every public
# Go test of tools, packages/envoy and packages/daemon, by main's reader over main's tree and by this head's reader
# over its own, with a control.
# Usage: rule-reader-proof.sh <main commit>, with --second-ref <main commit>.
set -euo pipefail
base=${1:?the main commit}
main=${RT_SECOND_ROOT:?the run needs --second-ref}
head=$PWD
source .github/scripts/ci-tools.sh
bin=$RUNNER_TEMP/bin
mkdir -p "$bin"
ci_tools_fetch bazel "$bin/bazel.real"
chmod +x "$bin/bazel.real"
printf '#!/bin/sh\nexec "%s" --host_jvm_args=-Xmx12g "$@"\n' "$bin/bazel.real" > "$bin/bazel"
chmod +x "$bin/bazel"
export PATH=$bin:$PATH
echo 'common:ci --color=no' >> "$HOME/.bazelrc"
out=/work/out/rr
mkdir -p "$out"
echo "RR at $(git rev-parse HEAD), the change $(git rev-parse HEAD^), main $base; the second tree's go.work: $(sha256sum < "$main/go.work" | cut -c1-12), this one's at main: $(git show "$base:go.work" | sha256sum | cut -c1-12)"

echo "RR == the tests of the root, lint, tools and bazel packages that a file the change edits reaches"
labels=()
while read -r f; do
  dir=$(dirname "$f")
  until [ "$dir" = . ] || [ -f "$dir/BUILD.bazel" ]; do dir=$(dirname "$dir"); done
  labels+=("//$dir:${f#"$dir"/}")
done < <(git diff --name-only --diff-filter=d "$base" HEAD^)
printf 'RR    changed %s\n' "${labels[@]}"
universe='//:all + //lint/... + //tools/... + //bazel/...'
bazel query --keep_going "tests(rdeps($universe, set(${labels[*]}))) except attr(tags, manual, $universe)" > "$out/reached.txt" 2> "$out/reached.err" || tail -5 "$out/reached.err"
echo "RR    $(wc -l < "$out/reached.txt") tests reach a changed file"
[ -s "$out/reached.txt" ] || echo "RR    UNKNOWN: the query names no test"
bazel test --config=ci --keep_going --target_pattern_file="$out/reached.txt" > "$out/reached.log" 2>&1 || echo "RR    bazel test: exit $?"
grep -E '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)|^Executed' "$out/reached.log" | cut -c1-160 | sed 's/^/RR    /' || true
# The same tests at main, so that testkeys_test's time beside the others is seen on both sides.
(cd "$main" && bazel test --config=ci --keep_going --target_pattern_file="$out/reached.txt" > "$out/reached-main.log" 2>&1) || echo "RR    main: bazel test: exit $?"
grep -E '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)|^Executed' "$out/reached-main.log" | cut -c1-160 | sed 's/^/RR    main: /' || true
(cd "$main" && bazel shutdown)

echo "RR == testkeys_test alone, each shard three runs one after another, at this head and at main, and the CPU of its binary"
for side in head main; do
  dir=$head
  [ "$side" = main ] && dir=$main
  mapfile -t tk < <(cd "$dir" && bazel query 'attr(name, "^testkeys_test(_shard_[0-9]+)?$", tests(//tools/testkeys:all))' 2> /dev/null)
  echo "RR    $side: ${tk[*]}"
  [ "${#tk[@]}" -gt 0 ] || echo "RR    $side: UNKNOWN: the query names no testkeys_test"
  (cd "$dir" && bazel test --config=ci --runs_per_test=3 --local_test_jobs=1 --test_output=errors "${tk[@]}" > "$out/tk-$side.log" 2>&1) || echo "RR    $side: bazel test exit $?"
  grep -E '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)|Stats over|^Executed' "$out/tk-$side.log" | cut -c1-200 | sed "s/^/RR    $side: /" || true
  (cd "$dir/tools" && go test -c -o "$RUNNER_TEMP/tk-$side.test" ./testkeys) > "$out/tk-$side-build.log" 2>&1 || echo "RR    $side: go test -c exit $?"
  python3 "$head/scripts/rr/cpu.py" "$RUNNER_TEMP/tk-$side.test" "$dir/tools/testkeys" 3 | sed "s/^/RR    $side: /"
  (cd "$dir" && bazel shutdown)
done

echo "RR == item 6: the ClickHouse tests of a state that the change's rule builds, six runs each, at this head and at main"
t6=(//packages/envoy/internal/dispatch/telemetry:telemetry_containers_unknown_migration_test //packages/envoy/internal/dispatch/telemetry:telemetry_containers_unknown_interval_test)
for side in head main; do
  dir=$head
  [ "$side" = main ] && dir=$main
  (cd "$dir" && bazel test --config=ci --keep_going --runs_per_test=6 --test_output=errors "${t6[@]}" > "$out/t6-$side.log" 2>&1) || echo "RR    $side: bazel test exit $?"
  grep -E '^//.*(PASSED|FAILED|TIMEOUT|NO STATUS|FLAKY)|Stats over|^Executed' "$out/t6-$side.log" | cut -c1-200 | sed "s/^/RR    $side: /" || true
  echo "RR    $side: $(grep -c 'panic: test timed out' "$out/t6-$side.log" || true) runs timed out"
  for t in "${t6[@]}"; do
    p=${t#//}
    logs=$(cd "$dir" && bazel info --config=ci bazel-testlogs 2> /dev/null)/${p%%:*}/${p#*:}
    for f in "$logs"/run_*_of_6/test.log "$logs"/test.log; do
      [ -f "$f" ] && cp "$f" "$out/t6-$side-${p#*:}-$(basename "$(dirname "$f")").log"
    done
  done
  (cd "$dir" && bazel shutdown)
done

echo "RR == every public Go test of tools, packages/envoy and packages/daemon"
universe='//tools/... + //packages/envoy/... + //packages/daemon/...'
edges=(--transitions=lite --notool_deps --noimplicit_deps --noproto:default_values --noproto:locations --noproto:rule_inputs_and_outputs --output=jsonproto)
made=(//bazel/clickhouse:state_migrated @nats_config_reloader_proxy//:proxy @pmdoc_head_proxy//:proxy)
graph() { # <side> <dir>: the outputs of Bazel that the sweep reads
  local side=$1 dir=$2
  cd "$dir"
  bazel query "kind(\"^(sh_test|service_test|timed_service_test) rule\$\", rdeps($universe, kind(\"go_test_binary rule\", $universe), 2)) except attr(name, \"_shards_test\$\", $universe)" 2> "$out/$side.query.err" | sort > "$out/$side.targets.txt" || tail -5 "$out/$side.query.err"
  [ -s "$out/$side.targets.txt" ] || { echo "RR    $side: UNKNOWN: the query names no test"; tail -5 "$out/$side.query.err"; return 1; }
  { echo 'kind(rule, deps(set('; cat "$out/$side.targets.txt"; echo ')))'; } > "$RUNNER_TEMP/$side.sweep.query"
  { echo 'set('; cat "$out/$side.targets.txt"; echo ')'; } > "$RUNNER_TEMP/$side.list.query"
  bazel build --config=ci --keep_going "${made[@]}" > "$out/$side.made.log" 2>&1 || echo "RR    $side: build for the sweep: exit $?"
  bazel cquery --config=ci --keep_going "${edges[@]}" --query_file="$RUNNER_TEMP/$side.sweep.query" > "$RUNNER_TEMP/$side.sweep.json" 2> "$out/$side.sweep.err" || tail -5 "$out/$side.sweep.err"
  bazel cquery --config=ci --keep_going --output=starlark --starlark:file=tools/testkeys/runfiles.bzl --query_file="$RUNNER_TEMP/$side.list.query" > "$RUNNER_TEMP/$side.runfiles.txt" 2> "$out/$side.list.err" || tail -5 "$out/$side.list.err"
  bazel mod dump_repo_mapping "" > "$RUNNER_TEMP/$side.repos.json"
  bazel info output_base > "$RUNNER_TEMP/$side.base"
  bazel shutdown
  echo "RR    $side: $(wc -l < "$out/$side.targets.txt") public Go tests, cquery $(wc -c < "$RUNNER_TEMP/$side.sweep.json") bytes, runfiles $(wc -l < "$RUNNER_TEMP/$side.runfiles.txt") lines"
}
sweep() { # <name> <side> <dir> <overlay>
  local name=$1 side=$2 dir=$3 overlay=$4
  (cd "$dir/tools" && SWEEP_BAZEL=$(cat "$RUNNER_TEMP/$side.base") SWEEP_ROOT=$dir SWEEP=$RUNNER_TEMP/$side.sweep.json SWEEP_TARGETS=$out/$side.targets.txt \
    SWEEP_RUNFILES=$RUNNER_TEMP/$side.runfiles.txt SWEEP_REPOS=$RUNNER_TEMP/$side.repos.json LEGION_PLATFORM=proof SWEEP_OUT=$out/$name.tsv \
    go test ./testkeys -overlay "$overlay" -run '^TestKindSweep$' -count=1 -timeout 90m) 2>&1 | tail -3 | sed "s/^/RR    $name: /"
}
graph main "$main"
graph head "$head"
printf '{"Replace": {"%s/tools/testkeys/kindsweep_test.go": "%s/scripts/rr/sweep_main_test.go.txt"}}\n' "$main" "$head" > "$RUNNER_TEMP/main.json"
printf '{"Replace": {"%s/tools/testkeys/kindsweep_test.go": "%s/scripts/rr/sweep_head_test.go.txt"}}\n' "$head" "$head" > "$RUNNER_TEMP/head.json"
# The control: this head's reader with the digest of _clickhouse_state's definition one off, so each test that gets
# a ClickHouse state has to lose its key.
sed 's/"_clickhouse_state", "d9b77e55c7712091"/"_clickhouse_state", "d9b77e55c7712092"/' "$head/tools/testkeys/kinds.go" > "$RUNNER_TEMP/broken-kinds.go"
echo "RR    the control's edit: $(git diff --no-index --numstat "$head/tools/testkeys/kinds.go" "$RUNNER_TEMP/broken-kinds.go" | cut -f1,2 | tr '\t' ' ')"
printf '{"Replace": {"%s/tools/testkeys/kindsweep_test.go": "%s/scripts/rr/sweep_head_test.go.txt", "%s/tools/testkeys/kinds.go": "%s"}}\n' "$head" "$head" "$head" "$RUNNER_TEMP/broken-kinds.go" > "$RUNNER_TEMP/broken.json"
sweep before main "$main" "$RUNNER_TEMP/main.json"
sweep after head "$head" "$RUNNER_TEMP/head.json"
sweep broken head "$head" "$RUNNER_TEMP/broken.json"
python3 "$head/scripts/rr/compare.py" "$out"
