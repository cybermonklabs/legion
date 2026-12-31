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
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const compactedIndex = "search_items_bm25_message"

func compactionLevels(t *testing.T, s *Store) SearchIndexLevels {
	t.Helper()
	levels, err := s.SearchIndexLevels(testwait.Context(t), compactedIndex)
	if err != nil {
		t.Fatal(err)
	}
	return levels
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

// The two kinds of work on the bm25 indexes that have a transaction, a name and a lease of their own.
var searchIndexWorks = []struct {
	name, application, lease, otherLease string
	run                                  func(context.Context, *Store) error
}{
	{"a step", SearchIndexStepApplicationName, searchIndexCompactionLease, searchIndexWriteOutLease, func(ctx context.Context, s *Store) error {
		_, err := s.CompactSearchIndex(ctx, compactedIndex)
		return err
	}},
	{"a write-out", SearchIndexWriteOutApplicationName, searchIndexWriteOutLease, searchIndexCompactionLease, func(ctx context.Context, s *Store) error {
		return s.writeOutSearchIndex(ctx, compactedIndex)
	}},
}

func takeLease(t *testing.T, tx pgx.Tx, lease string) (took bool) {
	t.Helper()
	took, err := duty.TryTransactionLease(testwait.Context(t), tx, lease)
	if err != nil {
		t.Fatal(err)
	}
	return took
}

// An index whose segments cannot be counted hides the counts of no other: its own count answers an
// error that names it, and each other index is counted as before. The list holds the bm25 indexes in
// the order of their names, without one that is not valid. A stand-in for bm25_level_counts, first on
// the store's search_path, fails for one index and counts the others.
//
// Negative controls: a count that reads every index in its statement fails for each; a list of all
// the bm25 indexes holds the one that is not valid.
func TestAnIndexWhoseSegmentsCannotBeCountedHidesNoOther(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["search_path"] = "stand_in, public"
	})
	oweAJoin(t, s, 0)
	const broken = "search_items_bm25_comment"
	names, err := s.SearchIndexNames(ctx)
	if err != nil || len(names) != 9 || !slices.IsSorted(names) || !slices.Contains(names, broken) || !slices.Contains(names, compactedIndex) {
		t.Fatalf("the list is %q, %v; want the nine bm25 indexes in order, %s and %s among them", names, err, broken, compactedIndex)
	}
	whole := map[string][]int32{}
	for _, name := range names {
		read, err := s.SearchIndexLevels(ctx, name)
		if err != nil || read.Index != name || read.Levels == nil {
			t.Fatalf("the count of %s answers %+v, %v; want its levels", name, read, err)
		}
		whole[name] = read.Levels
	}
	seedSearchItemsExec(t, s, "the stand-in's schema", `create schema stand_in`)
	seedSearchItemsExec(t, s, "the stand-in", `create function stand_in.bm25_level_counts(index regclass) returns integer[]
		language plpgsql as $$ begin
			if index = 'public.`+broken+`'::regclass then raise exception 'its first page is broken'; end if;
			return public.bm25_level_counts(index);
		end $$`)

	if read, err := s.SearchIndexLevels(ctx, broken); err == nil || !strings.Contains(err.Error(), "its first page is broken") || !strings.Contains(err.Error(), broken) {
		t.Errorf("the count of the broken index answers %+v, %v; want its name and what PostgreSQL said of it", read, err)
	}
	others := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return name == broken })
	for _, name := range others {
		if read, err := s.SearchIndexLevels(ctx, name); err != nil || !slices.Equal(read.Levels, whole[name]) {
			t.Errorf("beside the broken index the count of %s answers %+v, %v; want %v", name, read, err, whole[name])
		}
	}

	seedSearchItemsExec(t, s, "the index that is not valid", `update pg_index set indisvalid = false where indexrelid = $1::text::regclass`, broken)
	if read, err := s.SearchIndexNames(ctx); err != nil || !slices.Equal(read, others) {
		t.Errorf("beside an index that is not valid the list is %q, %v; want %q", read, err, others)
	}
	ended, end := context.WithCancel(ctx)
	end()
	if read, err := s.SearchIndexNames(ended); !errors.Is(err, context.Canceled) || read != nil {
		t.Errorf("a list whose context has ended is %q, %v; want its error and no index", read, err)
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
			int64(tx.Conn().PgConn().PID()), advisorystore.LeaseNamespace, searchIndexCompactionLease).Scan(&locks, &leases); err != nil || locks != 1 || leases != 1 {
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

func commentsOf(rows map[SearchItemKey]searchItemRow) map[SearchItemKey]searchItemRow {
	comments := map[SearchItemKey]searchItemRow{}
	for key, row := range rows {
		if key.Kind == "comment" {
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
	if !takeLease(t, other, searchIndexCompactionLease) {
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

// A step or a write-out whose process freezes between its statement and its COMMIT loses its session
// at the limit that each session of the store has for sitting idle in a transaction, and another
// process gets the lease. The work stands: it was published before.
//
// Negative controls: where the pool's sessions have no such limit, or a step lifts it, the frozen
// one keeps the lease for as long as it is frozen.
func TestAStepFrozenBeforeItsCommitLosesItsSessionAndTheLease(t *testing.T) {
	t.Parallel()
	for _, work := range searchIndexWorks {
		t.Run(work.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams[idleTransactionSetting] = "1000"
			})
			before := oweAJoin(t, s, 0)
			seedSearchItemsExec(t, s, "a message in the index's memory", savedMessage, "first")
			other := connectForTest(t, ctx, s)
			s.beforeSearchIndexStepCommit = func(context.Context, pgx.Tx) error {
				testwait.Eventually(t, "another process to get the lease of the frozen one", func() bool {
					tx, err := other.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer tx.Rollback(ctx)
					return takeLease(t, tx, work.lease)
				})
				return nil
			}
			if err := work.run(ctx, s); !ReadSQLState(err).Is(pgerrcode.IdleInTransactionSessionTimeout) {
				t.Fatalf("%s that froze answered %v, want its session ended for sitting idle", work.name, err)
			}
			if after := compactionLevels(t, s); slices.Equal(after.Levels, before.Levels) {
				t.Errorf("after %s that froze %s reads %v as before it, want its work to stand", work.name, compactedIndex, after.Levels)
			}
		})
	}
}

// A step and a write-out each run under limits and a name of their own, but under their session's
// limit on sitting idle, and their connection goes back to the pool with what it had. Neither writes
// a row of any table, which is what lets a read that waits for open writers of events pass over them
// (textVersionsOpenWritersQuery): a row of the test's own shows that the count sees one.
//
// Negative controls: a step that sets no statement_timeout reads the session's; a step that writes
// a row counts 1.
func TestAStepHasItsOwnLimitsAndNameAndWritesNoRow(t *testing.T) {
	t.Parallel()
	for _, work := range searchIndexWorks {
		t.Run(work.name, func(t *testing.T) {
			t.Parallel()
			migrated := openTestStore(t)
			oweAJoin(t, migrated, 0)
			seedSearchItemsExec(t, migrated, "a message in the index's memory", savedMessage, "first")
			s, _ := singleConnection(t, migrated)
			requireOwnLimitsAndNoRow(t, s, work.application, work.run)
		})
	}
}

func requireOwnLimitsAndNoRow(t *testing.T, s *Store, application string, run func(context.Context, *Store) error) {
	t.Helper()
	ctx := testwait.Context(t)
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
			return fmt.Errorf("the transaction wrote %d rows (%v), want none", written, err)
		}
		if _, err := tx.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('comment', 'witness')`); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, writtenRows).Scan(&witness); err != nil || witness != 1 {
			return fmt.Errorf("control: after one insert the transaction counts %d rows (%v), want 1", witness, err)
		}
		return nil
	}
	if err := run(ctx, s); err != nil || inside.name == "" {
		t.Fatalf("the work answered %v (its transaction was read: %v)", err, inside.name != "")
	}
	if err := s.Pool.QueryRow(ctx, settings).Scan(&after.statement, &after.lock, &after.idle, &after.name); err != nil {
		t.Fatal(err)
	}
	if want := (bounds{"4min", "40s", before.idle, application}); inside != want {
		t.Errorf("the work ran under %+v, want %+v", inside, want)
	}
	if after != before || after.name == inside.name {
		t.Errorf("after the work its connection holds %+v, want what it held before it, %+v", after, before)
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

// A search at a past time is answered for a time after a running step or write-out began, since
// neither writes an event. Any other open transaction of the same role still ends the reach at its own
// start, since it may write an event that carries that time, and so does one that has the name without
// the lease that goes with it, or with that lease in shared mode, or the lease without the name.
//
// Negative controls: a query that does not leave the step out ends the reach at the step's start; a
// query that asks for the name alone, for the lease alone, for either lease, or for the lease in any
// mode, answers a reach after the start of the transaction that has it.
func TestAStepDoesNotHoldBackASearchAtAPastTime(t *testing.T) {
	t.Parallel()
	for _, work := range searchIndexWorks {
		t.Run(work.name, func(t *testing.T) {
			t.Parallel()
			requireNoHoldOnThePast(t, work.application, work.lease, work.otherLease, work.run)
		})
	}
}

func requireNoHoldOnThePast(t *testing.T, application, lease, otherLease string, run func(context.Context, *Store) error) {
	t.Helper()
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
	if err := run(ctx, s); err != nil || !reached {
		t.Fatalf("the work: %v (its transaction was read: %v)", err, reached)
	}

	for _, other := range []struct {
		what   string
		name   bool
		lease  string
		shared bool
	}{
		{what: "another transaction"},
		{what: "a transaction with the name and no lease", name: true},
		{what: "a transaction with the lease and another name", lease: lease},
		{what: "a transaction with the name and the lease of the other work", name: true, lease: otherLease},
		{what: "a transaction with the name and its lease in shared mode", name: true, shared: true},
	} {
		writer, err := connectForTest(t, ctx, s).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if other.name {
			if _, err := writer.Exec(ctx, `set local application_name = '`+application+`'`); err != nil {
				t.Fatal(err)
			}
		}
		if other.lease != "" && !takeLease(t, writer, other.lease) {
			t.Fatalf("%s did not get the free lease", other.what)
		}
		if other.shared {
			if _, err := writer.Exec(ctx, `select pg_advisory_xact_lock_shared($1, hashtext($2))`, advisorystore.LeaseNamespace, lease); err != nil {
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

const savedMessage = `
	insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
	values ('message', $1, now(), 'message', $1, $1, to_tsvector('english', $1))`

func unwrittenNotes(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.Pool.Query(testwait.Context(t), `select id from search_items_unwritten order by id`)
	if err != nil {
		t.Fatal(err)
	}
	notes, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return notes
}

func requireNotes(t *testing.T, s *Store, when string, want ...string) {
	t.Helper()
	if notes := unwrittenNotes(t, s); !slices.Equal(notes, want) {
		t.Errorf("%s the notes are %q, want %q", when, notes, want)
	}
}

// A write-out puts the memory of the indexes into segments and then clears the notes of the rows
// that were saved before it was due. The note of a later save stays, also one of a save that was open
// then. Where another process writes out and holds the lease, nothing is written and every note stays.
//
// Negative control: a write-out that clears the notes before it writes leaves none beside the held
// lease.
func TestAWriteOutClearsOnlyTheNotesOfTheRowsThatItWrote(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	seedSearchItemsExec(t, s, "a message", savedMessage, "first")
	testwait.Eventually(t, "the first save to be older than every open transaction", func() bool {
		unwritten, err := s.SearchItemsUnwritten(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return unwritten.Rows == 1
	})
	open, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := open.Exec(ctx, savedMessage, "second"); err != nil {
		t.Fatal(err)
	}
	seedSearchItemsExec(t, s, "a later message", savedMessage, "third")
	var due SearchItemsUnwritten
	testwait.Eventually(t, "the first save alone to be due", func() bool {
		if due, err = s.SearchItemsUnwritten(ctx); err != nil {
			t.Fatal(err)
		}
		return due.Rows == 1
	})
	other, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !takeLease(t, other, searchIndexWriteOutLease) {
		t.Fatal("another process's write-out did not get the free lease")
	}
	before := compactionLevels(t, s)
	if err := s.WriteOutSearchIndexes(ctx, due); !errors.Is(err, ErrSearchIndexStepHeld) {
		t.Fatalf("the write-out beside another one answered %v, want %v", err, ErrSearchIndexStepHeld)
	}
	requireNotes(t, s, "beside another write-out", "first", "third")
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.WriteOutSearchIndexes(ctx, due); err != nil {
		t.Fatal(err)
	}
	if after := compactionLevels(t, s); after.Levels[0] != before.Levels[0]+1 {
		t.Errorf("the write-out moved the segments of %s from %v to %v, want one more", compactedIndex, before.Levels, after.Levels)
	}
	requireNotes(t, s, "after the write-out", "third")
	if err := open.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireNotes(t, s, "once the open save has ended", "second", "third")
}

// A write-out runs beside a step: while a step that has joined segments still holds its transaction
// open, and so the lease of the steps, a write-out adds a segment to the same index and clears the note of
// a row that was saved before. The note of a row saved in that moment would stay until the step commits,
// since a step takes a transaction ID as it publishes its join. It has none while it joins, so then it
// holds back no note (TestTheNotesAreClearedWhileAStepRuns).
//
// Negative control: a write-out under the lease of the steps answers ErrSearchIndexStepHeld and
// leaves the note.
func TestAWriteOutRunsBesideAStep(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	oweAJoin(t, s, 0)
	leaveJoinsToSteps(t, s, compactedIndex)
	seedSearchItemsExec(t, s, "a message", savedMessage, "first")
	reached := false
	s.beforeSearchIndexStepCommit = func(context.Context, pgx.Tx) error {
		s.beforeSearchIndexStepCommit = nil
		reached = true
		before := compactionLevels(t, s).Levels
		testwait.Eventually(t, "the write-out to clear every note beside the step", func() bool {
			due, err := s.SearchItemsUnwritten(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteOutSearchIndexes(ctx, due); err != nil {
				t.Fatalf("the write-out beside a step answered %v", err)
			}
			return len(unwrittenNotes(t, s)) == 0
		})
		if after := compactionLevels(t, s).Levels; after[0] != before[0]+1 {
			t.Errorf("beside the step the write-out moved the segments of %s from %v to %v, want one more", compactedIndex, before, after)
		}
		return nil
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !step.Ran || !reached {
		t.Fatalf("the step beside a write-out answers %+v, %v (its transaction was read: %v), want its join", step, err, reached)
	}
}

func leaveJoinsToSteps(t *testing.T, s *Store, indexes ...string) {
	t.Helper()
	for _, index := range indexes {
		if err := s.LeaveSearchIndexJoinsToSteps(testwait.Context(t), index); err != nil {
			t.Fatal(err)
		}
	}
}

// An index that leaves its joins to the steps joins nothing in a save or a write-out, although it owes
// a join: the write-out adds one segment. A step still joins. The index builder takes the nine indexes
// for its own and builds none of them again.
//
// Negative control: where the option is not set, the write-out joins.
func TestAnIndexThatLeavesItsJoinsToTheStepsJoinsInNoWrite(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	files := func() (files string) {
		t.Helper()
		if err := s.Pool.QueryRow(ctx, `select string_agg(format('%s %s %s', c.relname, c.oid, c.relfilenode), ', ' order by c.relname)
			from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam
			where i.indrelid = 'search_items'::regclass and a.amname = 'bm25'`).Scan(&files); err != nil {
			t.Fatal(err)
		}
		return files
	}
	before, built := oweAJoin(t, s, 0), files()
	if !before.JoinsInWrites {
		t.Fatalf("as the store builds it %s does not join in its writes", compactedIndex)
	}
	names, err := s.SearchIndexNames(ctx)
	if err != nil || len(names) != 9 {
		t.Fatalf("the bm25 indexes are %q, %v, want nine", names, err)
	}
	leaveJoinsToSteps(t, s, names...)
	seedSearchItemsExec(t, s, "a message", savedMessage, "first")
	if err := s.writeOutSearchIndex(ctx, compactedIndex); err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(before.Levels)
	want[0]++
	if after := compactionLevels(t, s); after.JoinsInWrites || !slices.Equal(after.Levels, want) {
		t.Errorf("after a save and a write-out %s reads %+v, want the segments %v and no join in its writes", compactedIndex, after, want)
	}
	if results, err := s.BuildSearchIndexes(ctx); err != nil || len(results) != 0 || files() != built {
		t.Errorf("the builder answers %v, %v and leaves the indexes %s, want no build and %s", results, err, files(), built)
	}
	if step, err := s.CompactSearchIndex(ctx, compactedIndex); err != nil || !step.Ran {
		t.Errorf("a step answers %+v, %v, want its join", step, err)
	}
}

// The first write-out after an upgrade can come before the first pass of the joins. It leaves the joins of
// each index to the steps before it writes it, so it adds one segment to an index that owes a join.
//
// Negative control: a write-out that takes the option as it finds it joins.
func TestAWriteOutThatComesFirstJoinsNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	before := oweAJoin(t, s, 0)
	seedSearchItemsExec(t, s, "a message", savedMessage, "first")
	unwritten, err := s.SearchItemsUnwritten(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteOutSearchIndexes(ctx, unwritten); err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(before.Levels)
	want[0]++
	if after := compactionLevels(t, s); after.JoinsInWrites || !slices.Equal(after.Levels, want) {
		t.Errorf("after the write-out %s reads %+v, want the segments %v and no join in its writes", compactedIndex, after, want)
	}
}

// SearchIndexLevels says of each value of the option whether the index joins in its writes. An option
// that stops those joins already is left as it is.
func TestAnIndexSaysWhetherItJoinsInItsWrites(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	for _, row := range []struct {
		option string
		joins  bool
	}{{"inline", true}, {"INLINE", true}, {"manual", false}, {"MANUAL", false}} {
		seedSearchItemsExec(t, s, row.option, `alter index `+compactedIndex+` set (compaction = '`+row.option+`')`)
		if read := compactionLevels(t, s); read.JoinsInWrites != row.joins {
			t.Errorf("with the option %s the index joins in its writes: %t, want %t", row.option, read.JoinsInWrites, row.joins)
		}
	}
}

// Beside another session that changes an option of the index and stays open, leaving the joins to the
// steps gives up after a moment and is no failure, so the caller's joins go on. The next try sets the
// option.
//
// Negative control: a change with no limit of its own waits for the other session.
func TestLeavingTheJoinsToTheStepsWaitsForNoOtherChange(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	other, err := connectForTest(t, ctx, s).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := other.Exec(ctx, `alter index `+compactedIndex+` set (compaction = 'inline')`); err != nil {
		t.Fatal(err)
	}
	leaveJoinsToSteps(t, s, compactedIndex)
	if read := compactionLevels(t, s); !read.JoinsInWrites {
		t.Error("beside another session's open change the option is set")
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	leaveJoinsToSteps(t, s, compactedIndex)
	if read := compactionLevels(t, s); read.JoinsInWrites {
		t.Error("once the other change is gone the index still joins in its writes")
	}
}

// TestAWriteOutGoesOnPastAnIndexThatFails writes out twice while one index fails. The other indexes
// are written. An index of the names that fails keeps no note and is logged each time. An index of
// the texts that fails keeps every note and is the write-out's error.
//
// Negative controls: a write-out that stops at the first error clears no note beside the failed index
// of the names; one that clears whatever failed loses the note beside the failed index of the texts.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the lines of the write-outs.
func TestAWriteOutGoesOnPastAnIndexThatFails(t *testing.T) {
	for _, row := range []struct {
		index string
		notes []string
		lines int
	}{
		{"search_items_name_bm25_issue", nil, 2},
		{"search_items_bm25_ask", []string{"first"}, 0},
	} {
		t.Run(row.index, func(t *testing.T) {
			logged := &logtest.Recorder{}
			logtest.SetDefault(t, logged)
			ctx := testwait.Context(t)
			s := openTestStore(t)
			seedSearchItemsExec(t, s, "the library's own write-out under another name", `alter function bm25_spill_index(text) rename to bm25_spill_index_itself`)
			seedSearchItemsExec(t, s, "a write-out that fails on one index", `create function bm25_spill_index(index_name text) returns integer language plpgsql as $$
				begin
					if index_name = '`+row.index+`' then raise exception 'planted'; end if;
					return bm25_spill_index_itself(index_name);
				end $$`)
			seedSearchItemsExec(t, s, "a message", savedMessage, "first")
			var due SearchItemsUnwritten
			testwait.Eventually(t, "the save to be due", func() (ready bool) {
				var err error
				if due, err = s.SearchItemsUnwritten(ctx); err != nil {
					t.Fatal(err)
				}
				return due.Rows == 1
			})
			before := compactionLevels(t, s)
			for range 2 {
				err := s.WriteOutSearchIndexes(ctx, due)
				if (err != nil) != (row.lines == 0) || err != nil && !strings.Contains(err.Error(), row.index) {
					t.Errorf("the write-out answers %v", err)
				}
			}
			if after := compactionLevels(t, s); after.Levels[0] != before.Levels[0]+1 {
				t.Errorf("the write-outs moved the segments of %s from %v to %v, want one more", compactedIndex, before.Levels, after.Levels)
			}
			requireNotes(t, s, "after two write-outs", row.notes...)
			lines := 0
			for _, record := range logged.Records() {
				if record.Message == searchNameIndexNotWrittenLine {
					lines++
				}
			}
			if lines != row.lines {
				t.Errorf("the write-outs log %d lines of a failed index of the names, want %d", lines, row.lines)
			}
		})
	}
}

// TestABuiltKeywordIndexIsWrittenOutWithItsBuild saves a message between the build of its keyword
// index and the end of the builder's work, as a save beside a concurrent build puts a row into the
// new index's memory. That row's note can be cleared before the worker looks at the new index, so the
// builder writes the memory out itself, and a write-out after it finds nothing.
//
// Negative control: a builder that leaves the memory as it is leaves the row to the second write-out.
func TestABuiltKeywordIndexIsWrittenOutWithItsBuild(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	s := openTestStore(t)
	seedSearchItemsExec(t, s, "a database without the index", `drop index `+compactedIndex)
	saved := 0
	s.searchIndexHooks.afterStatement = func(_ context.Context, statement string) error {
		if strings.Contains(statement, compactedIndex) {
			saved++
			seedSearchItemsExec(t, s, "a message beside the build", savedMessage, "late")
		}
		return nil
	}
	if _, err := s.BuildSearchIndexes(ctx); err != nil || saved != 1 {
		t.Fatalf("the build saved %d messages beside it: %v, want one", saved, err)
	}
	built := compactionLevels(t, s)
	seedSearchItemsExec(t, s, "a write-out", `select bm25_spill_index('`+compactedIndex+`')`)
	if again := compactionLevels(t, s); len(built.Levels) == 0 || built.Levels[0] != 1 || !slices.Equal(again.Levels, built.Levels) {
		t.Errorf("the built index has the segments %v, and %v after one more write-out, want one segment at the first level both times", built.Levels, again.Levels)
	}
}

// TestAKeyFillWhoseRowsMoveWritesNoNote fills the keys of search items, and each change gives every index new entries. The fill
// checks that a batch writes no other table, and a server of an earlier release checks the same. The trigger lets it pass: it
// writes no note and moves search_items_moved on.
//
// Negative control: a trigger that notes these rows stops the fill.
func TestAKeyFillWhoseRowsMoveWritesNoNote(t *testing.T) {
	t.Parallel()
	const items = 300
	database := openTestStore(t)
	seedContentProjects(t, database)
	contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by)
		select 'ALPHA-' || n, 'ALPHA', n, 'Lantern ' || n, lpad(n::text, 20, '0'), '{"kind":"user","id":"carol"}' from generate_series(1, $1::int) n`, items)
	contentExec(t, database, `insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, text, search)
		select 'issue', key, project_key, key, now(), 'issue', key, title, to_tsvector('english', title) from issues where project_key = 'ALPHA'`)
	_, keys := rowSecurityStoredProtection(t, database, "search_items")
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		return inReplicaRole(t.Context(), tx, `update search_items set `+strings.Join(keys, ` = null, `)+` = null`)
	}); err != nil {
		t.Fatal(err)
	}
	changeRow(t, database, `create index planted on search_items (subject_project); delete from search_items_unwritten`)
	fills := slices.DeleteFunc(rowSecurityKeyFills(), func(fill keyFill) bool { return fill.table != "search_items" })
	err := database.fillKeys(t.Context(), discardLog, RowSecurityClasses, fills)
	var stopped string
	var keyed, notes int
	var moved bool
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(stopped_because, ''), (select count(*) from search_items where subject_project = 'ALPHA'),
		(select count(*) from search_items_unwritten), (select is_called from search_items_moved) from key_fill_control`).Scan(&stopped, &keyed, &notes, &moved); err != nil {
		t.Fatal(err)
	}
	if err != nil || stopped != "" || keyed != items || notes != 0 || !moved {
		t.Errorf("the fill ends with %v, stopped by %q, with %d of %d items keyed, %d notes and the sequence moved on: %t; want no stop, every item, no note and true", err, stopped, keyed, items, notes, moved)
	}
}

// TestASaveOfALoginThatOwnsNothingLeavesItsNote runs the migration of the notes beside a login that has its rights on every
// table from before it and none on the notes, as the login of a server of an earlier release can have. The statements with
// which the worker of that release and of this one saves and deletes a row go through, and each save leaves its note. A
// person's move of a message changes the access keys of its row in the same write. The row that finds no room on its page
// gives each index an entry, and is noted; the one that stays on its page gives none, and is not.
//
// Negative control: with the rights of its caller the function ends the worker's save.
func TestASaveOfALoginThatOwnsNothingLeavesItsNote(t *testing.T) {
	t.Parallel()
	const moved, saved = "30000000-0000-4000-8000-000000000001", "30000000-0000-4000-8000-000000000002"
	ctx := testwait.Context(t)
	s := openTestStore(t)
	for _, direction := range []string{"down", "up"} {
		runNotesMigration(t, s, direction)
		seedSearchItemsExec(t, s, "no right on what a later migration makes", `alter default privileges in schema public revoke all on tables from dispatch_app;
			alter default privileges in schema public revoke all on sequences from dispatch_app`)
	}
	beginKeyFills(t, s)
	seedContentProjects(t, s)
	contentExec(t, s, `insert into messages (id, issue_key, author, body) select id::uuid, 'KEYCASE-1', '{"kind":"user","id":"carol"}', 'Lantern' from unnest($1::text[]) id`, []string{moved, saved})
	login := func() *pgx.Conn {
		t.Helper()
		conn := connectForTest(t, ctx, s)
		if _, err := conn.Exec(ctx, `set role dispatch_app; set dispatch.viewer_sees = 'SEEDA,SEEDB'; set dispatch.viewer_open = 'true'`); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	save := func(conn *pgx.Conn, id, text string) error {
		one := func(value string) []string { return []string{value} }
		_, err := conn.Exec(ctx, upsertSearchItemsQuery, one("message"), one(id), one("SEEDA"), one("KEYCASE-1"), one(`{"kind":"user","id":"carol"}`),
			[]time.Time{time.Unix(0, 0)}, one("message"), one(id), one(""), one(text), one("'"+text+"':1"))
		return err
	}
	requireStep := func(what string, err error, project string, notes ...string) {
		t.Helper()
		var keyed string
		if readErr := s.Pool.QueryRow(ctx, `select coalesce((select subject_project from search_items where id = $1), '')`, moved).Scan(&keyed); err != nil || readErr != nil || keyed != project {
			t.Errorf("%s ends with %v and leaves the moved message's row in the project %q (%v), want no error and %q", what, err, keyed, readErr, project)
		}
		requireNotes(t, s, "after "+what, notes...)
		seedSearchItemsExec(t, s, "no note", `delete from search_items_unwritten`)
	}
	move := func(issue string) error {
		_, err := login().Exec(ctx, `update messages set issue_key = $2 where id = $1`, moved, issue)
		return err
	}
	worker := login()
	requireStep("the first save", save(worker, moved, "lantern"), "SEEDA", moved)
	seedSearchItemsExec(t, s, "as many rows as fill the page", `insert into search_items (kind, id, project_key, issue_key, written_at, node_kind, node_id, text, search)
		select 'issue', 'KEYCASE-' || n, 'SEEDA', 'KEYCASE-1', now(), 'issue', 'KEYCASE-1', 'filler', '' from generate_series(3, 400) n`)
	seedSearchItemsExec(t, s, "no note", `delete from search_items_unwritten`)
	requireStep("the move of a row that finds no room on its page", move("KEYCASE-2"), "SEEDB", moved)
	requireStep("the move of a row that stays on its page", move("KEYCASE-1"), "SEEDA")
	requireStep("a save beside it", save(worker, saved, "lantern"), "SEEDA", saved)
	requireStep("a save of another text", save(worker, saved, "harbour"), "SEEDA", saved)
	_, err := worker.Exec(ctx, deleteSearchItemsQuery, []string{"message"}, []string{saved})
	requireStep("the deletion of a row", err, "SEEDA")

	seedSearchItemsExec(t, s, "the rights of its caller", `alter function note_search_items_unwritten() security invoker`)
	var refused *pgconn.PgError
	if err := save(worker, saved, "lantern"); !errors.As(err, &refused) || refused.Code != pgerrcode.InsufficientPrivilege {
		t.Errorf("control: with the rights of its caller the save ends with %v, want SQLSTATE %s", err, pgerrcode.InsufficientPrivilege)
	}
}

func runNotesMigration(t *testing.T, s *Store, direction string) {
	t.Helper()
	seedSearchItemsExec(t, s, direction, notesMigration(t, direction))
}

func notesMigration(t *testing.T, direction string) string {
	t.Helper()
	text, err := migrationFiles.ReadFile("migrations/20261230080000_search_items_unwritten." + direction + ".sql")
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// The migration of the notes behind a transaction that can last long: an open save of a search row,
// or an open change of an index's option. It gives up by a limit of its own, so that a later save
// waits behind it no longer than that, and applies nothing.
func TestTheMigrationOfTheNotesGivesUpBehindAnOpenTransaction(t *testing.T) {
	t.Parallel()
	for _, open := range []struct {
		name, statement string
		args            []any
	}{
		{"a save", savedMessage, []any{"open"}},
		{"a change of an index's option", `alter index ` + compactedIndex + ` set (compaction = 'manual')`, nil},
	} {
		t.Run(open.name, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			runNotesMigration(t, s, "down")
			begin := func() pgx.Tx {
				t.Helper()
				tx, err := s.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { tx.Rollback(context.Background()) })
				return tx
			}
			other, migrating := begin(), begin()
			if _, err := other.Exec(t.Context(), open.statement, open.args...); err != nil {
				t.Fatal(err)
			}
			if _, err := migrating.Exec(t.Context(), "set local lock_timeout = 0; set local statement_timeout = '20s'"); err != nil {
				t.Fatal(err)
			}
			_, err := migrating.Exec(t.Context(), notesMigration(t, "up"))
			var refused *pgconn.PgError
			if !errors.As(err, &refused) || refused.Code != pgerrcode.LockNotAvailable {
				t.Errorf("behind %s that is open the migration ends with %v, want it given up at a limit of its own (%s)", open.name, err, pgerrcode.LockNotAvailable)
			}
		})
	}
}

// The migration of the notes, on an index that owes a join: a write-out ends with that join unless
// the index's option compaction forbids it, and saves would wait for the join until the migration
// commits. So the migration writes the index out, joins nothing and leaves the option as it was.
//
// Negative control: without the change of the option the migration joins in the first two rows.
func TestTheMigrationOfTheNotesJoinsNoSegments(t *testing.T) {
	t.Parallel()
	for _, option := range []string{"", "compaction=inline", "compaction=manual"} {
		t.Run("option "+option, func(t *testing.T) {
			t.Parallel()
			s := openTestStore(t)
			runNotesMigration(t, s, "down")
			oweAJoin(t, s, 0)
			if option != "" {
				seedSearchItemsExec(t, s, option, `alter index `+compactedIndex+` set (`+option+`)`)
			}
			seedSearchItemsExec(t, s, "a message in the index's memory", savedMessage, "first")
			options := func() (options []string) {
				t.Helper()
				if err := s.Pool.QueryRow(testwait.Context(t), `select reloptions from pg_class where oid = $1::text::regclass`, compactedIndex).Scan(&options); err != nil {
					t.Fatal(err)
				}
				return options
			}
			before, want := options(), compactionLevels(t, s).Levels
			want[0]++
			runNotesMigration(t, s, "up")
			if after := compactionLevels(t, s).Levels; !slices.Equal(after, want) {
				t.Errorf("the migration leaves %s with the segments %v, want %v: one more and none joined", compactedIndex, after, want)
			}
			if after := options(); !slices.Equal(after, before) {
				t.Errorf("the migration leaves %s with the options %q, want %q", compactedIndex, after, before)
			}
		})
	}
}

// The migration of the notes, on a database whose indexes hold a row in their memory: it writes the
// indexes out, so the row needs no note, and each later save gets one. Its down file takes the notes
// away and leaves saves working.
func TestTheMigrationOfTheNotesWritesOutWhatTheIndexesHold(t *testing.T) {
	t.Parallel()
	s := openTestStore(t)
	runNotesMigration(t, s, "down")
	seedSearchItemsExec(t, s, "a message without a note", savedMessage, "first")
	before := compactionLevels(t, s)
	runNotesMigration(t, s, "up")
	if after := compactionLevels(t, s); after.Levels[0] != before.Levels[0]+1 {
		t.Errorf("the migration moved the segments of %s from %v to %v, want one more", compactedIndex, before.Levels, after.Levels)
	}
	requireNotes(t, s, "after the migration")
	seedSearchItemsExec(t, s, "a later message", savedMessage, "second")
	seedSearchItemsExec(t, s, "a changed message", `update search_items set text = 'changed' where id = 'first'`)
	requireNotes(t, s, "after a save and a change", "first", "second")
}
