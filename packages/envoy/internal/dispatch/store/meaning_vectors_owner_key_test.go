package store

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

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
	exec(`insert into embeddings_given (kind, id, text_snapshot, content_hash, embedded_hash, embedding, model, embedded_at)
		select 'document_block', $1 || '#old' || g, 'old ' || g, 'old' || g, 'old' || g,
		       ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now()
		  from generate_series(1, $2::int) g`, document, windows)
	var copies int
	if err := db.Pool.QueryRow(ctx, `select count(*) from meaning_vectors where kind = 'document_block' and owner_id = $1`, document).Scan(&copies); err != nil || copies != windows {
		t.Fatalf("the document has %d copies (%v), want %d", copies, err, windows)
	}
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
		var rewritten []string
		for g := range windows {
			rewritten = append(rewritten, fmt.Sprintf("%s#new%d", document, g+1))
		}
		readerSQL(t, tx, storedVectors("document_block", "0.01", "test", rewritten...))
		var oldCopies, newCopies, locks int
		if err := tx.QueryRow(ctx, `select
			(select count(*) from meaning_vectors where kind = 'document_block' and owner_id = $1 and id like $1 || '#old%'),
			(select count(*) from meaning_vectors where kind = 'document_block' and owner_id = $1 and id like $1 || '#new%'),
			(select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory')`, document).Scan(&oldCopies, &newCopies, &locks); err != nil {
			t.Fatal(err)
		}
		if oldCopies != 0 || newCopies != windows {
			t.Fatalf("the rewrite left %d old copies and %d new copies, want 0 and %d", oldCopies, newCopies, windows)
		}
		return locks
	}
	if locks := rewrite(); locks != 1 {
		t.Fatalf("rewriting a document of %d windows held %d advisory locks, want one, its owner's", windows, locks)
	}

	for function, owner := range map[string]string{
		`public.embeddings_store(text[], text[], text[], text)`: `split_part(v.id, '#', 1) as owner`,
		`public.meaning_vectors_embedding_delete_stmt()`:        `split_part(d.id, '#', 1) as owner`,
	} {
		var definition string
		if err := db.Pool.QueryRow(ctx, `select pg_get_functiondef($1::text::regprocedure)`, function).Scan(&definition); err != nil {
			t.Fatal(err)
		}
		if strings.Count(definition, owner) != 1 {
			t.Fatalf("%s does not name the key's owner once as %q:\n%s", function, owner, definition)
		}
		window := strings.NewReplacer("split_part(", "", ", '#', 1)", "").Replace(owner)
		exec(strings.Replace(definition, owner, window, 1))
	}
	if locks := rewrite(); locks != 2*windows {
		t.Fatalf("control: with the key by window, the rewrite held %d advisory locks, want %d", locks, 2*windows)
	}
}
