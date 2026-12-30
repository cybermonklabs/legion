package store

import (
	"strings"
	"testing"
)

const embeddingAttributesVersion = 20261229180447

const embeddingAttributesCompletionQuery = `select
  (select count(*) from public.embeddings e
    where e.kind in ('issue', 'document_block')
      and e.text_snapshot is distinct from public.document_without_unserved_attributes(e.text_snapshot))
  + (select count(*) from public.meaning_vectors v
       left join public.embeddings e on e.kind = v.kind and e.id = v.id
       where v.kind in ('issue', 'document_block') and
         (e.id is null or e.embedding is null or e.embedded_hash is distinct from e.content_hash
          or e.text_snapshot is distinct from public.document_without_unserved_attributes(e.text_snapshot)))`

func TestEmbeddingAttributesMigrationRemovesOldVectorsAndFencesEarlierWindowWrites(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, embeddingAttributesVersion))
	seedSearchItemsProject(t, db)
	issue := seedSearchItemsIssue(t, db, 1, "Compass")
	document := seedSearchItemsRow(t, db, "primary plan", `insert into artifacts
		(issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1, 'SRCH', 'plan', 'plan.md', 'doc', true, $2) returning id::text`, issue, searchItemsAlice)
	const markdown = ":::plan_task{#build needs=\"dispatch://PRIV-1/spec#b-umbraflint\"}\nBuild the cinnabar compass.\n:::\n"
	seedSearchItemsVersion(t, db, document, 1, markdown)
	seedSearchItemsExec(t, db, "indexed plan block", `insert into document_blocks
		(artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, 'build', 'SRCH-1/plan#build', 'plan_task', md5($2), $2, 1, now());`, document, markdown)
	seedSearchItemsExec(t, db, "recorded block text", `insert into document_block_texts (artifact_id, block_id, version, text)
		values ($1::uuid, 'build', 1, $2)`, document, markdown)
	seedSearchItemsExec(t, db, "indexed document", `insert into document_block_versions (artifact_id, version)
		values ($1::uuid, 1) on conflict (artifact_id) do update set version=1, windows_owed_at=null`, document)
	seedSearchItemsExec(t, db, "earlier window writer", `select embeddings_enqueue_window('document_block', $1 || '#build', $2, array['build'])`, document, markdown)
	seedSearchItemsExec(t, db, "old stored vectors", `update embeddings set
		embedding=('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,
		embedded_hash=content_hash, model='test', embedded_at=now()
		where kind in ('issue','document_block')`)
	var oldHash string
	if err := db.Pool.QueryRow(ctx, `select content_hash from embeddings where kind='issue' and id=$1`, issue).Scan(&oldHash); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	complete := func(phase string) {
		t.Helper()
		var count int
		if err := db.Pool.QueryRow(ctx, embeddingAttributesCompletionQuery).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s: completion count %d (%v), want zero", phase, count, err)
		}
	}
	complete("after migration before embedding")
	var owed bool
	if err := db.Pool.QueryRow(ctx, `select windows_owed_at is not null from document_block_versions where artifact_id=$1::uuid`, document).Scan(&owed); err != nil || !owed {
		t.Fatalf("document owed=%t (%v), want true", owed, err)
	}
	if tag, err := db.Pool.Exec(ctx, `update embeddings set embedding=('[' || array_to_string(array_fill(0.9::real,array[1536]),',') || ']')::vector,
		embedded_hash=content_hash, model='test' where kind='issue' and id=$1 and content_hash=$2`, issue, oldHash); err != nil || tag.RowsAffected() != 0 {
		t.Fatalf("late embedding answer wrote %d rows (%v), want none", tag.RowsAffected(), err)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil { t.Fatal(err) }
	if _, err := tx.Exec(ctx, `update document_block_versions set windows_owed_at=null where artifact_id=$1::uuid`, document); err != nil { t.Fatal(err) }
	if _, err := tx.Exec(ctx, `select embeddings_enqueue_window('document_block', $1 || '#build', $2, array['build'])`, document, markdown); err == nil {
		t.Fatal("the earlier window writer was accepted for a plan task")
	}
	_ = tx.Rollback(ctx)
	seedSearchItemsExec(t, db, "new window writer", `select embeddings_enqueue_document_window('document_block', $1 || '#build', document_without_unserved_attributes($2), array['build'])`, document, markdown)
	seedSearchItemsExec(t, db, "earlier issue writer", `select embeddings_enqueue('issue', $1, issue_embedding_text('Compass', $2))`, issue, markdown)
	complete("after earlier and current writes")
	var issueText string
	if err := db.Pool.QueryRow(ctx, `select text_snapshot from embeddings where kind='issue' and id=$1`, issue).Scan(&issueText); err != nil || strings.Contains(issueText, "umbraflint") {
		t.Fatalf("issue text %q (%v), want normalized text", issueText, err)
	}
	seedSearchItemsExec(t, db, "current vectors", `update embeddings set
		embedding=('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,
		embedded_hash=content_hash, model='test', embedded_at=now()
		where kind in ('issue','document_block')`)
	complete("after current embedding")
	seedSearchItemsExec(t, db, "late owner repair", `select meaning_vectors_repair_owner('document_block', $1)`, document)
	complete("after owner repair")
}
