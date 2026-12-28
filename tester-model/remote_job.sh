#!/usr/bin/env bash
# Tester evidence for the dispatch-fence model at one head. Never for merge.
# Usage: remote_job.sh queries|positive|controls <head> <main>. It runs at a commit whose one parent is <head>,
# copies itself away, checks out <head> clean, and runs every step on that tree. <main> is the main
# commit <head> merged. queries reads the head's selection and placement. positive runs the unpatched
# target and formal_models_validate. controls applies, runs and reverts the ts-replay patch alone.
# The script's exit is not a verdict: each step's exit and output are.
set -euo pipefail
mode=${1:?queries, samebuild, positive or controls} F=${2:?head} M=${3:?main commit}
[[ $F =~ ^[0-9a-f]{40}$ && $M =~ ^[0-9a-f]{40}$ ]] || exit 64
PKG=//packages/envoy/internal/dispatch/legion/fencemodel
T=$PKG:formal_model_dispatch_fence
if [[ ${MODEL_KIT_COPIED:-} != 1 ]]; then
  kit=$(mktemp -d "$RUNNER_TEMP/model-kit.XXXXXX")
  cp -a "$(dirname "$0")/." "$kit/"
  export MODEL_KIT_COPIED=1
  exec bash "$kit/remote_job.sh" "$@"
