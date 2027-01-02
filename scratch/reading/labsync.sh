#!/bin/bash
# labsync.sh <commit>: export the packages that doctext/compare needs, without other packages' test data
set -e
G=/legion/repos/github.com/cybermonklabs/legion/.git; L=/legion/scratch/tmp/r8402/lab
git -C $G archive $1 packages/envoy/go.mod packages/envoy/go.sum packages/envoy/clock packages/envoy/dispatchbody packages/envoy/internal/contracts packages/envoy/internal/dispatch/blockwire packages/envoy/internal/dispatch/bytelru packages/envoy/internal/dispatch/excerpt packages/envoy/internal/dispatch/pmdoc packages/envoy/internal/dispatch/doctext packages/envoy/internal/dispatch/text packages/envoy/internal/dispatch/memorybudget packages/envoy/checknames packages/envoy/cievidence packages/envoy/internal/id packages/envoy/internal/prtext packages/envoy/listenerwire packages/envoy/internal/weborigin packages/envoy/httpoutage packages/envoy/internal/fold | tar -x -C $L
echo $1 > $L/COMMIT
