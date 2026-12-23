package store

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// TestVacuumsAndConcurrentIndexBuildsHoldNoRepair holds the owner repair's wait for older
// transactions of the dispatch login to leaving out a backend found running a command PostgreSQL
// refuses inside a transaction block: a VACUUM waiting on another login's buffer pin, a CREATE
// INDEX CONCURRENTLY and a REINDEX INDEX CONCURRENTLY waiting on another login's open writer of
// their table, and a CREATE INDEX CONCURRENTLY whose parallel worker waits on another login's lock.
// Each command runs on a connection of the dispatch login and begins before a repair, queued 11
// minutes ago, is observed: the repair is claimed and done, and the pass warns of no stalled
// repair. The control, beside each: an ordinary transaction of the dispatch login, begun after the
// command and before a second repair's observation, holds that repair, and the stall warning names
// that transaction's backend and not the command's. The control of what is left out: a plain
// CREATE INDEX and a plain REINDEX, each in a transaction of the dispatch login that wrote a row
// and waiting on the other login's lock as they evaluate their index expression, still hold the
// repair, and the warning names their backend.
func TestVacuumsAndConcurrentIndexBuildsHoldNoRepair(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLogs) to read which backend the stall
	// warning names.
	db := openLabelTestStore(t)
	ctx := context.Background()
	comment, _ := commentWithAWindow(t, db, "1")
	// repair_gate_wait reads repair_gate_lock, so an index build that evaluates it waits while
	// another login holds that table. Each row of repair_gate_parallel fills a page of its own, so
	// a parallel worker of a build of it scans pages the leader has not taken. Autovacuum is off on
	// the two tables the fixture fills, so no ANALYZE of them holds a snapshot in this database that
	// would keep the VACUUM case's horizon before its rows (that case's settled).
	execFixture(t, ctx, db, "make the commands' tables", `
		create table public.repair_gate_lock (id integer);
		create function public.repair_gate_wait(id integer) returns integer
		  language plpgsql immutable parallel safe
		  as $$ begin perform 1 from public.repair_gate_lock limit 1; return id; end $$;
		create table public.repair_gate_vacuum (id integer) with (autovacuum_enabled = false);
		insert into public.repair_gate_vacuum select generate_series(1, 100);
		create table public.repair_gate_vacuum_xid as select pg_current_xact_id() as xid;
		create table public.repair_gate_build (id integer);
		create table public.repair_gate_reindex (id integer);
		create index repair_gate_reindex_id on public.repair_gate_reindex (id);
		create table public.repair_gate_parallel (id integer, pad text) with (fillfactor = 10, parallel_workers = 1, autovacuum_enabled = false);
		insert into public.repair_gate_parallel select g, repeat('x', 1000) from generate_series(1, 200) g;
		create table public.repair_gate_written (id integer);
		create table public.repair_gate_plain (id integer);
		insert into public.repair_gate_plain values (1);
		create index repair_gate_plain_kept on public.repair_gate_plain (public.repair_gate_wait(id))`)
	other := testdb.OtherLogin(t, db.Pool.Config().ConnConfig)
	execFixture(t, ctx, db, "let the other login read, write and lock the commands' tables", `grant all on all tables in schema public to `+other.Config().User)
	command, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect as the dispatch login: %v", err)
	}
	t.Cleanup(func() { _ = command.Close(context.Background()) })
	if _, err := command.Exec(ctx, `set max_parallel_maintenance_workers = 1`); err != nil {
		t.Fatal(err)
	}
	var pid int32
	if err := command.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)
	queued := func(t *testing.T) bool {
		return repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`) != 0
	}
	// pass queues a repair of the comment as one queued 11 minutes ago, when what is not empty, runs
	// a maintenance pass, and answers what the pass logged.
	pass := func(t *testing.T, what string) string {
		t.Helper()
		if what != "" {
			execFixture(t, ctx, db, what, `insert into meaning_vectors_owner_repairs (kind, owner_id, queued_at)
				values ('comment_block', 'comment/' || $1, clock_timestamp() - interval '11 minutes')`, comment)
		}
		from := logs.Len()
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, MeaningVectorOwnerRepairBatch); err != nil {
			t.Fatal(err)
		}
		return logs.String()[from:]
	}
	names := func(logged string, backend int32) bool {
		return strings.Contains(logged, fmt.Sprintf("blocking_pid=%d ", backend))
	}
	for _, c := range []struct {
		// hold is what the other login runs in its open transaction, run is the command the
		// dispatch login runs, and waits is the condition, $1 the command's backend, that the
		// command runs and waits on the other login.
		name, hold, run, waits string
		// settled, when not empty, is a condition the test waits for before the other login's
		// hold, so the command has something to wait on.
		settled string
		// holds is whether the command's backend holds a repair observed after it began.
		holds bool
	}{
		{
			name: "a VACUUM waiting on another login's buffer pin",
			hold: `declare pinned cursor for select * from public.repair_gate_vacuum; fetch 1 from pinned`,
			run:  `vacuum (freeze, index_cleanup off) public.repair_gate_vacuum`,
			waits: `exists (select from pg_stat_progress_vacuum where pid = $1)
				and exists (select from pg_stat_activity where pid = $1 and wait_event_type = 'BufferPin')`,
			// A VACUUM (FREEZE) waits for a pinned page only when a row on it needs freezing, which is
			// when the row's xmin precedes the vacuum's horizon. The cursor's snapshot takes as its
			// xmin the oldest transaction running in any database of the server, so while a
			// transaction older than the rows runs anywhere (another test's, on a server tests share),
			// the horizon falls before the rows, nothing on the page needs freezing, and the vacuum
			// passes the page without waiting: one run of ten under load failed so. A probe on PG 18
			// showed both outcomes: with no other transaction the pin's xmin was past the rows' and the
			// vacuum waited; with an open transaction of another database begun before the rows, the
			// pin's xmin was before them and the vacuum ended at once. A backend of this database with
			// a snapshot and no transaction id, an ANALYZE, would hold the horizon back the same way;
			// the fixture turns autovacuum off on its filled tables for that.
			settled: `pg_snapshot_xmin(pg_current_snapshot()) > (select xid from public.repair_gate_vacuum_xid)`,
		},
		{
			name: "a CREATE INDEX CONCURRENTLY waiting on another login's writer",
			hold: `insert into public.repair_gate_build values (1)`,
			run:  `create index concurrently repair_gate_build_id on public.repair_gate_build (id)`,
			waits: `exists (select from pg_stat_progress_create_index
				where pid = $1 and command = 'CREATE INDEX CONCURRENTLY' and phase = 'waiting for writers before build')`,
		},
		{
			name: "a REINDEX INDEX CONCURRENTLY waiting on another login's writer",
			hold: `insert into public.repair_gate_reindex values (1)`,
			run:  `reindex index concurrently public.repair_gate_reindex_id`,
			waits: `exists (select from pg_stat_progress_create_index
				where pid = $1 and command = 'REINDEX CONCURRENTLY' and phase = 'waiting for writers before build')`,
		},
		{
			name: "a CREATE INDEX CONCURRENTLY whose parallel worker waits on another login's lock",
			hold: `lock table public.repair_gate_lock in access exclusive mode`,
			run:  `create index concurrently repair_gate_parallel_wait on public.repair_gate_parallel (public.repair_gate_wait(id))`,
			waits: `exists (select from pg_stat_progress_create_index where pid = $1 and command = 'CREATE INDEX CONCURRENTLY')
				and exists (select from pg_stat_activity where leader_pid = $1 and ` + lockwaittest.Waiting + `)`,
		},
		{
			name: "control: a CREATE INDEX in a transaction that wrote a row",
			hold: `lock table public.repair_gate_lock in access exclusive mode`,
			run: `begin; insert into public.repair_gate_written values (1);
				create index repair_gate_plain_wait on public.repair_gate_plain (public.repair_gate_wait(id))`,
			waits: `exists (select from pg_stat_progress_create_index where pid = $1 and command = 'CREATE INDEX')
				and exists (select from pg_stat_activity where pid = $1 and ` + lockwaittest.Waiting + `)`,
			holds: true,
		},
		{
			name: "control: a REINDEX in a transaction that wrote a row",
			hold: `lock table public.repair_gate_lock in access exclusive mode`,
			run: `begin; insert into public.repair_gate_written values (2);
				reindex index public.repair_gate_plain_kept`,
			waits: `exists (select from pg_stat_progress_create_index where pid = $1 and command = 'REINDEX')
				and exists (select from pg_stat_activity where pid = $1 and ` + lockwaittest.Waiting + `)`,
			holds: true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			execFixture(t, ctx, db, "start with no repair queued", `delete from meaning_vectors_owner_repairs`)
			if c.settled != "" {
				testwait.Until(t, "no transaction older than the command's rows to run", func() (string, bool) {
					var settled bool
					var oldest string
					if err := db.Pool.QueryRow(ctx, `select `+c.settled+`, pg_snapshot_xmin(pg_current_snapshot())::text`).Scan(&settled, &oldest); err != nil {
						t.Fatal(err)
					}
					return "the oldest running transaction is " + oldest, settled
				})
			}
			hold, err := other.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var ran error
			finished := make(chan struct{})
			// The other login lets go first, so the command ends, before the dispatch login's
			// connection is used again; rollback ends the plain commands' transactions.
			defer func() {
				_ = hold.Rollback(ctx)
				<-finished
				_, _ = command.Exec(ctx, `rollback`)
			}()
			if _, err := hold.Exec(ctx, c.hold); err != nil {
				close(finished)
				t.Fatalf("the other login's hold: %v", err)
			}
			go func() {
				defer close(finished)
				_, ran = command.Exec(ctx, c.run)
			}()
			waiting := func() bool {
				t.Helper()
				var w bool
				if err := db.Pool.QueryRow(ctx, `select `+c.waits, pid).Scan(&w); err != nil {
					t.Fatal(err)
				}
				return w
			}
			// A parallel build that found no free worker slot runs in its leader alone, which is
			// why waits names the leader and its workers.
			testwait.Until(t, "the command to wait on the other login", func() (string, bool) {
				select {
				case <-finished:
					t.Fatalf("the command ended before it waited on the other login: %v", ran)
				default:
				}
				if waiting() {
					return "waiting", true
				}
				var seen string
				if err := db.Pool.QueryRow(ctx, `select coalesce(string_agg(format('%s %s %s/%s', pid, backend_type, wait_event_type, wait_event), '; '), 'none')
					from pg_stat_activity where pid = $1 or leader_pid = $1`, pid).Scan(&seen); err != nil {
					t.Fatal(err)
				}
				return "its backend and workers: " + seen, false
			})
			logged := pass(t, "queue a repair while the command waits")
			if !waiting() {
				t.Fatal("the command no longer waits after the pass, so the pass did not run beside it")
			}
			if c.holds {
				if !queued(t) {
					t.Error("a repair observed after the command's transaction began was claimed while it stayed open")
				}
				if !names(logged, pid) {
					t.Errorf("the stall warning does not name the command's backend %d: %q", pid, logged)
				}
			} else {
				if queued(t) {
					t.Error("a repair observed while the command ran is still queued: its backend held it")
				}
				if strings.Contains(logged, "meaning vector owner repair stalled") {
					t.Errorf("the pass warned of a stalled repair while the command ran: %q", logged)
				}
				older, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = older.Rollback(ctx) }()
				var olderPID int32
				if err := older.QueryRow(ctx, `select pg_backend_pid()`).Scan(&olderPID); err != nil {
					t.Fatal(err)
				}
				logged = pass(t, "queue a repair after an ordinary transaction began")
				if !queued(t) {
					t.Error("control: a repair observed after an ordinary transaction of the dispatch login began was claimed while that transaction stayed open")
				}
				if !names(logged, olderPID) || names(logged, pid) {
					t.Errorf("control: the stall warning names the ordinary transaction's backend %d %t and the command's %d %t; want only the first: %q",
						olderPID, names(logged, olderPID), pid, names(logged, pid), logged)
				}
				if !waiting() {
					t.Fatal("the command no longer waits after the control's pass")
				}
				if err := older.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				pass(t, "")
				if queued(t) {
					t.Error("control: once the ordinary transaction ended the repair is still queued")
				}
			}
			if err := hold.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			<-finished
			if ran != nil {
				t.Fatalf("the command once the other login let go: %v", ran)
			}
			if c.holds {
				if _, err := command.Exec(ctx, `rollback`); err != nil {
					t.Fatal(err)
				}
				pass(t, "")
				if queued(t) {
					t.Error("once the command's transaction ended its repair is still queued")
				}
			}
		})
	}
}

// commentWithAWindow seeds a comment on LABL-1 with one window embedded at a vector whose first
// axis is first, makes LABL's partition and builds its graphs, then forgets the repairs the fixture
// queued. It answers the comment's id and its window's id.
func commentWithAWindow(t *testing.T, db *Store, first string) (comment, window string) {
	t.Helper()
	ctx := context.Background()
	if err := db.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body) values ('LABL-1', '{"kind":"user","id":"alice"}', 'A remark.') returning id::text`).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	window = "comment/" + comment + "#b1"
	execFixture(t, ctx, db, "take away the windows the comment's triggers owed", `delete from embeddings where kind = 'comment_block'`)
	execFixture(t, ctx, db, "embed the comment's window", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('comment_block', $1, 'text', 'h', 'h', ('[`+first+`,' || array_to_string(array_fill(0::real, array[1535]), ',') || ']')::vector, 'model', now())`, window)
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "forget the fixture's repairs", `delete from meaning_vectors_owner_repairs`)
	return comment, window
}
