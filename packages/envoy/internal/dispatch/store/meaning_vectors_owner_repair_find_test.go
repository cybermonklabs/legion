package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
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

func beforeEachReadOf(t *testing.T, ctx context.Context, db *Store, owners map[string]string) {
	t.Helper()
	var do strings.Builder
	for owner, statements := range owners {
		do.WriteString("if p_id = '" + owner + "' then " + statements + " end if; ")
	}
	execFixture(t, ctx, db, "do something before the repair reads an owner", `create sequence public.owner_reads;
		alter function public.meaning_vectors_owner(text, text) rename to meaning_vectors_owner_at_once;
		create function public.meaning_vectors_owner(p_kind text, p_id text) returns table (owner_id text, project_key text, author_kind text) language plpgsql as $$ begin
			`+do.String()+`
			return query select * from public.meaning_vectors_owner_at_once(p_kind, p_id);
		end $$`)
}

const slowFirstRead = `if nextval('public.owner_reads') = 1 then perform pg_sleep(1.1); end if;`

func seedOtherDocuments(t *testing.T, ctx context.Context, db *Store, windows int) {
	t.Helper()
	execFixture(t, ctx, db, "leave both tables without statistics", `alter table embeddings set (autovacuum_enabled = off); alter table meaning_vectors_default set (autovacuum_enabled = off)`)
	execFixture(t, ctx, db, "make many sources quick to write", `drop index embeddings_cosine, embeddings_cosine_issue, embeddings_cosine_ask_part, embeddings_cosine_message_block`)
	of := `md5((n / 20)::text)::uuid || '#b' || n from generate_series(1, ` + strconv.Itoa(windows) + `) n`
	withoutTriggers(t, ctx, db, `insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
		select 'document_block', id, 'test', 'v1', array_fill(0.01::real, array[1536])::vector, 'first', now() from (select `+of+`) other(id)`)
	withoutTriggers(t, ctx, db, `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'LABL', 'document_block', id, split_part(id, '#', 1), 'user', 'first', array_fill(0.01::real, array[1536])::halfvec(1536) from (select `+of+`) other(id)`)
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
			seedOtherDocuments(t, ctx, db, 1000)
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

func TestTheReadOfAnOwnerReadsNoOtherOwner(t *testing.T) {
	t.Parallel()
	const others, versionsOfItsWindows = 2000, 2 * windowsOfThreeReads
	for _, plan := range []string{"force_custom_plan", "force_generic_plan"} {
		for _, analyzed := range []bool{false, true} {
			t.Run(plan+map[bool]string{false: " without statistics", true: " with statistics"}[analyzed], func(t *testing.T) {
				t.Parallel()
				db := openLabelTestStore(t)
				ctx := testwait.Context(t)
				seedOtherDocuments(t, ctx, db, others)
				seedOwnerToRepair(t, ctx, db, repairedDocument, windowsOfThreeReads)
				if analyzed {
					execFixture(t, ctx, db, "analyze the sources", `analyze embeddings`)
					execFixture(t, ctx, db, "analyze the copies", `analyze meaning_vectors`)
				}
				config := db.Pool.Config()
				config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
				config.ConnConfig.RuntimeParams["plan_cache_mode"] = plan
				pool, err := pgxpool.NewWithConfig(ctx, config)
				if err != nil {
					t.Fatal(err)
				}
				defer pool.Close()
				one := NewPool(pool)
				reads := func() map[string]int {
					t.Helper()
					if _, err := one.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
						t.Fatal(err)
					}
					rows, err := db.Pool.Query(ctx, `select relname || ' one after the other', seq_tup_read from pg_stat_user_tables where relname in ('embeddings', 'meaning_vectors_default')
						union all select indexrelname, idx_tup_read from pg_stat_user_indexes where relname in ('embeddings', 'meaning_vectors_default')`)
					if err != nil {
						t.Fatal(err)
					}
					found := map[string]int{}
					var name string
					var read int
					if _, err := pgx.ForEachRow(rows, []any{&name, &read}, func() error { found[name] = read; return nil }); err != nil {
						t.Fatal(err)
					}
					return found
				}
				repair := claimedRepair(t, ctx, db)
				before := reads()
				if _, err := repair.find(ctx, one, time.Now().Add(time.Minute)); err != nil || len(repair.differ) != windowsOfThreeReads {
					t.Fatalf("the read found %d different copies, %v; want %d", len(repair.differ), err, windowsOfThreeReads)
				}
				for name, read := range reads() {
					if read -= before[name]; read > versionsOfItsWindows || read != 0 && strings.HasSuffix(name, "one after the other") {
						t.Errorf("the read of an owner of %d windows in two versions read %d rows of %s, want no other owner's", windowsOfThreeReads, read, name)
					}
				}
			})
		}
	}
}

