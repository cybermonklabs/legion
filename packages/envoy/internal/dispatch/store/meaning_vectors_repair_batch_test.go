package store

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorRepairDoesNotRestoreAnOwnerHiddenBetweenBatches(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 3)
	repair, err := claimMeaningVectorOwnerRepair(ctx, db.Pool, nil)
	if err != nil || repair == nil {
		t.Fatalf("claim the document: %v, %v", repair, err)
	}
	if done, err := repair.batch(ctx, db.Pool, 0); err != nil || done {
		t.Fatalf("first batch: done %t, error %v; want part of the owner", done, err)
	}
	if n := copiesOf(t, db, repairedDocument, "second"); n != 1 {
		t.Fatalf("first batch repaired %d copies, want 1", n)
	}
	execFixture(t, ctx, db, "hide the document between batches", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by)
		values ($1::uuid, now(), '{"kind":"user","id":"alice"}')`, repairedDocument)
	if n := repairCount(t, db, `select count(*) from meaning_vectors where owner_id = $1`, repairedDocument); n != 0 {
		t.Fatalf("the hide left %d copies", n)
	}
	if done, err := repair.batch(ctx, db.Pool, time.Second); err != nil || !done {
		t.Fatalf("batch after the hide: done %t, error %v; want finished", done, err)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors where owner_id = $1`, repairedDocument); n != 0 {
		t.Errorf("the repair restored %d hidden copies", n)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where id = $1`, repair.id); n != 0 {
		t.Errorf("the finished hidden owner left %d queue entries", n)
	}
}

func TestTheReleaseBeforesMeaningVectorRepairCopiesTheWholeOwnerAndRespectsHiddenOwners(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"visible", "deleted document", "status-rule comment", "deleted comment"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			db := openLabelTestStore(t)
			ctx := testwait.Context(t)
			seedOwnerToRepair(t, ctx, db, repairedDocument, 2)
			if state == "visible" {
				execFixture(t, ctx, db, "add the other windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
					select 'document_block', $1 || '#extra' || n, 'text', 'h' || n, 'h' || n,
						array_fill(0.01::real, array[1536])::vector, 'first', now()
					from generate_series(3, 250) n`, repairedDocument)
				withoutTriggers(t, ctx, db, `update embeddings set model = 'second' where split_part(id, '#', 1) = '`+repairedDocument+`'`)
			}
			kind, owner, column := "document_block", repairedDocument, repairedDocument
			switch state {
			case "deleted document":
				execFixture(t, ctx, db, "mark the document deleted", `insert into artifact_deletions (artifact_id, deleted_at, deleted_by)
					values ($1::uuid, now(), '{"kind":"user","id":"alice"}')`, repairedDocument)
			case "status-rule comment", "deleted comment":
				comment, _ := commentWithAWindow(t, db, "1")
				kind, owner, column = "comment_block", "comment/"+comment, comment
				if state == "status-rule comment" {
					execFixture(t, ctx, db, "make the comment a status-rule comment", `update comments set author = '{"kind":"system","id":"parent-status-rule"}' where id = $1::uuid`, comment)
				} else {
					execFixture(t, ctx, db, "hide the comment", `update comments set deleted_at = now() where id = $1::uuid`, comment)
				}
			}
			execFixture(t, ctx, db, "repair once as the previous release does", `select public.meaning_vectors_repair_owner($1, $2)`, kind, owner)
			want := 0
			if state == "visible" {
				want = 250
			}
			if n := repairCount(t, db, `select count(*) from meaning_vectors where kind = $1 and owner_id = $2`, kind, column); n != want {
				t.Errorf("the previous release's call left %d copies, want %d", n, want)
			}
			if state == "visible" {
				if copiesOf(t, db, repairedDocument, "second") != 250 {
					t.Error("the previous release's call left windows with the old model")
				}
				withoutTriggers(t, ctx, db, `update meaning_vectors set model = 'first' where owner_id = '`+repairedDocument+`'`)
			}
			execFixture(t, ctx, db, "forget earlier repairs", `delete from meaning_vectors_owner_repairs`)
			execFixture(t, ctx, db, "queue the owner for the current repair", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ($1, $2)`, kind, owner)
			finishRepairs(t, ctx, db)
			if n := repairCount(t, db, `select count(*) from meaning_vectors where kind = $1 and owner_id = $2`, kind, column); n != want {
				t.Errorf("the current repair left %d copies, want %d", n, want)
			}
			if state == "visible" && copiesOf(t, db, repairedDocument, "second") != 250 {
				t.Error("the repair left windows with the old model")
			}
		})
	}
}

func TestMeaningVectorRepairKeepsRepeatQueueAndDerivedColumns(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := context.Background()
	seedOwnerToRepair(t, ctx, db, repairedDocument, 2)
	comment, _ := commentWithAWindow(t, db, "1")
	execFixture(t, ctx, db, "add a repeated comment window", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select kind, 'comment/' || $1 || '#b2', text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at
		from embeddings where kind = 'comment_block' and id = 'comment/' || $1 || '#b1'`, comment)
	execFixture(t, ctx, db, "embed the issue", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'issue', 'h', 'h', array_fill(0.01::real, array[1536])::vector, 'model', now())`)
	withoutTriggers(t, ctx, db, `delete from meaning_vectors where kind in ('document_block', 'comment_block', 'issue')`)
	execFixture(t, ctx, db, "forget earlier repeat work and repair entries", `delete from meaning_vectors_repeat_queue; delete from meaning_vectors_owner_repairs`)
	execFixture(t, ctx, db, "queue both owners and the issue", `insert into meaning_vectors_owner_repairs (kind, owner_id) values
		('document_block', $1), ('comment_block', 'comment/' || $2), ('issue', 'LABL-1')`, repairedDocument, comment)
	finishRepairs(t, ctx, db)
	if n := repairCount(t, db, `select count(distinct owner_id) from meaning_vectors_repeat_queue where owner_id in ($1, $2)`, repairedDocument, comment); n != 2 {
		t.Fatalf("repair queued repeat work for %d owners, want 2", n)
	}
	if _, err := MarkMeaningVectorRepeats(ctx, db.Pool); err != nil {
		t.Fatal(err)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors where owner_id in ($1, $2) and text_repeat`, repairedDocument, comment); n != 2 {
		t.Errorf("after repeat marking %d repaired copies are repeats, want 2", n)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors where text_repeat and
		(id = $1 || '#b02' or id = 'comment/' || $2 || '#b2')`, repairedDocument, comment); n != 2 {
		t.Errorf("%d repaired repeats are the later windows, want 2", n)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors where owner_id in ($1, $2) and
		(case when kind = 'document_block' then
			(comment_bits is null and embedding_prefix is null and
			 document_bits is not distinct from case when not text_repeat then repeat('1', 1024)::bit(1024) end)
		else (document_bits is null and embedding_prefix is null and
			 comment_bits is not distinct from case when not text_repeat then ('1' || repeat('0', 1023))::bit(1024) end) end)`, repairedDocument, comment); n != 4 {
		t.Errorf("%d repaired document/comment copies have correct generated columns, want 4", n)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors where kind = 'issue' and id = 'LABL-1'
		and document_bits is null and comment_bits is null and not text_repeat
		and embedding_prefix = array_fill(0.01::real, array[1024])::halfvec(1024)`); n != 1 {
		t.Errorf("%d repaired issue copies have their prefix and no bit columns, want 1", n)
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

func TestMeaningVectorRepairWithNoRequestedOwnersDoesNoWork(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{0, -1} {
		if repaired, err := RepairMeaningVectorOwners(context.Background(), nil, limit); err != nil || repaired != 0 {
			t.Errorf("limit %d: repaired %d, error %v; want no work", limit, repaired, err)
		}
	}
}

func TestMeaningVectorRepeatMarkingKeepsItsOwnStatementBound(t *testing.T) {
	t.Parallel()
	db := textRepeatFixture(t)
	ctx := testwait.Context(t)
	execFixture(t, ctx, db, "build the graph that makes repeat work due", `create index `+MeaningGraphName("meaning_vectors_p_labl", "document")+
		` on public.meaning_vectors_p_labl using hnsw (document_bits bit_hamming_ops) with (m = 16, ef_construction = 64)`)
	execFixture(t, ctx, db, "leave one owner's repeat work", `delete from meaning_vectors_repeat_queue where owner_id <> $1`, textRepeatDocument)
	execFixture(t, ctx, db, "make marking take longer than a repair statement", `create function public.slow_repeat_mark() returns trigger
		language plpgsql as $$ begin perform pg_sleep(2.1); return null; end $$;
		create trigger slow_repeat_mark before update of text_repeat on meaning_vectors for each statement execute function public.slow_repeat_mark()`)
	if marked, err := MarkMeaningVectorRepeats(ctx, db.Pool); err != nil || marked != 1 {
		t.Fatalf("marked %d owners, error %v; want the marking statement to finish", marked, err)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors_repeat_queue`); n != 0 {
		t.Errorf("marking left %d queue entries", n)
	}
}
