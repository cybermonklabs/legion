package docs

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/webcaps"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// pageActor writes every document text of this file, as a person at a browser does.
var pageActor = model.Actor{Kind: "user", ID: "alice"}

// earlierPageContext is ctx as a request of an earlier page carries it: a page that names its
// build and not the document-delete capability, which the API records on every route's context
// (webcaps.WithRequest, api's routeContext).
func earlierPageContext(ctx context.Context) context.Context {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/document/edits", nil)
	request.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-earlier.js")
	return webcaps.WithRequest(ctx, request)
}

// capabilityPageContext is ctx as a request of a page that names the document-delete capability
// carries it: the page a release of this build serves.
func capabilityPageContext(ctx context.Context) context.Context {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/document/edits", nil)
	request.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-current.js")
	request.Header.Set(contracts.DispatchWebCapabilitiesHeader, contracts.WebCapabilityDocumentDelete)
	return webcaps.WithRequest(ctx, request)
}

// pageTextWrite is one of the five writes that take text a page sent: how a document is readied
// for it, and the call the page's request makes.
type pageTextWrite struct {
	name string
	// seed makes the document of issue DOC-number the write is made to, readied for it, and
	// answers its id.
	seed func(t *testing.T, database *store.Store, service *Service, number int) string
	// write is the document service's call, on ctx, the request's own context joined to a
	// transaction (Service.Join).
	write func(ctx context.Context, service *Service, artifactID string) error
}

// pageTextWrites are the five methods that take text a page sent: an upload (ReplaceText), an
// edit batch (ApplyOps), a rebuild from markdown the caller supplied (RebuildDocument), a
// decision block's reword (SetAskBlockText) and an accepted suggestion (AcceptSuggestion).
func pageTextWrites() []pageTextWrite {
	return []pageTextWrite{
		{
			name: "ReplaceText",
			seed: func(t *testing.T, database *store.Store, service *Service, number int) string {
				return pageDocument(t, database, service, number, "Notes.\n")
			},
			write: func(ctx context.Context, service *Service, artifactID string) error {
				_, err := service.ReplaceText(ctx, artifactID, "Notes, replaced whole.\n", pageActor, nil)
				return err
			},
		},
		{
			name: "ApplyOps",
			seed: func(t *testing.T, database *store.Store, service *Service, number int) string {
				return pageDocument(t, database, service, number, "Notes.\n")
			},
			write: func(ctx context.Context, service *Service, artifactID string) error {
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{
					{Op: "replace", Find: "Notes.", With: "Notes, edited."},
				}, pageActor, nil)
				return err
			},
		},
		{
			name: "RebuildDocument",
			seed: func(t *testing.T, database *store.Store, service *Service, number int) string {
				artifactID := pageDocument(t, database, service, number, "Notes.\n")
				// A rebuild replaces a history ygo cannot load, and nothing else.
				corruptStoredHistory(t, database, artifactID)
				return artifactID
			},
			write: func(ctx context.Context, service *Service, artifactID string) error {
				markdown := "Notes, rebuilt from the page's markdown.\n"
				_, _, err := service.RebuildDocument(ctx, artifactID, &markdown, pageActor)
				return err
			},
		},
		{
			name: "SetAskBlockText",
			seed: func(t *testing.T, database *store.Store, service *Service, number int) string {
				return pageDocument(t, database, service, number, flipDecision)
			},
			write: func(ctx context.Context, service *Service, artifactID string) error {
				question := "Run the audit first?"
				_, err := service.SetAskBlockText(ctx, artifactID, "flip", AskBlockEdit{Question: &question}, pageActor)
				return err
			},
		},
		{
			name: "AcceptSuggestion",
			seed: func(t *testing.T, database *store.Store, service *Service, number int) string {
				artifactID := pageDocument(t, database, service, number, "Notes.\n")
				if err := joinedWrite(service, func(ctx context.Context) error {
					if _, err := service.MarkQuote(ctx, artifactID,
						MarkSpec{Kind: MarkSuggestion, ID: "s-page", By: pageActor}, "Notes.", nil); err != nil {
						return err
					}
					return service.ProjectMark(ctx, artifactID, "s-page", MarkRecord{
						Kind: "replace", By: "user:alice", CreatedAt: "2026-12-16T00:00:00Z",
						Replies: []MarkReply{}, Content: "Notes, as suggested.", Status: "pending",
					}, pageActor)
				}); err != nil {
					t.Fatalf("suggest a replacement in %s: %v", artifactID, err)
				}
				return artifactID
			},
			write: func(ctx context.Context, service *Service, artifactID string) error {
				return service.AcceptSuggestion(ctx, artifactID, "s-page", "Notes, as suggested.", pageActor)
			},
		},
	}
}

// pageDocument is a document of issue DOC-number holding markdown, with no room of it resident,
// so a write of it reads the stored document as a page's write of an idle document does.
func pageDocument(t *testing.T, database *store.Store, service *Service, number int, markdown string) string {
	t.Helper()
	artifactID := createIssueDocument(t, database, number, "# Notes\n")
	seedServiceText(t, service, artifactID, markdown)
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("close the room the seed of %s loaded: %v", artifactID, err)
	}
	return artifactID
}

