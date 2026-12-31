#!/usr/bin/env bash
set -uo pipefail
status=0
vet() { local dir=$1 tags=$2; echo "== vet $dir -tags '$tags'"; go -C "$dir" vet -tags "$tags" ./... 2>&1 | grep -vE '^(#|go: downloading)' | sort -u | head -80; [ "${PIPESTATUS[0]}" = 0 ] || { echo "FAILED $dir $tags"; status=1; }; }
vet packages/envoy testhooks
vet packages/envoy testhooks,twobuild
vet packages/envoy testhooks,basebuild
vet packages/envoy testhooks,multiprocess
vet packages/envoy testhooks,memory,natslive,e2e
vet packages/envoy ''
vet packages/daemon e2e
exit "$status"
