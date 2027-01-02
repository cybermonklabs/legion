#!/bin/bash
# lay_acts.sh <commit> <empty dir>
P=packages/envoy/internal/dispatch; mkdir -p "$2"; cd /legion/scratch/tmp/i10462/clone1 || exit 1
git archive "$1" -- packages/envoy/dispatchops/priorities "$P/api/issues/priority_operations.go" "$P/api/issues/v2_projects.go" "$P/api/issues/BUILD.bazel" \
  "$P/api/issues/route_api_v2_priorities_{id}_acts+get.go" "$P/app/modules.go" "$P/app/priorities_test.go" "$P/app/BUILD.bazel" | tar -x -C "$2"
cd "$2" && git init -q . && git add -A && git -c user.name=x -c user.email=x@x commit -qm base
