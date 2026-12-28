#!/usr/bin/env bash
# Runs each vet test of the three Go modules by itself and prints which planted faults it reports.
set -uo pipefail
export LEGION_BASE_SHA=${LEGION_BASE_SHA:-$(git rev-parse HEAD^)}
work=$(mktemp -d "${RUNNER_TEMP:-/work}/vets.XXXXXX")
curl -sSfL --retry 5 -o "$work/bazel" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 &&
  echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $work/bazel" | sha256sum -c - && chmod +x "$work/bazel" || exit 3
export BAZELISK_HOME=$work/bazelisk
bazel=$work/bazel
echo "bazel: $bazel, $(nproc) CPUs"
for t in //packages/daemon:go_vet_e2e //packages/daemon:go_vet_darwin \
  //packages/envoy:go_vet_moto_cipher //packages/envoy:go_vet_cipher_no_kubernetes //packages/envoy:go_vet_cipher_no_google \
  //packages/envoy:go_vet_cipher_no_github //packages/envoy:go_vet_darwin //packages/envoy:go_vet_linux \
  //packages/envoy:code_rules_vet //packages/envoy/infra:go_vet_live //packages/envoy/infra:go_vet_darwin; do
  out=$(mktemp)
  "$bazel" test --config=ci --remote_download_minimal --keep_going --test_output=all --nocache_test_results "$t" > "$out" 2>&1
  echo "VET $t exit $? $(grep -oE 'Analyzed .*' "$out" | tail -1) $(grep -oE '[0-9,]+ processes: .*' "$out" | tail -1)"
  grep -oE 'packages/[^ :]+\.go:[0-9]+:[0-9]+: .*' "$out" | sort -u | sed "s|^|FOUND $t |"
  grep -E '^ERROR' "$out" | grep -v 'go: ' | cut -c1-300 | sort -u | awk 'NR<6'
  rm -f "$out"
done
