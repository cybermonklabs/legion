package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

const windowsOfThreeReads = 2*meaningVectorOwnerComparePage + 1

func claimedRepair(t *testing.T, ctx context.Context, db *Store) *meaningVectorOwnerRepair {
	t.Helper()
	repair, err := claimMeaningVectorOwnerRepair(ctx, db.Pool, nil)
	if err != nil || repair == nil {
		t.Fatalf("claim the oldest repair: %v, %v", repair, err)
	}
	return repair
}

func foundRepair(t *testing.T, ctx context.Context, db *Store) *meaningVectorOwnerRepair {
	t.Helper()
	repair := claimedRepair(t, ctx, db)
	if done, err := repair.find(ctx, db.Pool, time.Now().Add(time.Minute)); err != nil || done || len(repair.stale)+len(repair.differ) == 0 {
		t.Fatalf("find what to repair: done = %t, %v, %d stale and %d different", done, err, len(repair.stale), len(repair.differ))
	}
	return repair
}

func finishTurn(t *testing.T, ctx context.Context, db *Store, repair *meaningVectorOwnerRepair) {
	t.Helper()
	repairs := meaningVectorOwnerRepairs{pool: db.Pool, hold: time.Minute, turn: time.Minute}
	if done, err := repairs.takeTurn(ctx, repair, time.Now().Add(time.Minute)); err != nil || !done {
		t.Fatalf("the turn ends with done = %t, %v; want it done", done, err)
	}
}

func slowOwner(t *testing.T, ctx context.Context, db *Store, owner string, reads int) {
	t.Helper()
	execFixture(t, ctx, db, "make the first reads of an owner slow", `create sequence public.slow_reads;
		alter function public.meaning_vectors_owner(text, text) rename to meaning_vectors_owner_at_once;
		create function public.meaning_vectors_owner(p_kind text, p_id text) returns table (owner_id text, project_key text, author_kind text) language plpgsql as $$ begin
			if p_id = '`+owner+`' and nextval('public.slow_reads') <= `+strconv.Itoa(reads)+` then
				perform pg_sleep(1.2);
			end if;
			return query select * from public.meaning_vectors_owner_at_once(p_kind, p_id);
		end $$`)
}

func TestAnOwnerOfManyWindowsIsDoneInOneTurn(t *testing.T) {
	t.Parallel()
	for name, wrong := range map[string]string{
		"with nothing to repair":                         "none",
		"with the copy of its last window alone missing": repairedDocument + "#b" + strconv.Itoa(windowsOfThreeReads),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedOwnerToRepair(t, ctx, db, repairedDocument, windowsOfThreeReads)
			execFixture(t, ctx, db, "make every copy right but one", `with missing as (delete from meaning_vectors where id = $2)
				update meaning_vectors set model = 'second' where owner_id = $1 and id <> $2`, repairedDocument, wrong)
			seedOwnerToRepair(t, ctx, db, documentBehind, 1)
			repairs := meaningVectorOwnerRepairs{pool: db.Pool, hold: time.Nanosecond, turn: time.Nanosecond}
			if done, err := repairs.takeTurn(ctx, claimedRepair(t, ctx, db), time.Now().Add(time.Minute)); err != nil || !done {
				t.Errorf("the first turn of the owner of %d windows ends with done = %t, %v; want it done", windowsOfThreeReads, done, err)
			}
			if copies := copiesOf(t, db, repairedDocument, "second"); copies != windowsOfThreeReads {
				t.Errorf("after its first turn the owner has %d right copies, want %d", copies, windowsOfThreeReads)
			}
			repairRun(t, db, 1, 1)
			if copies := copiesOf(t, db, documentBehind, "second"); copies != 1 {
				t.Errorf("the next turn repaired %d copies of the owner behind, want 1", copies)
			}
		})
	}
}

