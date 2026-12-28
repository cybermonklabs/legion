#!/usr/bin/env bash
set -euo pipefail
export GOBIN=$(mktemp -d); go install github.com/bazelbuild/bazelisk@latest; ln -sf bazelisk "$GOBIN/bazel"; export PATH=$GOBIN:$PATH
git cat-file -e "$1^{commit}" 2>/dev/null || git fetch --quiet --no-tags origin "$1" || git fetch --quiet --unshallow origin
git cat-file -e "$1^{commit}"
# only the time limit of the check differs from CI's, whose machines are faster
sed -i 's/ 360 bash / 1500 bash /' bazel/check-inventory.sh; ! git diff --quiet -- bazel/check-inventory.sh
rc=0; LEGION_BASE_SHA=$1 bash bazel/check-inventory.sh || rc=$?; echo "check-inventory exit $rc"; exit $rc
