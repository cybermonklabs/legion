#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"; cd packages/envoy; r=0
t() { echo "== $*"; "$@" || r=1; }
(cd infra && PRODUCTION_RENDER_OUT=$PWD/gcp/testdata/production-render.golden go test ./gcp -count=1 -run '^TestProductionRender$' > /dev/null 2>&1); echo "== what the test writes beside the commit"; git diff --stat | cat; git diff -- infra/gcp | grep '^[-+]' | cut -c1-200 | head -20; git checkout -q -- infra
t go vet ./natsgrant ./listenerwire ./internal/cipher/natscallout
t go test -count=1 -timeout 1500s ./natsgrant ./listenerwire ./internal/cipher/natscallout ./internal/cipher/config ./internal/bus/kvrecords
(cd infra; t go test -count=1 -timeout 1500s ./core ./gcp ./barrierread; exit $r) || r=1
t go test -count=1 -timeout 600s ./cmd/listener -run '^(TestLaneRule.*|Test.*Lane.*|Test.*ExceptionTopic.*)$'
echo "== end $r"; exit $r