func TestTheTurnOfAnOwnerBeginsAfterItsRead(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 5)
	slowOwner(t, ctx, db, repairedDocument, 1)
	repairs := meaningVectorOwnerRepairs{pool: db.Pool, hold: time.Nanosecond, turn: time.Second}
	if done, err := repairs.takeTurn(ctx, claimedRepair(t, ctx, db), time.Now().Add(time.Minute)); err != nil || !done {
		t.Errorf("the turn after a read that takes longer than a turn ends with done = %t, %v and %d of 5 copies repaired; want it done", done, err, copiesOf(t, db, repairedDocument, "second"))
	}
}

func TestAnOwnerUnderAnOpenWriteIsNotRead(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, windowsOfThreeReads)
	seedOwnerToRepair(t, ctx, db, documentBehind, 1)
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, writer, `update embeddings set model = 'third' where id = '`+repairedDocument+`#b01'`)
	slowOwner(t, ctx, db, repairedDocument, 1)
	repairRun(t, db, 1, 1)
	if copies := copiesOf(t, db, documentBehind, "second"); copies != 1 {
		t.Errorf("the pass repaired %d copies of the owner behind the one under a write, want 1", copies)
	}
	if reads := repairCount(t, db, `select case when is_called then last_value else 0 end from slow_reads`); reads != 0 {
		t.Errorf("the pass read the owner under a write %d times, want it to try the key first", reads)
	}
	if queued := queuedOwners(t, ctx, db); !slices.Equal(queued, []string{repairedDocument}) {
		t.Errorf("after the pass the queue is %q, want the owner under a write", queued)
	}
}

func TestAReadThatThePassCutsOff(t *testing.T) {
	t.Parallel()
	const documentLast = "33333333-3333-4333-8333-333333333333"
	for _, next := range []struct {
		name          string
		slow, limit   int
		pass          time.Duration
		repaired, err int
		queued        []string
	}{
		{"is the first of the next pass", 1, 1, time.Minute, 1, 0, []string{documentLast}},
		{"goes last when it was the first already", 2, 10, time.Second, 0, 1, []string{documentLast, documentBehind}},
	} {
		t.Run(next.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			for _, document := range []string{repairedDocument, documentBehind, documentLast} {
				seedOwnerToRepair(t, ctx, db, document, 1)
			}
			slowOwner(t, ctx, db, documentBehind, next.slow)
			repaired, err := meaningVectorOwnerRepairs{pool: db.Pool, hold: time.Minute, turn: time.Minute, pass: time.Second}.run(ctx, 10)
			if queued := queuedOwners(t, ctx, db); repaired != 1 || err != nil || !slices.Equal(queued, []string{documentBehind, documentLast}) {
				t.Fatalf("the pass that ends in the second owner's read repaired %d owners, %v, and left %q; want 1 and the second owner in its place", repaired, err, queued)
			}
			repaired, err = meaningVectorOwnerRepairs{pool: db.Pool, hold: time.Minute, turn: time.Minute, pass: next.pass}.run(ctx, next.limit)
			named := 0
			if err != nil {
				named = strings.Count(err.Error(), documentBehind)
			}
			if queued := queuedOwners(t, ctx, db); repaired != next.repaired || named != next.err || !slices.Equal(queued, next.queued) {
				t.Errorf("the next pass repaired %d owners, %v, and left %q; want %d, %d errors that name the owner, and %q", repaired, err, queued, next.repaired, next.err, next.queued)
			}
		})
	}
}

func TestARepairEndsEveryEntryThatItsReadCovers(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	queue := func(entries int, seen string) {
		t.Helper()
		execFixture(t, ctx, db, "queue the owner", `insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at) select 'document_block', $1, `+seen+` from generate_series(1, $2::int)`, repairedDocument, entries)
	}
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	queue(MeaningVectorOwnerRepairBatch-1, "clock_timestamp()")
	queue(1, "null")
	repair := claimedRepair(t, ctx, db)
	queue(1, "clock_timestamp()")
	finishTurn(t, ctx, db, repair)
	if left := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); left != 2 {
		t.Errorf("after the repair %d entries of the owner are left, want the one that no pass had seen and the one queued after the claim", left)
	}
}