// pageTextTransaction runs write in a transaction joined as every route's write is
// (Service.Join), on ctx, the request's own context, and commits it when the write succeeds. It
// answers the write's own error, which the rows read.
func pageTextTransaction(ctx context.Context, service *Service, write func(ctx context.Context) error) error {
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the page's write: %w", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if err := write(joined); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

// storedDocumentState is what a document's stored history and versions hold: the version its
// updates stand at, how many updates it holds and the number of its latest version. Every write
// of document text moves it, so two reads of it tell whether a write landed.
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

// An earlier page can hold text it typed before a document was deleted, and a delete and a
// restore leave that document live with a count of deletes above 0. Each of the five methods
// that take text a page sent refuses such a page's write, ErrEarlierPageRefused, and stores
// nothing of it. The same write of a document never deleted is stored, and so is a write of the
// deleted and restored document from a page that names the document-delete capability and from
// a caller that names no build, as an agent and the command line send: the refusal is the
// earlier page's alone. With the capability check turned off by the test hook
// (safedeletehooks.Settings.CapabilityCheckOff), the earlier page's write is stored, which is
// what the browser rows' negative controls rely on.
func TestAnEarlierPageWritesNoTextToADeletedDocument(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	deps := testServiceDeps(database)
	deps.SafeDeleteHooks = &safedeletehooks.Switches{}
	service := New(deps)
	service.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	service.settle = time.Hour
	number := 0
	for _, write := range pageTextWrites() {
		for _, state := range []struct {
			name     string
			deleted  bool
			page     func(context.Context) context.Context
			checkOff bool
			refused  bool
		}{
			{name: "an earlier page writes to a document deleted and restored", deleted: true, page: earlierPageContext, refused: true},
			{name: "an earlier page writes to a document never deleted", page: earlierPageContext},
			{name: "a page with the capability writes to a document deleted and restored", deleted: true, page: capabilityPageContext},
			{name: "a caller that names no build writes to a document deleted and restored", deleted: true, page: func(ctx context.Context) context.Context { return ctx }},
			{name: "an earlier page writes to a document deleted and restored with the capability check off", deleted: true, page: earlierPageContext, checkOff: true},
		} {
			number++
			issueKey := fmt.Sprintf("DOC-%d", number)
			artifactID := write.seed(t, database, service, number)
			if state.deleted {
				markDocumentDeleted(t, database, issueKey, artifactID)
				if err := restoreDocument(context.Background(), database, issueKey, artifactID); err != nil {
					t.Fatalf("restore %s: %v", artifactID, err)
				}
			}
			t.Run(write.name+"/"+state.name, func(t *testing.T) {
				deps.SafeDeleteHooks.Set(safedeletehooks.Settings{CapabilityCheckOff: state.checkOff})
				defer deps.SafeDeleteHooks.Set(safedeletehooks.Settings{})
				before := readStoredDocument(t, database, artifactID)
				err := pageTextTransaction(state.page(context.Background()), service, func(ctx context.Context) error {
					return write.write(ctx, service, artifactID)
				})
				after := readStoredDocument(t, database, artifactID)
				if state.refused {
					if !errors.Is(err, ErrEarlierPageRefused) {
						t.Fatalf("the write answered %v, want ErrEarlierPageRefused", err)
					}
					if after != before {
						t.Fatalf("the refused write left the document at %+v, want %+v as it stood", after, before)
					}
					return
				}
				if err != nil {
					t.Fatalf("the write answered %v, want it stored", err)
				}
				if after == before {
					t.Fatalf("the write left the document at %+v, want it stored", after)
				}
			})
		}
	}
}

// A write of an earlier page's text that follows another write of the same document in its
// transaction takes the fork the first write read (forkLive), with no read of its own: it is
// refused all the same, by the count that first read made under the document's lock, and the
// transaction stores nothing. Here the first write is a comment's anchor (MarkQuote), which takes
// no page's text, and the second an edit batch. The same transaction from a page that names the
// capability stores both.
func TestAnEarlierPagesTextAfterAnotherWriteInItsTransactionIsRefused(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	for number, state := range []struct {
		name    string
		page    func(context.Context) context.Context
		refused bool
	}{
		{name: "an earlier page", page: earlierPageContext, refused: true},
		{name: "a page with the capability", page: capabilityPageContext},
	} {
		issueKey := fmt.Sprintf("DOC-%d", number+1)
		artifactID := pageDocument(t, database, service, number+1, "Notes.\n")
		markDocumentDeleted(t, database, issueKey, artifactID)
		if err := restoreDocument(context.Background(), database, issueKey, artifactID); err != nil {
			t.Fatalf("restore %s: %v", artifactID, err)
		}
		t.Run(state.name, func(t *testing.T) {
			before := readStoredDocument(t, database, artifactID)
			err := pageTextTransaction(state.page(context.Background()), service, func(ctx context.Context) error {
				if _, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: "c-first", By: pageActor}, "Notes.", nil); err != nil {
					return fmt.Errorf("the first write, the comment's anchor: %w", err)
				}
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "Notes.", With: "Notes, edited."}}, pageActor, nil)
				return err
			})
			after := readStoredDocument(t, database, artifactID)
			if state.refused {
				if !errors.Is(err, ErrEarlierPageRefused) {
					t.Fatalf("the transaction answered %v, want ErrEarlierPageRefused", err)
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
