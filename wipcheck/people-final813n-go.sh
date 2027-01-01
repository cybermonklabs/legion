#!/usr/bin/env bash
# people-final813n-go.sh: after the join with main at 39323f8d: the refusals made anew, both vets of both modules, the packages that the join reaches, and the whole broker program
set -uo pipefail; export GOMAXPROCS=12; bad=0; C=./internal/cipher; r=packages/envoy/cmd/cipher-refgen/testdata/refusals.json
(cd packages/envoy && go run ./cmd/cipher-refgen --refusals ../.. >/tmp/refusals.json); rc=$?; echo "N_REFGEN_EXIT $rc"; [ $rc = 0 ] || bad=1
if cmp -s $r /tmp/refusals.json; then echo "N_REFUSALS unchanged"; else echo "N_REFUSALS differ"; diff -u $r /tmp/refusals.json; bad=1; [ $rc = 0 ] && cp /tmp/refusals.json $r; fi
for m in packages/envoy packages/envoy/infra; do for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C $m vet "${f[@]}" ./... >/tmp/v.log 2>&1; rc=$?; echo "N_VET_EXIT $rc $m $tag"; [ $rc = 0 ] || { bad=1; grep -aE '^#|\.go:[0-9]+' /tmp/v.log | cut -c1-300 | head -30; }; done; done
stamp=-ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1
broker=$(cd packages/envoy && go list -tags testhooks $C/... | grep -v '/proxyrules$' | sed 's#^github.com/sjawhar/envoy#.#' | paste -sd' ')
quint='^(TestTheRevocationModelHoldsItsBound|TestAModelCountingFromTheAnswerBreaksTheBound)$' # Bazel gives these two their model checker
for p in "$broker" "./internal/login/... ./internal/redirects/... ./internal/ciphertoken/... ./internal/cipherclient/... ./cipherclient ./internal/bus ./envoybus ./internal/webhook ./cmd/cipher-refgen/... ./infra/core ./infra/gcp" ./cmd/cipherd; do
  go -C packages/envoy test "$stamp" -tags testhooks -count=1 -p 4 -timeout 28m -skip "$quint" $p >/tmp/o.log 2>&1; rc=$?; grep -aE '^(ok|FAIL|panic)|--- FAIL|cannot find' /tmp/o.log | cut -c1-200
  [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' /tmp/o.log | grep -avE '_test\.go:[0-9]+: > ' | cut -c1-500 | tail -80; }; echo "N_TEST_EXIT $rc $p" | cut -c1-120
done
echo "N_GO_EXIT $bad"; exit $bad
