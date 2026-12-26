package docs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const containerListItems = 1980

func uploadDocumentVersion(t *testing.T, database *store.Store, service *Service, artifactID, markdown string) {
	t.Helper()
	if err := uploadDocumentVersionErr(service, artifactID, markdown); err != nil {
		t.Fatalf("upload a version of %s: %v", artifactID, err)
	}
	settle(t, database, artifactID)
}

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

func (r containerBlockRows) children(parent string) []string {
	var held []string
	for id, of := range r.parents {
		if of == parent {
			held = append(held, id)
		}
	}
	return held
}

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
