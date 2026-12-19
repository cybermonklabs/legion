package store

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

// readSearchItemOf reads the search item of artifactID, a document by its id: its text and vector,
// and whether it is there.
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
// table as the item of a document (INFRA-9261 R1): its text the file's name, its slug and its file
// text, and its vector the vector a document's text gets, search_vector over search_document_text.
// A new version that is not text takes the item out (R2, R3), and the oracle the table is held to
// (searchtest.ExpectedItemsQuery) expects the same rows.
func TestATextFilesTextIsADocumentItemOfTheSearchTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	objects := filestest.NewMemory()
	seedFileTextIssue(t, store)
	file := seedFileTextArtifact(t, store, "file", "audit.sql")
	body := "select key from issues -- whose project label differs from its owner\n"
	insertFileVersion(t, store, objects, file, 1, []byte(body), true)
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

	insertFileVersion(t, store, objects, file, 2, []byte("binary\x00bytes"), true)
	extractFileTexts(t, store, objects)
	requireFileText(t, store, "the file's binary version", file, 2, "not_text", "")
	drainSearchItems(t, store)
	if text, _, ok := readSearchItemOf(t, store, file); ok {
		t.Fatalf("the file whose latest version is not text keeps the search item %q", text)
	}
}
