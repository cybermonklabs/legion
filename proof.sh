#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"
v() { echo "== vet $1 $2"; (cd "$1" && go vet $2 ./... 2>&1) | grep -vE '^#|downloading' | cut -c1-240 | head -30; echo "exit ${PIPESTATUS[0]}"; }
v packages/envoy ""; v packages/envoy "-tags testhooks"; v packages/envoy "-tags natslive"; v packages/envoy/infra ""; v packages/envoy/infra "-tags natslive"; v packages/daemon ""; v packages/daemon "-tags e2e"; echo "== end"
