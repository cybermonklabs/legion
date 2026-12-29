package docs

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type documentHeadNotification struct {
	channel string
	payload string
}

func listenForDocumentChanges(t *testing.T, database *store.Store) <-chan documentHeadNotification {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	heard := make(chan documentHeadNotification, 16)
	listening := make(chan struct{})
	done := make(chan struct{})
	var connects atomic.Int32
	listener := &pglisten.Listener{
		Dial:     database.Pool.Listener,
		Channels: []string{documentHeadChannel, documentChangedChannel, documentTestMarkerChannel},
		OnConnected: func() {
			if connects.Add(1) == 1 {
				close(listening)
				return
			}
			select {
			case heard <- documentHeadNotification{channel: listenerRedialed}:
			case <-ctx.Done():
			}
		},
		OnNotify: func(channel, payload string) {
			select {
			case heard <- documentHeadNotification{channel: channel, payload: payload}:
			case <-ctx.Done():
			}
		},
	}
	go func() {
		defer close(done)
		listener.Run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		if _, stopped := testwait.Within(done, 5*time.Second); !stopped {
			t.Error("the document announcement listener did not stop within 5 seconds after cancellation")
		}
	})
	testwait.Receive(t, "the test's own listener to listen", listening)
	return heard
}

const listenerRedialed = "(the test's listener redialed)"

func requireAnnouncement(t *testing.T, heard <-chan documentHeadNotification, artifactID string, head, generation int64, sender, what string) {
	t.Helper()
	for _, want := range []string{documentHeadChannel, documentChangedChannel} {
		got := testwait.Receive(t, what+": the "+want+" announcement", heard)
		if got.channel != want {
			t.Fatalf("%s: heard %s first, want %s then %s", what, got.channel, documentHeadChannel, documentChangedChannel)
		}
		if want == documentChangedChannel {
			if got.payload != artifactID {
				t.Fatalf("%s: the bare announcement names %s, want %s", what, got.payload, artifactID)
			}
			continue
		}
		var announced documentHead
		if err := json.Unmarshal([]byte(got.payload), &announced); err != nil {
			t.Fatalf("%s: decode the head announcement %q: %v", what, got.payload, err)
		}
		if announced.G == nil {
			t.Fatalf("%s: the head announcement %+v carries no generation, want %d", what, announced, generation)
		}
		if announced.R != artifactID || announced.V != head || announced.P != sender || *announced.G != generation {
			t.Fatalf("%s: the head announcement is {R:%s V:%d P:%s G:%d}, want {R:%s V:%d P:%s G:%d}",
				what, announced.R, announced.V, announced.P, *announced.G, artifactID, head, sender, generation)
		}
	}
}

const documentTestMarkerChannel = "test_document_announcement_marker"

func requireNoAnnouncement(t *testing.T, database *store.Store, heard <-chan documentHeadNotification, what string) {
	t.Helper()
	marker := uuid.NewString()
	if _, err := database.Pool.Exec(testwait.Context(t), `select pg_notify($1, $2)`, documentTestMarkerChannel, marker); err != nil {
		t.Fatalf("%s: send the listener's progress marker: %v", what, err)
	}
	got := testwait.Receive(t, what+": the listener's progress marker", heard)
	if got.channel != documentTestMarkerChannel || got.payload != marker {
		t.Fatalf("%s: heard %s %q", what, got.channel, got.payload)
	}
}

type announcementFence struct {
	persist    *PgVersioned
	artifactID string
}

const fenceSender = "the-fence"

func newAnnouncementFence(t *testing.T, database *store.Store) *announcementFence {
	t.Helper()
	persist := NewPgVersioned(database)
	persist.processID = fenceSender
	return &announcementFence{persist: persist, artifactID: createIssueDocument(t, database, 900, "# Fence")}
}

