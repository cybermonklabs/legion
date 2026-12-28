#!/usr/bin/env bash
# bazel/check-inventory.sh at the change's own commit, this commit's parent.
main() {
  set -uo pipefail
  cd "$(git rev-parse --show-toplevel)"; work=$(mktemp -d "${RUNNER_TEMP:-/work}/check.XXXXXX");
  local proof; proof=$(git rev-parse HEAD); git checkout -q --detach HEAD^; rm -rf proof
  echo "FACT commit=$(git rev-parse HEAD) base=$(git rev-parse HEAD^) clean=$([[ -z $(git status --porcelain) ]] && echo yes || echo no) cpus=$(nproc)"
  curl -sSfL --retry 5 -o "$work/bazel" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 && echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $work/bazel" | sha256sum -c --quiet && chmod +x "$work/bazel" || { echo "RESULT no bazelisk"; exit 1; }
  export PATH=$work:$PATH BAZELISK_HOME=$work/bazelisk
  bazel version | grep 'Build label' || { echo "RESULT Bazel does not start"; exit 1; }
  local start=$SECONDS
  LEGION_BASE_SHA=041ff3634d7f7a1350d165b647632a7b4b385eba bash bazel/check-inventory.sh >"$work/inventory.log" 2>&1
  echo "RESULT check-inventory exit=$? seconds=$((SECONDS - start))"; tail -15 "$work/inventory.log" | cut -c1-300
  git checkout -q "$proof"
}
main "$@"
exit
