package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const compactedIndex = "search_items_bm25_message"

func compactionLevels(t *testing.T, s *Store) SearchIndexLevels {
	t.Helper()
	levels, err := s.SearchIndexLevels(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(levels, func(l SearchIndexLevels) bool { return l.Index == compactedIndex })
	if len(levels) != 9 || at < 0 {
		t.Fatalf("SearchIndexLevels read %+v, want the nine bm25 indexes and %s among them", levels, compactedIndex)
	}
	return levels[at]
}

func oweAJoin(t *testing.T, s *Store, from int) SearchIndexLevels {
	t.Helper()
	const segments = 9
	seedSearchItemsExec(t, s, "no join by the writes below", `alter index `+compactedIndex+` set (compaction = 'manual')`)
	for n := from; n < from+segments; n++ {
		seedSearchItemsExec(t, s, "a message", `
			insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
			values ('message', $1, now(), 'message', $1, $2, to_tsvector('english', $2))`,
			fmt.Sprintf("joined-%d", n), fmt.Sprintf("message %d alpha beta gamma", n))
		seedSearchItemsExec(t, s, "its segment", `select bm25_spill_index('`+compactedIndex+`')`)
	}
	seedSearchItemsExec(t, s, "the option as the store builds it", `alter index `+compactedIndex+` reset (compaction)`)
	levels := compactionLevels(t, s)
	if owes, err := s.SearchIndexOwesJoin(testwait.Context(t), compactedIndex); err != nil || !owes || levels.Levels[0] < segments {
		t.Fatalf("after %d spills %s reads %+v and owes a join: %v, %v; want them all at level 0 and a join owed", segments, compactedIndex, levels, owes, err)
	}
	return levels
}

func takeStepLease(t *testing.T, tx pgx.Tx) (took bool) {
	t.Helper()
	took, err := duty.TryTransactionLease(testwait.Context(t), tx, searchIndexCompactionLease)
	if err != nil {
		t.Fatal(err)
	}
	return took
}

// An index whose segments cannot be counted hides the counts of no other: the read answers its error
// beside the counts of the rest, in the order of their names. An index that the caller leaves out is
// not counted. A read that fails and can list no index fails as a whole. A stand-in for
// bm25_level_counts, first on the store's search_path, fails for one index and counts the others.
//
// Negative controls: a read of one statement alone answers an error and no counts; a read that does
// not leave the named index out answers its error again.
func TestAnIndexWhoseSegmentsCannotBeCountedHidesNoOther(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "stand_in, public"
	})
	oweAJoin(t, s, 0)
	whole, err := s.SearchIndexLevels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const broken = "search_items_bm25_comment"
	at := slices.IndexFunc(whole, func(l SearchIndexLevels) bool { return l.Index == broken })
	if at < 1 || at == len(whole)-1 {
		t.Fatalf("%s is at place %d of %+v, want indexes before and after it", broken, at, whole)
	}
	seedSearchItemsExec(t, s, "the stand-in's schema", `create schema stand_in`)
	seedSearchItemsExec(t, s, "the stand-in", `create function stand_in.bm25_level_counts(index regclass) returns integer[]
		language plpgsql as $$ begin
			if index = 'public.`+broken+`'::regclass then raise exception 'its first page is broken'; end if;
			return public.bm25_level_counts(index);
		end $$`)

	read, err := s.SearchIndexLevels(ctx)
	if err != nil || len(read) != len(whole) {
		t.Fatalf("beside a broken index the read answers %+v, %v; want all %d indexes", read, err, len(whole))
	}
	for n, index := range read {
		want := whole[n]
		if n == at {
			want.Levels = nil
		}
		if index.Index != want.Index || !slices.Equal(index.Levels, want.Levels) || (index.Err != nil) != (n == at) {
			t.Errorf("place %d of the read is %+v, want %+v and an error for %s alone", n, index, want, broken)
		}
	}
	if err := read[at].Err; err == nil || !strings.Contains(err.Error(), "its first page is broken") || !strings.Contains(err.Error(), broken) {
		t.Errorf("the broken index answers %v, want its name and what PostgreSQL said of it", err)
	}

	rest, err := s.SearchIndexLevels(ctx, broken)
	if want := slices.Delete(slices.Clone(whole), at, at+1); err != nil || !slices.EqualFunc(rest, want, func(a, b SearchIndexLevels) bool {
		return a.Index == b.Index && slices.Equal(a.Levels, b.Levels) && a.Err == nil
	}) {
		t.Errorf("without the broken index the read answers %+v, %v; want %+v", rest, err, want)
	}

	ended, end := context.WithCancel(ctx)
	end()
	if read, err := s.SearchIndexLevels(ended); !errors.Is(err, context.Canceled) || read != nil {
		t.Errorf("a read whose context has ended answers %+v, %v; want its error and no index", read, err)
	}
	seedSearchItemsExec(t, s, "the drop of the stand-in", `drop schema stand_in cascade`)
	seedSearchItemsExec(t, s, "the drop of the extension", `drop extension pg_textsearch cascade`)
	if read, err := s.SearchIndexLevels(ctx); err == nil {
		t.Errorf("without pg_textsearch the read answers %+v and no error, want an error", read)
	}
}