func TestTheTurnOfAnOwnerBeginsAfterItsRead(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 5)
	beforeEachReadOf(t, ctx, db, map[string]string{repairedDocument: slowFirstRead})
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
	beforeEachReadOf(t, ctx, db, map[string]string{repairedDocument: slowFirstRead})
	repairRun(t, db, 1, 1)
	if copies := copiesOf(t, db, documentBehind, "second"); copies != 1 {
		t.Errorf("the pass repaired %d copies of the owner behind the one under a write, want 1", copies)
	}
	if reads := repairCount(t, db, `select case when is_called then last_value else 0 end from owner_reads`); reads != 0 {
		t.Errorf("the pass read the owner under a write %d times, want it to try the key first", reads)
	}
	if queued := queuedOwners(t, ctx, db); !slices.Equal(queued, []string{repairedDocument}) {
		t.Errorf("after the pass the queue is %q, want the owner under a write", queued)
	}
}

func TestAReadThatThePassCutsOff(t *testing.T) {
	t.Parallel()
	const documentLast = "33333333-3333-4333-8333-333333333333"
	const late = `if nextval('public.owner_reads') = 1 then perform pg_sleep(0.6); raise exception 'busy' using errcode = 'lock_not_available'; end if;`
	const slow = `if nextval('public.owner_reads') <= 2 then perform pg_sleep(1.1); end if;`
	for _, read := range []struct {
		name          string
		owners        []string
		before        map[string]string
		named         int
		queued, after []string
	}{
		{"had less than half of it, behind a busy owner", []string{repairedDocument, documentBehind, documentLast}, map[string]string{repairedDocument: late, documentBehind: slow}, 0,
			[]string{repairedDocument, documentBehind, documentLast}, []string{documentLast}},
		{"had more than half of it", []string{documentBehind, documentLast}, map[string]string{documentBehind: slow}, 1, []string{documentLast, documentBehind}, nil},
	} {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			for _, document := range read.owners {
				seedOwnerToRepair(t, ctx, db, document, 1)
			}
			beforeEachReadOf(t, ctx, db, read.before)
			repaired, err := meaningVectorOwnerRepairs{pool: db.Pool, hold: time.Minute, turn: time.Minute, pass: time.Second}.run(ctx, 10)
			named := 0
			if err != nil {
				named = strings.Count(err.Error(), documentBehind)
			}
			if queued := queuedOwners(t, ctx, db); repaired != 0 || named != read.named || !slices.Equal(queued, read.queued) {
				t.Errorf("the pass that ends in the read repaired %d owners, %v, and left %q; want none, %d errors that name the owner, and %q", repaired, err, queued, read.named, read.queued)
			}
			if _, err := (meaningVectorOwnerRepairs{pool: db.Pool, hold: time.Minute, turn: time.Minute, pass: time.Minute}).run(ctx, 2); err != nil {
				t.Fatal(err)
			}
			if queued := queuedOwners(t, ctx, db); !slices.Equal(queued, read.after) || copiesOf(t, db, documentBehind, "second") != 1 {
				t.Errorf("the next pass leaves %q and %d repaired copies of the owner, want %q and 1", queued, copiesOf(t, db, documentBehind, "second"), read.after)
			}
		})
	}
}

func TestTheClaimLooksAtNoMoreThanTheNextEntries(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	execFixture(t, ctx, db, "queue others and then the owner again", `insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at)
		select case when n = $1::int then 'document_block' else 'issue' end, case when n = $1::int then $2 else 'none-' || n end, clock_timestamp() from generate_series(1, $1::int) n order by n`, meaningVectorRepairsLookedAt, repairedDocument)
	if repair := claimedRepair(t, ctx, db); repair.owner != repairedDocument || len(repair.entries) != 1 {
		t.Errorf("the claim takes %d entries of %s, want its oldest one and none behind the %d that a claim looks at", len(repair.entries), repair.owner, meaningVectorRepairsLookedAt)
	}
}

func TestAnOwnerWithNothingToRepairWaitsForNoWriter(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	execFixture(t, ctx, db, "make its copy right", `update meaning_vectors set model = 'second' where owner_id = $1`, repairedDocument)
	repair := claimedRepair(t, ctx, db)
	if done, err := repair.find(ctx, db.Pool, time.Now().Add(time.Minute)); err != nil || done {
		t.Fatalf("the read ends with done = %t, %v", done, err)
	}
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, writer, `update embeddings set model = 'third' where id = '`+repairedDocument+`#b01'`)
	repairs := meaningVectorOwnerRepairs{pool: db.Pool, hold: time.Nanosecond, turn: time.Nanosecond}
	if done, err := repairs.takeTurn(ctx, repair, time.Now().Add(time.Minute)); err != nil || !done {
		t.Errorf("the turn beside a writer that came after the read ends with done = %t, %v; want it done", done, err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if copies, left := copiesOf(t, db, repairedDocument, "third"), len(queuedOwners(t, ctx, db)); copies != 1 || left != 0 {
		t.Errorf("after the writer %d copies are as it wrote them and %d entries are left, want 1 and none", copies, left)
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
				execFixture(t, ctx, db, "make the copies right", `update meaning_vectors set model = 'second' where owner_id = $1`, repairedDocument)
				execFixture(t, ctx, db, "leave copies in the other project too", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
					select 'MVTO', kind, id, owner_id, author_kind, model, embedding from meaning_vectors where owner_id = $1`, repairedDocument)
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
