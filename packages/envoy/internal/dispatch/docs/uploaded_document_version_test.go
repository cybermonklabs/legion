package docs

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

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