// The two limits of a step hold only between two others. A step that waits less long than the
// longest write gives the lock up before a write that holds it ends, and a join that runs longer
// than a concurrent index build waits makes that build fail.
func TestAStepOutwaitsTheLongestWriteAndItsLimitIsShorterThanAConcurrentBuildWaits(t *testing.T) {
	t.Parallel()
	if SearchIndexStepLockTimeout <= RoleStatementTimeout {
		t.Errorf("a step waits %s for a lock that a write can hold for %s", SearchIndexStepLockTimeout, RoleStatementTimeout)
	}
	if room := pgmigrate.IndexBuildLockTimeout - SearchIndexStepTimeout; room < 30*time.Second {
		t.Errorf("a step's join runs up to %s, and a concurrent index build that waits for it gives up after %s: %s is no room for a cut-off step's clean-up",
			SearchIndexStepTimeout, pgmigrate.IndexBuildLockTimeout, room)
	}
}

// While a step's transaction stands, it holds the lease of the steps and no other advisory lock, so
// the worker of another process takes the search items lock and writes. Its session gives up a wait
// for a lock after 2 s.
//
// Negative control: a step that takes the search items lock makes the worker's batch fail.
func TestAWorkerBatchWritesWhileAStepsTransactionStands(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	seedSearchItemsProject(t, s)
	seedSearchItemsIssue(t, s, 1, "The comment's issue")
	drainSearchItems(t, s)
	before := oweAJoin(t, s, 0)
	seedSearchItemsExec(t, s, "a comment for the worker", `insert into comments (issue_key, author, body) values ('SRCH-1', $1, 'written beside a step')`, searchItemsAlice)
	worker, _ := singleConnection(t, s)
	if _, err := worker.Pool.Exec(ctx, `set lock_timeout = '2s'`); err != nil {
		t.Fatal(err)
	}
	s.beforeSearchIndexStepCommit = func(_ context.Context, tx pgx.Tx) error {
		var locks, leases int
		if err := s.Pool.QueryRow(ctx, `
			select count(*), count(*) filter (where classid = $2::int::oid and objid = hashtext($3)::oid and objsubid = 2)
			  from pg_locks where locktype = 'advisory' and granted and pid = $1`,
			int64(tx.Conn().PgConn().PID()), duty.LeaseNamespace, searchIndexCompactionLease).Scan(&locks, &leases); err != nil || locks != 1 || leases != 1 {
			return fmt.Errorf("the step holds %d advisory locks, the lease of the steps %d times (%v), want that lease alone", locks, leases, err)
		}
		if taken, _, holds, err := worker.TryDrainSearchItemsQueue(ctx, versions.HeadForm); err != nil || !holds || taken != 1 {
			return fmt.Errorf("the worker's batch beside the step took %d rows, held its lease %v and answered %v, want 1 row under the lease", taken, holds, err)
		}
		return nil
	}
	step, err := s.CompactSearchIndex(ctx, compactedIndex)
	if err != nil {
		t.Fatal(err)
	}
	if !step.Ran || step.Levels[0] >= before.Levels[0] || !slices.Equal(step.LevelsBefore, before.Levels) {
		t.Errorf("the step answered %+v from %v, want a join that leaves fewer segments at level 0", step, before.Levels)
	}
	requireSearchItems(t, commentsOf(storedSearchItems(t, s)), commentsOf(expectedSearchItems(t, s)))
}

func commentsOf(rows map[searchItemKey]searchItemRow) map[searchItemKey]searchItemRow {
	comments := map[searchItemKey]searchItemRow{}
	for key, row := range rows {
		if key.kind == "comment" {
			comments[key] = row
		}
	}
	return comments
}

