#!/usr/bin/env bash
# people-lines.sh PART...: the checks of the lines and metrics of a failed path read
set -uo pipefail
root=$PWD all=0; cd packages/envoy || exit 3
said() { echo "== $1: exit $2"; (($2 == 0)) || all=1; }
for part; do case $part in
vet) for tags in "" testhooks; do go vet ${tags:+-tags "$tags"} ./internal/cipher/... ./cmd/cipherd/... ./internal/cipherclient/... 2>&1 | grep -v downloading | head -60; said "vet '$tags'" "${PIPESTATUS[0]}"; done ;;
new) for r in 'sessionpath TestAReadThatFailsSaysHowMuchTimeItHadAndWhatItsPoolDid' 'podperson TestTheTimeOfEachCallCountsForItsRequest' 'oauth TestATokenRequestWithoutAPathLogsItsTimeAndItsPool' 'natscallout TestARefusalForAPathIsLoggedWithItsSessionOnceAMinute' '../../cmd/cipherd TestAPoolWithNoFreeConnectionShowsInEachFailedReadAndInTheMetrics'; do
	set -- $r; go test -tags testhooks -race -count=5 -v -run "^$2\$" "./internal/cipher/$1" >"$TMPDIR/new.out" 2>&1; rc=$?
	grep -A9 -E '^ *--- FAIL|_test\.go:[0-9]+: |^(ok|FAIL|panic)|\.go:[0-9]+:[0-9]+: |DATA RACE' "$TMPDIR/new.out" | cut -c1-700 | head -40; said "$2" "$rc"; done ;;
cost) cat >internal/cipher/sessionpath/zz_cost_test.go <<'G'
package sessionpath

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/testpool"
)

func BenchmarkReading(b *testing.B) {
	settings, err := testpool.ParseConfig(storetest.URL(b))
	if err != nil {
		b.Fatal(err)
	}
	settings.MaxConns = 8
	pool, err := pgxpoolNew(b, settings)
	if err != nil {
		b.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(b.Context(), time.Hour)
	defer cancel()
	for b.Loop() {
		_ = Reading(ctx, clock.Real(), pool)(nil)
	}
}
G
	cat >internal/cipher/sessionpath/zz_pool_test.go <<'G'
package sessionpath

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
)

func pgxpoolNew(b *testing.B, settings *pgxpool.Config) (*pgxpool.Pool, error) {
	pool, err := pgxpool.NewWithConfig(b.Context(), settings)
	if err != nil {
		return nil, err
	}
	b.Cleanup(pool.Close)
	for range settings.MaxConns {
		conn, err := pool.Acquire(b.Context())
		if err != nil {
			return nil, err
		}
		b.Cleanup(conn.Release)
	}
	return pool, nil
}
G
	go test -run '^$' -bench BenchmarkReading -benchmem -count=3 ./internal/cipher/sessionpath 2>&1 | grep -v downloading | tail -12; said cost "${PIPESTATUS[0]}"; rm -f internal/cipher/sessionpath/zz_*_test.go ;;
whole) go test -tags testhooks -count=1 -timeout 40m ./internal/cipher/answer ./internal/cipher/sessionpath ./internal/cipher/sessionlist ./internal/cipher/podperson ./internal/cipher/logindb ./internal/cipher/oauth ./internal/cipher/api ./internal/cipher/natscallout ./cmd/cipherd >"$TMPDIR/whole.out" 2>&1; rc=$?
	grep -E '^ *--- FAIL|_test\.go:[0-9]+: |^(ok|FAIL|panic)|\.go:[0-9]+:[0-9]+: ' "$TMPDIR/whole.out" | cut -c1-500 | head -150; said whole "$rc" ;;
faults) (cd "$root" && bash wipcheck/why.sh $(cd packages/envoy && ls internal/cipher/*/testdata/mutants/nats-path-*.patch | xargs -n1 basename | sed 's/\.patch$//') nats-session-list-refuses-the-token-request nats-session-path-token-of-an-unread-path-as-legacy nats-session-list-stored-with-the-token-request nats-session-list-stored-without-a-count) 2>&1 | cut -c1-700; said faults "${PIPESTATUS[0]}" ;;
esac; done
exit "$all"
