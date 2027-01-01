#!/usr/bin/env bash
# people-ln9-go.sh: people-lostnext8-go.sh, and the load program, which no Bazel target builds and go vet ./... passes over
bad=0
go -C packages/envoy vet -tags testhooks ./scripts/testdata/revocation-probe; rc=$?; echo "NINE_PROBE_VET_EXIT $rc"; [ "$rc" = 0 ] || bad=1
go -C packages/envoy test -tags testhooks -count=1 ./scripts/testdata/revocation-probe; rc=$?; echo "NINE_PROBE_TEST_EXIT $rc"; [ "$rc" = 0 ] || bad=1
bash wipcheck/people-lostnext8-go.sh || bad=1
echo "NINE_GO_EXIT $bad"; exit $bad
