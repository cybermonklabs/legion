package docs

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The room cap counts live rooms, and the service forgets a document's state once its room has
// gone: touching more documents than the cap since the service started - opened in the editor,
// read and written through the API - leaves a document nobody has opened openable, and once the
// rooms the editor opened go idle the service's per-document maps hold only the rooms still live.
// Before, the service kept state for every document it had touched and counted it against the
// cap, so the document socket answered every document not touched since the last restart 503.
//
// The editor opens its documents a batch at a time, each batch idling out before the next, as
// documents are opened over a day: what fills the cap is how many were touched, not how many are
// open at once. The rooms idle out at the idle sweeps the test runs itself once each batch has
// left (sweepToLiveRooms). The service's cap is releaseRoomCap, and every count is the cap's: a
// tenth of it written and a tenth read through the API, the cap's worth opened in the editor in
// two batches of half of it, and one document untouched. The written rooms and one batch, the
// most live at one time, stay below the cap, so only a service that counts every document it
// touched fills it. The service's settle delay is an hour, so the settlement each write owes runs
// when the test runs it, once the write is in (SettleNow), and not on its timer.
func TestDocumentsOpenAfterMoreThanTheRoomCapWereTouched(t *testing.T) {
	t.Parallel()
	service, database := newRoomReleaseServiceWith(t, releaseRoomCap, clocktest.Held())
	service.settle = time.Hour
	const written, read, opened, perBatch = releaseRoomCap / 10, releaseRoomCap / 10, releaseRoomCap, releaseRoomCap / 2
	ids := createDocuments(t, database, written+read+opened+1)
	writtenIDs, readIDs, openedIDs := ids[:written], ids[written:written+read], ids[written+read:len(ids)-1]
	untouched := ids[len(ids)-1]
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)

	for _, id := range writtenIDs {
		appendThroughAPI(t, service, id)
		service.SettleNow(id)
	}
	for _, id := range readIDs {
		if _, err := service.Text(context.Background(), id); err != nil {
			t.Fatalf("read document %s: %v", id, err)
		}
	}
	for batch := range slices.Chunk(openedIDs, perBatch) {
		openInEditor(t, service, httpServer.URL, batch)
		sweepToLiveRooms(t, service, "the rooms the editor opened to go idle", written)
	}
	if connection, err := dialDocument(t, httpServer.URL, untouched); err != nil {
		t.Errorf("open a document nobody touched after %d were: %v, want it admitted", len(ids)-1, err)
	} else {
		leaveDocument(connection)
	}
	sweepToLiveRooms(t, service, "the untouched document's room to go idle", written)
	waitForStateToFollowLiveRooms(t, service)
}

// Rooms the API opens - an agent's write, a read that warms the room - with no peer ever joining
// are evicted on the idle schedule too, so touching more documents than the cap through the API
// alone leaves a new document openable and the service's per-document maps empty once they idle,
// at the idle sweeps the test runs itself (sweepToLiveRooms). The service's cap is releaseRoomCap;
// the API touches fifty documents more than it. Its settle delay is an hour, so the settlement each
// write owes runs when the test runs it, once the write is in (SettleNow), and not on its timer.
func TestRoomsTheAPIOpenedReleaseTheCapOnceIdle(t *testing.T) {
	t.Parallel()
	service, database := newRoomReleaseServiceWith(t, releaseRoomCap, clocktest.Held())
	service.settle = time.Hour
	ids := createDocuments(t, database, releaseRoomCap+51)
	touched, untouched := ids[:len(ids)-1], ids[len(ids)-1]
	httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, httpServer.Close)

	for index, id := range touched {
		if index%2 == 0 {
			appendThroughAPI(t, service, id)
			service.SettleNow(id)
			continue
		}
		if _, err := service.docTree(context.Background(), id); err != nil {
			t.Fatalf("warm read of document %s: %v", id, err)
		}
	}
	sweepToLiveRooms(t, service, "the rooms the API opened to go idle", 0)
	connection, err := dialDocument(t, httpServer.URL, untouched)
	if err != nil {
		t.Fatalf("open a document nobody touched after %d were: %v, want it admitted", len(touched), err)
	}
	leaveDocument(connection)
	sweepToLiveRooms(t, service, "the untouched document's room to go idle", 0)
	waitForStateToFollowLiveRooms(t, service)
}

