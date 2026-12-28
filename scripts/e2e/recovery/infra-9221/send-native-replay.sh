#!/usr/bin/env bash
set -euo pipefail
umask 077

if (($# != 2 && $# != 5)); then
  printf '%s\n' 'usage: send-native-replay.sh BASE CANDIDATE_TREE [CONTROL_TREE TEST_TARGET TEST_PATTERN]' >&2
  exit 64
fi
base=$1
candidate_tree=$2
control_tree=${3:-}
control_target=${4:-}
test_pattern=${5:-}
if [[ ! $base =~ ^[0-9a-f]{40}$ || ! $candidate_tree =~ ^[0-9a-f]{40}$ ]] ||
  { (($# == 5)) && [[ ! $control_tree =~ ^[0-9a-f]{40}$ || -z $control_target || -z $test_pattern ]]; }; then
  printf '%s\n' 'invalid source pin or missing negative-control selector' >&2
  exit 64
fi

report=/work/send-native-replay
mkdir -p "$report"
checkout=$(git rev-parse --verify 'HEAD^{commit}')
[[ $checkout == "$base" ]]
git diff --exit-code HEAD
candidate="$RT_INPUTS/send-candidate.patch"
git apply --index --binary --whitespace=nowarn "$candidate"
[[ $(git write-tree) == "$candidate_tree" ]]
whitespace_status=0
git diff --cached --check > "$report/candidate-diff-check.log" 2>&1 || whitespace_status=$?
printf 'candidate git diff --check exit=%s\n' "$whitespace_status"
printf 'base=%s candidate_tree=%s\n' "$checkout" "$candidate_tree" | tee "$report/source.txt"
sha256sum "$candidate" | tee -a "$report/source.txt"

bazel_args=()
targets=(
  //packages/claude-envoy:bun_test_codex_native_relay_admission
  //packages/claude-envoy:bun_test_codex_native_relay_admission_restart
  //packages/claude-envoy:bun_test_codex_native_relay_wait_recovery
  //packages/claude-envoy:bun_test_codex_role_server
)
if [[ -n $control_tree ]]; then
  case "$control_target" in
    "${targets[0]}"|"${targets[1]}"|"${targets[2]}") targets=("$control_target") ;;
    *) printf '%s\n' 'control target must be a managed Codex native relay test' >&2; exit 64 ;;
  esac
  fault="$RT_INPUTS/send-replay-control.patch"
  git apply --index --binary --whitespace=nowarn "$fault"
  [[ $(git write-tree) == "$control_tree" ]]
  printf 'control_tree=%s target=%s test_pattern=%s\n' "$control_tree" "$control_target" "$test_pattern" | tee -a "$report/source.txt"
  sha256sum "$fault" | tee -a "$report/source.txt"
  bazel_args=("--test_arg=--test-name-pattern=$test_pattern")
fi

source .github/scripts/ci-tools.sh
source bazel/full-suite.sh
bin="$RUNNER_TEMP/send-proof-bin"
mkdir -p "$bin"
ci_tools_fetch bazel "$bin/bazel"
chmod +x "$bin/bazel"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
limits=$(full_suite_resource_args /sys/fs/cgroup)
mapfile -t resources <<< "$limits"
df -B1 /work | tee "$report/scratch-before.txt"

status=0
env LEGION_BASE_SHA="$base" "$bin/bazel" --host_jvm_args=-Xmx3g test \
  --config=ci --nocache_test_results --keep_going --test_output=all \
  "--build_metadata=COMMIT_SHA=$base" "--build_metadata=SEND_RECOVERY_TREE=$(git write-tree)" \
  "--build_event_json_file=$report/bep.json" --nobuild_event_json_file_path_conversion \
  "${resources[@]}" "${bazel_args[@]}" "${targets[@]}" \
  2>&1 | tee "$report/bazel.log" || status=$?
printf '%s\n' "$status" > "$report/bazel-exit.txt"
df -B1 /work | tee "$report/scratch-after.txt"
exit "$status"
