#!/usr/bin/env bash
set -u; mkdir -p "${TMPDIR:=/tmp}"; export BROKER_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}" DISPATCH_TEST_DATABASE_URL="${LEGION_TEST_PG_DSN:-}"
W=$(mktemp -d); (cd packages/envoy && go build -o $W/nats-server github.com/nats-io/nats-server/v2); export PATH="$W:$PATH" TESTNATS_SERVER_2_15_4=$W/nats-server; cd packages/envoy; D=internal/cipher/natscallout
go test -race -vet=off -tags testhooks -c -o /tmp/lvl.test ./$D && echo "built with race"; LOGIN=$(sed -n '/^LOGIN = \[/,/^\]/p' $D/BUILD.bazel | grep -oE '"Test[^"]+"' | tr -d '"' | paste -sd'|'); cd $D
for i in $(seq 24); do ( for n in $(seq 40); do /tmp/lvl.test -test.v -test.run "^($LOGIN)\$" -test.parallel=4 > /tmp/g.$i.$n 2>&1; grep -qE '^FAIL|^panic' /tmp/g.$i.$n || rm -f /tmp/g.$i.$n; echo x >> /tmp/count.$i; done ) & done; wait
echo "group runs $(cat /tmp/count.* | wc -l), failed $(ls /tmp/g.* 2>/dev/null | wc -l)"; grep -hE -- '^\s*--- FAIL' /tmp/g.* 2>/dev/null | sed -E 's/ \([0-9.]+s\)//' | sort | uniq -c | sort -rn | head -12
for f in $(ls /tmp/g.* 2>/dev/null | head -6); do echo "######## $f"; grep -nE '_test\.go:[0-9]+:|Error Trace|Error:|Messages|expected|actual|panic|gave up|--- FAIL' $f | cut -c1-320 | head -24; done; echo "== end"
