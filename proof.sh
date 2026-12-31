#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d); R=$PWD
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: |^\s+Error:|cannot use|undefined|DATA RACE' | cut -c1-360 | head -${1:-150}; }
m() { git apply packages/envoy/$1 && echo "== $1" && (cd $2 && go test -vet=off -count=1 -timeout 600s $3 -run "$4" -v 2>&1 | grep -aE '^\s*--- FAIL|^(ok|FAIL)' | cut -c1-200 | head -12); git checkout -q -- packages; }
C=infra/core/testdata/mutants
m $C/nats-layout-drops-kept-lane.patch packages/envoy/infra ./core '^TestEveryClosedListFamilyAndLegionLaneStillLands$'
m $C/nats-layout-kept-residual-crossed.patch packages/envoy/infra ./core '^TestAResidualKeptPublishFromCLIENTSIsNotStored$'
m $C/nats-layout-kept-residual-crossed.patch packages/envoy ./natslayout/verify '^TestTheDeclaredStepsPass$'
m $C/nats-layout-kept-whole.patch packages/envoy/infra ./core '^(TestEachFamilysNamedWriterPublishesAndOthersAreRefused|TestAResidualKeptPublishFromCLIENTSIsNotStored)$'
m natsgrant/testdata/mutants/nats-private-wake-names-the-project-twice.patch packages/envoy "$(sed -n 's/^# package: //p' packages/envoy/natsgrant/testdata/mutants/nats-private-wake-names-the-project-twice.patch | head -1)" "$(sed -n 's/^# must fail: //p' packages/envoy/natsgrant/testdata/mutants/nats-private-wake-names-the-project-twice.patch | cut -d/ -f1 | paste -sd'|')"
echo "== unmutated"; (cd packages/envoy/infra && go test -vet=off -count=1 -timeout 600s ./core -run '^(TestEveryClosedListFamilyAndLegionLaneStillLands|TestAResidualKeptPublishFromCLIENTSIsNotStored|TestEachFamilysNamedWriterPublishesAndOthersAreRefused)$' 2>&1 | tail -3)
echo "== end"
