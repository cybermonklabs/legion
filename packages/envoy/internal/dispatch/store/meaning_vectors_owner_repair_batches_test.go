package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	repairedDocument = "11111111-1111-4111-8111-111111111111"
	documentBehind   = "22222222-2222-4222-8222-222222222222"
)

func seedOwnerToRepair(t *testing.T, ctx context.Context, db *Store, document string, windows int) {
	t.Helper()
	execFixture(t, ctx, db, "seed a document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::text::uuid, 'LABL', 'doc-' || left($1::text, 1), 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document)
	execFixture(t, ctx, db, "seed its windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'document_block', $1 || '#b' || lpad(n::text, greatest(2, length(n::text)), '0'), 'test', 'v1', 'v1', array_fill(0.01::real, array[1536])::vector, 'first', now() from generate_series(1, $2::int) n`, document, windows)
	withoutTriggers(t, ctx, db, `update embeddings set model = 'second' where split_part(id, '#', 1) = '`+document+`'`)
	execFixture(t, ctx, db, "queue its repair alone", `with gone as (delete from meaning_vectors_owner_repairs where owner_id = $1)
		insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at) values ('document_block', $1, clock_timestamp())`, document)
}

func withoutTriggers(t *testing.T, ctx context.Context, db *Store, statement string) {
	t.Helper()
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, statement)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func slowCopies(t *testing.T, ctx context.Context, db *Store, seconds, before string) {
	t.Helper()
	execFixture(t, ctx, db, "make each copy of the document slow", `create function public.slow_copy() returns trigger language plpgsql as $$ begin
			`+before+`
			perform pg_sleep(`+seconds+`);
			return new;
		end $$;
		create trigger slow_copy before insert on public.meaning_vectors for each row when (new.owner_id = '`+repairedDocument+`') execute function public.slow_copy()`)
}

func copiesOf(t *testing.T, db *Store, document, model string) int {
	t.Helper()
	return repairCount(t, db, `select count(*) from meaning_vectors where owner_id = $1 and model = $2`, document, model)
}

func finishRepairs(t *testing.T, ctx context.Context, db *Store) {
	t.Helper()
	testwait.Until(t, "every queued repair to end", func() (int, bool) {
		if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 10); err != nil {
			t.Fatal(err)
		}
		left := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`)
		return left, left == 0
	})
}

func TestARepairThatTakesLongHoldsUpNoOtherOwner(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 20)
	seedOwnerToRepair(t, ctx, db, documentBehind, 1)
	slowCopies(t, ctx, db, "0.3", "")
	if _, err := RepairMeaningVectorOwners(ctx, db.Pool, 10); err != nil {
		t.Errorf("the pass that meets an owner with more than 5 s of work: %v", err)
	}
	if copies := copiesOf(t, db, documentBehind, "second"); copies != 1 {
		t.Fatalf("the pass repaired %d copies of the owner behind the long one, want 1", copies)
	}
	finishRepairs(t, ctx, db)
	if copies := copiesOf(t, db, repairedDocument, "second"); copies != 20 {
		t.Errorf("in the end %d copies of the long owner are repaired, want 20", copies)
	}
}

func TestAnErrorOfOneOwnerIsToldAndHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct{ name, seconds, before string }{
		{"a statement at its limit", "6", ""},
		{"a vector that cannot be copied", "0", "raise exception 'this vector cannot be copied';"},
	} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
			seedOwnerToRepair(t, ctx, db, documentBehind, 1)
			slowCopies(t, ctx, db, refusal.seconds, refusal.before)
			var began time.Time
			if err := db.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&began); err != nil {
				t.Fatal(err)
			}
			repaired, err := RepairMeaningVectorOwners(ctx, db.Pool, 10)
			if err == nil || strings.Count(err.Error(), repairedDocument) != 1 {
				t.Errorf("the pass answers %v, want one error that names the owner", err)
			}
			if copies := copiesOf(t, db, documentBehind, "second"); repaired != 1 || copies != 1 {
				t.Errorf("the pass repaired %d owners and %d copies of the one behind, want 1 and 1", repaired, copies)
			}
			if queued := queuedOwners(t, ctx, db); !slices.Equal(queued, []string{repairedDocument}) {
				t.Errorf("after the pass the queue is %q, want the owner that is not repaired", queued)
			}
			var renewed bool
			if err := db.Pool.QueryRow(ctx, `select queued_at > $1 and seen_at > $1 from meaning_vectors_owner_repairs`, began).Scan(&renewed); err != nil || !renewed {
				t.Errorf("the entry stands at the end of the queue = %t (%v), want true", renewed, err)
			}
		})
	}
}

func TestAWriteWaitsForOneBatchOfItsOwnersRepair(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 12)
	slowCopies(t, ctx, db, "0.3", "")
	ended := make(chan error, 1)
	repaired := 0
	go func() {
		var err error
		repaired, err = RepairMeaningVectorOwners(ctx, db.Pool, 10)
		ended <- err
	}()
	testwait.Until(t, "the repair to write a copy", func() (int, bool) {
		writing := repairCount(t, db, `select count(*) from pg_stat_activity where datname = current_database() and wait_event = 'PgSleep'`)
		return writing, writing != 0
	})
	execFixture(t, ctx, db, "write the vector of the last window", `update embeddings set model = 'third' where id = $1`, repairedDocument+"#b12")
	if copies := copiesOf(t, db, repairedDocument, "second"); copies >= 11 {
		t.Errorf("the write ended when %d of 11 other copies were repaired, want it to wait for a part of the repair alone", copies)
	}
	if err := testwait.Receive(t, "the pass beside the write", ended); err != nil {
		t.Fatal(err)
	}
	if repaired != 1 {
		t.Errorf("the pass repaired %d owners, want it to go on after the write", repaired)
	}
	finishRepairs(t, ctx, db)
	if second, third := copiesOf(t, db, repairedDocument, "second"), copiesOf(t, db, repairedDocument, "third"); second != 11 || third != 1 {
		t.Errorf("in the end %d copies are repaired and %d hold the newer vector, want 11 and 1", second, third)
	}
}

func TestAnInterruptedRepairGoesOnAndDropsNoLaterEntry(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 10)
	slowCopies(t, ctx, db, "0.3", "")
	interrupted, interrupt := context.WithCancel(ctx)
	defer interrupt()
	ended := make(chan error, 1)
	go func() {
		_, err := RepairMeaningVectorOwners(interrupted, db.Pool, 10)
		ended <- err
	}()
	testwait.Until(t, "the repair to have written a copy", func() (int, bool) {
		copies := copiesOf(t, db, repairedDocument, "second")
		return copies, copies != 0
	})
	interrupt()
	if err := testwait.Receive(t, "the interrupted pass", ended); err == nil {
		t.Error("control: the pass ended before it was interrupted")
	}
	if copies := copiesOf(t, db, repairedDocument, "second"); copies == 0 || copies == 10 {
		t.Errorf("the interrupted repair left %d of 10 copies repaired, want a part", copies)
	}
	repair := claimedRepair(t, ctx, db)
	execFixture(t, ctx, db, "queue the owner again", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('document_block', $1)`, repairedDocument)
	finishTurn(t, ctx, db, repair)
	if left := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs`); left != 1 {
		t.Errorf("once the owner is repaired %d entries are queued, want the one that was queued meanwhile", left)
	}
	repairRun(t, db, 10, 1)
	if copies := copiesOf(t, db, repairedDocument, "second"); copies != 10 {
		t.Errorf("in the end %d copies are repaired, want 10", copies)
	}
}

func TestAMoveOfTheOwnerDuringItsRepairLeavesNoCopyBehind(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	const holdKey = "7815264099344"
	execFixture(t, ctx, db, "create the other project", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@example.test')`)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 5)
	slowCopies(t, ctx, db, "0.2", `if new.id like '%#b03' then
				perform set_config('lock_timeout', '0', true);
				perform pg_advisory_xact_lock(`+holdKey+`);
			end if;`)
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, holder, `select pg_advisory_xact_lock(`+holdKey+`)`)
	ended := make(chan error, 1)
	go func() {
		_, err := RepairMeaningVectorOwners(ctx, db.Pool, 10)
		ended <- err
	}()
	testwait.Until(t, "the repair to have read the third source and to stand in its write", func() (int, bool) {
		waiting := repairCount(t, db, `select count(*) from pg_stat_activity where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, int(holder.Conn().PgConn().PID()))
		return waiting, waiting != 0
	})
	execFixture(t, ctx, db, "move the document", `update artifacts set project_key = 'MVTO' where id = $1::uuid`, repairedDocument)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the pass beside the move", ended); err != nil {
		t.Fatal(err)
	}
	finishRepairs(t, ctx, db)
	if moved, left := repairCount(t, db, `select count(*) from meaning_vectors where project_key = 'MVTO' and model = 'second'`), repairCount(t, db, `select count(*) from meaning_vectors where project_key = 'LABL' and kind = 'document_block'`); moved != 5 || left != 0 {
		t.Errorf("in the end %d copies stand in the new project and %d in the old one, want 5 and none", moved, left)
	}
}

func TestARepairLeavesTheOwnerOfAnOpenWriteForALaterPass(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	for _, document := range []string{repairedDocument, documentBehind} {
		seedOwnerToRepair(t, ctx, db, document, 1)
		withoutTriggers(t, ctx, db, `delete from embeddings where split_part(id, '#', 1) = '`+document+`'`)
	}
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := writer.Exec(ctx, `insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
		values ('document_block', $1, 'test', 'v1', array_fill(0.01::real, array[1536])::vector, 'first', now())`, repairedDocument+"#b01"); err != nil {
		t.Fatal(err)
	}
	type result struct {
		repaired int
		err      error
	}
	ended := make(chan result, 1)
	go func() {
		repaired, err := RepairMeaningVectorOwners(ctx, db.Pool, 10)
		ended <- result{repaired, err}
	}()
	if waiting := testwait.Until(t, "the repairs to end or to wait for the writer", func() (int, bool) {
		if len(ended) != 0 {
			return 0, true
		}
		waiting := repairCount(t, db, `select count(*) from pg_stat_activity where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, int(writer.Conn().PgConn().PID()))
		return waiting, waiting != 0
	}); waiting != 0 {
		t.Error("the repair of an owner under a write waits for the writer, want it to leave the owner alone")
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	r := testwait.Receive(t, "the repairs beside the writer", ended)
	if r.err != nil {
		t.Fatal(r.err)
	}
	if left := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where owner_id = $1`, repairedDocument); r.repaired != 1 || left != 1 {
		t.Errorf("beside the write the pass repaired %d owners and left %d entries of its owner, want the other owner alone repaired", r.repaired, left)
	}
	finishRepairs(t, ctx, db)
	if kept, gone := copiesOf(t, db, repairedDocument, "first"), copiesOf(t, db, documentBehind, "first"); kept != 1 || gone != 0 {
		t.Errorf("in the end the restored source has %d copies and the deleted one %d, want 1 and none", kept, gone)
	}
}

func queuedOwners(t *testing.T, ctx context.Context, db *Store) []string {
	t.Helper()
	rows, err := db.Pool.Query(ctx, `select owner_id from meaning_vectors_owner_repairs order by seen_at, id`)
	if err != nil {
		t.Fatal(err)
	}
	owners, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return slices.Clone(owners)
}

func TestARepairDeletesTheCopiesOfItsOwnOwnerAlone(t *testing.T) {
	t.Parallel()
	const item = "11111111-1111-4111-8111-111111111111"
	for _, owner := range []struct{ kind, name, mistake, make, remove string }{
		{"document_block", item, "document/" + item, `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, `delete from artifacts where id = $1::uuid`},
		{"comment_block", "comment/" + item, "comment/" + item + "/x", `insert into comments (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Comment')`, `delete from comments where id = $1::uuid`},
		{"message_block", "message/" + item, "message/" + item + "/x", `insert into messages (id, issue_key, author, body) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Message')`, `delete from messages where id = $1::uuid`},
		{"ask_part", "ask/" + item, "ask/" + item + "/x", `insert into asks (id, issue_key, author, question) values ($1::uuid, 'LABL-1', '{"kind":"user","id":"alice"}', 'Question?')`, `delete from asks where id = $1::uuid`},
	} {
		t.Run(owner.kind, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			source := func(id string) {
				t.Helper()
				execFixture(t, ctx, db, "write the source "+id, `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
					values ($1, $2, 'test', 'v1', 'v1', array_fill(0.01::real, array[1536])::vector, 'first', now())`, owner.kind, id)
			}
			requireCopies := func(when string, want int) {
				t.Helper()
				if copies := repairCount(t, db, `select count(*) from meaning_vectors where kind = $1 and split_part(id, '#', 1) = $2`, owner.kind, owner.name); copies != want {
					t.Errorf("%s the owner has %d copies, want %d", when, copies, want)
				}
			}
			execFixture(t, ctx, db, "make the owner", owner.make, item)
			for _, window := range []string{"#b1", "#b2", "#b3"} {
				source(owner.name + window)
			}
			finishRepairs(t, ctx, db)
			source(owner.mistake + "#bad")
			if queued := queuedOwners(t, ctx, db); !slices.Equal(queued, []string{owner.mistake}) {
				t.Fatalf("the source with a mistake in its id queued %q, want %q", queued, owner.mistake)
			}
			finishRepairs(t, ctx, db)
			requireCopies("after the repair of an owner that does not exist", 3)
			execFixture(t, ctx, db, "remove the owner", owner.remove, item)
			finishRepairs(t, ctx, db)
			requireCopies("after its removal and the repair", 0)
		})
	}
}

