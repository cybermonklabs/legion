package store

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A transaction that rewrites a document deletes its old windows and writes its new ones, and each
// row's sync takes the key of the row's owner, so the transaction holds one advisory lock for the
// document however many windows it has: the lock table that every session on the server shares
// does not fill with one entry per window. The control keys the lock by the window instead, and the
// same rewrite of 200 old and 200 new windows holds 400 advisory locks.
func TestMeaningVectorDocumentRewriteHoldsOneKey(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	const document = "11111111-1111-4111-8111-111111111111"
	const windows = 200
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'LABL', 'doc', 'Document', 'doc', '{"kind":"user","id":"alice"}')`, document)
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'document_block', $1 || '#old' || g, 'old ' || g, 'old' || g, 'old' || g,
		       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now()
		  from generate_series(1, $2::int) g`, document, windows)
	var copies int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = 'document_block' and owner_id = $1`, document).Scan(&copies); err != nil || copies != windows {
		t.Fatalf("the document has %d copies (%v), want %d", copies, err, windows)
	}
	// rewrite deletes the old windows and writes the new ones through the windows' enqueue
	// function in one transaction, and answers how many advisory locks the transaction holds.
	rewrite := func() int {
		t.Helper()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, `delete from embeddings where kind = 'document_block' and id like $1 || '#old%'`, document); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `select embeddings_enqueue_window('document_block', $1 || '#new' || g, 'new ' || g, array[]::text[])
			from generate_series(1, $2::int) g`, document, windows); err != nil {
			t.Fatal(err)
		}
		var left, locks int
		if err := tx.QueryRow(ctx, `select (select count(*) from meaning_vectors where kind = 'document_block' and owner_id = $1),
			(select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory')`, document).Scan(&left, &locks); err != nil {
			t.Fatal(err)
		}
		if left != 0 {
			t.Fatalf("the rewrite left %d copies of the deleted windows, want none", left)
		}
		return locks
	}
	if locks := rewrite(); locks != 1 {
		t.Fatalf("rewriting a document of %d windows held %d advisory locks, want one, its owner's", windows, locks)
	}

	// Control: the sync keyed by the window holds one lock for each window deleted or written.
	var definition string
	if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef('public.meaning_vectors_sync(text, text, text)'::regprocedure)`).Scan(&definition); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(definition, syncKeyLock) {
		t.Fatalf("meaning_vectors_sync does not take the key as syncKeyLock says:\n%s", definition)
	}
	exec(strings.Replace(definition, syncKeyLock, `perform pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || p_kind || '/' || p_id, 0));`, 1))
	if locks := rewrite(); locks != 2*windows {
		t.Fatalf("control: with the key by window, the rewrite held %d advisory locks, want %d", locks, 2*windows)
	}
}
