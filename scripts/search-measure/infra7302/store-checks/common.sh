#!/usr/bin/env bash
set -uo pipefail
export LC_ALL=C
here=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit 2

audit_step() {
  local name=$1 rc
  shift
  mkdir -p "$out/steps/$name" || return 2
  printf '%q ' "$@" >"$out/steps/$name/command.txt"
  printf '\n' >>"$out/steps/$name/command.txt"
  printf '%s\tstart\t%s\n' "$name" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
  "$@" >"$out/steps/$name/raw.log" 2>&1
  rc=$?
  printf '%s\n' "$rc" >"$out/steps/$name/raw.exit"
  printf '%s\texit %s\t%s\n' "$name" "$rc" "$(date -u +%FT%TZ)" >>"$out/steps.tsv"
  printf '%s: exit %s; full output %s/steps/%s/raw.log\n' "$name" "$rc" "$out" "$name"
  return "$rc"
}

identity() {
  [[ $(git -C "$tree" rev-parse HEAD) == "$head" ]] &&
    git -C "$tree" diff --exit-code "$head" -- &&
    git -C "$tree" diff --cached --exit-code "$head" -- || return 2
  [[ -z $(git -C "$tree" ls-files --others --exclude-standard) ]] || return 2
  printf 'candidate %s\nmeasurement %s\n' "$head" "$(git -C "${RT_ROOT:?}" rev-parse HEAD)"
  git -C "$tree" log -1 --format='%H %s'
  sha256sum "$here"/*
}

setup_bazel() {
  local version digest machine
  case $(uname -m) in
    x86_64) machine=x86_64; bazel_row=bazel; bazelisk_row=bazelisk ;;
    aarch64|arm64) machine=arm64; bazel_row=bazel-aarch64; bazelisk_row=bazelisk-aarch64 ;;
    *) return 2 ;;
  esac
  export CI_TOOLS_MANIFEST=$tree/.github/ci-tools.yaml
  source "$tree/.github/scripts/ci-tools.sh" || return 2
  version=$(ci_tools_field "$bazel_row" version) && digest=$(ci_tools_digest "$bazel_row") || return 2
  [[ $(tr -d '[:space:]' <"$tree/.bazelversion") == "$version" && $digest =~ ^[0-9a-f]{64}$ ]] || return 2
  mkdir -p "$work/bin" "$work/bazelisk/downloads/sha256/$digest/bin" "$work/bazelisk/downloads/metadata/bazelbuild" || return 2
  ci_tools_fetch "$bazelisk_row" "$work/bin/bazel" &&
    ci_tools_fetch "$bazel_row" "$work/bazelisk/downloads/sha256/$digest/bin/bazel" &&
    chmod 0755 "$work/bin/bazel" "$work/bazelisk/downloads/sha256/$digest/bin/bazel" || return 2
  printf '%s' "$digest" >"$work/bazelisk/downloads/metadata/bazelbuild/bazel-$version-linux-$machine" || return 2
  export BAZELISK_HOME=$work/bazelisk BAZELISK_VERIFY_SHA256=$digest PATH=$work/bin:$PATH
  (cd "$tree" && bazel --version)
}

bz() { (cd "$tree" && bazel --output_user_root="$work/bazel-root" "$@"); }

bazel_case() {
  local run_out=$1 package=$2 pattern=$3 labels_file=$4 rc copied
  local -a labels
  mapfile -t labels <"$labels_file"
  ((${#labels[@]} > 0)) || return 2
  mkdir -p "$run_out" || return 2
  printf '%s\n' "${labels[@]}" >"$run_out/targets.txt"
  printf '%q ' bazel --output_user_root="$work/bazel-root" test --config=ci --nocache_test_results --keep_going \
    "--build_metadata=COMMIT_SHA=$head" --nozip_undeclared_test_outputs "--jobs=$cpus" \
    "--local_resources=cpu=$cpus" "--local_resources=memory=$memory" \
    "--build_event_json_file=$run_out/bep.json" --nobuild_event_json_file_path_conversion \
    "--test_arg=-test.run=$pattern" "${labels[@]}" >"$run_out/command.txt"
  printf '\n' >>"$run_out/command.txt"
  bz test --config=ci --nocache_test_results --keep_going "--build_metadata=COMMIT_SHA=$head" \
    --nozip_undeclared_test_outputs "--jobs=$cpus" "--local_resources=cpu=$cpus" "--local_resources=memory=$memory" \
    "--build_event_json_file=$run_out/bep.json" --nobuild_event_json_file_path_conversion \
    "--test_arg=-test.run=$pattern" "${labels[@]}" >"$run_out/raw.log" 2>&1
  rc=$?
  printf '%s\n' "$rc" >"$run_out/raw.exit"
  python3 "$here/evidence.py" collect "$run_out" "$package"
  copied=$?
  printf '%s\n' "$copied" >"$run_out/collect.exit"
  return "$rc"
}
