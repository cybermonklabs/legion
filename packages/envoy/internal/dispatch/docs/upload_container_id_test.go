package docs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// containerListItems is how many items the flat list of this test holds, the count c-container-id
// names: a list minted afresh on an edit of one of them would reparent every other item.
const containerListItems = 1980

// uploadDocumentVersion writes markdown as the document's next version (uploadDocumentVersionErr)
// and fails the test where the write fails. The document's settlement is cleared after it, as the
// version it wrote settles it.
func uploadDocumentVersion(t *testing.T, database *store.Store, service *Service, artifactID, markdown string) {
	t.Helper()
	if err := uploadDocumentVersionErr(service, artifactID, markdown); err != nil {
		t.Fatalf("upload a version of %s: %v", artifactID, err)
	}
	settle(t, database, artifactID)
}

// uploadDocumentVersionErr writes markdown as the document's next version as the upload route
// writes one (api's storeArtifact): the document's text replaced by Docs.ReplaceText under the
// token of the version it replaces, the version row, and the version's references indexed by
// Docs.IndexDocumentReferences, whose store write the route appends under the event it records,
// all in one transaction. This helper records no event, so the store write carries the store's
// sentinel, as writeIndexedDocument's does. It returns any error rather than failing the test, so
// a goroutine may call it.
func uploadDocumentVersionErr(service *Service, artifactID, markdown string) error {
	alice := model.Actor{Kind: "user", ID: "alice"}
	return joinedWrite(service, func(ctx context.Context) error {
		precondition, err := replacementPrecondition(ctx, service, artifactID)
		if err != nil {
			return err
		}
		written, err := service.ReplaceText(ctx, artifactID, markdown, alice, precondition)
		if err != nil {
			return err
		}
		tx, _ := txFromContext(ctx)
		var number int
		if err := tx.QueryRow(ctx, `
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select $1, max(number) + 1, $2, '[{"kind":"user","id":"alice"}]' from artifact_versions where artifact_id = $1
			returning number
		`, artifactID, written.Markdown).Scan(&number); err != nil {
			return err
		}
		_, write, err := service.IndexDocumentReferences(ctx, artifactID, number, written.Markdown)
		if err != nil {
			return err
		}
		return causeInWritePhase(ctx, tx, write, graphstore.NoEvent)
	})
}

// containerBlockRows is the document_blocks rows of one document: each block's parent block id,
// the empty string for a block the document holds directly, its type and its excerpt.
type containerBlockRows struct {
	parents  map[string]string
	types    map[string]string
	excerpts map[string]string
}

func containerBlocks(t *testing.T, database *store.Store, artifactID string) containerBlockRows {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select block_id, coalesce(parent_block_id, ''), type, excerpt from document_blocks where artifact_id = $1
	`, artifactID)
	if err != nil {
		t.Fatalf("read the blocks of %s: %v", artifactID, err)
	}
	held := containerBlockRows{parents: map[string]string{}, types: map[string]string{}, excerpts: map[string]string{}}
	var id, parent, typ, excerpt string
	if _, err := pgx.ForEachRow(rows, []any{&id, &parent, &typ, &excerpt}, func() error {
		held.parents[id], held.types[id], held.excerpts[id] = parent, typ, excerpt
		return nil
	}); err != nil {
		t.Fatalf("scan the blocks of %s: %v", artifactID, err)
	}
	return held
}

// only is the id of the document's one block of typ.
func (r containerBlockRows) only(t *testing.T, typ string) string {
	t.Helper()
	var found []string
	for id, held := range r.types {
		if held == typ {
			found = append(found, id)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the document holds %d blocks of type %s (%v), want one", len(found), typ, found)
	}
	return found[0]
}

// children is the ids of the blocks parent holds.
func (r containerBlockRows) children(parent string) []string {
	var held []string
	for id, of := range r.parents {
		if of == parent {
			held = append(held, id)
		}
	}
	return held
}

// paragraph is the id of the one paragraph whose excerpt is text.
func (r containerBlockRows) paragraph(t *testing.T, text string) string {
	t.Helper()
	var found []string
	for id, excerpt := range r.excerpts {
		if r.types[id] == "paragraph" && excerpt == text {
			found = append(found, id)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the document holds %d paragraphs reading %q, want one", len(found), text)
	}
	return found[0]
}