// A document opened and left without an edit never armed a settlement, so its state holds no
// timer, and it goes with its room even while another document's settlement timer sits between its
// registration and its attachment, which the register holds as a nil entry. The test runs no idle
// sweep, and heldRoomIdleTimeout exceeds the package's CI deadlines, so no sweep of ygo's can
// release this state in place of the path the test proves during those runs.
func TestAStateWithNoTimerIsReleasedWhileAnotherRoomArmsOne(t *testing.T) {
	t.Parallel()
	service, _ := newRoomReleaseService(t)
	const id = "00000000-0000-4000-8000-000000000513"
	timerID := service.nextSettleTimer.Add(1)
	service.registerSettleTimer(timerID)
	testcleanup.Add(t, func() { service.unregisterSettleTimer(timerID) })
	state := service.lockState(id)
	service.unlockState(id, state)
	if _, kept := service.rooms.Load(id); kept {
		t.Fatal("a state holding nothing, for a document with no room, was kept while another room's timer was being armed")
	}
}

// A document written through the API whose issue closes before its settlement runs loses that
// settlement's timer to the close (closeRecordLocked), and nothing arms one again on the closed
// room, so its state goes with its room. Its pending-settlement row stays: the resumption settles
// the document from it whether or not the issue reopens (resumeOwedSettlements), as does its
// room's next load. The test runs no idle sweep, and heldRoomIdleTimeout exceeds the package's CI
// deadlines, so no sweep of ygo's stands in for the close during those runs.
func TestClosingAnIssueReleasesItsUnsettledDocuments(t *testing.T) {
	t.Parallel()
	service, database := newRoomReleaseService(t)
	service.settle = time.Hour // the issue closes before any settlement runs
	ctx := context.Background()
	ids := createDocuments(t, database, 3)
	for _, id := range ids {
		appendThroughAPI(t, service, id)
		service.ScheduleSettlement(id)
	}
	if _, err := database.Pool.Exec(ctx, `update issues set closed_at = now() where key = 'DOC-1'`); err != nil {
		t.Fatalf("close the documents' issue: %v", err)
	}
	service.issueOpenChanged(ctx, "DOC-1")
	waitForLiveRooms(t, service, "the closed issue's rooms to close", 0)
	waitForStateToFollowLiveRooms(t, service)
	var owed int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from doc_settlements_pending where artifact_id::text = any($1)
	`, ids).Scan(&owed); err != nil {
		t.Fatalf("read the documents' pending settlements: %v", err)
	}
	if owed != len(ids) {
		t.Fatalf("%d of %d closed documents still owe their settlement, want all", owed, len(ids))
	}
}

// A state forgotten between a lookup finding it and the lookup taking its lock is never the one the
// lookup hands out, so the write the lookup was for lands on the document's current state: here a
// seed's author, which the document's settlement attributes its ask blocks to.
func TestAStateReleasedAsALookupFindsItTakesNoWrite(t *testing.T) {
	t.Parallel()
	service, id := newTestService(t)
	drainsToTheGiveUp(t, service)
	actor := model.Actor{Kind: "session", ID: "seeding-session"}
	released := false
	service.afterStateLookup = func(room string) {
		if room != id || released {
			return
		}
		released = true
		service.releaseIfUnused(room)
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seeding transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	_, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	tree, err := pmdoc.ParseForWrite("", nil)
	if err != nil {
		t.Fatalf("parse the seed tree: %v", err)
	}
	ledger.seeded(id, renderedTree{tree: tree}, actor, true)
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the seeding transaction: %v", err)
	}
	if !released {
		t.Fatal("the seed's credit looked the document's state up without the release in between")
	}
	value, held := service.rooms.Load(id)
	if !held {
		t.Fatal("the seed's author reached no state the service holds")
	}
	state := value.(*roomState)
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.released || state.lastActor == nil || *state.lastActor != actor || !state.unsettled {
		t.Fatalf("the document's state: released=%t lastActor=%v unsettled=%t, want the seed's author waiting for a settlement",
			state.released, state.lastActor, state.unsettled)
	}
}

// releaseRoomCap is the room cap (Deps.MaxLiveRooms) of the tests that touch more documents than
// the cap, a tenth of production's maxLiveRooms: a socket's admission compares the count of rooms
// that hold places with the cap (reserveRoom), and nothing reads the cap's size, so the tests'
// counts, written from it, prove at a hundred what they would at a thousand.
const releaseRoomCap = 100

// newRoomReleaseService holds rooms past the package's CI deadlines (heldRoomIdleTimeout).
// During those runs rooms leave residency only at a close or at an idle sweep the test runs
// itself (sweepIdleRoomsUntil), not at ygo's wall-clock sweeper.
func newRoomReleaseService(t *testing.T) (*Service, *store.Store) {
	t.Helper()
	return newRoomReleaseServiceWith(t, 0, nil)
}

// newRoomReleaseServiceWith is newRoomReleaseService with a room cap of roomCap (Deps.MaxLiveRooms;
// zero is maxLiveRooms). ygo's idle sweeper reads the window (Deps.RoomIdleTimeout) when the first
// room starts it, and New sets it before any. Its cleanup's Shutdown fails the test on a drain cut
// short, so the drain ends where the test gives up (Deps.ShutdownDrainDeadline,
// testwait.GiveUpAt), not at production's ShutdownDrainBudget, a span on the wall clock that a
// loaded machine can outlast.
// Its timers run on serviceClock; nil keeps the real clock.
func newRoomReleaseServiceWith(t *testing.T, roomCap int, serviceClock clock.Clock) (*Service, *store.Store) {
	t.Helper()
	database := storetest.Open(t)
	service := New(Deps{
		Store:                 database,
		Clock:                 serviceClock,
		Events:                events.NewBroker(),
		Identity:              identity.HeaderIdentity{People: store.NewPgPeopleStore(database.Pool, testSigningKey, nil)},
		Origins:               testOrigins,
		Settle:                stagedAhead,
		MaxLiveRooms:          roomCap,
		RoomIdleTimeout:       heldRoomIdleTimeout,
		ShutdownDrainDeadline: clock.DeadlineAt(testwait.GiveUpAt(t)),
	})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service, database
}

// createDocuments creates n documents on issue DOC-1 holding one paragraph, in a few statements:
// each with that paragraph's Proof state stored and a first version matching it, so loading one
// owes no settlement.
func createDocuments(t *testing.T, database *store.Store, n int) []string {
	t.Helper()
	tree, err := pmdoc.Parse("Room cap probe.")
	if err != nil {
		t.Fatalf("parse seed document: %v", err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render seed document: %v", err)
	}
	seed := crdt.New()
	fragment := seed.GetXmlFragment(fragmentName)
	seed.Transact(func(txn *crdt.Transaction) {
		if err := pmdoc.Update(txn, fragment, tree); err != nil {
			t.Errorf("write seed document: %v", err)
		}
	})
	createDocument(t, database, "") // the DOC project and issue DOC-1
	rows, err := database.Pool.Query(context.Background(), `
		with created as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select 'DOC-1', 'DOC', 'room-release-' || g, 'document.md', 'doc', false, '{"kind":"user","id":"alice"}'
			from generate_series(1, $1) g
			returning id
		), seeded as (
			insert into doc_updates (artifact_id, version, update, content_changed)
			select id, 1, $2, true from created
		)
		insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version)
		select id, 1, $3, '[{"kind":"user","id":"alice"}]', 1 from created
		returning artifact_id::text
	`, n, crdt.EncodeStateAsUpdateV1(seed, nil), markdown)
	if err != nil {
		t.Fatalf("create documents: %v", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan created document: %v", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("create documents: %v", err)
	}
	return ids
}

// appendThroughAPI appends a paragraph as the edit route does: an edit joined to a transaction,
// published to the room once it commits.
func appendThroughAPI(t *testing.T, service *Service, id string) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin edit: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	ops := []model.EditOp{{Op: "insert", After: "end", Markdown: "Room cap probe."}}
	if _, err := service.ApplyOps(joined, id, ops, model.Actor{Kind: "session", ID: "agent"}, nil); err != nil {
		t.Fatalf("edit document %s: %v", id, err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit edit of document %s: %v", id, err)
	}
}

// openInEditor opens each document as a browser does, eight at a time, finds its room live and
// leaves. ygo loads a socket's room before it answers the handshake (Server.ServeHTTP's
// getOrCreateRoom, then the upgrade) and evicts no room a socket is joining, so the room of a
// socket the dial returned is live: one that is not fails the open, as a refused socket does. The
// opens run off the test goroutine, so the wait for the last of them is the shared wait
// (testwait.Returns), and a socket that never answers fails the test naming the opens.
func openInEditor(t *testing.T, service *Service, serverURL string, ids []string) {
	t.Helper()
	ctx := testwait.Context(t)
	var refused []error
	testwait.Returns(t, "the editor's opens", func() {
		work := make(chan string)
		failures := make(chan error, len(ids))
		var workers sync.WaitGroup
		for range 8 {
			workers.Add(1)
			go func() {
				defer workers.Done()
				for id := range work {
					connection, err := dialDocumentWithin(ctx, serverURL, id)
					if err != nil {
						failures <- fmt.Errorf("open document %s: %w", id, err)
						continue
					}
					if service.srv.GetDoc(id) == nil {
						failures <- fmt.Errorf("document %s's room was not live once its socket was admitted", id)
					}
					leaveDocument(connection)
				}
			}()
		}
		for _, id := range ids {
			work <- id
		}
		close(work)
		workers.Wait()
		close(failures)
		for err := range failures {
			refused = append(refused, err)
		}
	})
	if len(refused) > 0 {
		t.Errorf("%d of %d editor opens failed; the first: %v", len(refused), len(ids), refused[0])
	}
}

// dialDocument opens id's document socket as a browser does (dialDocumentWithin), under the shared
// wait's give-up (testwait.Context); a refusal names the status it answered.
func dialDocument(t *testing.T, serverURL, id string) (*gws.Conn, error) {
	t.Helper()
	return dialDocumentWithin(testwait.Context(t), serverURL, id)
}

// dialDocumentWithin opens id's document socket as a browser does, through gorilla's default
// dialer less its handshake's 45 s: the handshake ends on the server's answer, and its one bound
// is ctx's deadline, which gorilla puts on the connection while the handshake runs. The server's
// whole admission of the socket, the room's load among it, comes before that answer. A refusal
// names the status it answered.
func dialDocumentWithin(ctx context.Context, serverURL, id string) (*gws.Conn, error) {
	dialer := *gws.DefaultDialer
	dialer.HandshakeTimeout = 0
	connection, response, err := dialer.DialContext(ctx,
		"ws"+strings.TrimPrefix(serverURL, "http")+"/ws/doc/"+id,
		http.Header{"X-Dispatch-User": []string{"alice"}},
	)
	if err != nil {
		status := "no response"
		if response != nil {
			status = response.Status
		}
		return nil, fmt.Errorf("%s: %w", status, err)
	}
	return connection, nil
}

// leaveDocument closes connection as a browser tab does, with a close frame, and waits for the
// server's close in reply. Its callers hand it no t, so it waits as a helper with none does
// (testwait.ReceiveInHelper): the close frame's write and the reads up to the server's close run
// on a goroutine of their own with no deadline, and the wait's one bound is the test binary's
// deadline less testwait's margin. A wait that gives up says so on stderr, and the tab then closes
// its socket without the reply; the server forgets a socket that closes either way.
func leaveDocument(connection *gws.Conn) {
	replied := make(chan struct{})
	go func() {
		defer close(replied)
		_ = connection.WriteControl(gws.CloseMessage, gws.FormatCloseMessage(gws.CloseNormalClosure, ""), time.Time{})
		for {
			if _, _, err := connection.NextReader(); err != nil {
				return
			}
		}
	}()
	_, _ = testwait.ReceiveInHelper("leaveDocument", "the server's close in reply to the tab's", replied)
	_ = connection.Close()
}

// waitForLiveRooms waits until at most most of ygo's rooms are live (Server.Rooms), and fails
// naming what with the count it last read. The rooms it waits on go once a close the test asked
// for ends them.
func waitForLiveRooms(t *testing.T, service *Service, what string, most int) {
	t.Helper()
	testwait.Until(t, what, liveRoomsAtMost(service, most))
}

// sweepToLiveRooms is waitForLiveRooms for rooms that go on the idle schedule: it runs ygo's idle
// sweep itself until at most most of ygo's rooms are live (sweepIdleRoomsUntil).
func sweepToLiveRooms(t *testing.T, service *Service, what string, most int) {
	t.Helper()
	sweepIdleRoomsUntil(t, service, what, liveRoomsAtMost(service, most))
}

// liveRoomsAtMost reads how many of ygo's rooms are live (Server.Rooms), and holds once at most
// most are.
func liveRoomsAtMost(service *Service, most int) func() (int, bool) {
	return func() (int, bool) {
		live := len(service.srv.Rooms())
		return live, live <= most
	}
}

// waitForStateToFollowLiveRooms waits until every map the service keeps per document holds the
// live rooms at most - room state for each live room and nothing else, and nothing in the maps that
// last only while an operation runs - and fails naming what is left when that does not come. ygo
// takes a room out of its map before the room's persistence worker drains and OnUnloadDocument
// releases the state, so this holds a few milliseconds after the room count does.
func waitForStateToFollowLiveRooms(t *testing.T, service *Service) {
	t.Helper()
	testwait.Until(t, "every map the service keeps per document to hold the live rooms at most", func() ([]string, bool) {
		problems := perDocumentStateProblems(service)
		return problems, len(problems) == 0
	})
}

func perDocumentStateProblems(service *Service) []string {
	var problems []string
	live := map[string]bool{}
	for _, room := range service.srv.Rooms() {
		live[room] = true
	}
	states, detached := 0, 0
	service.rooms.Range(func(key, _ any) bool {
		states++
		if !live[key.(string)] {
			detached++
		}
		return true
	})
	if detached > 0 || states != len(live) {
		problems = append(problems, fmt.Sprintf("the service keeps state for %d documents, %d of them with no live room, want state for the %d live rooms alone",
			states, detached, len(live)))
	}
	for name, registry := range map[string]*sync.Map{
		"conditional edit gates": &service.conditionalGates,
		"preloads":               &service.preloads,
		"rebuilds":               &service.rebuilding,
	} {
		registry.Range(func(key, _ any) bool {
			problems = append(problems, fmt.Sprintf("the service's %s keep document %s", name, key))
			return true
		})
	}
	service.suppressMu.Lock()
	suppressed := len(service.suppressed)
	service.suppressMu.Unlock()
	if suppressed != 0 {
		problems = append(problems, fmt.Sprintf("the service holds persistence-suppression slots for %d documents, want none", suppressed))
	}
	service.srv.gatesMu.Lock()
	gates := len(service.srv.gates)
	service.srv.gatesMu.Unlock()
	if gates != 0 {
		problems = append(problems, fmt.Sprintf("the service holds room close gates for %d documents, want none", gates))
	}
	persistence := service.persistence.(*PgVersioned)
	persistence.locksMu.Lock()
	locks := len(persistence.locks)
	persistence.locksMu.Unlock()
	if locks != 0 {
		problems = append(problems, fmt.Sprintf("the document store keeps a room lock for %d documents nothing holds, want none", locks))
	}
	return problems
}
