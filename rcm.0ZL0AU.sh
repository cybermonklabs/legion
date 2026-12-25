#!/bin/bash
set -u
git apply --whitespace=nowarn "$RT_INPUTS/change.diff" || { echo "remote-cmd: the change does not apply"; exit 3; }
cd packages/envoy || exit 3
echo "### gofmt"; gofmt -l internal/fanout/protocol internal/fanout/scan internal/fanout/store internal/fanout/service listenerwire; echo "gofmt exit $?"
echo "### vet"; go vet -tags natslive ./internal/fanout/protocol/ ./internal/fanout/scan/ ./internal/fanout/store/ ./internal/fanout/service/ ./listenerwire/ ./internal/fanout/router/ ./internal/fanout/replay/ ./internal/fanout/fenceproof/ ./cmd/fanout/; echo "vet exit $?"
echo "### service"; go test -tags natslive -count=1 -timeout 3000s -v ./internal/fanout/service/; echo "service exit $?"
echo "### misc"; go test -tags natslive -count=1 -timeout 3000s ./internal/fanout/store/ ./listenerwire/ ./internal/fanout/protocol/ ./internal/fanout/router/ ./internal/fanout/replay/ ./internal/fanout/fenceproof/ ./cmd/fanout/; echo "misc exit $?"
echo "remote-cmd: done"
