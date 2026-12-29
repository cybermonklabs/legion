//go:build testhooks

package docs

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var editingAgent = model.Actor{Kind: "session", ID: "session-0123456789abcdef"}

func TestAPersonsEditDoesNotKeepItsDocumentOpen(t *testing.T) {
	t.Parallel()
	for name, write := range map[string]struct {
		run   func(t *testing.T, service *Service, artifactID string)
		keeps bool
	}{
		"a person's edit": {run: func(t *testing.T, service *Service, artifactID string) {
			t.Helper()
			appendAs(t, service, artifactID, model.Actor{Kind: "user", ID: "alice"})
		}},
		"an agent's comment": {run: func(t *testing.T, service *Service, artifactID string) {
			t.Helper()
			if err := joinedWrite(service, func(ctx context.Context) error {
				_, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: uuid.NewString(), By: editingAgent}, "cap probe", nil)
				return err
			}); err != nil {
				t.Fatalf("comment on the document: %v", err)
			}
		}},
		"an agent's edit": {keeps: true, run: func(t *testing.T, service *Service, artifactID string) {
			t.Helper()
			appendAs(t, service, artifactID, editingAgent)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			id := createDocuments(t, database, 1)[0]
			service, idle := newIdleClockService(t, database)
			openByRead(t, service, id)
			head := storedHead(t, database, id)
			write.run(t, service, id)
			if after := storedHead(t, database, id); after == head {
				t.Fatalf("the write stored nothing after version %d, so nothing here is tested", head)
			}
			idle.Advance(90 * time.Second)
			if !write.keeps {
				requireClosed(t, service, id, "90 s after the write")
				return
			}
			requireOpen(t, service, id, "90 s after the write")
			idle.Advance(27 * time.Minute)
			requireOpen(t, service, id, "28.5 minutes after the write")
			idle.Advance(2 * time.Minute)
			requireClosed(t, service, id, "30.5 minutes after the write")
		})
	}
}

// editWithVersion edits the document as the edits route does: the edit and its version are one
// transaction.
func editWithVersion(t *testing.T, service *Service, artifactID, markdown string) {
	t.Helper()
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "end", Markdown: markdown}}, editingAgent, nil); err != nil {
			return err
		}
		_, err := service.SnapshotVersion(ctx, artifactID, editingAgent)
		return err
	}); err != nil {
		t.Fatalf("edit document %s: %v", artifactID, err)
	}
}

func requireOwes(t *testing.T, service *Service, artifactID string, want owedSave) {
	t.Helper()
	state := service.lockExistingState(artifactID)
	if state == nil {
		t.Fatalf("no record of document %s is held, so nothing here is tested", artifactID)
	}
	defer service.unlockState(artifactID, state)
	if state.owed != want {
		t.Fatalf("the open document owes %d, want %d, or nothing here is tested", state.owed, want)
	}
}

func requireRebuilt(t *testing.T, service *Service, artifactID, want string) {
	t.Helper()
	corruptStoredHistory(t, service.store, artifactID)
	if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
		t.Fatalf("rebuild the document that no longer loads: %v", err)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != want {
		t.Fatalf("the rebuilt document reads %q (%v), want %q", text, err, want)
	}
}

func TestAClosingForARebuildDoesNotWaitForTheGate(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	id := createDocuments(t, database, 1)[0]
	service, _ := newIdleClockService(t, database)
	openByRead(t, service, id)
	editWithVersion(t, service, id, "An edit.")
	gate := service.srv.acquireGate(id)
	gate.Lock()
	var once sync.Once
	free := func() {
		once.Do(func() {
			gate.Unlock()
			service.srv.releaseGate(id, gate)
		})
	}
	testcleanup.Add(t, free)
	answered := make(chan bool, 1)
	go func() { answered <- service.closeForRebuild(context.Background(), id, nil) }()
	if testwait.Receive(t, "the close to answer while the document's gate is taken", answered) {
		t.Fatal("the close answered that the document is closed while its gate was taken")
	}
	requireOpen(t, service, id, "while its gate is taken")
	free()
	if !service.closeForRebuild(context.Background(), id, nil) {
		t.Fatal("the close answered false once the gate was free")
	}
	requireClosed(t, service, id, "after its close for a rebuild")
}

