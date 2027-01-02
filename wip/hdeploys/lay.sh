#!/bin/bash
# lay.sh <commit> <empty dir> : the files of the two changes, as the commit holds them
commit=$1; out=$2; P=packages/envoy/internal/dispatch
mkdir -p "$out"
cd /legion/scratch/tmp/i10462/clone1 || exit 1
git archive "$commit" -- "$P/api/server.go" "$P/app/modules.go" "$P/app/humadoc" "$P/app/modules_test.go" "$P/app/openapi_test.go" \
  "$P/app/scratch_rig_test.go" "$P/app/BUILD.bazel" "$P/api/AGENTS.md" "$P/api/delivery/results_deploys.go" "$P/api/delivery/deploy_receipts.go" \
  "$P/api/delivery/route_api_v2_deploys+get.go" "$P/api/delivery/route_api_v2_deploys+post.go" "$P/api/delivery/BUILD.bazel" \
  "$P/api/testdata/issue_key_census/deploys.txt" .dispatch/architecture/dispatch-deploys.md "${@:3}" | tar -x -C "$out"
