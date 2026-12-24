package docs

import (
	"context"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	closedSettlementParagraph  = "Stored before the close."
	closedSettlementText       = closedSettlementParagraph + "\n"
	closedSettlementVersionOne = "Versioned before the document was edited.\n"
	closedSettlementDelay      = 20 * time.Millisecond
	refusedKeystroke           = "Typed after the close margin."
	settlementEndedOnRefusal   = "dispatch: document settlement ended on a room update its closed issue refused"
)

<<<<<<< ours
||||||| base
func TestAClosedIssuesOwedSettlementCompletes(t *testing.T) {
	t.Parallel()
	t.Run("AppendInsideTheCloseMargin", settleAnAppendInsideTheCloseMargin)
	t.Run("RoomLoad", settleOnARoomLoad)
	t.Run("Resumption", settleOnTheResumption)
	t.Run("ArmedBeforeTheClose", settleWhatTheCloseStopped)
	t.Run("ReplacedHistory", settleAReplacedHistory)
	t.Run("RefusedUpdateAfterTheMargin", func(t *testing.T) {
		t.Run("TheSettlementsStoreWriteIsRefused", settleAfterItsStoreWriteIsRefused)
		t.Run("TheRoomsPersistenceIsRefusedFirst", settleAfterTheRoomsPersistenceIsRefused)
	})
}

=======
// If this test fails because it is brittle, delete it.
func TestAClosedIssuesOwedSettlementCompletes(t *testing.T) {
	t.Parallel()
	t.Run("AppendInsideTheCloseMargin", settleAnAppendInsideTheCloseMargin)
	t.Run("RoomLoad", settleOnARoomLoad)
	t.Run("Resumption", settleOnTheResumption)
	t.Run("ArmedBeforeTheClose", settleWhatTheCloseStopped)
	t.Run("ReplacedHistory", settleAReplacedHistory)
	t.Run("RefusedUpdateAfterTheMargin", func(t *testing.T) {
		t.Run("TheSettlementsStoreWriteIsRefused", settleAfterItsStoreWriteIsRefused)
		t.Run("TheRoomsPersistenceIsRefusedFirst", settleAfterTheRoomsPersistenceIsRefused)
	})
}

>>>>>>> theirs
type closedSettlementFixture struct {
	database   *store.Store
	service    *Service
	server     *httptest.Server
	held       *heldStore
	artifactID string
}

func newClosedSettlementFixture(t *testing.T) closedSettlementFixture {
	t.Helper()
	return newClosedSettlementFixtureTo(t, nil)
}

func newClosedSettlementFixtureTo(t *testing.T, logger *slog.Logger) closedSettlementFixture {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed project CORE: %v", err)
	}
	artifactID := uuid.NewString()
	versioned := NewPgVersioned(database)
	versioned.logger = logger
	held := &heldStore{
		VersionedStore: versioned,
		room:           artifactID,
		entered:        make(chan struct{}),
		release:        make(chan struct{}),
	}
	service := New(Deps{
		Store:       database,
		Persistence: held,
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
		Origins:     testOrigins,
		Settle:      time.Hour,
		TestHooks:   closedSettlementTestHooks,
		Logger:      logger,
	})
	testcleanup.Add(t, func() {
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	testcleanup.Add(t, held.let)
	server := newTestServer(t, service)
	createOwedDocument(t, database, service, "CORE-1", artifactID, "spec", closedSettlementText, closedSettlementVersionOne)
	return closedSettlementFixture{database: database, service: service, server: server, held: held, artifactID: artifactID}
}

func (f closedSettlementFixture) settleSoon() {
	if f.service.settle != closedSettlementDelay {
		f.service.settle = closedSettlementDelay
	}
}

func (f closedSettlementFixture) resume(t *testing.T) {
	t.Helper()
	f.settleSoon()
	if err := f.service.resumeOwedSettlements(context.Background(), 0); err != nil {
		t.Fatalf("resume the owed settlements: %v", err)
	}
}

func (f closedSettlementFixture) settlementState() string {
	record := "the service holds no record of the document"
	if state := f.service.lockExistingState(f.artifactID); state != nil {
		failure := "none"
		if state.failed != nil {
			failure = state.failed.Error()
		}
		record = fmt.Sprintf("settle timer armed %t, settlements running %d, generation %d, reloading %t, settle warming %t, settle deferred %t, reads its issue closed %t, failed %s, settlements failed %d",
			f.service.isSettleTimerArmed(state.settle), state.settling, state.roomGeneration, state.reloading,
			state.settleWarming, state.settleDeferred, state.closed, failure, state.settleFailures)
		f.service.unlockState(f.artifactID, state)
	}
	room := "resident false"
	if live := f.service.srv.GetDoc(f.artifactID); live != nil {
		room = "resident true, instance listed false"
		if cursor := f.service.cursorOf(live); cursor != nil {
			room = fmt.Sprintf("resident true, instance holds every update through %d", cursor.heldThrough())
		}
	}
	_, loadHeld := f.service.roomLoads.Load(f.artifactID)
	failures := "unread"
	if count, read := f.roomFailures(); read {
		failures = fmt.Sprint(count)
	}
	room = fmt.Sprintf("%s, load record held %t, room failures %s", room, loadHeld, failures)

	var clock time.Time
	var latest int
	var head int64
	var markedAt, triedAt *time.Time
	var lastActor []byte
	var stored string
	if err := f.database.Pool.QueryRow(context.Background(), `
		select clock_timestamp(),
			(select coalesce(max(number), 0) from artifact_versions where artifact_id = $1),
			(select coalesce(max(version), 0) from doc_updates where artifact_id = $1),
			p.marked_at, p.tried_at, p.last_actor
		from (select 1) one left join doc_settlements_pending p on p.artifact_id = $1
	`, f.artifactID).Scan(&clock, &latest, &head, &markedAt, &triedAt, &lastActor); err != nil {
		stored = fmt.Sprintf("unread: %v", err)
	} else {
		pending := "no pending-settlement row"
		if markedAt != nil {
			tried, actor := "null", "null"
			if triedAt != nil {
				tried = triedAt.Format(time.RFC3339Nano)
			}
			if lastActor != nil {
				actor = string(lastActor)
			}
			pending = fmt.Sprintf("pending-settlement row marked_at %s, tried_at %s, last_actor %s",
				markedAt.Format(time.RFC3339Nano), tried, actor)
		}
		stored = fmt.Sprintf("database clock %s, %s, latest version %d, durable head %d, stored text %s",
			clock.Format(time.RFC3339Nano), pending, latest, head, f.storedText())
	}
	return fmt.Sprintf("the document's settlement state:\n  record: %s\n  room: %s\n  store: %s", record, room, stored)
}

func (f closedSettlementFixture) storedText() string {
	loaded, err := NewPgVersioned(f.database).Load(context.Background(), f.artifactID)
	if err != nil {
		return fmt.Sprintf("unread: %v", err)
	}
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		return fmt.Sprintf("undecodable: %v", err)
	}
	tree, err := treeOf(doc)
	if err != nil {
		return fmt.Sprintf("unreadable: %v", err)
	}
	markdown, err := renderTree(tree)
	if err != nil {
		return fmt.Sprintf("unrendered: %v", err)
	}
	return fmt.Sprintf("%q", markdown)
}

