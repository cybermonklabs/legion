#!/usr/bin/env bash
# targets.sh <head>: starts the static and page targets at a pushed head, in four runs under the 20 minute limit.
set -euo pipefail
head=$1; d=//packages/envoy/cmd/dispatch k=//packages/envoy/internal/dispatch p=//packages/dispatch e=//packages/proof-editor
run() { gh workflow run test-target.yaml --repo cybermonklabs/legion --ref main -f "tested_sha=$head" -f "labels=$2" -f evidence=target-exit -f "request_id=infra-7364-$1-${head:0:8}"; }
run dead "//packages/envoy/checks/dead-code:deadcode_test //packages/envoy/checks/dead-code:unused_test"
run vetlinux "//packages/envoy:go_vet_linux"
run static "$d:dispatch_production_build_test $k/docs:docs_untagged_test $k/pmdoc:pmdoc_untagged_test $k/docs:envoy_gofmt_test $d:envoy_gofmt_test $d:openapi_check $d:openapi_hooks_check"
run web "//packages/contracts:check_go //packages/contracts:bun_test $p:typecheck_app $p:typecheck_test $p:typecheck_e2e $p:bun_test_web_main_features_doc $p:bun_test_web_wide $p:bun_test_web_main_features_kept-edits $e:bun_test_main $e:bun_test_main_4 $e:bun_test_live_collaboration $e:typecheck $p:spec_targets_test"
