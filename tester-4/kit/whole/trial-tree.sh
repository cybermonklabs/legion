#!/usr/bin/env bash
# prints a commit: #20938's head with the change's migration files alone
set -euo pipefail
export GIT_DIR=/legion/repos/github.com/cybermonklabs/legion/.git; P=$1 H=$2; W=$(mktemp -d /legion/scratch/tmp/t4/trial.XXXX); export GIT_INDEX_FILE=$W/index
git read-tree "$P"
git ls-tree "$H" packages/envoy/internal/dispatch/store/migrations/ | grep -E '/2027010106313[23]_' | while read -r mode _ blob path; do git update-index --add --cacheinfo "$mode,$blob,$path"; done
git commit-tree "$(git write-tree)" -p "$P" -m "test(dispatch): scratch tree of INFRA-10507's tester, not for merge"
