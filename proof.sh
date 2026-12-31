#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" GOFLAGS=-mod=readonly
W=$(mktemp -d); R=$PWD
(cd packages/daemon && go build -o $W/nats-server github.com/nats-io/nats-server/v2 ); export TESTNATS_SERVER_2_15_4=$W/nats-server; (cd packages/envoy && go build -o $W/natsimage ./internal/testnats/cmd/natsimage) && export LEGION_TEST_NATS_IMAGE_HELPER=$W/natsimage
f() { grep -aE '^\s*--- FAIL|^(ok|FAIL|panic|\?)|_test\.go:[0-9]+: |^\s+Error:|cannot use|undefined|DATA RACE' | cut -c1-360 | head -${1:-150}; }
T='^TestTheTakeoverGrantIsAskedOncePerEpisode$'
r() { go test -c -vet=off -tags testhooks -o $W/$1.test ./cmd/listener && (cd cmd/listener && for load in 1 16; do $W/$1.test -test.run "$T" -test.count=400 -test.cpu $load -test.timeout 600s > $W/$1.$load 2>&1; echo "$1 cpu $load: $(grep -ac '^--- FAIL' $W/$1.$load) of 400 failed"; for i in $(seq 1 24); do (nice $W/$1.test -test.run "$T" -test.count=60 -test.timeout 600s > $W/$1.p$i 2>&1) & done; wait; echo "$1 24 at once: $(cat $W/$1.p* | grep -ac '^--- FAIL') of 1440 failed"; done; cat $W/$1.* 2>/dev/null | grep -a '_test\.go:' | sed -E 's/[0-9a-f]{16,}//g' | cut -c1-260 | sort | uniq -c | sort -rn | head -6); }
cd packages/envoy; echo "== change"; r change
git worktree add -q $W/old HEAD~2; cd $W/old/packages/envoy; echo "== base"; r base
echo "== end"
