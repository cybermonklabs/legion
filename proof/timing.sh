#!/usr/bin/env bash
# Seconds that the lint steps of two large tests take: on the base of #15219 (rules) and on its test merge, without
# our 50 code rules (plain); and before (joint) and after (types) the types are in the facts files.
# One machine, eight jobs, one tree after the other.
main() {
  set -uo pipefail
  cd "$(git rev-parse --show-toplevel)" || exit 1
  local work t c i=0; work=$(mktemp -d "${RUNNER_TEMP:-/work}/timing.XXXXXX"); mkdir -p /work/keys-out
  local -A at=([rules]=bc2d3b8b4a3ed6710001d5bc9389d4524a9718a3 [plain]=ff3433b4c082d2e0630df009fda74197253929f5 [joint]=c41c366c40ef6df75b52a567afa5cffaebeba210 [types]=e7e5fb69922d1aa3194dbc65c0c24f1674481b7b)
  curl -sSfL --retry 5 -o "$work/bazel" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 && echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $work/bazel" | sha256sum -c --quiet && chmod +x "$work/bazel" || { echo "RESULT no bazelisk"; exit 1; }
  export PATH=$work:$PATH BAZELISK_HOME=$work/bazelisk
  echo "FACT cpus=$(nproc) cpu=$(sed -n 's/^model name[^:]*: //p' /proc/cpuinfo | head -1)"
  for t in rules plain joint types; do
    git checkout -q --detach "${at[$t]}" && rm -rf proof; echo "FACT $t commit=$(git rev-parse HEAD) clean=$([[ -z $(git status --porcelain) ]] && echo yes || echo no)"
    bazel --output_user_root="$work/root" build --config=ci --repository_cache="$work/downloads" //bazel/go:nogo >"$work/$t-nogo.log" 2>&1; echo "RESULT $t nogo exit=$?"
    bazel --output_user_root="$work/root" build --config=ci --repository_cache="$work/downloads" --disk_cache= --jobs=8 --local_resources=cpu=8 --execution_log_compact_file="/work/keys-out/$t.binpb.zst" \
      --output_groups=nogo_fix //packages/envoy/internal/dispatch/api:api_test_vet //packages/daemon/internal/daemon:daemon_test_vet >"$work/$t.log" 2>&1
    c=$?; echo "RESULT $t exit=$c $(grep -E 'INFO: [0-9]+ process|Critical Path' "$work/$t.log" | tr '\n' ' ')"; grep -E '^ERROR' "$work/$t.log" | cut -c1-300 | head -5
    bazel --output_user_root="$work/root" clean >/dev/null 2>&1
  done
}
main "$@"
exit
