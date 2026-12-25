#!/bin/bash
set -u
git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "remote-cmd: the change does not apply"; exit 3; }
cd packages/envoy || exit 3
go test -tags natslive -count=1 -timeout 5000s -v ./internal/fanout/scan/; echo "scan exit $?"
echo "remote-cmd: done"
