#!/usr/bin/env bash
export SRC=/legion/scratch/tmp/infra9586-tester/tbclone
R=/legion/scratch/tmp/infra9586-tester/row.sh
TB='^(TestATwoBuildRollSendsEachTopicSendUnderOneID)$'
envrun() { env -u ENVOY_TEST_BINARIES -u DISPATCH_CURRENT_COMMIT DISPATCH_TEST_LAZY_TEMPLATES=1 DISPATCH_PREVIOUS_BUILD=/legion/scratch/tmp/infra9586-dispatch-base-8cde5156 "$@"; }
envrun $R c-order-twobuild ./cmd/dispatch/ "$TB" -tags twobuild -parallel 1 -v -timeout 30m
envrun env GOFLAGS=-overlay=/legion/scratch/tmp/infra9586-tester/mutants/m11/overlay-ws.json $R mut-m11-twobuild ./cmd/dispatch/ "$TB" -tags twobuild -parallel 1 -v -timeout 30m
envrun env GOFLAGS=-overlay=/legion/scratch/tmp/infra9586-tester/mutants/m14/overlay-ws.json $R mut-m14-twobuild ./cmd/dispatch/ "$TB" -tags twobuild -parallel 1 -v -timeout 30m
echo TWOBUILD DONE
