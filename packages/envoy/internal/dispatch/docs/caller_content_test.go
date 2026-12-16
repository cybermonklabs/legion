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

// contentCaller is one kind of caller that writes document content, and the refusal its write
// made at a count other than the document's gets.
type contentCaller struct {
	name    string
	context func(context.Context) context.Context
	refusal error
}

// contentCallers are a page that names the document-delete capability, a caller that names no
// build (an agent, the command line) and an earlier page.
var contentCallers = []contentCaller{
	{name: "a page with the capability", context: capabilityPageContext, refusal: ErrDocumentDeletedSinceRead},
	{name: "a caller that names no build", context: func(ctx context.Context) context.Context { return ctx }, refusal: ErrDocumentDeletedSinceRead},
	{name: "an earlier page", context: earlierPageContext, refusal: ErrEarlierPageRefused},
}

// madeAt is the precondition of a write made at the document's count of deletes deletes, and
// nothing else.
func madeAt(deletes int64) *model.EditPrecondition {
	return &model.EditPrecondition{DeleteCount: &deletes}
}

// madeAtCurrent is the precondition of a write made at the count of deletes the document
// artifactID holds now: a write made after its delete and restore, which the comparison takes.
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

// contentWrite is one of the four methods that store content a caller sent: how a document is
// readied for it, and the call the caller's request makes.
type contentWrite struct {
	name string
	// seed makes the document of issue DOC-number the write is made to, readied for it, and
	// answers its id.
	seed func(t *testing.T, database *store.Store, service *Service, number int) string
	// write is the document service's call, on ctx, the request's own context joined to a
	// transaction (Service.Join), with precondition the one the request carries.
	write func(ctx context.Context, service *Service, artifactID string, precondition *model.EditPrecondition) error
	// liveFork is whether the write forks the document's open room when one is resident
	// (readFork, warmFork), as a write to a document someone has open does. A rebuild refuses
	// an open room (ErrDocumentLive), so it has no such row.
	liveFork bool
}

// contentWrites are the four methods that store content a caller sent: an upload (ReplaceText),
// an edit batch (ApplyOps), a rebuild from markdown the caller supplied (RebuildDocument) and a
// decision block's reword (SetAskBlockText).
func contentWrites() []contentWrite {
	return []contentWrite{
		{
			name: "ReplaceText", liveFork: true,
			seed: func(t *testing.T, database *store.Store, service *Service, number int) string {
				return pageDocument(t, database, service, number, "Notes.\n")
			},
			write: func(ctx context.Context, service *Service, artifactID string, precondition *model.EditPrecondition) error {
				_, err := service.ReplaceText(ctx, artifactID, "Notes, replaced whole.\n", pageActor, precondition)
				return err
			},
		},
		{
			name: "ApplyOps", liveFork: true,
			seed: func(t *testing.T, database *store.Store, service *Service, number int) string {
				return pageDocument(t, database, service, number, "Notes.\n")
			},
			write: func(ctx context.Context, service *Service, artifactID string, precondition *model.EditPrecondition) error {
				_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{
					{Op: "replace", Find: "Notes.", With: "Notes, edited."},
				}, pageActor, precondition)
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
			write: func(ctx context.Context, service *Service, artifactID string, precondition *model.EditPrecondition) error {
				markdown := "Notes, rebuilt from the caller's markdown.\n"
				_, _, err := service.RebuildDocument(ctx, artifactID, &markdown, pageActor, precondition)
				return err
			},
		},
		{
			name: "SetAskBlockText", liveFork: true,
			seed: func(t *testing.T, database *store.Store, service *Service, number int) string {
				return pageDocument(t, database, service, number, flipDecision)
			},
			write: func(ctx context.Context, service *Service, artifactID string, precondition *model.EditPrecondition) error {
				question := "Run the audit first?"
				_, err := service.SetAskBlockText(ctx, artifactID, "flip", AskBlockEdit{Question: &question}, pageActor, precondition)
				return err
			},
		},
	}
}

// pageDocument is a document of issue DOC-number holding markdown, with no room of it resident,
// so a write of it reads the stored document as a write of an idle document does.
func pageDocument(t *testing.T, database *store.Store, service *Service, number int, markdown string) string {
	t.Helper()
	artifactID := createIssueDocument(t, database, number, "# Notes\n")
	seedServiceText(t, service, artifactID, markdown)
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("close the room the seed of %s loaded: %v", artifactID, err)
	}
	return artifactID
}

