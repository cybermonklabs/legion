package docs

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAColdWriteLoadsNoRoom(t *testing.T) {
	t.Parallel()
	for _, conditional := range []bool{false, true} {
		name := "unconditional"
		if conditional {
			name = "conditional"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = stagedAhead
			seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n")
			closeDocumentRoom(t, service, artifactID)
			ops := []model.EditOp{{Op: "replace", Find: "Bravo", With: "Charlie"}}
			var precondition *model.EditPrecondition
			if conditional {
				token := documentToken(t, service, artifactID)
				closeDocumentRoom(t, service, artifactID)
				precondition = &model.EditPrecondition{Document: token}
			}
			var write *liveWrite
			var ledger *Ledger
			err := joinedWrite(service, func(ctx context.Context) error {
				if _, err := service.ApplyOps(ctx, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, precondition); err != nil {
					return err
				}
				if service.srv.GetDoc(artifactID) != nil {
					t.Error("the write loaded the document's room before it committed")
				}
				write, ledger = joinedLiveWrite(ctx, artifactID), ledgerFrom(ctx)
				if write == nil || write.private == nil || !write.cold {
					t.Errorf("the write's document is not the stored document's: %+v", write)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("apply the edit: %v", err)
			}
			if write.private != nil || write.storedState != nil || write.tree != nil || write.updates != nil || write.renderings != nil || write.pointRendering != nil {
				t.Error("the committed write kept its document, its rendering, its updates or the renderings beside them")
			}
			if service.roomHeld(artifactID) {
				t.Fatal("the published write loaded a room of the document")
			}
			if lost, verdict := ledger.LostOps(artifactID); !verdict || len(lost) != 0 {
				t.Fatalf("the write's lost operations = %v (verdict %t), want none, judged on the store", lost, verdict)
			}
			got, err := service.Text(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("read the document: %v", err)
			}
			if want := "Alpha paragraph.\n\nCharlie paragraph.\n"; got != want {
				t.Fatalf("document = %q, want %q", got, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestColdWritesSettledOneAfterAnotherLoadTheDocumentOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = 20 * time.Millisecond
	holdRoomsResident(t, service)
	var loads atomic.Int32
	service.bootstrapping = func(room string, _ []byte) {
		if room == artifactID {
			loads.Add(1)
		}
	}
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("a room of the document is resident before the first write; nothing here is tested")
	}
	const writes = 5
	for i := 1; i <= writes; i++ {
		if _, err := joinedReplaceText(service, artifactID, fmt.Sprintf("Write %d of an agent, with no browser open.\n", i), model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
		testwait.Until(t, fmt.Sprintf("write %d to settle and its settlement to end", i), func() (string, bool) {
			owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
			underway := settlementUnderway(service, artifactID)
			return fmt.Sprintf("owed %t (%v), settlement underway %t", owed, err, underway), err == nil && !owed && !underway
		})
	}
	if got := loads.Load(); got != 1 {
		t.Errorf("%d writes, each settled before the next, loaded the document %d times, want once: the room the first settlement loaded stays for the writes after it", writes, got)
	}
	if service.srv.GetDoc(artifactID) == nil {
		t.Error("no room of the document is resident after its writes settled, want the one the first settlement loaded")
	}
}

type insideFirstLoadStore struct {
	VersionedStore
	room   string
	armed  atomic.Bool
	during func()
}

// LoadRoom is the room's own load and the cold read behind a socket's admission, which is where
// the window this store holds opens; Load, ygo's, runs through it so a cold write's read lands in
// the same window.
func (s *insideFirstLoadStore) LoadRoom(ctx context.Context, room string) (StoredLoad, error) {
	result, err := s.VersionedStore.LoadRoom(ctx, room)
	if err == nil && room == s.room && s.armed.CompareAndSwap(true, false) {
		s.during()
	}
	return result, err
}

func (s *insideFirstLoadStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	loaded, err := s.LoadRoom(ctx, room)
	if err != nil {
		return persistence.LoadResult{}, err
	}
	return loaded.loadResult(), nil
}

func TestABrowserOpeningADocumentMidColdWriteKeepsBothEdits(t *testing.T) {
	t.Parallel()
	for _, during := range []bool{true, false} {
		name := "after the store read"
		if during {
			name = "during the store read"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			store := &insideFirstLoadStore{VersionedStore: NewPgVersioned(database), room: artifactID}
			deps := testServiceDeps(database)
			deps.Persistence, deps.Settle = store, stagedAhead
			service := New(deps)
			testcleanup.Add(t, func() {
				drainToGiveUp(t, service)
				if err := docstest.Shutdown(t, context.Background(), service); err != nil {
					t.Errorf("shutdown document service: %v", err)
				}
			})
			seedServiceText(t, service, artifactID, "Alpha paragraph.\n\nBravo paragraph.\n")
			closeDocumentRoom(t, service, artifactID)

			browserEdit := appendBlocks(t, "Browser paragraph.\n")
			browserOpens := func() {
				if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
					t.Errorf("a browser opens the document: %v", err)
					return
				}
				if err := browserStyleWrite(service, artifactID, browserEdit, make(chan struct{})); err != nil {
					t.Errorf("the browser edits the document: %v", err)
				}
			}
			if during {
				store.during = browserOpens
				store.armed.Store(true)
			} else {
				opened := false
				service.afterForkRead = func(room string) {
					if room == artifactID && !opened && service.srv.GetDoc(artifactID) == nil {
						opened = true
						browserOpens()
					}
				}
			}

			ops := []model.EditOp{{Op: "replace", Find: "Bravo", With: "Charlie"}}
			err := joinedWrite(service, func(ctx context.Context) error {
				if _, err := service.ApplyOps(ctx, artifactID, ops, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
					return err
				}
				room := service.srv.GetDoc(artifactID)
				if room == nil {
					t.Error("the browser's room is not resident")
					return nil
				}
				write := joinedLiveWrite(ctx, artifactID)
				if during && (write.cold || write.point.cursor != service.cursorOf(room)) {
					t.Error("the write kept a copy of the document read from the store beside the browser's room")
				}
				return nil
			})
			if err != nil {
				t.Fatalf("apply the edit: %v", err)
			}
			if during && store.armed.Load() {
				t.Fatal("the cold write never read the store")
			}
			want := "Alpha paragraph.\n\nCharlie paragraph.\n\nBrowser paragraph.\n"
			requireText(t, service, artifactID, want)
			closeDocumentRoom(t, service, artifactID)
			requireText(t, service, artifactID, want)
		})
	}
}

func closeDocumentRoom(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if service.srv.GetDoc(artifactID) == nil {
		return
	}
	if err := closeRoomJoined(t, service, artifactID, true); err != nil {
		t.Fatalf("close the document's room: %v", err)
	}
	waitForNoLiveDocument(t, service, artifactID)
}

func documentToken(t *testing.T, service *Service, artifactID string) string {
	t.Helper()
	outcome, err := joinedApplyOps(service, artifactID, nil, model.Actor{Kind: "user", ID: "alice"}, nil)
	if err != nil {
		t.Fatalf("read the document's token: %v", err)
	}
	return outcome.Token
}

func TestAgentEditsPreserveStrictContentRefusals(t *testing.T) {
	t.Parallel()
	const alpha = "Alpha paragraph holds the words the edit rewrites."
	const bravo = "Bravo paragraph stands untouched beside it.\n"
	const refusal = "apply live document operations: outside Proof schema: unsupported Yjs text embed string"
	for _, cold := range []bool{false, true} {
		for _, conditional := range []bool{false, true} {
			for _, remove := range []bool{false, true} {
				t.Run(fmt.Sprintf("cold=%t/conditional=%t/delete=%t", cold, conditional, remove), func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					service, artifactID := newTestService(t)
					service.settle = time.Hour
					holdRoomsResident(t, service)
					seedServiceText(t, service, artifactID, alpha+"\n\n"+bravo)
					closeDocumentRoom(t, service, artifactID)
					if err := AppendStoredChangeForTest(ctx, service.store, artifactID, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
						paragraph := fragment.Children()[0].(*crdt.YXmlElement)
						text := paragraph.Children()[0].(*crdt.YXmlText)
						text.InsertEmbed(txn, 0, "an embedded string", nil)
						return nil
					}); err != nil {
						t.Fatalf("store the string embed: %v", err)
					}
					prior, err := service.storedTree(ctx, artifactID)
					if err != nil {
						t.Fatalf("read the string embed's document: %v", err)
					}
					if got := pmdoc.TextContent(prior.Children[0]); got != "an embedded string"+alpha {
						t.Fatalf("the crafted paragraph reads %q, want its embedded string and original text", got)
					}
					if !cold {
						if err := service.warmLiveDocument(ctx, artifactID); err != nil {
							t.Fatalf("load the crafted document's room: %v", err)
						}
					}
					if warm := service.srv.GetDoc(artifactID) != nil; warm == cold {
						t.Fatalf("the crafted document's room is warm=%t, want %t", warm, !cold)
					}
					var precondition *model.EditPrecondition
					if conditional {
						token, err := nodeToken(prior)
						if err != nil {
							t.Fatalf("read the crafted document's token: %v", err)
						}
						precondition = &model.EditPrecondition{Document: token}
					}
					ops := []model.EditOp{{Op: "replace", Find: "Bravo paragraph stands", With: "Bravo paragraph still stands"}}
					if remove {
						ops = []model.EditOp{{Op: "delete", Block: prior.Children[0].ID()}}
					}
					before := liveWritesOf(t, service, artifactID)
					beforeVersion := latestVersionNumber(t, service, artifactID)
					actor := model.Actor{Kind: "session", ID: "session-0123456789abcdef"}
					var outcome EditOutcome
					var version int
					err = joinedWrite(service, func(ctx context.Context) (err error) {
						outcome, err = service.ApplyOps(ctx, artifactID, ops, actor, precondition)
						if err != nil {
							return err
						}
						result, err := service.SnapshotVersion(ctx, artifactID, actor)
						version = result.Version.Number
						return err
					})
					if !remove {
						if !errors.Is(err, pmdoc.ErrSchema) || err.Error() != refusal {
							t.Fatalf("editing the embed's neighbour = %v, want %s", err, refusal)
						}
						if outcome.Changed || outcome.Applied != 0 || outcome.Token != "" || version != 0 {
							t.Fatalf("the refused edit returned outcome %+v and version %d, want no applied edit or version", outcome, version)
						}
						if after := liveWritesOf(t, service, artifactID); after != before {
							t.Fatalf("the refused edit changed stored writes from %+v to %+v", before, after)
						}
						after, err := service.storedTree(ctx, artifactID)
						if err != nil || !after.EqualWithBlockIDs(prior) {
							t.Fatalf("the refused edit changed the stored document: %v", err)
						}
						return
					}
					if err != nil {
						t.Fatalf("delete the embed's paragraph: %v", err)
					}
					if !outcome.Changed || outcome.Applied != 1 || outcome.Token == "" || version != beforeVersion+1 {
						t.Fatalf("deleting the embed returned outcome %+v and version %d, want one applied edit and version %d", outcome, version, beforeVersion+1)
					}
					if got := versionMarkdown(t, service.store, artifactID, version); got != bravo {
						t.Fatalf("the deletion's version renders %q, want %q", got, bravo)
					}
					after, err := service.storedTree(ctx, artifactID)
					if err != nil {
						t.Fatalf("read the document after deleting the embed: %v", err)
					}
					if len(after.Children) != 1 || !after.Children[0].EqualWithBlockIDs(prior.Children[1]) {
						t.Fatalf("deleting the embed did not retain the original Bravo block: %+v", after)
					}
				})
			}
		}
	}
}
