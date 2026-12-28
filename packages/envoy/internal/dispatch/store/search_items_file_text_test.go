package store

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func readSearchItemOf(t *testing.T, store *Store, artifactID string) (text, vector string, ok bool) {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(),
		`select text, search::text from search_items where kind = 'document' and id = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the search item of %s: %v", artifactID, err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := rows.Scan(&text, &vector); err != nil {
			t.Fatalf("read the search item of %s: %v", artifactID, err)
		}
		ok = true
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the search item of %s: %v", artifactID, err)
	}
	return text, vector, ok
}

// TestATextFilesTextIsADocumentItemOfTheSearchTable: a text file's file text reaches the search
// table as the item of a document: its text the file's name, its slug and its file text, and its
// vector the vector a document's text gets, search_vector over search_document_text. A new version
// that is not text takes the item out, and the oracle the table is held to
// (searchtest.ExpectedItemsQuery) expects the same rows.
func TestATextFilesTextIsADocumentItemOfTheSearchTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	objects := filestest.NewMemory()
	seedFileTextIssue(t, store)
	file := seedFileTextArtifact(t, store, "file", "audit.sql")
	body := "select key from issues -- whose project label differs from its owner\n"
	storeFileVersion(t, store, objects, file, 1, []byte(body), true)
	extractFileTexts(t, store, objects)
	requireFileText(t, store, "the text file", file, 1, "text", body)
	drainSearchItems(t, store)

	text, vector, ok := readSearchItemOf(t, store, file)
	if !ok {
		t.Fatal("the text file has no search item")
	}
	var wantText, wantVector string
	if err := store.Pool.QueryRow(ctx, `
		select search_text('audit.sql') || ' ' || search_text('audit.sql') || E'\n' || search_document_text($1),
		       search_vector('', search_document_text($1))::text`, body).Scan(&wantText, &wantVector); err != nil {
		t.Fatal(err)
	}
	if text != wantText || vector != wantVector {
		t.Fatalf("the text file's search item holds text %q and vector %q, want %q and %q", text, vector, wantText, wantVector)
	}
	if stored, expected := storedSearchItems(t, store), expectedSearchItems(t, store); len(stored) != len(expected) {
		t.Fatalf("the search table holds %d items and its oracle expects %d", len(stored), len(expected))
	} else {
		for key, row := range expected {
			if stored[key] != row {
				t.Fatalf("the search table's item %v is %v, and its oracle expects %v", key, stored[key], row)
			}
		}
	}

	storeFileVersion(t, store, objects, file, 2, []byte("binary\x00bytes"), true)
	extractFileTexts(t, store, objects)
	requireFileText(t, store, "the file's binary version", file, 2, "not_text", "")
	drainSearchItems(t, store)
	if text, _, ok := readSearchItemOf(t, store, file); ok {
		t.Fatalf("the file whose latest version is not text keeps the search item %q", text)
	}
}

// TestTheQueueDrainsOnASchemaWithoutFileText: on the schema of migration 20261223225043, which has
// the version form and no file_text, a batch told so writes a document's item, as dispatch-seed
// drains the queue of a database that a release of that schema migrated.
//
// Negative control: a batch told that the schema holds file_text fails on the missing table.
func TestTheQueueDrainsOnASchemaWithoutFileText(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, 20261223225043)
	seedFileTextIssue(t, store)
	document := seedFileTextArtifact(t, store, "doc", "notes.md")
	seedSearchItemsExec(t, store, "the document's version", `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, 1, 'Notes on the quokka.', '[]')`, document)
	drain := func(fileText bool) error {
		return pgx.BeginFunc(ctx, store.Pool, func(tx pgx.Tx) error {
			_, err := DrainSearchItemsQueueIn(ctx, tx, versions.HeadForm, fileText)
			return err
		})
	}
	if err := drain(true); err == nil {
		t.Fatal("a batch told that the schema holds file_text drained a queue without that table")
	}
	if err := drain(false); err != nil {
		t.Fatalf("drain the queue of a schema without file_text: %v", err)
	}
	if text, _, ok := readSearchItemOf(t, store, document); !ok || !strings.Contains(text, "quokka") {
		t.Errorf("the document's search item is %q (there: %v), want its text", text, ok)
	}
}
