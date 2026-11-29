package docs

import (
	"context"
	"log/slog"
	"math"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The fixture every test of two envoy-dispatch processes on one database runs on: the rooms
// behind the durable head (room_behind_head_test.go), the catch-up (room_catch_up_test.go), the
// room queries (room_query_test.go), the awareness relay (awareness_relay_test.go) and the
// conditional edit queue (conditional_edit_queue_test.go).

// processPair is one document served by two processes: taskA, whose rooms the tests leave behind
// the head, and taskB, the other process, on a pool of its own (storetest.SecondProcess) as a
// second envoy-dispatch task has. serverA and serverB are their document websockets, which the
// catch-up tests (room_catch_up_test.go) and the awareness tests (awareness_relay_test.go)
// connect browsers to. Task B's room appends pass gateB, which is open until a test holds it
// (gatedAppends), so an update task B's room applied stays unstored for as long as a test needs
// (room_query_test.go). Neither process runs room sync; a test that needs it runs it
// (processPair.runRoomSync, runCatchUps).
type processPair struct {
	database   *store.Store
	artifactID string
	taskA      *Service
	serverA    *httptest.Server
	taskB      *Service
	serverB    *httptest.Server
	gateB      *gatedAppends
}

// newProcessPair is the pair on a document of two paragraphs, settled: where most of the tests
// over the pair start.
func newProcessPair(t *testing.T) processPair {
	t.Helper()
	return newProcessPairTo(t, nil)
}

// newProcessPairTo is newProcessPair with both processes writing their lines to logger
// (newSeededProcessPairTo).
func newProcessPairTo(t *testing.T, logger *slog.Logger) processPair {
	t.Helper()
	pair := newSeededProcessPairTo(t, "First.\n\nSecond.\n", logger)
	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	return pair
}

// newProcessPairOn is newProcessPair with both processes on serviceClock (Deps.Clock): each room's
// settlement timer, and every other wait and bound their services keep on that clock, runs on it,
// so a test that hands a clocktest fake runs a settlement where it moves the fake. Each process is
// shut down through the shared wait (docstest.Shutdown), since its drain budget runs on that clock
// too.
func newProcessPairOn(t *testing.T, serviceClock clock.Clock) processPair {
	t.Helper()
	pair := newSeededProcessPairOn(t, "First.\n\nSecond.\n", nil, serviceClock)
	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	return pair
}

// roomQueryTestWait gives each process what is left of the shared wait when its fixture is built.
// The room query takes a duration, not an absolute deadline. Production's roomQueryWait
// is a latency budget: on a loaded machine an answer can take longer to cross Postgres
// twice (INFRA-3904). TestAMemberThatNeverAnswersCostsTheWaitAndAWarn sets that budget
// itself. With -timeout 0, use the largest duration the query's timer can take.
func roomQueryTestWait(t *testing.T) time.Duration {
	t.Helper()
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return max(time.Until(end), time.Nanosecond)
	}
	return time.Duration(math.MaxInt64)
}

// newSeededProcessPair is the pair on a document seeded with markdown and not settled, which
// leaves task A holding no room of its own: where the room-query tests start. Each process's
// queries wait for the other's answers for what is left of the shared wait (roomQueryTestWait),
// not production's roomQueryWait: what the tests over the pair check is what an answer holds and
// what a write does with it, and on a loaded machine an answer can take longer than that latency
// budget to cross Postgres twice, which failed TestAShareHoldsEveryQueuedUpdateOfAPendingBatch
// with no answer at all (dispatch://INFRA-3904). TestAMemberThatNeverAnswersCostsTheWaitAndAWarn
// holds the budget itself.
func newSeededProcessPair(t *testing.T, markdown string) processPair {
	t.Helper()
	return newSeededProcessPairTo(t, markdown, nil)
}

// newSeededProcessPairTo is newSeededProcessPair with both processes, and task B's gated store,
// writing their lines to logger (Deps.Logger); nil writes them where the default logger points as
// each is written.
func newSeededProcessPairTo(t *testing.T, markdown string, logger *slog.Logger) processPair {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA, serverA := newTestServiceInstanceTo(t, database, logger)
	taskB, gateB := newGatedServiceInstanceTo(t, storetest.SecondProcess(t, database), logger)
	return seedProcessPair(t, processPair{
		database: database, artifactID: artifactID,
		taskA: taskA, serverA: serverA,
		taskB: taskB, gateB: gateB,
	}, markdown)
}