func TestMeaningVectorRepairOfAnOwnerThatNamesNoItemDeletesNoCopy(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	finishRepairs(t, ctx, db)
	withoutTriggers(t, ctx, db, `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select v.project_key, k.kind, k.noun || '/' || v.owner_id || '#b1', v.owner_id, v.author_kind, v.model, v.embedding
		from meaning_vectors v cross join (values ('comment_block', 'comment'), ('message_block', 'message'), ('ask_part', 'ask')) k (kind, noun)
		where v.kind = 'document_block'`)
	for _, owner := range []struct{ kind, queued string }{
		{"document_block", "document/" + repairedDocument},
		{"document_block", repairedDocument + "/x"},
		{"comment_block", repairedDocument},
		{"comment_block", "document/" + repairedDocument},
		{"comment_block", "comment/" + repairedDocument + "/x"},
		{"message_block", repairedDocument},
		{"message_block", "comment/" + repairedDocument},
		{"message_block", "message/" + repairedDocument + "/x"},
		{"ask_part", repairedDocument},
		{"ask_part", "comment/" + repairedDocument},
		{"ask_part", "ask/" + repairedDocument + "/x"},
	} {
		execFixture(t, ctx, db, "queue an owner that names no item", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ($1, $2)`, owner.kind, owner.queued)
		finishRepairs(t, ctx, db)
		if n := repairCount(t, db, `select count(*) from meaning_vectors where kind = $1 and owner_id = $2`, owner.kind, repairedDocument); n != 1 {
			t.Fatalf("the repair of the %s owner %q left %d copies of %s, want 1", owner.kind, owner.queued, n, repairedDocument)
		}
	}
}

func TestAnOwnerWithManyEntriesHoldsUpNoOther(t *testing.T) {
	t.Parallel()
	const entries = meaningVectorRepairsLookedAt + 1
	for _, owner := range []struct {
		name, seconds, before string
		written               bool
		limit, errors, left   int
	}{
		{"an owner under an open write", "0", "", true, 1, 0, entries},
		{"an owner whose repair fails", "0", "raise exception 'this vector cannot be copied';", false, 2, 1, entries},
		{"an owner that needs more than its turn", "0.6", "", false, 2, 0, entries - meaningVectorRepairsLookedAt},
	} {
		t.Run(owner.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedOwnerToRepair(t, ctx, db, repairedDocument, 3)
			execFixture(t, ctx, db, "queue the owner many times", `insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at)
				select 'document_block', $1, clock_timestamp() from generate_series(2, $2::int)`, repairedDocument, entries)
			seedOwnerToRepair(t, ctx, db, documentBehind, 1)
			slowCopies(t, ctx, db, owner.seconds, owner.before)
			times := func() string {
				var times string
				if err := db.Pool.QueryRow(ctx, `select coalesce(string_agg(id || ' ' || queued_at || ' ' || seen_at, ', ' order by id), '') from meaning_vectors_owner_repairs where owner_id = $1`, repairedDocument).Scan(&times); err != nil {
					t.Fatal(err)
				}
				return times
			}
			before := times()
			if owner.written {
				writer, err := db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
				readerSQL(t, writer, `update embeddings set model = 'third' where id = '`+repairedDocument+`#b01'`)
			}
			_, err := RepairMeaningVectorOwners(ctx, db.Pool, owner.limit)
			told := 0
			if err != nil {
				told = strings.Count(err.Error(), repairedDocument)
			}
			if told != owner.errors {
				t.Errorf("the pass names the owner in %d errors, want %d: %v", told, owner.errors, err)
			}
			if copies := copiesOf(t, db, documentBehind, "second"); copies != 1 {
				t.Errorf("the pass repaired %d copies of the owner behind, want 1", copies)
			}
			if left := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where owner_id = $1`, repairedDocument); left != owner.left {
				t.Errorf("after the pass the owner has %d entries, want %d", left, owner.left)
			}
			if after := times(); owner.written && after != before {
				t.Errorf("the entries of an owner under a write stand at %s, want them where they were, at %s", after, before)
			}
		})
	}
}