// runBeside runs statement in a session of its own, where a read of a bm25 index's segments pauses for
// as long as pause under the locks it has then. The session ends with the test.
func runBeside(t *testing.T, s *Store, pause time.Duration, statement string) (pid uint32, ended <-chan struct{}) {
	t.Helper()
	ctx := testwait.Context(t)
	const pauseSetting = "pg_textsearch.debug_segment_graph_snapshot_pause_ms"
	var settable bool
	if err := s.Pool.QueryRow(ctx, `select has_parameter_privilege($1, 'SET')`, pauseSetting).Scan(&settable); err != nil {
		t.Fatal(err)
	}
	if !settable {
		testdb.SkipOutsideCI(t, "the test login may not set "+pauseSetting+", which takes a superuser or a grant")
	}
	conn := connectForTest(t, ctx, s)
	pid = conn.PgConn().PID()
	if _, err := conn.Exec(ctx, fmt.Sprintf(`set %s = %d`, pauseSetting, pause.Milliseconds())); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := conn.Exec(ctx, statement); err != nil && !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
			t.Errorf("%s: %v", statement, err)
		}
	}()
	t.Cleanup(func() {
		if _, err := s.Pool.Exec(context.Background(), `select pg_cancel_backend($1)`, int64(pid)); err != nil {
			t.Error(err)
		}
		testwait.ReceiveInCleanup(t, statement+" to end", done)
	})
	return pid, done
}

// indexLocked is the bm25 index on which the session pid has pg_textsearch's lock, or waits for it.
func indexLocked(t *testing.T, s *Store, pid uint32, granted bool) (index string) {
	t.Helper()
	if err := s.Pool.QueryRow(testwait.Context(t), `select coalesce((select objid::regclass::text from pg_locks
		where pid = $1 and locktype = 'object' and classid = 'pg_am'::regclass and granted = $2 limit 1), '')`, int64(pid), granted).Scan(&index); err != nil {
		t.Fatal(err)
	}
	return index
}

// asTableOwner is s under a role that owns search_items and may not read what other roles' sessions
// do: there pg_stat_activity shows no kind of the VACUUM's process.
func asTableOwner(t *testing.T, s *Store) *Store {
	t.Helper()
	seedSearchItemsExec(t, s, "the table's owner", `alter table search_items owner to dispatch_app`)
	owner, _ := singleConnection(t, s)
	if _, err := owner.Pool.Exec(testwait.Context(t), `set role dispatch_app`); err != nil {
		t.Fatal(err)
	}
	owner.searchIndexStepLockTimeout = 500 * time.Millisecond
	return owner
}

