#!/usr/bin/env bash
set -euo pipefail
read -r -a check <<< "${CHECK:-bazel run --config=ci //tools/cmd/x --}"
"${check[@]}" untouched --repo "$GITHUB_REPOSITORY"
