#!/usr/bin/env bash
# people-nohub-listener.sh: vet and the whole tests of cmd/listener with testhooks. This base does not build internal/dispatch/api/core with that tag, so the run first makes main's own one-word correction of it
set -uo pipefail
export GOMAXPROCS=8
printf 'NOHUB_HEAD %s\n' "$(git rev-parse HEAD)"
sed -i 's/(\*Server)\.callerReadsRow$/(*Server).CallerReadsRow/' packages/envoy/internal/dispatch/api/core/bridge_routes_testhooks.go
git diff --stat; git diff | grep '^[-+]var'
go -C packages/envoy vet -tags testhooks ./cmd/listener; r0=$?; printf 'NOHUB_LISTENER_VET_EXIT %d\n' "$r0"
go -C packages/envoy test -tags testhooks -count=1 -timeout 40m ./cmd/listener 2>&1 | grep -E '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: ' | grep -vE '> (POST|PUT|GET) ' | cut -c1-500; r1=${PIPESTATUS[0]}; printf 'NOHUB_LISTENER_TEST_EXIT %d\n' "$r1"
[ "$r0$r1" = 00 ]