func TestASourceRestoredAfterTheReadKeepsItsCopy(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{false, true} {
		t.Run(map[bool]string{false: "committed before the batch", true: "open during the batch"}[open], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
			withoutTriggers(t, ctx, db, `delete from embeddings where split_part(id, '#', 1) = '`+repairedDocument+`'`)
			repair := foundRepair(t, ctx, db)
			writer, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := writer.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
				values ('document_block', $1, 'test', 'v1', array_fill(0.01::real, array[1536])::vector, 'first', now())`, repairedDocument+"#b01"); err != nil {
				t.Fatal(err)
			}
			if open {
				ended := make(chan error, 1)
				go func() {
					_, err := repair.batch(ctx, db.Pool, time.Minute)
					ended <- err
				}()
				testwait.Until(t, "the batch to end or to wait for the writer", func() (int, bool) {
					waiting := repairCount(t, db, `select count(*) from pg_stat_activity where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, int(writer.Conn().PgConn().PID()))
					return waiting, waiting != 0 || len(ended) != 0
				})
				if err := writer.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "the batch beside the writer", ended); !errors.Is(err, errMeaningVectorOwnerBusy) {
					t.Errorf("the batch beside the writer answers %v, want that the owner is busy", err)
				}
			} else if err := writer.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			finishTurn(t, ctx, db, repair)
			if copies := copiesOf(t, db, repairedDocument, "first"); copies != 1 {
				t.Errorf("after the repair the restored source has %d copies, want 1", copies)
			}
		})
	}
}

func TestAMoveAfterTheReadLeavesEachCopyInItsProject(t *testing.T) {
	t.Parallel()
	for _, back := range []bool{false, true} {
		t.Run(map[bool]string{false: "away from the copies", true: "to a copy that was wrong"}[back], func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			execFixture(t, ctx, db, "create the other project", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@example.test')`)
			seedOwnerToRepair(t, ctx, db, repairedDocument, 3)
			if back {
				execFixture(t, ctx, db, "let the copies stand in the other project", `with gone as (delete from meaning_vectors where owner_id = $1 returning *)
					insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding) select 'MVTO', kind, id, owner_id, author_kind, 'second', embedding from gone`, repairedDocument)
			}
			repair := foundRepair(t, ctx, db)
			execFixture(t, ctx, db, "move the document", `update artifacts set project_key = 'MVTO' where id = $1::uuid`, repairedDocument)
			finishTurn(t, ctx, db, repair)
			copies := func(project string) int {
				return repairCount(t, db, `select count(*) from meaning_vectors where project_key = $1 and owner_id = $2 and model = 'second'`, project, repairedDocument)
			}
			if moved := copies("MVTO"); moved != 3 {
				t.Errorf("after the turn %d right copies stand in the new project, want 3", moved)
			}
			finishRepairs(t, ctx, db)
			if moved, left := copies("MVTO"), repairCount(t, db, `select count(*) from meaning_vectors where project_key = 'LABL' and owner_id = $1`, repairedDocument); moved != 3 || left != 0 {
				t.Errorf("once the queue is empty %d right copies stand in the new project and %d in the old one, want 3 and none", moved, left)
			}
		})
	}
}

func TestACopyThatAWriterMadeRightAfterTheReadIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	repair := foundRepair(t, ctx, db)
	execFixture(t, ctx, db, "write the source", `update embeddings set model = 'third' where split_part(id, '#', 1) = $1`, repairedDocument)
	written := func() string {
		t.Helper()
		var row string
		if err := db.Pool.QueryRow(ctx, `select model || ' ' || ctid || ' ' || xmin from meaning_vectors where owner_id = $1`, repairedDocument).Scan(&row); err != nil {
			t.Fatal(err)
		}
		return row
	}
	before := written()
	finishTurn(t, ctx, db, repair)
	if after := written(); after != before || !strings.HasPrefix(after, "third ") {
		t.Errorf("after the repair the copy is %s, want it as the writer left it: %s", after, before)
	}
}
