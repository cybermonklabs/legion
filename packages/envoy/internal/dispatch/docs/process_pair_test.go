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

// newProcessPairTo is newProcessPairOnClock on the real clock.
func newProcessPairTo(t *testing.T, logger *slog.Logger) processPair {
	t.Helper()
	return newProcessPairOnClock(t, logger, nil)
}

// newProcessPairOnClock is newProcessPair with both processes writing their lines to logger and
// running on serviceClock (newSeededProcessPairOnClock).
func newProcessPairOnClock(t *testing.T, logger *slog.Logger, serviceClock clock.Clock) processPair {
	t.Helper()
	return newProcessPairExpiringOnClock(t, logger, serviceClock, awarenessExpiry)
}

// newProcessPairExpiringOnClock is newProcessPairOnClock with each process's rooms forgetting an
// awareness client they hear nothing from after expiry (Server.AwarenessExpiry), not after the
// awarenessExpiry New gives them. ygo reads that field as it creates each room, and starts the
// room's expiry sweep then: the seeded pair holds no room, and the settlement below loads task
// A's, so the field is set between the two.
func newProcessPairExpiringOnClock(t *testing.T, logger *slog.Logger, serviceClock clock.Clock, expiry time.Duration) processPair {
	t.Helper()
	pair := newSeededProcessPairOnClock(t, "First.\n\nSecond.\n", logger, serviceClock)
	pair.taskA.srv.AwarenessExpiry, pair.taskB.srv.AwarenessExpiry = expiry, expiry
	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	return pair
}

// roomQueryTestWait is what is left of the shared wait, read at each ask (roomQueries.waitEach): a
// query asked late in a test waits no longer than the test has left. Under -timeout 0 it is the
// largest duration the query's timer can take. On a pair's fake clock the query's timer is armed
// at the fake's now plus this duration, a cap that nothing moves the fake past (settleOnFake
// moves it only while no other timer is due before its target): such a query ends with its
// answers, or on its context at the shared give-up.
func roomQueryTestWait(t *testing.T) time.Duration {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return max(time.Until(end), time.Nanosecond)
	}
	return time.Duration(math.MaxInt64)
}

// newSeededProcessPair is the pair on a document seeded with markdown and not settled, which
// leaves task A holding no room of its own: where the room-query tests start. Each process's
// queries wait for the other's answers for what is left of the shared wait when each is asked
// (roomQueryTestWait), not production's roomQueryWait: what the tests over the pair check is what
// an answer holds and what a write does with it, and on a loaded machine an answer can take
// longer than that latency budget to cross Postgres twice.
// TestAMemberThatNeverAnswersCostsTheWaitAndAWarn holds the budget itself.
func newSeededProcessPair(t *testing.T, markdown string) processPair {
	t.Helper()
	return newSeededProcessPairTo(t, markdown, nil)
}

// newSeededProcessPairTo is newSeededProcessPairOnClock on the real clock.
func newSeededProcessPairTo(t *testing.T, markdown string, logger *slog.Logger) processPair {
	t.Helper()
	return newSeededProcessPairOnClock(t, markdown, logger, nil)
}

// newSeededProcessPairOnClock is newSeededProcessPair with both processes, and task B's gated
// store, writing their lines to logger (Deps.Logger) and running on serviceClock (Deps.Clock): a
// nil logger writes them where the default logger points as each is written, and a nil clock is
// the real clock. Each process's socket writes, and ygo's first read of each socket, end at the
// test's give-up: the pair sets each service's srv.PeerWriteTimeout and srv.HandshakeTimeout after
// New to the span New gives for Deps.PeerWriteDeadline (socketWriteTimeout). Each process shuts
// down through docstest.Shutdown (newTestServiceInstanceOnClock, newGatedServiceInstanceOnClock).
func newSeededProcessPairOnClock(t *testing.T, markdown string, logger *slog.Logger, serviceClock clock.Clock) processPair {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA, serverA := newTestServiceInstanceOnClock(t, database, logger, serviceClock)
	taskB, gateB := newGatedServiceInstanceOnClock(t, storetest.SecondProcess(t, database), logger, serviceClock)
	taskA.roomQueries.waitEach = func() time.Duration { return roomQueryTestWait(t) }
	taskB.roomQueries.waitEach = func() time.Duration { return roomQueryTestWait(t) }
	// ygo's real-clock sweeper must not close an idle room on a slow run. Set both timeouts
	// before the first room loads.
	holdRoomsResident(t, taskA)
	holdRoomsResident(t, taskB)
	// Each socket write of the pair's services ends at the test's give-up and not at ygo's ten
	// seconds of the wall clock, and so does ygo's first read of a socket within thirty seconds of
	// its upgrade, so a peer a loaded machine is slow to serve keeps its socket. The bounds are
	// srv.PeerWriteTimeout and srv.HandshakeTimeout, the span New gives for Deps.PeerWriteDeadline
	// (socketWriteTimeout), set here after New. Task A's server already serves, but no socket has
	// connected yet: ygo reads the bounds once a socket upgrades, the write bound at each write on
	// a peer's writer goroutine.
	writes := socketGiveUp(t)
	taskA.srv.PeerWriteTimeout, taskB.srv.PeerWriteTimeout = writes, writes
	taskA.srv.HandshakeTimeout, taskB.srv.HandshakeTimeout = writes, writes
	serverB := newTestServer(t, taskB)
	seedServiceText(t, taskA, artifactID, markdown)
	return processPair{
		database: database, artifactID: artifactID,
		taskA: taskA, serverA: serverA,
		taskB: taskB, serverB: serverB, gateB: gateB,
	}
}

// runRoomSync is runRoomSyncOnClock on the real clock.
func (pair processPair) runRoomSync(t *testing.T) {
	t.Helper()
	pair.runRoomSyncOnClock(t, nil)
}

// runRoomSyncOnClock runs both processes' room sync, as cmd/dispatch does, each on a listener hub
// whose waits run on hubClock (the function runRoomSyncOnClock): each process's listener makes it
// a member (roomSyncMembers) and carries what the other announces.
func (pair processPair) runRoomSyncOnClock(t *testing.T, hubClock clock.Clock) {
	t.Helper()
	runRoomSyncOnClock(t, newRoomSync(pair.taskA), hubClock)
	runRoomSyncOnClock(t, newRoomSync(pair.taskB), hubClock)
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
