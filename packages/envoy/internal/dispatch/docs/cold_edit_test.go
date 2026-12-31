package docs

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
				if write == nil || write.fork == nil || !write.cold {
					t.Errorf("the write's fork is not the stored document's: %+v", write)
				}
				return nil
			})
			if err != nil {
				t.Fatalf("apply the edit: %v", err)
			}
			if write.fork != nil || write.rendered != nil || write.updates != nil || write.renderings != nil || write.forkRendering != nil {
				t.Error("the committed write kept its fork, its rendering, its updates or the renderings beside them")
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

// LoadRoom and LoadForEdit open the same held window for room loads and cold writes.
func (s *insideFirstLoadStore) LoadRoom(ctx context.Context, room string) (StoredLoad, error) {
	result, err := s.VersionedStore.LoadRoom(ctx, room)
	s.afterRead(room, err)
	return result, err
}

func (s *insideFirstLoadStore) LoadForEdit(ctx context.Context, room string, client crdt.ClientID) (LoadedDocument, error) {
	loaded, err := s.VersionedStore.LoadForEdit(ctx, room, client)
	s.afterRead(room, err)
	return loaded, err
}

func (s *insideFirstLoadStore) afterRead(room string, err error) {
	if err == nil && room == s.room && s.armed.CompareAndSwap(true, false) {
		s.during()
	}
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

//nolint:paralleltest // it reads the whole process's heap statistics (runtime.ReadMemStats, TotalAlloc) around the fork, which every goroutine's allocations move.
func TestAColdEditDecodesTheStoredHistoryOnce(t *testing.T) {
	const versions, added = 8, 512
	const paragraph = "A paragraph of the stored history."
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	writer := crdt.New()
	fragment := writer.GetXmlFragment(fragmentName)
	tree, _, _, err := pmdoc.ParseWritten(strings.Repeat(paragraph+"\n\n", added), nil)
	if err != nil {
		t.Fatalf("parse the first history version: %v", err)
	}
	var history [][]byte
	for version := 1; version <= versions; version++ {
		if version > 1 {
			next := *tree
			next.Children = make([]*pmdoc.Node, added*version)
			copy(next.Children, tree.Children)
			for i := len(tree.Children); i < len(next.Children); i++ {
				next.Children[i] = &pmdoc.Node{
					Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: paragraph}},
				}
			}
			pmdoc.EnsureBlockIDs(&next)
			if version == 2 {
				reference, _, _, err := pmdoc.ParseWritten(strings.Repeat(paragraph+"\n\n", added*version), tree)
				if err != nil || !next.Equal(reference) {
					t.Fatalf("the appended history differs from the parsed version: %v", err)
				}
				ids := make(map[string]bool, len(next.Children))
				for i, node := range reference.Children {
					if node.ID() == "" || ids[node.ID()] {
						t.Fatalf("parsed history paragraph %d holds an absent or repeated block ID", i)
					}
					ids[node.ID()] = true
					if i >= len(tree.Children) {
						node.Attrs.BlockID = next.Children[i].Attrs.BlockID
					}
				}
				if !next.EqualWithBlockIDs(reference) {
					t.Fatal("the appended history changed which earlier blocks kept their IDs")
				}
			}
			if version == versions {
				next.Children = next.Children[:len(next.Children)-1]
			}
			tree = &next
		}
		held := writer.StateVector()
		if err := writer.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
			t.Fatalf("write version %d: %v", version, err)
		}
		history = append(history, crdt.EncodeStateAsUpdateV1(writer, held))
	}
	appendUpdates(t, NewPgVersioned(database), artifactID, history...)

	allocated := func(work func()) uint64 {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		work()
		runtime.ReadMemStats(&after)
		return after.TotalAlloc - before.TotalAlloc
	}
	client := crdt.NewClientID()
	once := allocated(func() {
		decoded := crdt.New(forkOptions(client)...)
		for _, update := range history {
			if err := decodeStoredState(decoded, update); err != nil {
				t.Errorf("decode the stored history: %v", err)
			}
		}
	})
	service := &Service{srv: newRoomServer(websocket.NewServer()), persistence: NewPgVersioned(database)}
	write := &liveWrite{artifactID: artifactID, clientID: client, state: newRoomState()}
	var fork *crdt.Doc
	forked := allocated(func() { fork, err = service.coldFork(context.Background(), write, historyHead{head: versions}, 0) })
	if err != nil || fork == nil || !write.cold {
		t.Fatalf("fork the stored document: %v (cold %t)", err, write.cold)
	}
	if forked >= 2*once {
		t.Errorf("the cold edit's fork allocated %d bytes, %.1f times the %d bytes of one decode of the stored history: it decoded the history more than once", forked, float64(forked)/float64(once), once)
	}
	read, err := treeOf(fork)
	if err != nil || len(read.Children) != versions*added {
		t.Fatalf("the fork reads %v (%v), want the %d paragraphs of the stored history", read, err, versions*added)
	}
	if !read.EqualWithBlockIDs(tree) {
		t.Fatal("the fork did not reconstruct the prepared history's tree and block IDs")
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
