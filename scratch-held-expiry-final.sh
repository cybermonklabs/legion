#!/usr/bin/env bash
set -euo pipefail
source .github/scripts/ci-tools.sh
bin=$(mktemp -d "$RUNNER_TEMP/held-expiry-final.XXXXXX")
ci_tools_fetch bazel "$bin/bazel"
chmod +x "$bin/bazel"
B=("$bin/bazel" --output_user_root=/work/cache/bazel --host_jvm_args=-Xmx1536m)
trap '"${B[@]}" shutdown' EXIT
printf 'HELD_EXPIRY_FINAL_HEAD=%s\n' "$(git rev-parse HEAD)"
"${B[@]}" run --config=ci --jobs=8 //:gazelle
git diff --exit-code -- '**/BUILD.bazel'
printf 'HELD_EXPIRY_GAZELLE_NO_DIFF\n'
"${B[@]}" test --config=ci --jobs=8 --nocache_test_results --test_output=errors //packages/envoy/cmd/listener:listener_test_shard_18 //packages/envoy/cmd/listener:envoy_gofmt_test //:gazelle_test
printf 'HELD_EXPIRY_WHOLE_SHARD_PASSED\n'
