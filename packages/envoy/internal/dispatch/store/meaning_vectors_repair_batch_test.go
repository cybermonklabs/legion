package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

const repairedDocument = "11111111-1111-4111-8111-111111111111"

func seedOwnerToRepair(t *testing.T, ctx context.Context, db *Store, document string, windows int) {
	t.Helper()
	execFixture(t, ctx, db, "seed a document", `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::text::uuid, 'LABL', 'doc-' || left($1::text, 1), 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document)
	execFixture(t, ctx, db, "seed its windows", `insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'document_block', $1 || '#b' || n, 'test', 'v1', 'v1', array_fill(0.01::real, array[1536])::vector, 'first', now() from generate_series(1, $2::int) n`, document, windows)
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
		(id = $1 || '#b2' or id = 'comment/' || $2 || '#b2')`, repairedDocument, comment); n != 2 {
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

func TestMeaningVectorRepairWithNoRequestedOwnersDoesNoWork(t *testing.T) {
	t.Parallel()
	for _, limit := range []int{0, -1} {
		if repaired, err := RepairMeaningVectorOwners(context.Background(), nil, limit); err != nil || repaired != 0 {
			t.Errorf("limit %d: repaired %d, error %v; want no work", limit, repaired, err)
		}
	}
}

func TestMeaningVectorRepairRetriesAHeldOwnerFirstOnEveryPass(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 1)
	execFixture(t, ctx, db, "make the held entry oldest", `update meaning_vectors_owner_repairs set seen_at = clock_timestamp() - interval '1 minute' where owner_id = $1`, repairedDocument)
	var firstID int64
	var firstQueued, firstSeen time.Time
	if err := db.Pool.QueryRow(ctx, `select id, queued_at, seen_at from meaning_vectors_owner_repairs where owner_id = $1`, repairedDocument).Scan(&firstID, &firstQueued, &firstSeen); err != nil {
		t.Fatal(err)
	}
	holder, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	readerSQL(t, holder, `set local application_name = '`+MaintenanceIndexBuildApplication+`'`)
	readerSQL(t, holder, `select pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:document_block/`+repairedDocument+`', 0))`)
	repairRun(t, db, 1, 0)
	for pass := range 3 {
		execFixture(t, ctx, db, "queue an owner behind the held one", `insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at)
			values ('issue', $1, clock_timestamp() - interval '1 microsecond')`, fmt.Sprintf("missing-%d", pass))
		repairRun(t, db, 2, 1)
		var id int64
		var queued, seen time.Time
		if err := db.Pool.QueryRow(ctx, `select id, queued_at, seen_at from meaning_vectors_owner_repairs where owner_id = $1`, repairedDocument).Scan(&id, &queued, &seen); err != nil {
			t.Fatalf("pass %d did not leave the held entry in the queue: %v", pass+1, err)
		}
		if id != firstID || !queued.Equal(firstQueued) || !seen.Equal(firstSeen) || copiesOf(t, db, repairedDocument, "second") != 0 {
			t.Fatalf("pass %d changed or copied the held entry", pass+1)
		}
	}
	execFixture(t, ctx, db, "leave a later owner waiting", `insert into meaning_vectors_owner_repairs (kind, owner_id, seen_at)
		values ('issue', 'missing-later', clock_timestamp() - interval '1 microsecond')`)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	repairRun(t, db, 1, 1)
	if copiesOf(t, db, repairedDocument, "second") != 1 || repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where owner_id = 'missing-later'`) != 1 {
		t.Error("the first pass after the key was free did not repair its owner before the later one")
	}
}

func TestMeaningVectorRepairOfANewlyAttachedOwnerAndMissingCopies(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 5)
	execFixture(t, ctx, db, "create a project for the document", `insert into projects (key, name, default_assignee) values ('ATRP', 'Attached', 'alice')`)
	execFixture(t, ctx, db, "move the document to its project", `update artifacts set project_key = 'ATRP' where id = $1::uuid`, repairedDocument)
	if _, err := db.Pool.Exec(ctx, `select meaning_vectors_repair_owner('document_block', $1)`, repairedDocument); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "forget repairs before the attach", `delete from meaning_vectors_owner_repairs`)
	if n := repairCount(t, db, `select count(*) from meaning_vectors_default where owner_id = $1`, repairedDocument); n != 5 {
		t.Fatalf("the default partition holds %d copies, want 5 before the attach", n)
	}
	if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if n := repairCount(t, db, `select count(*) from meaning_vectors_owner_repairs where owner_id = $1`, repairedDocument); n != 1 {
		t.Fatalf("the attach queued %d entries for its owner, want 1", n)
	}
	repairRun(t, db, 1, 1)
	if n := repairCount(t, db, `select count(*) from meaning_vectors_p_atrp where owner_id = $1 and model = 'second'`, repairedDocument); n != 5 {
		t.Fatalf("the attach's repair left %d right copies, want 5", n)
	}
	readyMeaningFill(t, ctx, db)
	if _, err := db.BuildMeaningVectorIndexes(ctx, GraphBuildBudget{}); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "delete a few copies beside the graph", `delete from meaning_vectors where owner_id = $1 and id in ($1 || '#b2', $1 || '#b4')`, repairedDocument)
	execFixture(t, ctx, db, "queue the missing copies", `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('document_block', $1)`, repairedDocument)
	finishRepairs(t, ctx, db)
	if n := repairCount(t, db, `select count(*) from meaning_vectors_p_atrp where owner_id = $1 and model = 'second'`, repairedDocument); n != 5 {
		t.Errorf("the repair beside the graph left %d copies, want 5", n)
	}
}
