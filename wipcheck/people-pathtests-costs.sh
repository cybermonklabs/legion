#!/usr/bin/env bash
# people-pathtests-costs.sh: what the use costs' clean-up does today, its repair, and each planted fault that names a test of sessionpath
set -uo pipefail
M=packages/envoy/internal/cipher/oauth/testdata/mutants
cat > packages/envoy/internal/cipher/oauthstore/zz_shown_test.go <<'T'
package oauthstore_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

func TestShown(t *testing.T) {
	for _, own := range []bool{false, true} {
		for _, first := range []int{-1, 0, 1, 1400} {
			params, plan := storetest.SubqueryAgainForEachRow, "forced plan"
			if own {
				params, plan = nil, "PostgreSQL's own plan"
			}
			pool := poolWith(t, storetest.URL(t, params...), oneConnection)
			at := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
			add := func(from, to int) {
				execute(t, pool, `insert into oauth_use_costs (number, first_at, confirmed_at, sealed, person, service, project)
					select n, $1, case when n <= 700 then $1::timestamptz end, false, false, false, true from generate_series($2::int, $3::int) n`, at, from, to)
				execute(t, pool, `insert into oauth_confirmed_uses (number) select generate_series($1::int, $2::int)`, from, to)
			}
			execute(t, pool, `alter table oauth_use_costs set (autovacuum_enabled = false)`)
			if first >= 0 {
				add(1, first)
				execute(t, pool, `analyze oauth_use_costs`)
				execute(t, pool, `analyze oauth_confirmed_uses`)
			}
			add(max(first, 0)+1, 1400)
			deleted := storetest.CountDeletes(t, pool, "oauth_use_costs")
			began := time.Now()
			if _, err := oauthstore.New(pool).MeasureUseCosts(t.Context(), at.Add(time.Second), 2*time.Second); err != nil {
				t.Error(err)
				continue
			}
			took := time.Since(began)
			var left int
			if err := pool.QueryRow(t.Context(), `select count(*) from oauth_use_costs where confirmed_at = $1`, at.Add(time.Second)).Scan(&left); err != nil {
				t.Error(err)
			}
			t.Logf("SHOWN %s|table last analyzed with %d rows|deleted %v|confirmed and left %d|%s", plan, first, deleted(), left, took.Round(100*time.Microsecond))
		}
	}
}
T
shown() { (cd packages/envoy && go test -tags testhooks -v -count=1 -run '^(TestShown|TestAMeasurement.*)$' ./internal/cipher/oauthstore/ 2>&1 | grep -E 'SHOWN|use_costs_test|^---|^ok|^FAIL|zz_shown|rror' | cut -c1-260); }
echo "PATHTESTS as today"; for f in $M/nats-sweep-use-costs-*.patch; do git apply "$f" || exit 1; done; shown
for f in $M/nats-sweep-use-costs-*.patch; do git apply -R "$f" || exit 1; done
echo "PATHTESTS with this change"; shown
rm packages/envoy/internal/cipher/oauthstore/zz_shown_test.go; git diff --stat | tail -2
bash wipcheck/people-sweep-vet.sh; v=$?
(cd packages/envoy && go test -tags testhooks -count=10 -run '^(TestAMeasurement|TestACostThat)' ./internal/cipher/oauthstore/ && go test -race -tags testhooks -count=3 -run '^(TestAMeasurement|TestACostThat)' ./internal/cipher/oauthstore/ && go test -tags testhooks -timeout 20m ./internal/cipher/oauthstore/ ./internal/cipher/oauth/) 2>&1 | tail -30; c=${PIPESTATUS[0]}
echo "PATHTESTS costs vet $v tests $c"
bash wipcheck/why.sh nats-sweep-use-costs-confirmed-past-their-page nats-sweep-use-costs-deleted-past-their-page; u=$?; echo "PATHTESTS costs' faults $u"
bash wipcheck/people-air-bazel.sh //:gazelle_test //:changelog_fragments_test //packages/envoy/scripts:airlock_mutants_apply_test //packages/envoy/internal/cipher/oauthstore:oauthstore_test //packages/envoy/internal/cipher/sessionpath:sessionpath_test; b=$?
bash wipcheck/people-pathtests-faults.sh; f=$?
echo "PATHTESTS_COSTS_EXIT vet $v tests $c costs-faults $u bazel $b path-faults $f"; exit $((v+c+u+b+f))
