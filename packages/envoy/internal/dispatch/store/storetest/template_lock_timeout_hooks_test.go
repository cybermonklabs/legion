//go:build testhooks

package storetest

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestATemplateRetirementUsesItsBoundsWithoutChangingProduction(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, bounds := traceIndexBounds(t, Open(t))
	end := time.Now().Add(2 * pgmigrate.IndexBuildLockTimeout)
	for _, mode := range []string{"template", "unbounded template", "production"} {
		if _, err := database.Pool.Exec(ctx, `create index concurrently delivery_run_jobs_failed on public.delivery_run_jobs (repo, run_id) where conclusion = 'failure'`); err != nil {
			t.Fatalf("%s: rebuild the retired index: %v", mode, err)
		}
		bounds.rows, bounds.err = nil, nil
		lockTimeout, statementTimeout := pgmigrate.IndexBuildLockTimeout, pgmigrate.IndexBuildStatementTimeout
		var dropped []string
		var err error
		if mode == "production" {
			dropped, err = database.RetireIndexes(ctx)
		} else {
			bounded := mode == "template"
			locking := templateLocking(end, bounded)
			lockTimeout, statementTimeout = locking.Timeout, locking.StatementTimeout
			if bounded && (statementTimeout <= lockTimeout || statementTimeout == pgmigrate.IndexBuildStatementTimeout) {
				t.Fatalf("template statement allowance %s does not distinguish lock bound %s and production DROP default %s", statementTimeout, lockTimeout, pgmigrate.IndexBuildStatementTimeout)
			}
			dropped, err = underLocking(t, database, locking).RetireIndexes(ctx)
		}
		if err != nil || !slices.Equal(dropped, []string{"public.delivery_run_jobs_failed"}) {
			t.Fatalf("%s: retirement dropped %q, %v; want [public.delivery_run_jobs_failed] and no error", mode, dropped, err)
		}
		if bounds.err != nil || len(bounds.rows) != 1 {
			t.Fatalf("%s: read the retirement DROP: rows=%+v, read error %v; want one drop", mode, bounds.rows, bounds.err)
		}
		row := bounds.rows[0]
		if !strings.HasPrefix(row.sql, "drop index concurrently") || row.lock != lockTimeout.Milliseconds() || row.statement != statementTimeout.Milliseconds() || row.transaction != 0 {
			t.Errorf("%s: retirement ran under %+v; want DROP with lock_timeout=%dms, statement_timeout=%dms, transaction_timeout=0ms",
				mode, row, lockTimeout.Milliseconds(), statementTimeout.Milliseconds())
		}
		var remaining *string
		if err := database.Pool.QueryRow(ctx, "select to_regclass('public.delivery_run_jobs_failed')::text").Scan(&remaining); err != nil || remaining != nil {
			t.Errorf("%s: public.delivery_run_jobs_failed still resolves to %v, %v", mode, remaining, err)
		}
		t.Logf("%s: retirement read %+v", mode, row)
	}
}
