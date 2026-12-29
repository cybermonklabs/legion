#!/usr/bin/env bash
set -euo pipefail
source .github/scripts/ci-tools.sh
bin=$(mktemp -d "$RUNNER_TEMP/launcher-gazelle.XXXXXX")
ci_tools_fetch bazel "$bin/bazel"
chmod +x "$bin/bazel"
B=("$bin/bazel" --output_user_root=/work/cache/bazel --host_jvm_args=-Xmx1536m)
trap '"${B[@]}" shutdown' EXIT
"${B[@]}" run --config=ci --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 //:gazelle
git diff --exit-code -- '**/BUILD.bazel'
printf 'LAUNCHER_GAZELLE_NO_BUILD_DIFF\n'
"${B[@]}" test --config=ci --jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048 //:gazelle_test //packages/daemon/internal/launcher:daemon_gofmt_test //packages/envoy/cmd/architecture-check:architecture_notes
