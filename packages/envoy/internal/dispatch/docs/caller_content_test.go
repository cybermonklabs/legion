//go:build testhooks

package docs

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/safedeletehooks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// contentCaller is a caller of the content writes: refusal is what a write made at a count below
// the document's answers, and above what one made at a count above it answers. The earlier page's
// refusal comes first, so it answers ErrEarlierPageRefused at either count.
type contentCaller struct {
	name    string
	context func(context.Context) context.Context
	refusal error
	above   error
}

var contentCallers = []contentCaller{
	{name: "a page with the capability", context: capabilityPageContext, refusal: ErrDocumentDeletedSinceRead, above: ErrDeleteCountNotRead},
	{name: "a caller that names no build", context: func(ctx context.Context) context.Context { return ctx }, refusal: ErrDocumentDeletedSinceRead, above: ErrDeleteCountNotRead},
	{name: "an earlier page", context: earlierPageContext, refusal: ErrEarlierPageRefused, above: ErrEarlierPageRefused},
}

type contentWrite struct {
	name     string
	seed     func(t *testing.T, database *store.Store, service *Service, number int) string
	write    func(ctx context.Context, service *Service, artifactID string, precondition *model.EditPrecondition) error
	liveFork bool
}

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

// A caller can hold content it read before a document was deleted, and a delete and a restore
// leave that document live at a count of deletes above 0. Each of the four methods that store
// content a caller sent stores it only at the count the caller made it at: a write made at any
// other count is refused and stores nothing. From a page that names the document-delete capability
// and from a caller that names no build, a count below the document's is ErrDocumentDeletedSinceRead
// and one above it ErrDeleteCountNotRead; from an earlier page each is ErrEarlierPageRefused. A write that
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
		drainToGiveUp(t, service)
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
					above        bool
				}{
					{name: "made at count 0 to a document at count 1", deleted: true, precondition: madeAt(0)},
					{name: "made at count 2 to a document at count 1", deleted: true, precondition: madeAt(2), above: true},
					{name: "made at count 1 to a document at count 1", deleted: true, precondition: madeAt(1), stored: true},
					{name: "with no count to a document at count 1", deleted: true},
					{name: "with no count to a document at count 0", stored: true},
					{name: "made at count 0 to a document at count 1 with the check off", deleted: true, precondition: madeAt(0), checkOff: true, stored: true},
					{name: "made at count 2 to a document at count 1 with the check off", deleted: true, precondition: madeAt(2), checkOff: true, stored: true},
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
							want := caller.refusal
							if state.above {
								want = caller.above
							}
							if !errors.Is(err, want) {
								t.Fatalf("the write answered %v, want the stale write is refused with %v", err, want)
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
				return service.AcceptSuggestion(ctx, artifactID, "", "s-page", "Notes, as suggested.", pageActor)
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
