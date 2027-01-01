//go:build testhooks

package rest_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func seedIssueContinuations(t *testing.T, database *store.Store, count int, expiresIn string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		with made as (
			insert into issue_continuations (id, owner, route, path, filters, projects, total, created_at, expires_at)
			select gen_random_uuid(), 'alice', 'GET /api/v2/issues', '', repeat('0', 64), array['SWEEP'], 251,
			       now() + $2::interval - make_interval(secs => n) - interval '15 minutes',
			       now() + $2::interval - make_interval(secs => n)
			from generate_series(0, $1::integer - 1) as n
			returning id, expires_at
		), chunks as (
			insert into issue_continuation_keys (continuation_id, chunk, keys)
			select m.id, 0, array(select 'SWEEP-' || k from generate_series(1, 250) as k) from made m
			union all
			select m.id, 1, array['SWEEP-251'] from made m
		)
		select id::text from made order by expires_at`, count, expiresIn)
	if err != nil {
		t.Fatalf("seed %d continuations expiring at now() + %s: %v", count, expiresIn, err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("read a seeded continuation's id: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil || len(ids) != count {
		t.Fatalf("seeded %d continuations of %d: %v", len(ids), count, err)
	}
	return ids
}

func requireIssueContinuationsLeft(t *testing.T, database *store.Store, label string, kept, gone []string) {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select c.id::text, (select count(*) from issue_continuation_keys k where k.continuation_id = c.id)
		from issue_continuations c order by c.expires_at, c.id`)
	if err != nil {
		t.Fatalf("%s: read the continuations left: %v", label, err)
	}
	defer rows.Close()
	var left []string
	for rows.Next() {
		var id string
		var keyRows int
		if err := rows.Scan(&id, &keyRows); err != nil {
			t.Fatalf("%s: read a continuation left: %v", label, err)
		}
		if keyRows != 2 {
			t.Errorf("%s: the continuation %s holds %d key rows, want its two", label, id, keyRows)
		}
		left = append(left, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: read the continuations left: %v", label, err)
	}
	if !slices.Equal(left, kept) {
		t.Fatalf("%s: %d continuations are left (%v), want %d (%v)", label, len(left), apitest.CutList(left), len(kept), apitest.CutList(kept))
	}
	var orphaned int
	if err := database.Pool.QueryRow(t.Context(),
		`select count(*) from issue_continuation_keys where continuation_id::text = any($1::text[])`, gone).Scan(&orphaned); err != nil {
		t.Fatalf("%s: count the key rows of the deleted continuations: %v", label, err)
	}
	if orphaned != 0 {
		t.Errorf("%s: %d key rows of the %d deleted continuations are left, want none", label, orphaned, len(gone))
	}
}

// TestTheMaintenancePassDeletesTheExpiredContinuationAndKeepsTheLiveOne: of two continuations, each
// with its key rows, one whose expires_at passed a second ago by the database's clock and one that
// expires in 15 minutes, one maintenance pass (maintenancePass, the work RunMaintenanceSweep runs
// at each tick) deletes the first and its key rows and keeps the second with its own. The test
// triggers the pass rather than running the loop on a shortened interval.
func TestTheMaintenancePassDeletesTheExpiredContinuationAndKeepsTheLiveOne(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	expired := seedIssueContinuations(t, database, 1, "-1 second")
	live := seedIssueContinuations(t, database, 1, "15 minutes")
	requireIssueContinuationsLeft(t, database, "before the pass", slices.Concat(expired, live), nil)
	usecases.MaintenancePassForTest(t.Context(), database.Pool)
	requireIssueContinuationsLeft(t, database, "after one pass", live, expired)
}

// TestOnePassOfTheContinuationSweepDeletesAtMostOneThousandOldestFirst: of 1,001 continuations past
// their expiry, the nth n seconds older than the one before, and one live continuation, the first
// maintenance pass deletes the 1,000 that expired first with their key rows and leaves the last of
// them to expire, and the second pass deletes it. The live one stays through both, so no statement
// on the tables runs long however many lists expired at once.
func TestOnePassOfTheContinuationSweepDeletesAtMostOneThousandOldestFirst(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	expired := seedIssueContinuations(t, database, issues.IssueContinuationSweepLimitForTest+1, "-1 second")
	live := seedIssueContinuations(t, database, 1, "15 minutes")
	last := expired[issues.IssueContinuationSweepLimitForTest:]
	usecases.MaintenancePassForTest(t.Context(), database.Pool)
	requireIssueContinuationsLeft(t, database, "after the first pass", slices.Concat(last, live), expired[:issues.IssueContinuationSweepLimitForTest])
	usecases.MaintenancePassForTest(t.Context(), database.Pool)
	requireIssueContinuationsLeft(t, database, "after the second pass", live, expired)
}