// deleteAndRestore deletes and restores the document of issueKey, which leaves it live at one
// delete.
func deleteAndRestore(t *testing.T, database *store.Store, issueKey, artifactID string) {
	t.Helper()
	markDocumentDeleted(t, database, issueKey, artifactID)
	if err := restoreDocument(context.Background(), database, issueKey, artifactID); err != nil {
		t.Fatalf("restore %s: %v", artifactID, err)
	}
}

// contentTransaction runs write in a transaction joined as every route's write is
// (Service.Join), on ctx, the request's own context, and commits it when the write succeeds. It
// answers the write's own error, which the rows read.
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

// A caller can hold content it read before a document was deleted, and a delete and a restore
// leave that document live at a count of deletes above 0. Each of the four methods that store
// content a caller sent stores it only at the count the caller made it at: a write made at any
// other count - below the document's or above it - is refused and stores nothing, from a page
// that names the document-delete capability and from a caller that names no build
// (ErrDocumentDeletedSinceRead) as from an earlier page (ErrEarlierPageRefused). A write that
// names no count is made at 0: stored on a document never deleted, refused on one deleted and
// restored. Each write that forks an open room runs every row twice: with no room resident, so
// it forks from the store, and with the room open after the delete and restore, so it forks the
// room. With the check turned off by the test hook
// (safedeletehooks.Settings.GenerationCheckOff) the stale write is stored, which is what the
// checks' negative controls rely on. An accepted suggestion applies text the server already
// holds, so it is stored at any count, from every caller.
func TestEveryCallerWritesAtTheCurrentCount(t *testing.T) {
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
	for _, write := range contentWrites() {
		for _, open := range []bool{false, true} {
			if open && !write.liveFork {
				continue
			}
			name := write.name
			if open {
				name += " through an open room"
			}
			for _, caller := range contentCallers {
				for _, state := range []struct {
					name         string
					deleted      bool
					precondition *model.EditPrecondition
					checkOff     bool
					stored       bool
				}{
					{name: "made at count 0 to a document at count 1", deleted: true, precondition: madeAt(0)},
					{name: "made at count 2 to a document at count 1", deleted: true, precondition: madeAt(2)},
					{name: "made at count 1 to a document at count 1", deleted: true, precondition: madeAt(1), stored: true},
					{name: "with no count to a document at count 1", deleted: true},
					{name: "with no count to a document at count 0", stored: true},
					{name: "made at count 0 to a document at count 1 with the check off", deleted: true, precondition: madeAt(0), checkOff: true, stored: true},
				} {
					number++
					artifactID := write.seed(t, database, service, number)
					if state.deleted {
						deleteAndRestore(t, database, fmt.Sprintf("DOC-%d", number), artifactID)
					}
					if open {
						if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
							t.Fatalf("open the room of %s: %v", artifactID, err)
						}
					}
					t.Run(name+"/"+caller.name+"/"+state.name, func(t *testing.T) {
						deps.SafeDeleteHooks.Set(safedeletehooks.Settings{GenerationCheckOff: state.checkOff})
						defer deps.SafeDeleteHooks.Set(safedeletehooks.Settings{})
						if open && service.srv.GetDoc(artifactID) == nil {
							t.Fatalf("UNKNOWN: no room of %s is open before the write, so the row cannot reach the room's fork", artifactID)
						}
						before := readStoredDocument(t, database, artifactID)
						err := contentTransaction(caller.context(context.Background()), service, func(ctx context.Context) error {
							return write.write(ctx, service, artifactID, state.precondition)
						})
						after := readStoredDocument(t, database, artifactID)
						if open && service.srv.GetDoc(artifactID) == nil {
							t.Fatalf("UNKNOWN: the room of %s closed during the write, so the row cannot say it forked the room", artifactID)
						}
						if !state.stored {
							if !errors.Is(err, caller.refusal) {
								t.Fatalf("the write answered %v, want the stale write is refused with %v", err, caller.refusal)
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
	}

	for _, caller := range contentCallers {
		number++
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
		deleteAndRestore(t, database, fmt.Sprintf("DOC-%d", number), artifactID)
		t.Run("AcceptSuggestion/"+caller.name+"/made at count 0 and accepted at count 1", func(t *testing.T) {
			before := readStoredDocument(t, database, artifactID)
			err := contentTransaction(caller.context(context.Background()), service, func(ctx context.Context) error {
				return service.AcceptSuggestion(ctx, artifactID, "s-page", "Notes, as suggested.", pageActor)
			})
			if err != nil {
				t.Fatalf("the accept answered %v, want it stored", err)
			}
			if after := readStoredDocument(t, database, artifactID); after == before {
				t.Fatalf("the accept left the document at %+v, want it stored", after)
			}
		})
	}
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