fi
K=$(cd "$(dirname "$0")" && pwd)
OUT=/work/tester-out/$mode
mkdir -p "$OUT"
exec > >(tee "$OUT/driver.log") 2>&1
say() { printf '[%s] %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
# A Job without a source bundle gets a clone with no history.
if [[ $(git rev-parse --is-shallow-repository) == true ]]; then
  git fetch -q --unshallow --filter=blob:none origin "$(git rev-parse HEAD)" || exit 70
fi
say "SOURCE scratch=$(git rev-parse HEAD) parent=$(git rev-parse 'HEAD^1') target=$F mode=$mode"
[[ $(git rev-parse 'HEAD^1') == "$F" ]] || exit 70
for c in "$F" "$M"; do
  git cat-file -e "$c^{commit}" 2>/dev/null || git fetch -q --filter=blob:none origin "$c"
done
git checkout -q --detach "$F"
say "TESTED_HEAD $(git rev-parse HEAD) changed=$(git status --porcelain | wc -l) merge_base=$(git merge-base "$F" "$M")"
[[ $(git rev-parse HEAD) == "$F" && -z $(git status --porcelain) ]] || exit 70
unset LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL DISPATCH_TEST_DATABASE_URL LEGION_E2E_PG_DSN LEGION_TEST_NATS_URL LEGION_TEST_NATS_MONITOR_URL
export LEGION_BASE_SHA=$M PYTHONDONTWRITEBYTECODE=1
snapshots=$(mktemp -d "$RUNNER_TEMP/change-base.XXXXXX")
export LEGION_BASE_SNAPSHOTS=$snapshots/snapshots
python3 bazel/stage-change-base.py --fetch-missing-blobs "$M" "$LEGION_BASE_SNAPSHOTS"
url=https://github.com/bazelbuild/bazel/releases/download/8.9.0/bazel-8.9.0-linux-x86_64
sum=bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
grep -qF "$url" .github/ci-tools.yaml
grep -qF "$sum" .github/ci-tools.yaml
[[ $(<.bazelversion) == 8.9.0 ]] || exit 70
bin=/work/cache/tester-bin
mkdir -p "$bin"
curl -fsSL --retry 3 --max-time 300 "$url" -o "$bin/bazel"
printf '%s  %s\n' "$sum" "$bin/bazel" | sha256sum -c -
chmod 755 "$bin/bazel"
export PATH=$bin:$PATH BAZEL=$bin/bazel
printf '%s\n' 'startup --host_jvm_args=-Xmx3g' \
  'common --repository_cache=/work/cache/tester-repository-cache' \
  "build --local_resources=cpu=${GOMAXPROCS:?}" \
  "build:ci --local_resources=cpu=$GOMAXPROCS" \
  'test:ci --jobs=64' 'test:ci --test_env=GOMAXPROCS' >"$HOME/.bazelrc"
bazel version
trap 'bazel shutdown || true' EXIT

step() {
  local name=$1 code=0
  shift
  printf '\n'
  say "COMMAND $name: $(printf '%q ' "$@")"
  "$@" >"$OUT/$name.out" 2>"$OUT/$name.err" </dev/null || code=$?
  printf '%s exit=%s\n' "$name" "$code" | tee -a "$OUT/exits.txt"
}
show() { head -n "${2:-40}" "$OUT/$1.out" | sed -e "s/^/  $1: /"; }
run_test() {
  local name=$1 log
  shift
  log=$(bazel info --config=ci bazel-testlogs 2>/dev/null)/${PKG#//}/formal_model_dispatch_fence
  rm -f "$log/test.log" "$log/test.xml"
  step "$name" bazel test "$@" "--build_event_json_file=$OUT/$name.bep.json" "--build_metadata=COMMIT_SHA=$F" "$T"
  if [[ -f $log/test.log ]]; then cp "$log/test.log" "$OUT/$name.test.log"; else say "$name left no test.log"; fi
  grep -hE '(^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)|^Executed |^ERROR:|test targets were found)' "$OUT/$name.out" "$OUT/$name.err" | head -20 || true
  if [[ -f $OUT/$name.test.log ]]; then
    grep -nE '^(PASS|FAIL|NORESULT|NOTRUN) dispatch-fence|^\s*--- (FAIL|SKIP)|state [0-9]+ \(|run\.sh:|^All selected' "$OUT/$name.test.log" | cut -c1-420 | head -60 || true
  fi
}
apply_control() {
  git apply --check "$K/patches/$1.patch"
  git apply "$K/patches/$1.patch"
  git diff >"$OUT/$1.applied.patch"
  say "CONTROL $1 applied: $(git diff --numstat | tr '\n\t' '; ')"
}
restore_control() {
  git checkout -q "$F" -- .
  [[ -z $(git status --porcelain) ]] || exit 70
  say "CONTROL $1 reverted"
}

case $mode in
runner)
  # The runner's own tests, as they are and under each planted fault. GOFLAGS stays the image's.
  unit() {
    (cd tools/models && go test -count=1 -v -timeout 15m ./internal/runner) >"$OUT/unit-$1.log" 2>&1 && c=0 || c=$?
    say "UNIT $1 exit=$c pass=$(grep -cE '^--- PASS' "$OUT/unit-$1.log" || true) fail=$(grep -cE '^--- FAIL' "$OUT/unit-$1.log" || true) skip=$(grep -cE '^--- SKIP' "$OUT/unit-$1.log" || true) built=$(grep -qE 'build failed|setup failed' "$OUT/unit-$1.log" && echo no || echo yes): $(grep -oE '^ *--- FAIL: .+ \(' "$OUT/unit-$1.log" | sed -E 's/^ *--- FAIL: //; s/ \($//' | sort -u | tr '\n' ' ' | cut -c1-900)"
  }
  unit head
  for name in $(python3 "$K/mutate.py" . list); do
    if python3 "$K/mutate.py" . "$name" && gofmt -l tools/models/internal/runner && git diff >"$OUT/unit-$name.patch"; then unit "$name"; else say "UNIT $name NOT APPLIED"; fi
    restore_control "$name"
  done
  # Every target whose model runs a declared binary, on the merged runner.
  step declared bazel query 'filter("^//", kind(".*_test rule", attr("env", "MODELS_GO_TEST_BINARY", //packages/... + //tests/... + //tools/...)))'
  show declared
  mapfile -t others < <(grep '^//' "$OUT/declared.out" | grep -v formal_model_dispatch_fence || true)
  say "OTHERS ${#others[@]}"
  step others bazel test --config=ci --nocache_test_results --keep_going --build_event_json_file="$OUT/others.bep.json" "${others[@]}"
  grep -hE '(^//.*(PASSED|FAILED|TIMEOUT|NO STATUS|SKIPPED)|^Executed |^ERROR:)' "$OUT/others.out" "$OUT/others.err" | sort -u | head -40 || true
  run_test runner-head --config=ci --nocache_test_results
  for name in fault-unpatched binary-ignored faults-dropped; do
    python3 "$K/mutate.py" . "$name" || { say "TARGET $name NOT APPLIED"; continue; }
    run_test "target-$name" --config=ci --nocache_test_results
    restore_control "$name"
  done
  ;;
probe)
  n=0
  while read -r kind label file reason; do
    [[ $kind == required || $kind == extra ]] || continue
    n=$((n + 1))
    step "somepath_$n" bazel query "somepath($T, \"$label\")"
    if [[ $(tail -n 1 "$OUT/somepath_$n.out") == "$label" ]]; then verdict=PATH; else verdict=NO_PATH; fi
    printf '%s %s somepath_%s %s (%s): %s\n' "$verdict" "$kind" "$n" "$label" "$reason" "$(tr '\n' ' ' <"$OUT/somepath_$n.out")" | tee -a "$OUT/somepath-results.txt"
  done <"$K/fence-files.txt"
  say "SOMEPATH required with a path: $(grep -c '^PATH required' "$OUT/somepath-results.txt"); required without: $(grep -c '^NO_PATH required' "$OUT/somepath-results.txt" || true)"

  step validate bazel test --config=ci --nocache_test_results --test_output=errors //tests/models:formal_models_validate
  show validate 40
  ;;