func TestARebuildLeavesAPagesTextThatWaitsForItsSave(t *testing.T) {
	t.Parallel()
	const typed = "Room cap probe.\n\nAn edit.\n\nA page's text.\n"
	typedAndLeft := func(t *testing.T) (service *Service, idle *clocktest.Fake, id string, letSave func()) {
		t.Helper()
		database := storetest.Open(t)
		id = createDocuments(t, database, 1)[0]
		service, idle = newIdleClockService(t, database)
		var fails atomic.Bool
		failed := make(chan struct{}, 1)
		service.afterSettleVersionWrite = func(string) error {
			if !fails.Load() {
				return nil
			}
			signal(failed)
			return errors.New("injected failure after the version write")
		}
		openByRead(t, service, id)
		editWithVersion(t, service, id, "An edit.")
		page := connectWithScope(t, newTestServer(t, service).URL, id, "alice", "read-write", "Room cap probe.\n\nAn edit.\n")
		editAsBrowser(t, service, id, page, typed)
		page.Close()
		awaitIdle(t, service, id)
		fails.Store(true)
		testcleanup.Add(t, func() { fails.Store(false) })
		settleCurrentGeneration(t, service, id)
		testwait.Receive(t, "the save after the page left to fail", failed)
		requireOwes(t, service, id, owesPageText)
		return service, idle, id, func() { fails.Store(false) }
	}
	refused := func(t *testing.T, service *Service, id string) {
		t.Helper()
		_, _, err := rebuildDocument(t, service, id, nil)
		requireLiveRebuildRefusal(t, err, savedVersion(t, service.store, id), roomOpenHere, askAfterTwoMinutes)
		requireOpen(t, service, id, "after the refused rebuild")
	}
	t.Run("until its save", func(t *testing.T) {
		t.Parallel()
		service, _, id, letSave := typedAndLeft(t)
		refused(t, service, id)
		letSave()
		settleCurrentGeneration(t, service, id)
		requireOwes(t, service, id, owesNoSave)
		requireRebuilt(t, service, id, typed)
	})
	t.Run("in a document that was opened again", func(t *testing.T) {
		t.Parallel()
		first, firstIdle, id, _ := typedAndLeft(t)
		firstIdle.Advance(keptAfterEdit + 2*time.Minute)
		testwait.Eventually(t, "the document to close once no retry of its save is inside", func() bool {
			first.closeIdleRooms(firstIdle.Now())
			return !first.roomHeld(id)
		})

		second, idle := newIdleClockService(t, storetest.SecondProcess(t, first.store))
		openByRead(t, second, id)
		requireOwes(t, second, id, owesPageText)
		editWithVersion(t, second, id, "Another edit.")
		refused(t, second, id)
		idle.Advance(61 * time.Second)
		requireRebuilt(t, second, id, typed+"\nAnother edit.\n")
	})
}

func TestARebuildClosesADocumentWhoseAgentsEditWaitsForItsSave(t *testing.T) {
	t.Parallel()
	t.Run("a person", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		id := createDocuments(t, database, 1)[0]
		service, _ := newIdleClockService(t, database)
		openByRead(t, service, id)
		editWithVersion(t, service, id, "An edit.")
		settleCurrentGeneration(t, service, id)
		editWithVersion(t, service, id, "Another edit.")
		requireOwes(t, service, id, owesStoredText)
		requireRebuilt(t, service, id, "Room cap probe.\n\nAn edit.\n\nAnother edit.\n")
	})
	t.Run("a write at the cap on another server", func(t *testing.T) {
		t.Parallel()
		pair := newSeededProcessPair(t, "Text.\n")
		pair.runRoomSync(t)
		id := pair.artifactID
		openByRead(t, pair.taskB, id)
		editWithVersion(t, pair.taskB, id, "An edit.")
		settleCurrentGeneration(t, pair.taskB, id)
		editWithVersion(t, pair.taskB, id, "Another edit.")
		requireOwes(t, pair.taskB, id, owesStoredText)
		if _, err := attemptRebuild(pair.taskA, id, capRebuildEdit, func() {}); err != nil {
			t.Fatalf("rebuild the document that the other server keeps open: %v", err)
		}
		requireClosed(t, pair.taskB, id, "on the server that kept it, after the rebuild")
		const want = "Text.\n\nAn edit.\n\nAnother edit.\n"
		if text, err := pair.taskB.Text(context.Background(), id); err != nil || text != want {
			t.Fatalf("the rebuilt document reads %q (%v), want %q", text, err, want)
		}
	})
}

func TestAWriteThatRebuiltPublishesNothingOfTheOldHistory(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	// The first text of an empty document has no neighbor in its history, so a document of another
	// history would take it a second time.
	id := createDocument(t, database, "")
	service, _ := newIdleClockService(t, database)
	server := newTestServer(t, service)
	const want = "The only text.\n"
	var page *docstest.Peer
	service.beforePublish = func(write *liveWrite) {
		if write.artifactID == id && page == nil {
			page = connectWithScope(t, server.URL, id, "alice", "read-write", want)
		}
	}
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, id, []model.EditOp{{Op: "insert", After: "end", Markdown: "The only text."}}, editingAgent, nil); err != nil {
			return err
		}
		_, err := rebuildAtCap(ctx, service, id, capRebuildEdit, func() {})
		return err
	}); err != nil {
		t.Fatalf("write and rebuild in one transaction: %v", err)
	}
	if page == nil {
		t.Fatal("no page opened between the commit and the publish, so nothing here is tested")
	}
	if text, err := service.Text(context.Background(), id); err != nil || text != want {
		t.Errorf("the open document reads %q (%v), want %q as the store holds it", text, err, want)
	}
	if err := page.AwaitText(t, peerMarkdown, want); err != nil {
		t.Errorf("the page never read %q: %v", want, err)
	}
	if stored := storedMarkdown(t, database, id); stored != want {
		t.Errorf("the store holds %q, want %q", stored, want)
	}
}