func TestACopyWithTheWrongOwnerIsLeftToItsOwn(t *testing.T) {
	t.Parallel()
	for _, kind := range []struct{ name, prefix, wrong, right, make string }{
		{"issue", "", "LABL-1", "MVTO-1", ""},
		{"document_block", "", repairedDocument, documentBehind, `insert into artifacts (id, project_key, slug, name, kind, created_by) values ($1::uuid, split_part($2, '-', 1), 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`},
		{"comment_block", "comment/", repairedDocument, documentBehind, `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}', 'Comment')`},
		{"message_block", "message/", repairedDocument, documentBehind, `insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"user","id":"alice"}', 'Message')`},
		{"ask_part", "ask/", repairedDocument, documentBehind, `insert into asks (id, issue_key, author, question) values ($1::uuid, $2, '{"kind":"user","id":"alice"}', 'Question?')`},
	} {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			window := func(item string) string {
				if kind.name == "issue" {
					return item
				}
				return kind.prefix + item + "#b1"
			}
			execFixture(t, ctx, db, "create the other project", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@example.test')`)
			execFixture(t, ctx, db, "create an issue in it", `insert into issues (key, project_key, number, title, created_by, rank) values ('MVTO-1', 'MVTO', 1, 'Issue', '{"kind":"user","id":"alice"}', 'U')`)
			for item, issue := range map[string]string{kind.wrong: "LABL-1", kind.right: "MVTO-1"} {
				if kind.make != "" {
					execFixture(t, ctx, db, "make the owner "+item, kind.make, item, issue)
				}
				execFixture(t, ctx, db, "write its source", `insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
					values ($1, $2, 'test', 'v1', array_fill(0.01::real, array[1536])::vector, 'first', now())
					on conflict (kind, id) do update set embedding = excluded.embedding, model = excluded.model, embedded_at = excluded.embedded_at`, kind.name, window(item))
			}
			finishRepairs(t, ctx, db)
			requireCopy := func(when, want string) {
				t.Helper()
				var held string
				if err := db.Pool.QueryRow(ctx, `select coalesce(string_agg(concat_ws(' ', project_key, owner_id, author_kind), ', '), 'none') from meaning_vectors where kind = $1 and id = $2`, kind.name, window(kind.right)).Scan(&held); err != nil {
					t.Fatal(err)
				}
				if held != want {
					t.Errorf("%s the copy is %s, want %s", when, held, want)
				}
			}
			requireCopy("at first", "MVTO "+kind.right+" user")
			execFixture(t, ctx, db, "give the copy to the wrong owner", `update meaning_vectors set owner_id = $1, author_kind = 'session' where kind = $2 and id = $3`, kind.wrong, kind.name, window(kind.right))
			for _, owner := range []struct{ item, when, want string }{
				{kind.wrong, "after the repair of the wrong owner", "MVTO " + kind.wrong + " session"},
				{kind.right, "after the repair of its own owner", "MVTO " + kind.right + " user"},
			} {
				execFixture(t, ctx, db, "queue the owner "+owner.item, `insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at) values ($1, $2, clock_timestamp())`, kind.name, kind.prefix+owner.item)
				finishRepairs(t, ctx, db)
				requireCopy(owner.when, owner.want)
			}
		})
	}
}