// A step on an index whose lock a VACUUM or an ANALYZE has, or waits for, joins nothing and does
// not wait for that lock. These are started by hand, which PostgreSQL ends for no waiting session;
// the automatic VACUUM is TestASearchIndexStepLetsAnAutomaticVacuumFinish (cmd/dispatch).
//
// Negative controls: a step that does not look waits until its lock timeout beside all three; one
// that looks for locks that are held alone waits beside the last.
func TestAStepStandsAsideForAVacuum(t *testing.T) {
	t.Parallel()
	for _, command := range []string{"VACUUM", "ANALYZE"} {
		t.Run(command+" that holds the index's lock", func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStore(t)
			oweAJoin(t, s, 0)
			owner := asTableOwner(t, s)
			pid, _ := runBeside(t, s, 2*time.Second, command+` search_items`)
			var hidden bool
			if err := owner.Pool.QueryRow(ctx, `select backend_type is null from pg_stat_activity where pid = $1`, int64(pid)).Scan(&hidden); err != nil || !hidden {
				t.Fatalf("the owner of the table may not read the kind of the %s's process: %v, %v; want that", command, hidden, err)
			}
			testwait.Until(t, "a step beside the "+command+" on one index", func() (struct{}, bool) {
				index := indexLocked(t, s, pid, true)
				if index == "" {
					return struct{}{}, false
				}
				step, err := owner.CompactSearchIndex(ctx, index)
				if indexLocked(t, s, pid, true) != index {
					return struct{}{}, false
				}
				if !errors.Is(err, ErrSearchIndexStepBesideVacuum) || step.Ran {
					t.Errorf("beside the %s on %s the step answers %+v, %v, want %v", command, index, step, err, ErrSearchIndexStepBesideVacuum)
				}
				return struct{}{}, true
			})
		})
	}
	t.Run("VACUUM that waits for the index's lock", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		s := openTestStore(t)
		owner := asTableOwner(t, s)
		until := func(ended <-chan struct{}, holds func() bool) {
			for !holds() {
				select {
				case <-ended:
					return
				case <-time.After(testwait.Poll):
				}
			}
		}
		segments := 0
		// The reader pauses under a lock inside the index that the other session's join needs at its end.
		// Until then that join keeps the lock for which the VACUUM waits. A round in which the VACUUM did
		// not wait from before the step until after it says nothing, and another one follows.
		testwait.Until(t, "a step beside a VACUUM that waits for the index's lock", func() (struct{}, bool) {
			oweAJoin(t, s, segments)
			segments += 9
			reader, read := runBeside(t, s, 3*time.Second, `select bm25_summarize_index('`+compactedIndex+`')`)
			until(read, func() (reads bool) {
				if err := s.Pool.QueryRow(ctx, `select exists (select from pg_locks where pid = $1 and relation = $2::text::regclass)`, int64(reader), compactedIndex).Scan(&reads); err != nil {
					t.Fatal(err)
				}
				return reads
			})
			joiner, joined := runBeside(t, s, 0, `select bm25_compact_step('`+compactedIndex+`')`)
			until(joined, func() bool { return indexLocked(t, s, joiner, true) == compactedIndex })
			vacuum, vacuumed := runBeside(t, s, 0, `vacuum search_items`)
			waits := func() bool { return indexLocked(t, s, vacuum, false) == compactedIndex }
			until(vacuumed, waits)
			step, err := owner.CompactSearchIndex(ctx, compactedIndex)
			waited := waits()
			for _, ended := range []<-chan struct{}{read, joined, vacuumed} {
				testwait.Receive(t, "the sessions beside the step to end", ended)
			}
			if waited && (!errors.Is(err, ErrSearchIndexStepBesideVacuum) || step.Ran) {
				t.Errorf("beside a VACUUM that waits the step answers %+v, %v, want %v", step, err, ErrSearchIndexStepBesideVacuum)
			}
			return struct{}{}, waited
		})
	})
}

