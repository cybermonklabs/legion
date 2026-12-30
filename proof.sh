#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"
echo "== consumernames"; (cd packages/envoy && go test -vet=off -count=1 -timeout 900s ./consumernames 2>&1) | grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+:' | cut -c1-300 | head -40
echo "== gcp"; (cd packages/envoy/infra && go test -vet=off -count=1 -timeout 1500s ./gcp 2>&1) | grep -aE '^\s*--- FAIL|^(ok|FAIL|panic)|_test\.go:[0-9]+:|undefined|cannot use' | cut -c1-300 | head -60
echo "== vet gcp"; (cd packages/envoy/infra && go vet ./gcp 2>&1) | tail -3 | cut -c1-200; echo "== end"
