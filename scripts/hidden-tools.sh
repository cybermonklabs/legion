#!/usr/bin/env bash
# Scratch, never merged: what CI would select for the two build-rule commits, whether they build the same
# bytes as main, whether the tests that use them pass, and how many targets get keys with them.
set -euo pipefail
base=74add55017c7fc4c4ccfd0375b2b00552d33bb89 clickhouse=0ec334d24f1753f7f551a9ba61c66ccb49a82b28 both=db46be88b231f3d8676fa147986560f404591db0
source .github/scripts/ci-tools.sh
bin=$RUNNER_TEMP/bin
mkdir -p "$bin"
ci_tools_fetch bazel "$bin/bazel.real"
ci_tools_fetch bazel-diff "$bin/bazel-diff"
chmod +x "$bin/bazel.real" "$bin/bazel-diff"
printf '#!/bin/sh\nexec "%s" --host_jvm_args=-Xmx14g "$@"\n' "$bin/bazel.real" > "$bin/bazel"
chmod +x "$bin/bazel"
export PATH=$bin:$PATH
# As .github/actions/setup-bazel/home-rc.sh does for a runner: .bazelrc defines ci for build and test alone.
echo 'common:ci --color=no' >> "$HOME/.bazelrc"
out=/work/out/hidden
mkdir -p "$out"
top=$PWD
scratch=$(mktemp -d "$RUNNER_TEMP/diff.XXXXXXXX")
export GIT_AUTHOR_NAME=scratch GIT_AUTHOR_EMAIL=scratch@example.com GIT_COMMITTER_NAME=scratch GIT_COMMITTER_EMAIL=scratch@example.com
echo "HIDDEN at $(git rev-parse HEAD), main at $base"

git worktree add --quiet --detach "$scratch/base" "$base"
git worktree add --quiet --detach "$scratch/head" "$clickhouse"
echo "HIDDEN == what CI selects, by its own commands"
bazel-diff generate-hashes --workspacePath "$scratch/base" --bazelPath "$bin/bazel" --bazelStartupOptions=--batch \
  --bazelStartupOptions="--output_base=$scratch/base-output" --bazelCommandOptions=--config=ci --partialGraph "$scratch/base.json"
measure() { # <name> <commit>
  git -C "$scratch/head" checkout --quiet --detach "$2"
  echo "HIDDEN    $1: shared inputs of every target: [$(cd "$scratch/head" && python3 .github/scripts/ci-selection-inputs.py shared "$base" "$(git rev-parse HEAD)" | paste -sd ' ')]"
  bazel-diff generate-hashes --workspacePath "$scratch/head" --bazelPath "$bin/bazel" --bazelCommandOptions=--config=ci --partialGraph \
    --baseHashes "$scratch/base.json" --partialGraphRebuildPattern go.mod,go.sum,go.work.sum "$scratch/$1.json"
  bazel-diff get-impacted-targets --startingHashes "$scratch/base.json" --finalHashes "$scratch/$1.json" --targetType Rule --output "$out/$1.txt"
  { echo 'set('; grep -E '^(@@?)?//' "$out/$1.txt" || true; echo ')'; } > "$scratch/$1.set"
  { echo 'let s = '; cat "$scratch/$1.set"; echo ' in tests($s) except attr(tags, "\bmanual\b", $s)'; } > "$scratch/$1.tests"
  { echo 'let s = '; cat "$scratch/$1.set"; echo ' in attr(size, small, tests($s)) except attr(tags, "\bmanual\b", $s)'; } > "$scratch/$1.small"
  (cd "$scratch/head" && bazel query --config=ci --keep_going --query_file="$scratch/$1.tests" 2> "$out/$1.err" | sort > "$out/$1.tests.txt") || true
  (cd "$scratch/head" && bazel query --config=ci --keep_going --query_file="$scratch/$1.small" 2>> "$out/$1.err" | sort > "$out/$1.small.txt") || true
  run_under=$(cd "$scratch/head" && python3 .github/scripts/ci-selection-inputs.py run-under "$(git rev-parse HEAD)")
  echo "HIDDEN    $1: $(wc -l < "$out/$1.txt") target patterns selected; $(wc -l < "$out/$1.tests.txt") tests among them, $(wc -l < "$out/$1.small.txt") small ones, which CI runs; run_under selected: $(sed -E 's/^@@?//' "$out/$1.txt" | grep -cxF "$run_under" || true)"
  sed -E 's/^@@?//; s,^(//[^/:]*(/[^/:]*){0,2}).*,\1,' "$out/$1.txt" | sort | uniq -c | sort -rn | head -12 | sed 's/^/HIDDEN       /' || true
}
measure clickhouse "$clickhouse"
measure both "$both"
git -C "$scratch/head" checkout --quiet --detach "$base"
git -C "$scratch/head" cherry-pick "$both" > /dev/null
measure tar "$(git -C "$scratch/head" rev-parse HEAD)"