// TestAFailedContinuationSweepStillLetsTheNextSweepRun: where the continuation sweep fails, here
// because the test's own database has renamed issue_continuations away, so the sweep's statement
// names no table, the maintenance pass logs the failure and still runs the sweeps after it: the same
// pass deletes a search record past its 90 days (sweepSearchRecords, a later sweep of the pass) and
// keeps one inside them.
func TestAFailedContinuationSweepStillLetsTheNextSweepRun(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	records := apitest.SeedSearchRecords(t, database, apitest.SeededSearchRecord{CallerID: "alice"}, apitest.SeededSearchRecord{CallerID: "alice"})
	apitest.AgeSearchRecord(t, database, records[0], "90 days 1 second")
	apitest.SeedExec(t, database, "issue_continuations renamed away", `alter table issue_continuations rename to issue_continuations_away`)
	if err := issues.SweepIssueContinuationsForTest(t.Context(), database.Pool); err == nil {
		t.Fatal("the continuation sweep answered no error with issue_continuations renamed away, so no pass here runs past its failure")
	}
	usecases.MaintenancePassForTest(t.Context(), database.Pool)
	if left := testserver.SearchRecordsLeft(t, database); !slices.Equal(left, records[1:]) {
		t.Fatalf("after a pass whose continuation sweep failed the records %v are left, want the one inside its 90 days alone, %s", left, records[1])
	}
}

// TestTheContinuationSweepStopsWithItsPassAndLogsOnlyAFailure holds the continuation sweep to its
// pass's cutoff over one expired continuation: a pass at its cutoff before the sweep starts no
// delete, a pass that reaches it while PostgreSQL runs the delete, here one that waits on a row
// another transaction holds, ends the delete, and neither logs a failure of the sweep, since the
// next pass deletes the row, but each logs one line that names the sweep as cut off. A stop of the
// process while the delete runs logs neither. A delete that fails in a running pass, here because
// the table is renamed away, is logged once.
//
//nolint:paralleltest // it swaps the default logger (captureLog, logtest.SetDefault).
func TestTheContinuationSweepStopsWithItsPassAndLogsOnlyAFailure(t *testing.T) {
	const failure = "dispatch: issue continuation sweep failed"
	for _, c := range []struct {
		name                   string
		before                 bool
		during, shutdown, away bool
		deletes, failures, cut int
	}{
		{name: "the cutoff before the sweep", before: true, cut: 1},
		{name: "the cutoff while the delete runs", during: true, deletes: 1, cut: 1},
		{name: "a shutdown while the delete runs", during: true, shutdown: true, deletes: 1},
		{name: "a delete that fails", away: true, deletes: 1, failures: 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			database := storetest.Open(t)
			expired := seedIssueContinuations(t, database, 1, "-1 second")
			if c.away {
				apitest.SeedExec(t, database, "issue_continuations renamed away", `alter table issue_continuations rename to issue_continuations_away`)
			}
			ticks := clocktest.New(time.Now())
			deletes := 0
			trace := &apitest.SweepQueryTrace{
				Match: func(_ context.Context, sql string) bool {
					return strings.HasPrefix(sql, "delete from issue_continuations ")
				},
				Start: func(string) { deletes++ },
			}
			pool := storetest.Traced(t, database.Pool, trace, nil)
			process, shutDown := context.WithCancel(t.Context())
			defer shutDown()
			pass, stop := core.WithSweepCutoffForTest(process, ticks, usecases.MaintenanceSweepInterval)
			defer stop()
			end := func() { ticks.Advance(usecases.MaintenanceSweepInterval) }
			if c.shutdown {
				end = shutDown
			}
			if c.before {
				end()
			}
			logged := apitest.CaptureLog(t)
			if c.during {
				stopTheDeleteThatWaitsOnARow(t, database, expired[0], end, func() { usecases.MaintenancePassForTest(pass, pool) })
			} else {
				usecases.MaintenancePassForTest(pass, pool)
			}
			if deletes != c.deletes {
				t.Errorf("the pass started %d deletes of the continuations, want %d", deletes, c.deletes)
			}
			if failures := strings.Count(logged.String(), failure); failures != c.failures {
				t.Errorf("the pass logged %d failures of the sweep, want %d:\n%s", failures, c.failures, logged)
			}
			cut := 0
			for _, sweep := range apitest.SweepsCutOff(t, logged) {
				if sweep == "issue continuations" {
					cut++
				}
			}
			if cut != c.cut {
				t.Errorf("the pass named the sweep as cut off %d times, want %d:\n%s", cut, c.cut, logged)
			}
			if c.away {
				return
			}
			requireIssueContinuationsLeft(t, database, "after the stopped pass", expired, nil)
			usecases.MaintenancePassForTest(t.Context(), database.Pool)
			requireIssueContinuationsLeft(t, database, "after the next pass", nil, expired)
		})
	}
}

func stopTheDeleteThatWaitsOnARow(t *testing.T, database *store.Store, id string, end, pass func()) {
	t.Helper()
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the row: %v", err)
	}
	defer holder.Rollback(context.WithoutCancel(t.Context()))
	if _, err := holder.Exec(t.Context(), `select from issue_continuations where id = $1::uuid for update`, id); err != nil {
		t.Fatalf("hold the continuation's row: %v", err)
	}
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		pass()
	}()
	testwait.Until(t, "the delete to wait on the held row", func() (int, bool) {
		waiting, err := storetest.CountLockWaits(t.Context(), database, "%delete from issue_continuations%")
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 1
	})
	end()
	testwait.Receive(t, "the pass to end while the row is held", ended)
	testwait.Eventually(t, "PostgreSQL to end the delete", func() bool {
		var active bool
		if err := database.Pool.QueryRow(t.Context(), `
			select exists (select 1 from pg_stat_activity
				where datname = current_database() and pid <> pg_backend_pid()
				  and query like '%delete from issue_continuations%' and state = 'active')`).Scan(&active); err != nil {
			t.Fatalf("read whether the delete runs: %v", err)
		}
		return !active
	})
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("let the row go: %v", err)
	}
}
