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

// A closed issue's document settles as an open one's does (settleRoomWithin), whatever armed its
// settlement: a browser's append the store admitted inside the close margin, a room's load, the
// resumption, or the resumption after the close stopped a settlement that was armed. A settlement
// whose room's stored history was replaced under it reloads the room and goes on, and one whose
// room took an update the store refused after the close margin saves nothing of that room and
// leaves the document to the resumption once the room has closed (endOnRefusedUpdate). Each case
// ends on the same three readings (requireSettledFromTheStore): a new version holds the text the
// store holds, the document owes no settlement, and its block index reads that version.

const (
	// closedSettlementParagraph is the owed document's one paragraph, which a browser types over
	// whole (typeOver).
	closedSettlementParagraph = "Stored before the close."
	// closedSettlementText is the owed document's live text, which its store holds.
	closedSettlementText = closedSettlementParagraph + "\n"
	// closedSettlementVersionOne is the owed document's version 1. It is not the live text, so the
	// document's settlement writes a version.
	closedSettlementVersionOne = "Versioned before the document was edited.\n"
	// closedSettlementDelay is the settle delay a test sets once the settlement it waits for may
	// run: the fixture's own delay is an hour, so a settlement armed before then does not run.
	closedSettlementDelay = 20 * time.Millisecond
	// refusedKeystroke is what a browser types after the close margin, which the store refuses.
	refusedKeystroke = "Typed after the close margin."
	// settlementEndedOnRefusal is the line a settlement logs when it ends on an update its closed
	// issue refused (endOnRefusedUpdate).
	settlementEndedOnRefusal = "dispatch: document settlement ended on a room update its closed issue refused"
)

// closedSettlementFixture is one document of issue CORE-1 that owes a settlement, with CORE-1 still
// open: its live text, which its store holds, is closedSettlementText, and its version 1 is
// closedSettlementVersionOne (createOwedDocument). Its seed arms no settlement and loads no room.
// The service serves browsers on server, its settle delay is an hour, and held holds the room's
// next append of a browser's update once a test arms it (holdOneRoomUpdate), until the test lets
// it go.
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

// newClosedSettlementFixtureTo is newClosedSettlementFixture with the service, and the store it
// holds, writing their lines to logger (Deps.Logger); nil writes them where the default logger
// points as each is written.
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
	// Cleanups run in reverse, and Shutdown waits for the room's persistence worker this hold parks.
	testcleanup.Add(t, held.let)
	server := newTestServer(t, service)
	createOwedDocument(t, database, service, "CORE-1", artifactID, "spec", closedSettlementText, closedSettlementVersionOne)
	return closedSettlementFixture{database: database, service: service, server: server, held: held, artifactID: artifactID}
}

// settleSoon sets the service's settle delay to closedSettlementDelay, so the next settlement armed
// runs at once. The delay is written once, before what it arms: the service's goroutines read it.
func (f closedSettlementFixture) settleSoon() {
	if f.service.settle != closedSettlementDelay {
		f.service.settle = closedSettlementDelay
	}
}

// resume runs one settlement-resumption pass that arms the settlement of every document owing one,
// however young its pending row (resumeOwedSettlements), and that settlement runs at once.
func (f closedSettlementFixture) resume(t *testing.T) {
	t.Helper()
	f.settleSoon()
	if err := f.service.resumeOwedSettlements(context.Background(), 0); err != nil {
		t.Fatalf("resume the owed settlements: %v", err)
	}
}

// settlementState is what the service and the store hold of the document's settlement, for the
// failure text of a wait that gave up on it, so a room that failed, an append that never landed
// and a settlement nobody armed read apart. The room's record is read under its lock, as the
// service reads it (lockExistingState): whether its settle timer is armed, the settlements running
// on it, its generation, whether a close is retiring its room for a reload (reloading) or a
// settlement is loading the room (settleWarming), whether a live write took a settlement over
// (settleDeferred), whether it reads the issue closed, its failure, and the settlements it counts
// failed. The room is read after the record's lock is let go: whether a room of the document is
// resident and the durable version that room's instance holds every update through (cursorOf),
// whether the service holds a load's record of the room (roomLoads), and the times a room of the
// document failed (RoomCounters, failRoomLocked). The store's reading is the database's clock, the
// document's pending-settlement row, its latest version, its durable head (doc_updates) and the
// text its stored updates fold to.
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

// storedText is the quoted rendering the document's stored updates fold to, or why it could not
// be read: a diagnostic's reading, which fails no test.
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

// waitFor is waitFor within roomWait, failing with the document's settlement state
// (settlementState) when it gives up.
func (f closedSettlementFixture) waitFor(t *testing.T, description string, condition func() bool) {
	t.Helper()
	if !testwait.Holds(roomWait(t), 5*time.Millisecond, condition) {
		t.Fatalf("timed out waiting for %s\n%s", description, f.settlementState())
	}
}

// requireEnds is requireEnds, failing with the document's settlement state (settlementState). It
// reads the socket's end as true or false (testwait.Received) rather than through
// testwait.Receive, whose give-up fails the test itself, so the state is read and reported when
// the wait gives up.
func (f closedSettlementFixture) requireEnds(t *testing.T, peer *docstest.Peer, what string) {
	t.Helper()
	if _, ended := testwait.Received(t, peer.Ended); !ended {
		t.Fatalf("%s: the browser's socket was still open by the test's deadline\n%s", what, f.settlementState())
	}
}

// waitForNoSettlement waits until no settlement of the document is armed or running: the timer's
// callback has returned, with what follows its settlement (followUpSettlement), and nothing armed
// the settlement again. A settlement that stopped short is run again a settle delay later, so the
// wait goes on through each retry until the retries end or fail the room.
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

// requireSettledFromTheStore waits for the document's settlement after its issue closed and fails
// unless it settled: a version past before holds the text the store holds, the document owes no
// settlement, and its block index reads that version. It answers that version's text.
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

// admitBeforeTheClose connects alice's browser writable while CORE-1 is open, and then closes
// CORE-1 two minutes back in the database alone: nothing calls issueOpenChanged, as on a process
// whose listener has not heard the close, so the room keeps taking alice's keystrokes, and the
// append gate refuses each one the room takes from here on, well past closeMargin
// (observedBeforeClose).
func (f closedSettlementFixture) admitBeforeTheClose(t *testing.T) *docstest.Peer {
	t.Helper()
	alice := connectWithScope(t, f.server.URL, f.artifactID, "alice", "read-write", closedSettlementText)
	closeIssueAgo(t, f.database, "CORE-1", 2*time.Minute)
	return alice
}