// What takes SHARE UPDATE EXCLUSIVE on search_items and leaves the bm25 indexes alone keeps no step
// from its join.
//
// Negative control: a step that looks at the table's lock alone stands aside.
func TestAStepJoinsBesideAnotherHolderOfTheVacuumsTableLock(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	oweAJoin(t, s, 0)
	tx, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `lock table search_items in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !step.Ran {
		t.Errorf("beside a session with that lock alone the step answers %+v, %v, want its join", step, err)
	}
}

// Two processes never join at once: a step that finds the lease of the steps held joins nothing, and
// joins once it is free.
//
// Negative control: a step that does not try the lease joins beside the other one.
func TestAStepThatFindsAnotherProcesssStepJoinsNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	before := oweAJoin(t, s, 0)
	other, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !takeStepLease(t, other) {
		t.Fatal("another process's step did not get the free lease")
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); !errors.Is(err, ErrSearchIndexStepHeld) {
		t.Fatalf("the step beside another one answered %+v, %v, want %v", step, err, ErrSearchIndexStepHeld)
	}
	if after := compactionLevels(t, s); !slices.Equal(after.Levels, before.Levels) {
		t.Fatalf("the refused step moved the segments from %v to %v", before.Levels, after.Levels)
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !step.Ran {
		t.Fatalf("once the lease was free the step answered %+v, %v, want a join", step, err)
	}
}

// A step whose process freezes between its statement and its COMMIT loses its session at the limit
// that each session of the store has for sitting idle in a transaction, and another process's step
// gets the lease. The join stands: the step had published it.
//
// Negative controls: where the pool's sessions have no such limit, or a step lifts it, the frozen
// step keeps the lease for as long as it is frozen.
func TestAStepFrozenBeforeItsCommitLosesItsSessionAndTheLease(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams[idleTransactionSetting] = "1000"
	})
	before := oweAJoin(t, s, 0)
	other := connectForTest(t, ctx, s)
	s.beforeSearchIndexStepCommit = func(context.Context, pgx.Tx) error {
		testwait.Eventually(t, "another process's step to get the lease of the frozen one", func() bool {
			tx, err := other.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(ctx)
			return takeStepLease(t, tx)
		})
		return nil
	}
	step, err := s.CompactSearchIndex(ctx, compactedIndex)
	if !ReadSQLState(err).Is(pgerrcode.IdleInTransactionSessionTimeout) {
		t.Fatalf("the frozen step answered %+v, %v, want its session ended for sitting idle", step, err)
	}
	if after := compactionLevels(t, s); after.Levels[0] >= before.Levels[0] {
		t.Errorf("after the frozen step %s reads %v, want its join to stand over %v", compactedIndex, after.Levels, before.Levels)
	}
}

// A step runs under its own limits and its own name, but under its session's limit on sitting idle,
// and its connection goes back to the pool with what it had. It writes no row of any table, which is
// what lets a read that waits for open writers of events pass over it
// (textVersionsOpenWritersQuery): a row of the test's own shows that the count sees one.
//
// Negative controls: a step that sets no statement_timeout reads the session's; a step that writes
// a row counts 1.
func TestAStepHasItsOwnLimitsAndNameAndWritesNoRow(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	migrated := openTestStore(t)
	oweAJoin(t, migrated, 0)
	s, _ := singleConnection(t, migrated)
	const settings = `select current_setting('statement_timeout'), current_setting('lock_timeout'), current_setting('idle_in_transaction_session_timeout'), current_setting('application_name')`
	const writtenRows = `select coalesce(sum(n_tup_ins + n_tup_upd + n_tup_del), 0)::bigint from pg_stat_xact_all_tables`
	type bounds struct{ statement, lock, idle, name string }
	var before, inside, after bounds
	if err := s.Pool.QueryRow(ctx, settings).Scan(&before.statement, &before.lock, &before.idle, &before.name); err != nil {
		t.Fatal(err)
	}
	s.beforeSearchIndexStepCommit = func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, settings).Scan(&inside.statement, &inside.lock, &inside.idle, &inside.name); err != nil {
			return err
		}
		var written, witness int64
		if err := tx.QueryRow(ctx, writtenRows).Scan(&written); err != nil || written != 0 {
			return fmt.Errorf("the step's transaction wrote %d rows (%v), want none", written, err)
		}
		if _, err := tx.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('comment', 'witness')`); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, writtenRows).Scan(&witness); err != nil || witness != 1 {
			return fmt.Errorf("control: after one insert the transaction counts %d rows (%v), want 1", witness, err)
		}
		return nil
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !step.Ran {
		t.Fatalf("the step answered %+v, %v, want a join", step, err)
	}
	if err := s.Pool.QueryRow(ctx, settings).Scan(&after.statement, &after.lock, &after.idle, &after.name); err != nil {
		t.Fatal(err)
	}
	if want := (bounds{"4min", "40s", before.idle, SearchIndexStepApplicationName}); inside != want {
		t.Errorf("the step ran under %+v, want %+v", inside, want)
	}
	if after != before || after.name == inside.name {
		t.Errorf("after the step its connection holds %+v, want what it held before it, %+v", after, before)
	}
}

