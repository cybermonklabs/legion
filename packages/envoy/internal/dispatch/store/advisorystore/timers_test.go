package advisorystore

import (
	"context"
	"log/slog"
	"net"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

type timerTest struct {
	t    *testing.T
	ctx  context.Context
	pool *pgxpool.Pool
	met  *metrics.Registry
}

func (r timerTest) samples(row *Row, metric string) (count int, seconds float64) {
	r.t.Helper()
	label := `{lock="` + row.Name + `"} `
	for line := range strings.SplitSeq(string(r.met.Text(metric)), "\n") {
		if value, ok := strings.CutPrefix(line, metric+"_count"+label); ok {
			n, err := strconv.Atoi(value)
			must(r.t, err)
			count = n
		}
		if value, ok := strings.CutPrefix(line, metric+"_sum"+label); ok {
			s, err := strconv.ParseFloat(value, 64)
			must(r.t, err)
			seconds = s
		}
	}
	return
}

func (r timerTest) counts(row *Row, wait, hold int) {
	r.t.Helper()
	for _, m := range []struct {
		name string
		want int
	}{{waitMetric, wait}, {holdMetric, hold}} {
		count, _ := r.samples(row, m.name)
		if count != m.want {
			r.t.Errorf("%s{lock=%q}: %d samples; want %d", m.name, row.Name, count, m.want)
		}
	}
}

func (r timerTest) take(q Execer, lock Take) {
	r.t.Helper()
	_, err := lock.Exec(r.ctx, q)
	must(r.t, err)
}

func (r timerTest) tx() pgx.Tx {
	r.t.Helper()
	tx, err := r.pool.Begin(r.ctx)
	must(r.t, err)
	r.t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func (r timerTest) conn() *pgxpool.Conn {
	r.t.Helper()
	c, err := r.pool.Acquire(r.ctx)
	must(r.t, err)
	r.t.Cleanup(c.Release)
	return c
}

func (r timerTest) sql(q Execer, sql string, args ...any) {
	r.t.Helper()
	_, err := q.Exec(r.ctx, sql, args...)
	must(r.t, err)
}

func (r timerTest) ownerLocks(q Querier, mode Mode, keys ...string) {
	r.t.Helper()
	rows, err := OwnerLocks(mode, keys).Query(r.ctx, q)
	must(r.t, err)
	for rows.Next() {
	}
	must(r.t, rows.Err())
}

//nolint:paralleltest // each row installs a fresh process-wide metrics registry, and the blocking rows measure at least 1 s of real time after PostgreSQL confirms the take is queued.
func TestTheHoldTable(t *testing.T) {
	pool := testPool(t, true)
	for _, tc := range []struct {
		name string
		run  func(timerTest)
	}{
		{"histograms have only lock labels and the specified buckets", func(r timerTest) {
			r.take(r.pool, LockIssueRank("ACME"))
			for _, metric := range []string{"envoy_dispatch_advisory_lock_wait_seconds", "envoy_dispatch_advisory_lock_hold_seconds"} {
				text := string(r.met.Text(metric))
				const bucketBounds = "0.001 0.002 0.005 0.01 0.02 0.05 0.1 0.2 0.5 1 2 5 10 30 60 300 1800 3600 +Inf"
				var got []string
				for line := range strings.SplitSeq(text, "\n") {
					if sample, ok := strings.CutPrefix(line, metric+`_bucket{lock="issue-rank",le="`); ok {
						bound, _, _ := strings.Cut(sample, `"} `)
						got = append(got, bound)
					}
				}
				if strings.Join(got, " ") != bucketBounds || !strings.Contains(text, metric+`_count{lock="issue-rank"} 1`) {
					r.t.Errorf("%s has wrong buckets or labels:\n%s", metric, text)
				}
			}
		}},
		{"exclusive take waits behind a holder", func(r timerTest) {
			r.waitBehind(false)
		}},
		{"shared take starts a hold", func(r timerTest) {
			tx := r.tx()
			r.take(tx, LockDashboardAssets(Shared))
			r.counts(&DashboardAssets, 1, 0)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&DashboardAssets, 1, 1)
		}},
		{"transaction re-take on a write batch", func(r timerTest) {
			tx := r.tx()
			r.ownerLocks(tx, Exclusive, "issue:ACME-1")
			stmt := OwnerWrite("issue:ACME-1")
			sql, args := stmt.SQL()
			var batch pgx.Batch
			q := batch.Queue(sql, args...)
			consumed := false
			q.Fn = func(results pgx.BatchResults) error { _, err := results.Exec(); consumed = true; return err }
			var tracked Batch
			tracked.Track(q, stmt)
			must(r.t, tracked.Send(r.ctx, tx, &batch).Close())
			if !consumed {
				r.t.Fatal("the write batch callback was not called")
			}
			r.counts(&OwnerIssue, 1, 0)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&OwnerIssue, 1, 1)
		}},
		{"true try", func(r timerTest) {
			tx := r.tx()
			granted, err := TryBuildAnnounce().Try(r.ctx, tx)
			must(r.t, err)
			if !granted {
				r.t.Fatal("uncontended try did not grant")
			}
			r.counts(&BuildAnnounce, 1, 0)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&BuildAnnounce, 1, 1)
		}},
		{"false try", func(r timerTest) {
			holder, tx := r.tx(), r.tx()
			r.sql(holder, `select pg_advisory_xact_lock($1)`, BuildAnnounceKey)
			granted, err := TryBuildAnnounce().Try(r.ctx, tx)
			must(r.t, err)
			if granted {
				r.t.Fatal("try granted a key another transaction holds")
			}
			r.counts(&BuildAnnounce, 1, 0)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&BuildAnnounce, 1, 0)
		}},
		{"an exclusive take after a shared try of its key is a new grant", func(r timerTest) {
			tx := r.tx()
			granted, err := TryPullRequestLinkReadShared("example/shared", 7).Try(r.ctx, tx)
			must(r.t, err)
			if !granted {
				r.t.Fatal("uncontended shared try did not grant")
			}
			r.counts(&PullRequestLinkRead, 1, 0)
			r.take(tx, LockPullRequestLinkRead("example/shared", 7))
			r.counts(&PullRequestLinkRead, 2, 0)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&PullRequestLinkRead, 2, 2)
		}},
		{"a shared try after a shared take of its key is skipped", func(r timerTest) {
			recorded := recordTakes(r.t)
			tx := r.tx()
			r.take(tx, LockRepositoryHeadWrites([]string{"example/shared"}))
			r.counts(&RepositoryDefaultBranch, 1, 0)
			granted, err := sharedTry(&RepositoryDefaultBranch, "example/shared", "example/shared").Try(r.ctx, tx)
			must(r.t, err)
			if !granted {
				r.t.Fatal("a shared try of a key its transaction holds shared did not grant")
			}
			r.counts(&RepositoryDefaultBranch, 1, 0)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&RepositoryDefaultBranch, 1, 1)
			if takes := recorded(); len(takes) != 1 || takes[0].Class != RepositoryDefaultBranch.Name {
				r.t.Errorf("the recorder took %v, want the shared take of %s alone", takes, RepositoryDefaultBranch.Name)
			}
		}},
		{"commit ends the hold", func(r timerTest) {
			tx := r.tx()
			r.take(tx, LockIssueRank("ACME"))
			r.counts(&IssueRank, 1, 0)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&IssueRank, 1, 1)
		}},
		{"rollback ends the hold", func(r timerTest) {
			tx := r.tx()
			r.take(tx, LockIssueRank("ACME"))
			r.counts(&IssueRank, 1, 0)
			must(r.t, tx.Rollback(r.ctx))
			r.counts(&IssueRank, 1, 1)
		}},
		{"rollback to savepoint keeps earlier holds", func(r timerTest) {
			tx := r.tx()
			r.take(tx, LockIssueRank("ACME"))
			sp, err := tx.Begin(r.ctx)
			must(r.t, err)
			r.take(sp, LockSpecTerms("ACME-1"))
			r.counts(&SpecTerms, 1, 0)
			must(r.t, sp.Rollback(r.ctx))
			r.counts(&SpecTerms, 1, 1)
			r.counts(&IssueRank, 1, 0)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&SpecTerms, 1, 1)
			r.counts(&IssueRank, 1, 1)
		}},
		{"rollback accepts a quoted savepoint named like a keyword", func(r timerTest) {
			tx := r.tx()
			r.sql(tx, `savepoint "savepoint"`)
			r.take(tx, LockIssueRank("ACME"))
			r.sql(tx, `rollback to /* optional SAVEPOINT keyword omitted */ "savepoint"`)
			r.counts(&IssueRank, 1, 1)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&IssueRank, 1, 1)
		}},
		{"release saves the hold in the parent", func(r timerTest) {
			tx := r.tx()
			r.sql(tx, `savepoint "sp_1"`)
			r.take(tx, LockIssueRank("ACME"))
			r.sql(tx, `RELEASE SAVEPOINT "sp_1"`)
			r.counts(&IssueRank, 1, 0)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&IssueRank, 1, 1)
		}},
		{"commit after text begin in a batch", func(r timerTest) {
			conn := r.conn()
			var batch pgx.Batch
			batch.Queue("begin")
			must(r.t, conn.SendBatch(r.ctx, &batch).Close())
			r.take(conn, LockIssueRank("ACME"))
			r.counts(&IssueRank, 1, 0)
			r.sql(conn, "commit")
			r.counts(&IssueRank, 1, 1)
		}},
		{"autocommit ends the hold at the statement", func(r timerTest) {
			r.take(r.pool, LockIssueRank("ACME"))
			r.counts(&IssueRank, 1, 1)
		}},
		{"batch take waits for its own lock", func(r timerTest) {
			r.waitBehind(true)
		}},
		{"one statement over two rows", func(r timerTest) {
			tx := r.tx()
			var batch pgx.Batch
			var tracked Batch
			item := tracked.Queue(&batch, OwnerLocks(Exclusive, []string{"issue:ACME-1", "project:ACME"}))
			batch.Queue(`select 1`)
			results := tracked.Send(r.ctx, tx, &batch)
			defer func() { _ = results.Close() }()
			rows, err := item.Query(results)
			must(r.t, err)
			if !rows.Next() {
				r.t.Fatalf("owner lock gave no row: %v", rows.Err())
			}
			rows.Close()
			must(r.t, rows.Err())
			r.counts(&OwnerIssue, 1, 0)
			r.counts(&OwnerProject, 1, 0)
			must(r.t, results.Close())
			must(r.t, tx.Commit(r.ctx))
			r.counts(&OwnerIssue, 1, 1)
			r.counts(&OwnerProject, 1, 1)
		}},
		{"only the granted row starts a hold in a multi-row try", func(r timerTest) {
			holder, tx := r.tx(), r.tx()
			sql, args := OwnerWrite("issue:ACME-1").SQL()
			r.sql(holder, sql, args...)
			r.ownerLocks(tx, Tried, "issue:ACME-1", "project:ACME")
			r.counts(&OwnerIssue, 1, 0)
			r.counts(&OwnerProject, 1, 0)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&OwnerIssue, 1, 0)
			r.counts(&OwnerProject, 1, 1)
		}},
		{"a select that answers its grants holds the key of each ask it answers", func(r timerTest) {
			holder, tx, refused := r.tx(), r.tx(), r.tx()
			r.sql(holder, `select pg_advisory_xact_lock(hashtext('backlink_counts'), hashtext($1))`, "ask-2")
			fill := func(q Querier, asks ...string) []string {
				lock := TryBacklinkCountsAsksToFill()
				try, _ := lock.Fragment()
				rows, err := lock.Embed(`select a from unnest($1::text[]) a where `+try, asks).Query(r.ctx, q)
				must(r.t, err)
				taken, err := pgx.CollectRows(rows, pgx.RowTo[string])
				must(r.t, err)
				return taken
			}
			if taken := fill(tx, "ask-1", "ask-2"); !slices.Equal(taken, []string{"ask-1"}) {
				r.t.Fatalf("the select took %q; want ask-1 alone, since another transaction holds ask-2's key", taken)
			}
			r.counts(&BacklinkCountsAsk, 1, 0)
			if taken := fill(refused, "ask-2"); len(taken) != 0 {
				r.t.Fatalf("the select took %q; want none, since another transaction holds ask-2's key", taken)
			}
			r.counts(&BacklinkCountsAsk, 1, 0)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&BacklinkCountsAsk, 1, 1)
		}},
		{"a try of several issue ranks refused a key holds each key it took below that key", func(r timerTest) {
			recorded := recordTakes(r.t)
			holder, tx := r.tx(), r.tx()
			rows, err := r.pool.Query(r.ctx, `select p from unnest($1::text[]) p order by hashtext('issue-rank:' || p)::bigint`, []string{"ACME", "BETA"})
			must(r.t, err)
			ordered, err := pgx.CollectRows(rows, pgx.RowTo[string])
			must(r.t, err)
			lower, higher := ordered[0], ordered[1]
			r.sql(holder, `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, higher)
			rows, err = TryIssueRanks([]string{higher, lower}).Query(r.ctx, tx)
			must(r.t, err)
			refused, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByPos[struct {
				Project string
				Key     int64
			}])
			must(r.t, err)
			if refused.Project != higher {
				r.t.Fatalf("the try was refused %s's key; want %s's, which another transaction holds", refused.Project, higher)
			}
			r.counts(&IssueRank, 1, 0)
			must(r.t, holder.Commit(r.ctx))
			r.take(tx, LockIssueRank(lower))
			r.counts(&IssueRank, 1, 0)
			r.take(tx, LockIssueRank(higher))
			r.counts(&IssueRank, 2, 0)
			must(r.t, tx.Rollback(r.ctx))
			r.counts(&IssueRank, 2, 2)
			if takes := recorded(); len(takes) != 2 || takes[0].Class != IssueRank.Name || takes[1].Class != IssueRank.Name {
				r.t.Errorf("the recorder took %v, want the try of %s and the take of its refused key", takes, IssueRank.Name)
			}
		}},
		{"two spellings of one repository take one link-read key, timed once", func(r timerTest) {
			recorded := recordTakes(r.t)
			tx := r.tx()
			for _, lock := range []Take{
				LockPullRequestLinkRead("Example/Wait", 7),
				LockPullRequestLinkRead("example/wait", 7),
				LockPullRequestLinkReadPairs([]string{"EXAMPLE/WAIT", "example/Wait"}, []int{7, 7}),
			} {
				_, err := lock.Exec(r.ctx, tx)
				must(r.t, err)
			}
			must(r.t, tx.Commit(r.ctx))
			r.counts(&PullRequestLinkRead, 1, 1)
			if takes := recorded(); len(takes) != 1 {
				r.t.Errorf("the recorder took %v, want one take of the one key", takes)
			}
		}},
		{"session hold ends at unlock", func(r timerTest) {
			conn := r.conn()
			lock := LockDocumentRoom("the-room", Exclusive, Session)
			r.take(conn, lock)
			r.counts(&DocumentRoom, 1, 0)
			var batch pgx.Batch
			batch.Queue("begin")
			batch.Queue("commit")
			must(r.t, conn.SendBatch(r.ctx, &batch).Close())
			r.counts(&DocumentRoom, 1, 0)
			freed, err := lock.Unlock().Try(r.ctx, conn)
			must(r.t, err)
			if !freed {
				r.t.Fatal("unlock answered false")
			}
			r.counts(&DocumentRoom, 1, 1)
		}},
		{"a shared session hold ends at its unlock", func(r timerTest) {
			conn := r.conn()
			lock := LockMeaningGraphBuilds()
			r.take(conn, lock)
			r.counts(&MeaningGraphBuilds, 1, 0)
			freed, err := lock.Unlock().Try(r.ctx, conn)
			must(r.t, err)
			if !freed {
				r.t.Fatal("the shared unlock answered false")
			}
			r.counts(&MeaningGraphBuilds, 1, 1)
		}},
		{"a session hold ends at its unlock sent in exec mode", func(r timerTest) {
			conn := r.conn()
			lock := LockDocumentRoom("the-room", Exclusive, Session)
			r.take(conn, lock)
			r.counts(&DocumentRoom, 1, 0)
			freed, err := lock.Unlock().TryInExecMode(r.ctx, conn.Conn())
			must(r.t, err)
			if !freed {
				r.t.Fatal("the unlock sent in exec mode answered false")
			}
			r.counts(&DocumentRoom, 1, 1)
		}},
		{"failed unlock leaves hold until close", func(r timerTest) {
			conn := r.conn().Hijack()
			defer func() { _ = conn.Close(context.Background()) }()
			lock := LockDocumentRoom("the-room", Exclusive, Session)
			r.take(conn, lock)
			freed, err := LockDocumentRoom("not-the-room", Exclusive, Session).Unlock().Try(r.ctx, conn)
			must(r.t, err)
			if freed {
				r.t.Fatal("unlock freed a different room")
			}
			r.counts(&DocumentRoom, 1, 0)
			must(r.t, conn.Close(r.ctx))
			ReportClosed(conn)
			r.counts(&DocumentRoom, 1, 1)
		}},
		{"a transaction whose connection the pool destroys ends its hold", func(r timerTest) {
			tx := r.tx()
			r.take(tx, LockIssueRank("ACME"))
			r.counts(&IssueRank, 1, 0)
			ended, cancel := context.WithCancel(r.ctx)
			cancel()
			if err := tx.Rollback(ended); err == nil {
				r.t.Fatal("a rollback on an ended context succeeded")
			}
			testwait.Until(r.t, "the hold of a destroyed connection", func() (int, bool) {
				count, _ := r.samples(&IssueRank, holdMetric)
				return count, count == 1
			})
			r.counts(&IssueRank, 1, 1)
		}},
		{"test-hook hold ends only at listener close", func(r timerTest) {
			conn := r.conn().Hijack()
			defer func() { _ = conn.Close(context.Background()) }()
			granted, err := take(&TestHook, Tried, Session, "", TestHookNamespace, int32(conn.PgConn().PID())).Try(r.ctx, conn)
			must(r.t, err)
			if !granted {
				r.t.Fatal("test hook did not take its connection's PID key")
			}
			r.counts(&TestHook, 1, 0)
			must(r.t, conn.Close(r.ctx))
			testwait.Until(r.t, "test-hook hold at listener close", func() (int, bool) {
				count, _ := r.samples(&TestHook, holdMetric)
				return count, count == 1
			})
			r.counts(&TestHook, 1, 1)
		}},
		{"a trigger's take emits no series", func(r timerTest) {
			tx := r.tx()
			r.sql(tx, `insert into delivery_session_groups (name,created_by,updated_by) values ('test', '{}', '{}')`)
			r.ownerLocks(tx, Exclusive, "issue:ACME-1")
			var sqlOnly int
			must(r.t, tx.QueryRow(r.ctx, `select count(*) from pg_locks where pid=pg_backend_pid() and locktype='advisory' and classid = 6900`).Scan(&sqlOnly))
			if sqlOnly != 1 {
				r.t.Fatalf("the trigger took %d locks inside SQL, want one", sqlOnly)
			}
			must(r.t, tx.Commit(r.ctx))
			r.counts(&OwnerIssue, 1, 1)
			if text := string(r.met.Text(waitMetric, holdMetric)); strings.Contains(text, DeliveryChangeLog.Name) {
				r.t.Errorf("lock takes inside SQL exposed metrics:\n%s", text)
			}
		}},
		{"batched Go change log take is timed through commit", func(r timerTest) {
			tx := r.tx()
			var batch pgx.Batch
			var locks Batch
			locks.Queue(&batch, LockDeliveryChangeLog())
			batch.Queue(`insert into delivery_session_groups (name,created_by,updated_by) values ('go take', '{}', '{}')`)
			must(r.t, locks.Send(r.ctx, tx, &batch).Close())
			r.counts(&DeliveryChangeLog, 1, 0)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&DeliveryChangeLog, 1, 1)
		}},
		{"no tracer mark keeps no holds", func(r timerTest) {
			config := r.pool.Config()
			config.ConnConfig.Tracer = nil
			pool, err := pgxpool.NewWithConfig(r.ctx, config)
			must(r.t, err)
			defer pool.Close()
			tx, err := pool.Begin(r.ctx)
			must(r.t, err)
			defer func() { _ = tx.Rollback(context.Background()) }()
			r.take(tx, LockIssueRank("ACME"))
			var batch pgx.Batch
			var tracked Batch
			tracked.Queue(&batch, LockSpecTerms("ACME-1"))
			must(r.t, tracked.Send(r.ctx, tx, &batch).Close())
			if _, marked := tx.Conn().PgConn().CustomData()[stateKey]; marked {
				r.t.Fatal("untraced connection has hold state")
			}
			must(r.t, tx.Commit(r.ctx))
			r.counts(&IssueRank, 1, 0)
			r.counts(&SpecTerms, 1, 0)
		}},
		{"polled try measures the whole loop", func(r timerTest) {
			holder, conn := r.tx(), r.conn()
			r.sql(holder, `select pg_advisory_xact_lock($1)`, MigrationKey)
			lock := LockMigration()
			start := time.Now()
			for range 2 {
				granted, err := lock.PollTry(r.ctx, conn.Conn(), start)
				must(r.t, err)
				if granted {
					r.t.Fatal("poll granted the lock before its holder committed")
				}
			}
			r.counts(&Migration, 0, 0)
			must(r.t, holder.Commit(r.ctx))
			beforeGrant := time.Since(start)
			granted, err := lock.PollTry(r.ctx, conn.Conn(), start)
			must(r.t, err)
			if !granted {
				r.t.Fatal("third try did not grant the lock")
			}
			r.counts(&Migration, 1, 0)
			if _, sum := r.samples(&Migration, waitMetric); sum+0.0000005 < beforeGrant.Seconds() {
				r.t.Errorf("polled wait = %g s, want at least %v", sum, beforeGrant)
			}
			freed, err := lock.Unlock().Try(r.ctx, conn)
			must(r.t, err)
			if !freed {
				r.t.Fatal("unlock answered false")
			}
			r.counts(&Migration, 1, 1)
		}},
		{"uninstrumented registry emits nothing", func(r timerTest) {
			activeMetrics.Store(nil)
			tx := r.tx()
			r.take(tx, LockIssueRank("ACME"))
			must(r.t, tx.Commit(r.ctx))
			r.counts(&IssueRank, 0, 0)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.run(instrumented(t, pool))
		})
	}
}

// A batched take and a statement over keys on a traced connection with no write clock - its pool's
// config set, after TracePool, an AfterNetConnect of its own that wraps the connection, as a
// diagnostic wrapper does - have no S: their part logs one error that names the take's lock and the
// statement's, and neither observes a wait or a hold, while the connection still keeps both holds
// to the commit.
//
//nolint:paralleltest // it installs the process's lock timers and default logger.
func TestABatchedTakeWithNoWriteClockLogsAndTimesNothing(t *testing.T) {
	r := instrumented(t, testPool(t, false))
	logged := &logtest.Recorder{}
	logtest.SetDefault(t, logged)
	config := r.pool.Config()
	config.ConnConfig.AfterNetConnect = func(_ context.Context, _ *pgconn.Config, conn net.Conn) (net.Conn, error) {
		return struct{ net.Conn }{conn}, nil
	}
	pool, err := pgxpool.NewWithConfig(r.ctx, config)
	must(t, err)
	t.Cleanup(pool.Close)
	tx, err := pool.Begin(r.ctx)
	must(t, err)
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	var batch pgx.Batch
	var locks Batch
	locks.Queue(&batch, LockIssueRank("UNCLOCKED"))
	locks.QueueKeys(&batch, WaitKeys(LockSpecTerms("UNCLOCKED").Keys(), []Mode{Exclusive}))
	must(t, locks.Send(r.ctx, tx, &batch).Close())
	held := 0
	if s, _ := tx.Conn().PgConn().CustomData()[stateKey].(*connection); s != nil {
		held = len(s.tx)
	}
	if held != 2 {
		t.Errorf("the connection keeps %d transaction holds after the take and the statement, want their two", held)
	}
	must(t, tx.Commit(r.ctx))
	r.counts(&IssueRank, 0, 0)
	r.counts(&SpecTerms, 0, 0)
	failures := slices.DeleteFunc(logged.Records(), func(record slog.Record) bool { return record.Level != slog.LevelError })
	var named []string
	if len(failures) == 1 {
		failures[0].Attrs(func(attr slog.Attr) bool {
			if attr.Key == "locks" {
				named, _ = attr.Value.Any().([]string)
			}
			return true
		})
	}
	if len(failures) != 1 || !slices.Equal(named, []string{IssueRank.Name, SpecTerms.Name}) {
		t.Errorf("the part logged %d errors (%v), want one that names the locks %s and %s", len(failures), failures, IssueRank.Name, SpecTerms.Name)
	}
}

func (r timerTest) waitBehind(asBatch bool) {
	r.t.Helper()
	holder, waiter := r.tx(), r.conn()
	lock := LockIssueRank("ACME")
	r.holdLock(holder, lock)
	pid := waiter.Conn().PgConn().PID()
	result := make(chan error, 1)
	ctx, cancel := context.WithCancel(r.ctx)
	defer func() {
		cancel()
		for range result {
		}
	}()
	go func() {
		defer close(result)
		if asBatch {
			var batch pgx.Batch
			var tracked Batch
			batch.Queue(`begin`)
			item := tracked.Queue(&batch, lock)
			batch.Queue(`select 1`)
			res := tracked.Send(ctx, waiter, &batch)
			defer func() { _ = res.Close() }()
			if _, err := res.Exec(); err != nil {
				result <- err
				return
			}
			_, err := item.Exec(res)
			result <- err
			return
		}
		if _, err := waiter.Exec(ctx, `begin`); err != nil {
			result <- err
			return
		}
		_, err := lock.Exec(ctx, waiter)
		result <- err
	}()
	reading := testwait.ReadingContext(r.t)
	testwait.Until(r.t, "the waiter to queue on its advisory lock", func() (bool, bool) {
		select {
		case err := <-result:
			r.t.Fatalf("take answered before it queued: %v", err)
		default:
		}
		var waiting bool
		must(r.t, r.pool.QueryRow(reading, `select exists(select 1 from pg_stat_activity where pid=$1 and `+lockwaittest.WaitingOn("advisory")+`)`, pid).Scan(&waiting))
		return waiting, waiting
	})
	r.pause(time.Second)
	must(r.t, holder.Commit(r.ctx))
	must(r.t, testwait.Receive(r.t, "the lock take to finish", result))
	r.counts(&IssueRank, 1, 0)
	if _, sum := r.samples(&IssueRank, waitMetric); sum < 1 {
		r.t.Errorf("wait = %g seconds, want at least 1", sum)
	}
	for range result {
	}
	r.sql(waiter, `commit`)
	r.counts(&IssueRank, 1, 1)
}
