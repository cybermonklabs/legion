#!/usr/bin/env bash
set -euo pipefail
bazel=${BAZEL:-bazel}
"$bazel" run //tools/cmd/x -- --workspace "$PWD"