// A step that its limits end says whether it lost a join: at its statement_timeout, and at a lock
// it waited for after it had worked, it did, and at a lock it waited for from its start it did not.
// A stand-in for bm25_compact_step, first on the store's search_path, takes a known time and waits
// for a lock the test holds.
func TestAStepThatALimitEndsSaysWhetherItLostItsJoin(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                 string
		body                 string
		statement, lockLimit time.Duration
		want                 error
	}{
		{"its statement_timeout", `perform pg_sleep(60)`, 200 * time.Millisecond, time.Minute, ErrSearchIndexStepCut},
		{"a lock after its work", `perform pg_sleep(1); perform pg_advisory_xact_lock(4711)`, time.Minute, 2 * time.Second, ErrSearchIndexStepCut},
		{"a lock from its start", `perform pg_advisory_xact_lock(4711)`, time.Minute, 2 * time.Second, ErrSearchIndexStepBusy},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["search_path"] = "stand_in, public"
			})
			before := compactionLevels(t, s)
			seedSearchItemsExec(t, s, "the stand-in's schema", `create schema stand_in`)
			seedSearchItemsExec(t, s, "the stand-in", `create function stand_in.bm25_compact_step(regclass) returns boolean
				language plpgsql as 'begin `+row.body+`; return true; end'`)
			holder, err := connectForTest(t, ctx, s).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(4711)`); err != nil {
				t.Fatal(err)
			}
			s.searchIndexStepTimeout, s.searchIndexStepLockTimeout = row.statement, row.lockLimit
			step, err := s.CompactSearchIndex(ctx, compactedIndex)
			if !errors.Is(err, row.want) || step.Ran || !slices.Equal(step.LevelsBefore, before.Levels) {
				t.Fatalf("the step answered %+v, %v, want %v over %v", step, err, row.want, before.Levels)
			}
			if lost := errors.Is(err, ErrSearchIndexStepCut); lost && !slices.Equal(step.Levels, before.Levels) {
				t.Errorf("the step that was cut off says it left %v, want %v", step.Levels, before.Levels)
			}
		})
	}
}

func TestAStepWhoseCallerLeftIsNotCutByALimit(t *testing.T) {
	t.Parallel()
	left, leave := context.WithCancel(context.Background())
	leave()
	canceled := &pgconn.PgError{Code: pgerrcode.QueryCanceled}
	if end := searchIndexStepEnd(left, canceled, time.Second, time.Minute); end != nil {
		t.Errorf("the end of a step whose caller left = %v, want none of the limits' ends", end)
	}
}

// A search at a past time is answered for a time after a running step began, since a step writes no
// event. Any other open transaction of the same role still ends the reach at its own start, since it
// may write an event that carries that time, and so does one that has the name of a step without the
// lease of the steps, or with that lease in shared mode, or the lease without the name.
//
// Negative controls: a query that does not leave the step out ends the reach at the step's start; a
// query that asks for the name alone, for the lease alone, or for the lease in any mode, answers a
// reach after the start of the transaction that has it.
func TestAStepDoesNotHoldBackASearchAtAPastTime(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	s.TextVersionsReachMargin = 10 * time.Millisecond
	seedSearchItemsExec(t, s, "a fill with nothing left to write", `
		insert into search_text_versions_fill (id, event_id, reach, rules)
		select 1, coalesce(max(id), 0), now() - interval '1 hour', $1 from events`, TextVersionsRules)
	oweAJoin(t, s, 0)
	justAfter := func(tx pgx.Tx) (start, cut time.Time) {
		t.Helper()
		if err := tx.QueryRow(ctx, `select now()`).Scan(&start); err != nil {
			t.Fatal(err)
		}
		cut = start.Add(time.Millisecond)
		testwait.Eventually(t, "the database's clock to pass the cut and the margin", func() bool {
			return databaseNow(t, s.Pool).After(cut.Add(10 * s.TextVersionsReachMargin))
		})
		return start, cut
	}
	reached := false
	s.beforeSearchIndexStepCommit = func(_ context.Context, tx pgx.Tx) error {
		reached = true
		start, cut := justAfter(tx)
		if reach, ok, err := s.TextVersionsReach(ctx); err != nil || !ok || reach.Before(cut) {
			t.Errorf("beside the step, which began at %s, the reach is %s (%v, %v), want a time after that start", start, reach, ok, err)
		}
		for _, privilege := range []string{"INSERT", "UPDATE"} {
			var oldest *time.Time
			var hidden bool
			if err := s.Pool.QueryRow(ctx, textVersionsOpenWritersQuery, privilege).Scan(&oldest, &hidden); err != nil || hidden || oldest != nil && !oldest.After(start) {
				t.Errorf("with %s the oldest open writer began at %v (hidden %v, %v), want none as old as the step's %s", privilege, oldest, hidden, err, start)
			}
		}
		return nil
	}
	if _, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !reached {
		t.Fatalf("the step: %v (its transaction was read: %v)", err, reached)
	}

	for _, other := range []struct {
		what                string
		name, lease, shared bool
	}{
		{what: "another transaction"},
		{what: "a transaction with the name of a step and no lease", name: true},
		{what: "a transaction with the lease of the steps and another name", lease: true},
		{what: "a transaction with the name of a step and its lease in shared mode", name: true, shared: true},
	} {
		writer, err := connectForTest(t, ctx, s).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if other.name {
			if _, err := writer.Exec(ctx, `set local application_name = '`+SearchIndexStepApplicationName+`'`); err != nil {
				t.Fatal(err)
			}
		}
		if other.lease && !takeStepLease(t, writer) {
			t.Fatalf("%s did not get the free lease", other.what)
		}
		if other.shared {
			if _, err := writer.Exec(ctx, `select pg_advisory_xact_lock_shared($1, hashtext($2))`, duty.LeaseNamespace, searchIndexCompactionLease); err != nil {
				t.Fatal(err)
			}
		}
		start, _ := justAfter(writer)
		if reach, ok, err := s.TextVersionsReach(ctx); err != nil || !ok || reach.After(start) {
			t.Errorf("beside %s, which began at %s, the reach is %s (%v, %v), want a time no later than that start", other.what, start, reach, ok, err)
		}
		if err := writer.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}