func TestADurableAppendIsAnnouncedOnlyWhenItsTransactionCommits(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	heard := listenForDocumentChanges(t, database)
	persist := NewPgVersioned(database)
	persist.processID = "process-under-test"
	ctx := context.Background()

	for _, commit := range []bool{false, true} {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the append: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		version, err := persist.AppendUpdateTx(ctx, tx, artifactID, paragraphUpdate(), true)
		if err != nil {
			t.Fatalf("append an update: %v", err)
		}
		requireNoAnnouncement(t, database, heard, "before the append's transaction ended")
		if !commit {
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("roll the append back: %v", err)
			}
			requireNoAnnouncement(t, database, heard, "a rolled-back append")
			continue
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the append: %v", err)
		}
		requireAnnouncement(t, heard, artifactID, int64(version), 0, "process-under-test", "a committed append")
		requireNoAnnouncement(t, database, heard, "after the committed append's one announcement")
	}
}

// If this test fails because it is brittle, delete it.
func TestAJoinedTransactionAnnouncesEachDocumentOnceWithItsLastVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	heard := listenForDocumentChanges(t, service.store)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	for _, paragraph := range []string{"Agent's first.", "Agent's second."} {
		if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "insert", Markdown: paragraph, After: "Second."}}, agent, nil); err != nil {
			t.Fatalf("apply %q: %v", paragraph, err)
		}
	}
	write := joinedLiveWrite(joined, artifactID)
	if write == nil || len(write.versions) != 2 {
		t.Fatal("the transaction did not append twice, so nothing here is tested")
	}
	last := int64(write.versions[1])
	requireNoAnnouncement(t, service.store, heard, "before the commit")
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireAnnouncement(t, heard, artifactID, last, 0, service.ProcessID(), "the joined transaction's commit")
	requireNoAnnouncement(t, service.store, heard, "after the commit's one announcement")
}

// One transaction a caller joined can append to several documents - an accept writes a document
// and the issue's own - and owes each of them one room state row write and one announcement at
// its commit, whatever it appended: the row holds the last version it appended to that document,
// at the generation the row held, since an append replaces no history (Ledger.announceAppends).
func TestOneJoinedTransactionAnnouncesEachDocumentOnce(t *testing.T) {
	t.Parallel()
	service, firstID := newTestService(t)
	service.settle = time.Hour
	secondID := createIssueDocument(t, service.store, 2, "# Second")
	for _, artifactID := range []string{firstID, secondID} {
		seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	}
	heard := listenForDocumentChanges(t, service.store)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	last := map[string]int64{}
	for _, artifactID := range []string{firstID, secondID} {
		for _, paragraph := range []string{"Agent's first.", "Agent's second."} {
			if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "insert", Markdown: paragraph, After: "Second."}}, agent, nil); err != nil {
				t.Fatalf("apply %q to %s: %v", paragraph, artifactID, err)
			}
		}
		write := joinedLiveWrite(joined, artifactID)
		if write == nil || len(write.versions) != 2 {
			t.Fatalf("the transaction did not append twice to %s, so nothing here is tested", artifactID)
		}
		last[artifactID] = int64(write.versions[1])
	}
	requireNoAnnouncement(t, service.store, heard, "before the commit")
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	requireAnnouncement(t, heard, firstID, last[firstID], 0, service.ProcessID(), "the first document's announcement")
	requireAnnouncement(t, heard, secondID, last[secondID], 0, service.ProcessID(), "the second document's announcement")
	requireNoAnnouncement(t, service.store, heard, "after the commit's one announcement per document")
	for _, artifactID := range []string{firstID, secondID} {
		if generation, head := docRoomStateRow(t, service.store, artifactID); generation != 0 || head != last[artifactID] {
			t.Fatalf("the room state row of %s is (%d, %d), want (0, %d)", artifactID, generation, head, last[artifactID])
		}
	}
}

func TestARebuildAnnouncesTheDocumentsChange(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	service := New(Deps{Store: database, Persistence: &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	heard := listenForDocumentChanges(t, database)

	replacement := "Rebuilt.\n"
	report, _, err := rebuildDocument(t, service, artifactID, &replacement)
	if err != nil {
		t.Fatalf("rebuild the document: %v", err)
	}
	requireAnnouncement(t, heard, artifactID, report.Head, 1, "", "the rebuild")
}

func paragraphUpdate() []byte {
	doc := crdt.New()
	fragment := doc.GetXmlFragment(fragmentName)
	doc.Transact(func(transaction *crdt.Transaction) {
		fragment.InsertElement(transaction, 0, crdt.NewYXmlElement("paragraph"))
	})
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}