queries)
  step target_build bazel query --output=build "$T"
  show target_build 60
  step target_data bazel query "labels(data, $T)"
  step target_props python3 "$K/target_props.py" "$OUT/target_build.out"
  show target_props
  step driver_build bazel query --output=build "$PKG:fencemodel_test"
  step fault_binaries bazel query --output=build "kind('go_test_binary rule', $PKG:*)"
  step package_tests bazel query --output=label_kind "kind('_test rule', $PKG:*)"
  show package_tests
  step nonmanual_tests bazel query "kind('_test rule', $PKG:*) except attr(tags, '\\bmanual\\b', kind('_test rule', $PKG:*))"
  show nonmanual_tests

  n=0
  while read -r kind label file reason; do
    [[ $kind == required || $kind == extra ]] || continue
    n=$((n + 1))
    step "somepath_$n" bazel query "somepath($T, \"$label\")"
    if [[ $(tail -n 1 "$OUT/somepath_$n.out") == "$label" ]]; then verdict=PATH; else verdict=NO_PATH; fi
    printf '%s %s somepath_%s %s (%s): %s\n' "$verdict" "$kind" "$n" "$label" "$reason" "$(tr '\n' ' ' <"$OUT/somepath_$n.out")" | tee -a "$OUT/somepath-results.txt"
  done <"$K/fence-files.txt"
  say "SOMEPATH required with a path: $(grep -c '^PATH required' "$OUT/somepath-results.txt"); required without: $(grep -c '^NO_PATH required' "$OUT/somepath-results.txt" || true)"

  step models_build bazel build --config=ci //tools/models/cmd/models
  step models_path bazel cquery --config=ci --output=files //tools/models/cmd/models
  models=$(tail -n 1 "$OUT/models_path.out")
  [[ $models == /* ]] || models="$(bazel info --config=ci execution_root 2>/dev/null)/$models"
  for depth in ci deep; do
    step "select_$depth" "$models" select --depth "$depth" --model dispatch-fence
    show "select_$depth"
    step "select_${depth}_one" jq -e 'length == 1 and .[0].id == "dispatch-fence" and .[0].model == "dispatch-fence"' "$OUT/select_$depth.out"
  done
  step manifest python3 "$K/manifest_check.py" .
  show manifest
  grep -nE 'schedule:|cron:' .github/workflows/*.yaml || say "NO schedule or cron in $(find .github/workflows -name '*.yaml' | wc -l) workflows at $F"

  step inventory bash bazel/test-inventory.sh --rules "$OUT/rules.jsonl"
  show inventory
  step name_lists python3 bazel/go/go_name_lists.py --rules "$OUT/rules.jsonl"
  show name_lists
  step inner_holders python3 "$K/inner_holders.py" . "$OUT/rules.jsonl" TestReplayRaiseSetupFailures TestReplayRaiseControl
  show inner_holders 80
  # How do the files that changed since 612b356b reach the test? Graphs are kept for a reading outside the Job.
  FW=//packages/envoy/internal/lint/fencewrite
  for f in fencewrite.go fencewrite_test.go BUILD.bazel; do
    step "changed_$f" bazel query "somepath($T, \"$FW:$f\")"
    say "CHANGED $f: $([[ $(tail -n 1 "$OUT/changed_$f.out") == "$FW:$f" ]] && echo PATH || echo NO_PATH)"
  done
  step graph_rule bazel query --output=graph --nograph:factored --graph:node_limit=-1 "allpaths($T, \"$FW:fencewrite.go\")"
  step graph_fence bazel query --output=graph --nograph:factored --graph:node_limit=-1 "allpaths($T, \"//packages/envoy/internal/dispatch/legion:fence.go\")"
  ;;
samebuild)
  # Builds the test and never runs it: the files it would run with, at F, at the head BEFORE it, and with a fence file changed.
  B=${4:?the earlier head}
  V=//tests/models:formal_models_validate
  git cat-file -e "$B^{commit}" 2>/dev/null || git fetch -q --filter=blob:none origin "$B"
  say "BEFORE $B; files changed to F: $(git diff --name-only "$B" "$F" | tr '\n' ' ')"
  hash_built() {
    local name=$1 b rf key
    step "build_$name" bazel build --config=ci --build_runfile_links "$T" "$V"
    [[ $(tail -n 1 "$OUT/exits.txt") == "build_$name exit=0" ]] || return 1
    b=$(bazel info --config=ci bazel-bin 2>/dev/null)
    for key in "test ${PKG#//}/formal_model_dispatch_fence" "validate tests/models/formal_models_validate"; do
      rf=$b/${key#* }.runfiles
      (cd "$rf" && find -L . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum) >"$OUT/$name.${key%% *}.sha256"
      (cd "$rf" && find -L . -type l) >"$OUT/$name.${key%% *}.broken"
      sha256sum "$b/${key#* }" | sed 's/ .*//' >"$OUT/$name.${key%% *}.launcher"
      say "HASHED $name ${key%% *}: $(wc -l <"$OUT/$name.${key%% *}.sha256") files, $(wc -l <"$OUT/$name.${key%% *}.broken") broken links, list $(sha256sum "$OUT/$name.${key%% *}.sha256" | cut -c1-16), launcher $(cut -c1-16 "$OUT/$name.${key%% *}.launcher")"
    done
  }
  compare() {
    local n
    n=$(diff "$OUT/$1.$3.sha256" "$OUT/$2.$3.sha256" | tee "$OUT/$1-$2.$3.diff" | grep -c '^[<>]' || true)
    say "COMPARE $1 $2 $3: $n differing lines, launcher $(cmp -s "$OUT/$1.$3.launcher" "$OUT/$2.$3.launcher" && echo same || echo differs)"
  }
  hash_built head
  git checkout -q --detach "$B"
  say "NOW AT $(git rev-parse HEAD) changed=$(git status --porcelain | wc -l)"
  hash_built before
  git checkout -q --detach "$F"
  compare head before test
  compare head before validate
  apply_control ts-replay
  hash_built control
  restore_control ts-replay
  compare head control test
  head -20 "$OUT/head-control.test.diff"
  say "TEST RUNS IN THIS JOB: $(grep -c 'COMMAND .*bazel test' "$OUT/driver.log" || true)"
  ;;
builds)
  # Builds the test and never runs it: the files it would run with, at F, at the head BEFORE it, and with a fence file changed.
  : "${4:?a commit to compare with}"
  V=//tests/models:formal_models_validate
  hash_built() {
    local name=$1 b rf key
    step "build_$name" bazel build --config=ci --build_runfile_links "$T" "$V"
    [[ $(tail -n 1 "$OUT/exits.txt") == "build_$name exit=0" ]] || return 1
    b=$(bazel info --config=ci bazel-bin 2>/dev/null)
    for key in "test ${PKG#//}/formal_model_dispatch_fence" "validate tests/models/formal_models_validate"; do
      rf=$b/${key#* }.runfiles
      (cd "$rf" && find -L . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum) >"$OUT/$name.${key%% *}.sha256"
      (cd "$rf" && find -L . -type l) >"$OUT/$name.${key%% *}.broken"
      sha256sum "$b/${key#* }" | sed 's/ .*//' >"$OUT/$name.${key%% *}.launcher"
      say "HASHED $name ${key%% *}: $(wc -l <"$OUT/$name.${key%% *}.sha256") files, $(wc -l <"$OUT/$name.${key%% *}.broken") broken links, list $(sha256sum "$OUT/$name.${key%% *}.sha256" | cut -c1-16), launcher $(cut -c1-16 "$OUT/$name.${key%% *}.launcher")"
    done
  }
  compare() {
    local n
    n=$(diff "$OUT/$1.$3.sha256" "$OUT/$2.$3.sha256" | tee "$OUT/$1-$2.$3.diff" | grep -c '^[<>]' || true)
    say "COMPARE $1 $2 $3: $n differing lines, launcher $(cmp -s "$OUT/$1.$3.launcher" "$OUT/$2.$3.launcher" && echo same || echo differs)"
  }
  hash_built head
  # The model manifest's own test, once, at F. It is not the model's test.
  step validate bazel test --config=ci --nocache_test_results --build_event_json_file="$OUT/validate.bep.json" --build_metadata=COMMIT_SHA="$F" "$V"
  n=0
  for B in "${@:4}"; do
    n=$((n + 1))
    git cat-file -e "$B^{commit}" 2>/dev/null || git fetch -q --filter=blob:none origin "$B"
    say "OTHER $n is $B; files that differ from F: $(git diff --name-only "$B" "$F" | wc -l)"
    git checkout -q --detach "$B"
    say "NOW AT $(git rev-parse HEAD) changed=$(git status --porcelain | wc -l)"
    hash_built "other$n"
    git checkout -q --detach "$F"
    compare head "other$n" test
    compare head "other$n" validate
    cut -c1-2,68- "$OUT/head-other$n.test.diff" | grep '^[<>]' | sort -u | head -40
  done
  apply_control ts-replay
  hash_built control
  restore_control ts-replay
  compare head control test
  head -20 "$OUT/head-control.test.diff"
  say "TEST RUNS IN THIS JOB: $(grep 'COMMAND .*bazel test' "$OUT/driver.log" | grep -c 'formal_model_dispatch_fence' || true)"
  ;;
positive)
  filters=(--config=ci --build_tests_only --skip_incompatible_explicit_targets --test_tag_filters=-manual --test_size_filters=small --test_timeout=60,300,900,4200)
  run_test filter_head "${filters[@]}"
  step read_filter_head python3 "$K/cifilter_read.py" "$OUT/filter_head.bep.json" passed
  show read_filter_head
  V=//tests/models:formal_models_validate
  log=$(bazel info --config=ci bazel-testlogs 2>/dev/null)/tests/models/formal_models_validate
  rm -f "$log/test.log" "$log/test.xml"
  [[ $(git rev-parse HEAD) == "$F" && -z $(git status --porcelain) ]] || exit 70
  step validate bazel test --config=ci --nocache_test_results "--build_event_json_file=$OUT/validate.bep.json" "--build_metadata=COMMIT_SHA=$F" "$V"
  if [[ -f $log/test.log ]]; then cp "$log/test.log" "$OUT/validate.test.log"; else say "validate left no test.log"; fi
  grep -hE '(^//.*(PASSED|FAILED|TIMEOUT|NO STATUS)|^Executed |^ERROR:)' "$OUT/validate.out" "$OUT/validate.err" | head -20 || true
  tail -n 5 "$OUT/validate.test.log" 2>/dev/null | sed -e 's/^/  validate: /' || true
  if ! grep -qx 'read_filter_head exit=0' "$OUT/exits.txt"; then
    say "STOP: the head's own filtered run holds no uncached PASSED result"
    exit 1
  fi
  ;;
controls)
  apply_control ts-replay
  run_test ts-replay --config=ci --nocache_test_results
  restore_control ts-replay
  step judge_ts-replay python3 "$K/judge_controls.py" ts-replay "$OUT/ts-replay.test.log"
  show judge_ts-replay
  ;;
*) exit 64 ;;
esac
say "DRIVER_COMPLETE mode=$mode"
