#!/usr/bin/env bash
# people-rolestores-big.sh: the whole tests of the listener's, the broker's and Dispatch's programs and of the daemon's two packages that import natsgrant
set -uo pipefail
export GOMAXPROCS=8
printf 'ROLES_BIG_HEAD %s\n' "$(git rev-parse HEAD)"
stamp=-X=github.com/nats-io/nats-server/v2/server.gitCommit=e2e7cb1; bad=0
run() { local name=$1 module=$2; shift 2
  go -C "$module" test -tags testhooks -ldflags="$stamp" -count=1 -p 2 -timeout 40m "$@" 2>&1 | grep -E '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: ' | grep -vE '> (POST|PUT|GET) ' | cut -c1-400; local rc=${PIPESTATUS[0]}
  printf 'ROLES_BIG_%s_EXIT %d\n' "$name" "$rc"; [ "$rc" = 0 ] || bad=1; }
run ENVOY packages/envoy ./cmd/cipherd ./cmd/dispatch ./cmd/listener
run DAEMON packages/daemon ./internal/intake ./internal/daemon
printf 'ROLES_BIG_EXIT %d\n' "$bad"; exit "$bad"
