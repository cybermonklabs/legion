package advisorystore

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // each case installs the process's advisory lock timers.
func TestSameRowSessionFormsExcludeTransactionsAndKeepTheirHoldThroughCommit(t *testing.T) {
	pool := testPool(t, false)
	const run = "00000000-0000-4000-8000-000000000003"
	for _, tc := range []struct {
		name        string
		row         *Row
		transaction Take
		session     Take
		probeSQL    string
		probeArgs   []any
	}{
		{"build-announce", &BuildAnnounce, TryBuildAnnounce(), TryBuildAnnounceSession(),
			`select pg_try_advisory_xact_lock($1)`, []any{BuildAnnounceKey}},
		{"going-plan-writes", &GoingPlanWrites, LockGoingPlanWrites(run), TryGoingPlanWritesSession(run),
			`select pg_try_advisory_xact_lock(hashtextextended('going_plan_writes:' || $1, 0))`, []any{run}},
	} {
		for _, closeSession := range []bool{false, true} {
			ending := "unlock"
			if closeSession {
				ending = "close"
			}
			t.Run(tc.name+"/"+ending, func(t *testing.T) {
				r := instrumented(t, pool)
				holder := r.tx()
				sql, args := tc.transaction.Fragment()
				r.sql(holder, sql, args...)
				conn := r.conn().Hijack()
				defer func() {
					_ = conn.Close(context.Background())
					ReportClosed(conn)
				}()
				granted, err := tc.session.Try(r.ctx, conn)
				must(t, err)
				if granted {
					t.Fatal("the session try acquired a key held by another transaction")
				}
				r.counts(tc.row, 1, 0)
				must(t, holder.Rollback(r.ctx))
				r.counts(tc.row, 1, 0)
				granted, err = tc.session.Try(r.ctx, conn)
				must(t, err)
				if !granted {
					t.Fatal("the session try did not acquire the released transaction key")
				}
				r.counts(tc.row, 2, 0)
				r.sql(conn, `create temporary table session_marks (id integer primary key)`)
				mark, err := conn.Begin(r.ctx)
				must(t, err)
				r.sql(mark, `insert into session_marks values (1)`)
				must(t, mark.Commit(r.ctx))
				var marks int
				must(t, conn.QueryRow(r.ctx, `select count(*) from session_marks`).Scan(&marks))
				if marks != 1 {
					t.Fatalf("the committed mark count is %d, want 1", marks)
				}
				r.counts(tc.row, 2, 0)
				probe := r.tx()
				tryTransaction := func(want bool) {
					t.Helper()
					var granted bool
					must(t, probe.QueryRow(r.ctx, tc.probeSQL, tc.probeArgs...).Scan(&granted))
					if granted != want {
						t.Fatalf("the other transaction's try answered %t, want %t", granted, want)
					}
				}
				tryTransaction(false)
				if closeSession {
					freed, err := tc.session.Unlock().Try(r.ctx, probe)
					must(t, err)
					if freed {
						t.Fatal("another session unlocked the held key")
					}
					r.counts(tc.row, 2, 0)
					tryTransaction(false)
					must(t, conn.Close(r.ctx))
					ReportClosed(conn)
				} else {
					freed, err := tc.session.Unlock().Try(r.ctx, conn)
					must(t, err)
					if !freed {
						t.Fatal("the owning session's unlock answered false")
					}
				}
				r.counts(tc.row, 2, 1)
				testwait.Until(t, "the transaction key to become available after session "+ending, func() (bool, bool) {
					var granted bool
					must(t, probe.QueryRow(r.ctx, tc.probeSQL, tc.probeArgs...).Scan(&granted))
					return granted, granted
				})
				must(t, probe.Rollback(r.ctx))
				must(t, conn.Close(r.ctx))
				ReportClosed(conn)
				r.counts(tc.row, 2, 1)
			})
		}
	}
}
