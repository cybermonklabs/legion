#!/usr/bin/env bash
# people-final813k-go.sh: after the join: the refusals made anew, both vets of both modules, the packages that differ from a parent and meet a package of ours, and the whole broker
set -uo pipefail; export GOMAXPROCS=12; bad=0; C=./internal/cipher; r=packages/envoy/cmd/cipher-refgen/testdata/refusals.json
(cd packages/envoy && go run ./cmd/cipher-refgen --refusals ../.. >/tmp/refusals.json); rc=$?; echo "K_REFGEN_EXIT $rc"; [ $rc = 0 ] || bad=1
if cmp -s $r /tmp/refusals.json; then echo "K_REFUSALS unchanged"; else echo "K_REFUSALS differ"; diff -u $r /tmp/refusals.json; bad=1; [ $rc = 0 ] && cp /tmp/refusals.json $r; fi
for m in packages/envoy packages/envoy/infra; do for tag in none testhooks; do f=(); [ $tag = none ] || f=(-tags $tag); go -C $m vet "${f[@]}" ./... >/tmp/v.log 2>&1; rc=$?; echo "K_VET_EXIT $rc $m $tag"; [ $rc = 0 ] || { bad=1; grep -aE '^#|\.go:[0-9]+' /tmp/v.log | cut -c1-300 | head -30; }; done; done
stamp=-ldflags=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1
broker=$(cd packages/envoy && go list -tags testhooks $C/... | grep -v '/proxyrules$' | sed 's#^github.com/sjawhar/envoy#.#' | paste -sd' ')
for p in "$broker" "./accesswire ./internal/oidc ./internal/login/... ./internal/holdrecord/... ./internal/testnats/... ./internal/ciphertoken/... ./internal/cipherclient/... ./internal/bus ./natslevel/... ./natsgrant/... ./natscred/... ./natslayout/... ./nativeclient ./cmd/cipher ./cmd/cipher-refgen/... ./cmd/envoy-probe/... ./cipherclient ./infra/core ./infra/gcp ./infra/hubfile ./infra/barrierread ./infra/census ./infra/provider ./infra/internal/... ./infra/cmd/envoy-infra/..." ./cmd/cipherd; do
  go -C packages/envoy test "$stamp" -tags testhooks -count=1 -p 4 -timeout 28m $p >/tmp/o.log 2>&1; rc=$?; grep -aE '^(ok|FAIL|panic)|--- FAIL|cannot find' /tmp/o.log | cut -c1-200
  [ $rc = 0 ] || { bad=1; grep -aE '_test\.go:[0-9]+: |\.go:[0-9]+:[0-9]+: ' /tmp/o.log | grep -avE '_test\.go:[0-9]+: > ' | cut -c1-500 | tail -80; }; echo "K_TEST_EXIT $rc $p" | cut -c1-120
done
echo "K_GO_EXIT $bad"; exit $bad