func (f closedSettlementFixture) waitFor(t *testing.T, description string, condition func() bool) {
	t.Helper()
	if !testwait.Holds(roomWait(t), 5*time.Millisecond, condition) {
		t.Fatalf("timed out waiting for %s\n%s", description, f.settlementState())
	}
}

func (f closedSettlementFixture) requireEnds(t *testing.T, peer *docstest.Peer, what string) {
	t.Helper()
	if _, ended := testwait.Received(t, peer.Ended); !ended {
		t.Fatalf("%s: the browser's socket was still open by the test's deadline\n%s", what, f.settlementState())
	}
}

func (f closedSettlementFixture) waitForNoSettlement(t *testing.T) {
	t.Helper()
	waitFor(t, roomWait(t), "no settlement of the document to be armed or running", func() bool {
		state := f.service.lockExistingState(f.artifactID)
		if state == nil {
			return true
		}
		defer f.service.unlockState(f.artifactID, state)
		return state.settling == 0 && !f.service.isSettleTimerArmed(state.settle)
	})
}

func (f closedSettlementFixture) requireSettledFromTheStore(t *testing.T, before int) string {
	t.Helper()
	ctx := context.Background()
	f.waitFor(t, "the closed issue's document to settle and owe no settlement", func() bool {
		owed, err := settlementPending(ctx, f.database.Pool, f.artifactID)
		return err == nil && !owed
	})
	number, markdown, _ := latestDocumentVersion(t, f.database, f.artifactID)
	if number <= before {
		t.Fatalf("the document's latest version is %d, want one past %d: its settlement wrote no version", number, before)
	}
	stored := storedMarkdown(t, f.database, f.artifactID)
	if markdown == "" || stored == "" {
		t.Fatalf("version %d reads %q and the store holds %q, want the document in both", number, markdown, stored)
	}
	if markdown != stored {
		t.Fatalf("version %d reads %q, want the text the store holds, %q", number, markdown, stored)
	}
	indexed := blockIndexAt(t, f.database, f.artifactID)
	if indexed == nil {
		t.Fatalf("the document's block index reads no version, want the settled version %d", number)
	}
	if *indexed != number {
		t.Fatalf("the document's block index reads version %d, want the settled version %d", *indexed, number)
	}
	return markdown
}

func (f closedSettlementFixture) admitBeforeTheClose(t *testing.T) *docstest.Peer {
	t.Helper()
	alice := connectWithScope(t, f.server.URL, f.artifactID, "alice", "read-write", closedSettlementText)
	closeIssueAgo(t, f.database, "CORE-1", 2*time.Minute)
	return alice
}
