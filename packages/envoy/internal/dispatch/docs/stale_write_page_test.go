package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/webcaps"
)

var pageActor = model.Actor{Kind: "user", ID: "alice"}

func earlierPageContext(ctx context.Context) context.Context {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/document/edits", nil)
	request.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-earlier.js")
	return webcaps.WithRequest(ctx, request)
}

func capabilityPageContext(ctx context.Context) context.Context {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/document/edits", nil)
	request.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-current.js")
	request.Header.Set(contracts.DispatchWebCapabilitiesHeader, contracts.WebCapabilityDocumentDelete)
	return webcaps.WithRequest(ctx, request)
}

func madeAt(deletes int64) *model.EditPrecondition {
	return &model.EditPrecondition{DeleteCount: &deletes}
}

func madeAtCurrent(t *testing.T, database *store.Store, artifactID string) *model.EditPrecondition {
	t.Helper()
	var deletes int64
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(max(delete_count), 0) from artifact_deletions where artifact_id = $1
	`, artifactID).Scan(&deletes); err != nil {
		t.Fatalf("read %s's count of deletes: %v", artifactID, err)
	}
	return madeAt(deletes)
}

func pageDocument(t *testing.T, database *store.Store, service *Service, number int, markdown string) string {
	t.Helper()
	artifactID := createIssueDocument(t, database, number, "# Notes\n")
	seedServiceText(t, service, artifactID, markdown)
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("close the room the seed of %s loaded: %v", artifactID, err)
	}
	return artifactID
}

func deleteAndRestore(t *testing.T, database *store.Store, issueKey, artifactID string) {
	t.Helper()
	markDocumentDeleted(t, database, issueKey, artifactID)
	if err := restoreDocument(context.Background(), database, issueKey, artifactID); err != nil {
		t.Fatalf("restore %s: %v", artifactID, err)
	}
}

func contentTransaction(ctx context.Context, service *Service, write func(ctx context.Context) error) error {
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the caller's write: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := write(joined); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

type storedDocumentState struct {
	head    int64
	updates int
	version int
}

func readStoredDocument(t *testing.T, database *store.Store, artifactID string) storedDocumentState {
	t.Helper()
	var state storedDocumentState
	if err := database.Pool.QueryRow(context.Background(), `
		select
			(select coalesce(max(version), 0) from doc_updates where artifact_id = $1),
			(select count(*) from doc_updates where artifact_id = $1),
			(select coalesce(max(number), 0) from artifact_versions where artifact_id = $1)
	`, artifactID).Scan(&state.head, &state.updates, &state.version); err != nil {
		t.Fatalf("read the stored document %s: %v", artifactID, err)
	}
	return state
}

// A write of caller content that follows another write of the same document in its transaction
// takes the fork the first write read (forkLive), with no read of its own: it is judged all the
// same, by the count that first read made under the document's lock, and a stale one leaves the
// transaction storing nothing. Here the first write is a comment's anchor (MarkQuote), which takes
// no caller content, and the second an edit batch.
func TestAStaleWriteAfterAnotherWriteInItsTransactionIsRefused(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	for number, state := range []struct {
		name         string
		page         func(context.Context) context.Context
		precondition *model.EditPrecondition
		refusal      error
	}{
		{name: "a page with the capability, made at count 0", page: capabilityPageContext, precondition: madeAt(0), refusal: ErrDocumentDeletedSinceRead},
		{name: "an earlier page, with no count", page: earlierPageContext, refusal: ErrEarlierPageRefused},
		{name: "a page with the capability, made at count 1", page: capabilityPageContext, precondition: madeAt(1)},
	} {
		issueKey := fmt.Sprintf("DOC-%d", number+1)
		artifactID := pageDocument(t, database, service, number+1, "Notes.\n")
		deleteAndRestore(t, database, issueKey, artifactID)
		t.Run(state.name, func(t *testing.T) {
			before := readStoredDocument(t, database, artifactID)
			err := contentTransaction(state.page(context.Background()), service, func(ctx context.Context) error {
				if _, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c-first", By: pageActor}, "Notes.", nil); err != nil {
					return fmt.Errorf("the first write, the comment's anchor: %w", err)
				}
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Notes.", With: "Notes, edited."}}, pageActor, state.precondition)
				return err
			})
			after := readStoredDocument(t, database, artifactID)
			if state.refusal != nil {
				if !errors.Is(err, state.refusal) {
					t.Fatalf("the transaction answered %v, want %v", err, state.refusal)
				}
				if after != before {
					t.Fatalf("the refused transaction left the document at %+v, want %+v as it stood", after, before)
				}
				return
			}
			if err != nil {
				t.Fatalf("the transaction answered %v, want it stored", err)
			}
			if after == before {
				t.Fatalf("the transaction left the document at %+v, want it stored", after)
			}
		})
	}
}