func TestARepairLeavesACopyThatGoesToAnotherOwnerMeanwhile(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	const holdKey = "7815264099345"
	execFixture(t, ctx, db, "create the other project", `insert into projects (key, name, default_assignee) values ('MVTO', 'Destination', 'alice@example.test')`)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	execFixture(t, ctx, db, "write one copy more than a batch deletes into the wrong project", `insert into meaning_vectors (project_key, kind, id, owner_id, author_kind, model, embedding)
		select 'MVTO', kind, $1 || '#w' || lpad(n::text, 4, '0'), owner_id, author_kind, model, embedding
		from meaning_vectors, generate_series(0, $2::int) n where owner_id = $1 order by n`, repairedDocument, meaningVectorOwnerStaleBatch)
	execFixture(t, ctx, db, "stop the repair before it deletes", `create function public.hold_the_delete() returns trigger language plpgsql as $$ begin
			perform set_config('lock_timeout', '0', true);
			perform pg_advisory_xact_lock(`+holdKey+`);
			return null;
		end $$;
		create trigger hold_the_delete before delete on public.meaning_vectors for each statement execute function public.hold_the_delete();
		create table public.deleted_copies (batch serial, copies bigint);
		create function public.count_the_deleted() returns trigger language plpgsql as $$ begin
			insert into public.deleted_copies (copies) select count(*) from deleted;
			return null;
		end $$;
		create trigger count_the_deleted after delete on public.meaning_vectors referencing old table as deleted for each statement execute function public.count_the_deleted()`)
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, holder, `select pg_advisory_xact_lock(`+holdKey+`)`)
	ended := make(chan error, 1)
	go func() {
		_, err := meaningVectorOwnerRepairs{pool: db.Pool, hold: time.Minute, turn: time.Minute, pass: time.Minute}.run(ctx, 1)
		ended <- err
	}()
	testwait.Until(t, "the repair to stand in its delete, with the copies as they were", func() (int, bool) {
		waiting := repairCount(t, db, `select count(*) from pg_stat_activity where datname = current_database() and $1 = any(pg_blocking_pids(pid))`, int(holder.Conn().PgConn().PID()))
		return waiting, waiting != 0
	})
	execFixture(t, ctx, db, "give the first copy to another owner", `update meaning_vectors set owner_id = $1 where project_key = 'MVTO' and id = $2 || '#w0000'`, documentBehind, repairedDocument)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the repair", ended); err != nil {
		t.Fatal(err)
	}
	if deleted := repairCount(t, db, `select copies from deleted_copies where batch = 1`); deleted != meaningVectorOwnerStaleBatch-1 {
		t.Fatalf("the first batch deleted %d copies, want all %d that it chose but the one that changed its owner", deleted, meaningVectorOwnerStaleBatch)
	}
	if left := repairCount(t, db, `select count(*) from meaning_vectors where project_key = 'MVTO' and owner_id = $1`, repairedDocument); left != 0 {
		t.Errorf("the repair ended with %d copies of its owner left in the wrong project, want 0", left)
	}
	if left := repairCount(t, db, `select count(*) from meaning_vectors where project_key = 'MVTO' and owner_id = $1`, documentBehind); left != 1 {
		t.Errorf("the repair left %d copies that another transaction had given to another owner, want 1", left)
	}
}