echo "HIDDEN == the bytes that main and the two commits build"
made=(//bazel/clickhouse:state_migrated //bazel/clickhouse:state_before_starting_state //bazel/clickhouse:state_before_unknown_intervals
  //bazel/clickhouse:state_before_check_attempts //bazel/clickhouse:state_ci_wait_volume //bazel/clickhouse:state_github_use_volume
  @nats_config_reloader_proxy//:proxy @pmdoc_head_proxy//:proxy)
digest() { # <name> <commit>
  git -C "$scratch/head" checkout --quiet --detach "$2"
  (cd "$scratch/head" && bazel build --config=ci --keep_going "${made[@]}" > "$out/$1.build.log" 2>&1) || { echo "HIDDEN    $1: bazel build: exit $?"; grep -E 'ERROR|rror:' "$out/$1.build.log" | head -6; }
  root=$(cd "$scratch/head" && bazel info --config=ci execution_root 2>/dev/null)
  (cd "$scratch/head" && bazel cquery --config=ci --output=files "set(${made[*]})" 2>/dev/null) | while read -r d; do
    if [ -d "$root/$d" ]; then
      n=$(find -L "$root/$d" -type f | wc -l)
      echo "${d##*/bin/} $n $(cd "$root/$d" && find -L . -type f -print0 | sort -z | xargs -0 sha256sum | sha256sum | cut -c1-16)"
    else echo "${d##*/bin/} MISSING"; fi
  done > "$out/$1.digests"
}
digest main "$base"
digest both "$both"
paste -d ' ' "$out/main.digests" "$out/both.digests" | awk '{print "HIDDEN    " $1 ": " $2 " files; main " $3 ", the commits " $6 (NF == 6 && $1 == $4 && $2 == $5 && $3 == $6 && $2 > 0 ? "  the same" : "  DIFFERS OR UNKNOWN")}'

echo "HIDDEN == the tests that use them, at both commits"
git -C "$scratch/head" checkout --quiet --detach "$both"
(cd "$scratch/head" && bazel test --config=ci --keep_going --build_tests_only --local_test_jobs=8 --test_timeout=60,300,900,4200 --target_pattern_file="$out/clickhouse.small.txt" > "$out/test.log" 2>&1) || echo "HIDDEN    bazel test: exit $?"
grep -E '^Executed|^//.*(FAILED|TIMEOUT|NO STATUS|FLAKY)' "$out/test.log" | cut -c1-180 | sed 's/^/HIDDEN    /' || true

echo "HIDDEN == the reader with both kinds of rule known, over every public Go test"
cd "$top"
bazel query 'kind("^(sh_test|service_test|timed_service_test) rule$", rdeps(//tools/... + //packages/envoy/..., kind("go_test_binary rule", //tools/... + //packages/envoy/...), 2)) except attr(name, "_shards_test$", //tools/... + //packages/envoy/...)' 2>/dev/null | sort > "$out/sweep.txt" || true
{ echo 'kind(rule, deps(set('; cat "$out/sweep.txt"; echo ')))'; } > "$out/sweep.query"
{ echo 'set('; cat "$out/sweep.txt"; echo ')'; } > "$out/list.query"
edges=(--transitions=lite --notool_deps --noimplicit_deps --noproto:default_values --noproto:locations --noproto:rule_inputs_and_outputs --output=jsonproto)
bazel build --config=ci --keep_going "${made[@]}" > "$out/top.build.log" 2>&1 || echo "HIDDEN    build for the sweep: exit $?"
bazel cquery --config=ci --keep_going "${edges[@]}" --query_file="$out/sweep.query" > "$RUNNER_TEMP/sweep.json" 2> "$out/sweep.err" || tail -5 "$out/sweep.err"
bazel cquery --config=ci --keep_going --output=starlark --starlark:file=tools/testkeys/runfiles.bzl --query_file="$out/list.query" > "$RUNNER_TEMP/runfiles.txt" 2> "$out/list.err" || tail -5 "$out/list.err"
bazel mod dump_repo_mapping "" > "$RUNNER_TEMP/repos.json"
SWEEP_BAZEL=$(bazel info output_base)
export SWEEP_BAZEL SWEEP_ROOT=$PWD SWEEP=$RUNNER_TEMP/sweep.json SWEEP_TARGETS=$out/sweep.txt SWEEP_RUNFILES=$RUNNER_TEMP/runfiles.txt SWEEP_REPOS=$RUNNER_TEMP/repos.json SWEEP_OUT=$out/sweep.json
(cd tools && go test ./testkeys -run TestSweep -count=1 -v -timeout 40m) 2>&1 | grep -E '^SWEEP|FAIL|panic|_test\.go:' | cut -c1-420 || true
