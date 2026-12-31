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

func takeStepLease(t *testing.T, tx pgx.Tx) (took bool) {
	t.Helper()
	took, err := duty.TryTransactionLease(testwait.Context(t), tx, searchIndexCompactionLease)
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
