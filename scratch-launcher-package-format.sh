#!/usr/bin/env bash
set -euo pipefail
source .github/scripts/ci-tools.sh
bin=$(mktemp -d "$RUNNER_TEMP/launcher-format.XXXXXX")
ci_tools_fetch bazel "$bin/bazel"
chmod +x "$bin/bazel"
B=("$bin/bazel" --output_user_root=/work/cache/bazel --host_jvm_args=-Xmx1536m)
trap '"${B[@]}" shutdown' EXIT
"${B[@]}" test --config=ci --jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048 //packages/daemon/internal/launcher:daemon_gofmt_test //packages/daemon/internal/ompsessions:daemon_gofmt_test //packages/daemon/internal/claudelaunch:daemon_gofmt_test //packages/daemon/internal/claudebridge:daemon_gofmt_test
