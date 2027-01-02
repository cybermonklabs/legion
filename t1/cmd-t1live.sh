rm -f zz-loop.sh
export DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
mkdir -p /tmp/t1live && cd packages/envoy || exit 1
go build -o /tmp/t1live/head ./cmd/dispatch; echo "build exit $?"
go build -tags testhooks -o /tmp/t1live/hooked ./cmd/dispatch; echo "hooked build exit $?"
DISPATCH_TEST_HEAD_BIN=/tmp/t1live/head DISPATCH_TEST_HOOKED_BIN=/tmp/t1live/hooked DISPATCH_TEST_BASE_BIN=/tmp/t1live/head UNREADABLE_ROWS_READER_OUT=/tmp/t1live/r.jsonl UNREADABLE_ROWS_INDEX_OUT=/tmp/t1live/i.json go test $(./scripts/nats-server-stamp.sh) -tags e2e,testhooks -count=1 -v -timeout 30m -run '^(TestUnreadableRowsLive|TestUnreadableRowsLiveTester)$' ./cmd/dispatch > /tmp/t1live/out 2>&1; echo "live exit $?"
grep -cE '^ *--- PASS' /tmp/t1live/out; grep -nE '^ *--- FAIL|^(ok|FAIL|panic)' /tmp/t1live/out | head -40; L=$(grep -n -m1 -E '^--- FAIL: TestUnreadableRowsLive ' /tmp/t1live/out | cut -d: -f1); [ -z "$L" ] || head -$L /tmp/t1live/out | grep -E '_test.go:[0-9]+' | tail -8 | cut -c1-500
