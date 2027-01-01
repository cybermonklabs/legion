package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestASnapshotOfARetiredDocumentIsRefusedAndWritesNoVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n")
	settleCurrentGeneration(t, service, artifactID)
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	browserReplaceText(t, service, artifactID, "First.\n\nTyped as the document is retired.\n", alice)
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := RetireDocument(ctx, tx, events.NewBroker(), artifactID, alice, "The test retires it."); err != nil {
		t.Fatalf("retire the document: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	before := latestVersionNumber(t, service, artifactID)

	err = joinedWrite(service, func(ctx context.Context) error {
		_, err := service.SnapshotVersion(ctx, artifactID, alice)
		return err
	})
	if !errors.Is(err, ErrDocumentRetired) {
		t.Errorf("a snapshot of the retired document, its typing stored and versioned by nothing, answered %v, want ErrDocumentRetired", err)
	}
	if after := latestVersionNumber(t, service, artifactID); after != before {
		t.Errorf("the snapshot of the retired document wrote version %d of it, past its version %d", after, before)
	}
}