// newSeededProcessPairOn is newSeededProcessPairTo with both processes on serviceClock
// (newProcessPairOn): each is newTestServiceInstanceTo's service, and task B's appends pass
// newGatedServiceInstanceTo's gate, on that clock.
func newSeededProcessPairOn(t *testing.T, markdown string, logger *slog.Logger, serviceClock clock.Clock) processPair {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA := newPairProcessOn(t, database, nil, logger, serviceClock)
	second := storetest.SecondProcess(t, database)
	gateB := newGatedAppends(second, logger)
	taskB := newPairProcessOn(t, second, gateB, logger, serviceClock)
	// Registered after task B's shutdown, so it runs first, as newGatedServiceInstanceTo orders
	// the two: a test that fails with the gate held does not leave the shutdown waiting on an
	// append that never comes.
	testcleanup.Add(t, gateB.release)
	return seedProcessPair(t, processPair{
		database: database, artifactID: artifactID,
		taskA: taskA, serverA: newTestServer(t, taskA),
		taskB: taskB, gateB: gateB,
	}, markdown)
}

// newPairProcessOn is one process of a pair on serviceClock (Deps.Clock), its settlements staged
// past the run (stagedAhead) until a test sets a delay of its own, and appends, when set, standing
// in for its document persistence; it is shut down through the shared wait when the test ends.
func newPairProcessOn(t *testing.T, database *store.Store, appends VersionedStore, logger *slog.Logger, serviceClock clock.Clock) *Service {
	t.Helper()
	deps := testServiceDeps(database)
	deps.Persistence = appends
	deps.Settle = stagedAhead
	deps.Clock = serviceClock
	deps.Logger = logger
	service := New(deps)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, testwait.Context(t), service); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	return service
}

// seedProcessPair seeds pair's document with markdown through task A, with each process's room
// queries waiting for roomQueryTestWait (newSeededProcessPair) and task B's document websocket
// served, and returns pair with that websocket.
func seedProcessPair(t *testing.T, pair processPair, markdown string) processPair {
	t.Helper()
	pair.taskA.roomQueries.wait = roomQueryTestWait(t)
	pair.taskB.roomQueries.wait = roomQueryTestWait(t)
	pair.serverB = newTestServer(t, pair.taskB)
	seedServiceText(t, pair.taskA, pair.artifactID, markdown)
	return pair
}

// runRoomSync runs both processes' room sync, as cmd/dispatch does: each process's listener makes
// it a member (roomSyncMembers) and carries what the other announces.
func (pair processPair) runRoomSync(t *testing.T) {
	t.Helper()
	runRoomSync(t, newRoomSync(pair.taskA))
	runRoomSync(t, newRoomSync(pair.taskB))
}

// openReader connects login's reader to the document on server and waits for the document.
func (pair processPair) openReader(t *testing.T, server *httptest.Server, login string) *docstest.Peer {
	t.Helper()
	reader := connectPeer(t, server.URL, pair.artifactID, login)
	if err := reader.AwaitText(t, peerMarkdown, storedMarkdown(t, pair.database, pair.artifactID)); err != nil {
		t.Fatalf("%s's reader never received the document: %v", login, err)
	}
	return reader
}

// heldEditOnB holds task B's appends and has actor's browser on task B make edit, which task B's
// room applies and then waits to store at the gate. actor stays connected to task B's room.
func (pair processPair) heldEditOnB(t *testing.T, connection uint64, actor model.Actor, edit func(tree *pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	pair.gateB.hold()
	pair.taskB.addConnection(pair.artifactID, connection, actor)
	editAsPeer(t, pair.taskB, pair.artifactID, edit)
	testwait.Until(t, "task B's append of the edit to wait at the gate", func() (int32, bool) {
		waiting := pair.gateB.waiting.Load()
		return waiting, waiting == 1
	})
}

// leaveTaskABehind loads task A's room, then has a browser on task B edit the document: task A's
// room holds every update through the head it loaded and not that one, which is the state every
// derived write's gate refuses to write from until a catch-up takes the edit in.
func (pair processPair) leaveTaskABehind(t *testing.T, connection uint64, peer model.Actor, markdown string) {
	t.Helper()
	pair.leaveTaskABehindWith(t, connection, peer, appendBlocks(t, markdown))
}

// leaveTaskABehindWith is leaveTaskABehind for a browser edit other than an appended block.
func (pair processPair) leaveTaskABehindWith(t *testing.T, connection uint64, peer model.Actor, edit func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	editAsBrowserPeer(t, pair.taskB, pair.artifactID, connection, peer, edit)
	waitForLandedAppends(t, pair.taskB, pair.artifactID)
	if behind := roomBehind(t, pair.taskA, pair.artifactID); !behind {
		t.Fatal("task A's room stands at the head after task B's edit, so nothing here is tested")
	}
}

// replaceTaskAsHistory loads task A's room and then replaces the document's stored history under
// it, as a rebuild on the other process does (replaceStoredHistory), with the seeded text and Bob's
// paragraph: no stored row the room could take in leads from what it holds to the new head, so it
// is closed and reloaded rather than caught up.
func (pair processPair) replaceTaskAsHistory(t *testing.T) {
	t.Helper()
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	replaceStoredHistory(t, pair.database, pair.artifactID, "First.\n\nSecond.\n\nBob's paragraph.\n")
}
