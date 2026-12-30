package docs

import (
	"context"
	"log/slog"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
)

type processPair struct {
	database   *store.Store
	artifactID string
	taskA      *Service
	serverA    *httptest.Server
	taskB      *Service
	serverB    *httptest.Server
	gateB      *gatedAppends

	roomsA, roomsB       *envoybus.Rooms
	traceB               *storetest.StatementRecorder
	busServer            *testnats.Server
	catchUpsA, catchUpsB catchUpNotes
	appendReleasesA      chan string
}

func newProcessPair(t *testing.T) processPair {
	t.Helper()
	return newProcessPairTo(t, nil)
}

func newProcessPairTo(t *testing.T, logger *slog.Logger) processPair {
	t.Helper()
	return newProcessPairOnClock(t, logger, nil)
}

func newProcessPairOnClock(t *testing.T, logger *slog.Logger, serviceClock clock.Clock) processPair {
	t.Helper()
	pair := newSeededProcessPairOnClock(t, "First.\n\nSecond.\n", logger, serviceClock)
	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	return pair
}

func newResidentProcessPair(t *testing.T) processPair {
	t.Helper()
	pair := seededProcessPair(t, "First.\n\nSecond.\n", nil, nil, true)
	settleCurrentGeneration(t, pair.taskA, pair.artifactID)
	return pair
}

func newSeededProcessPair(t *testing.T, markdown string) processPair {
	t.Helper()
	return newSeededProcessPairTo(t, markdown, nil)
}

func newSeededProcessPairTo(t *testing.T, markdown string, logger *slog.Logger) processPair {
	t.Helper()
	return newSeededProcessPairOnClock(t, markdown, logger, nil)
}

func newSeededProcessPairOnClock(t *testing.T, markdown string, logger *slog.Logger, serviceClock clock.Clock) processPair {
	t.Helper()
	return seededProcessPair(t, markdown, logger, serviceClock, false)
}

func seededProcessPair(t *testing.T, markdown string, logger *slog.Logger, serviceClock clock.Clock, residentA bool) processPair {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	deps := testServiceDeps(database)
	deps.TestHooks, deps.Settle, deps.Logger, deps.Clock = testHooksOn, time.Hour, logger, serviceClock
	taskA := newSeamService(t, deps)
	if residentA {
		holdRoomsResident(t, taskA)
	}
	databaseB := storetest.SecondProcess(t, database)
	gateB := newGatedAppends(databaseB, logger)
	deps = testServiceDeps(databaseB)
	deps.Persistence = gateB
	deps.TestHooks, deps.Settle, deps.Logger, deps.Clock = testHooksOn, time.Hour, logger, serviceClock
	taskB := newSeamService(t, deps)
	testcleanup.Add(t, gateB.release)
	waitForAnswers(t, taskA, taskB)
	seedServiceText(t, taskA, artifactID, markdown)
	return processPair{
		database: database, artifactID: artifactID,
		taskA: taskA, serverA: newTestServer(t, taskA),
		taskB: taskB, serverB: newTestServer(t, taskB), gateB: gateB,
	}
}

func waitForAnswers(t *testing.T, tasks ...*Service) {
	t.Helper()
	wait := roomWait(t)
	for _, task := range tasks {
		task.roomAnswerWait = func() time.Duration { return wait }
	}
}

func (pair processPair) runRoomSync(t *testing.T) {
	t.Helper()
	runRoomSync(t, newRoomSync(pair.taskA))
	runRoomSync(t, newRoomSync(pair.taskB))
}

func (pair processPair) openReader(t *testing.T, server *httptest.Server, login string) *docstest.Peer {
	t.Helper()
	reader := connectWriter(t, server.URL, pair.artifactID, login)
	if err := reader.AwaitText(t, peerMarkdown, storedMarkdown(t, pair.database, pair.artifactID)); err != nil {
		t.Fatalf("%s's reader never received the document: %v", login, err)
	}
	return reader
}

func (pair processPair) heldEditOnB(t *testing.T, connection uint64, actor model.Actor, edit func(tree *pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	pair.gateB.hold()
	pair.taskB.addConnection(pair.artifactID, connection, actor)
	editAsPeer(t, pair.taskB, pair.artifactID, edit)
	waitFor(t, roomWait(t), "task B's append of the edit to wait at the gate", func() bool { return pair.gateB.waiting.Load() == 1 })
}

func (pair processPair) leaveTaskABehind(t *testing.T, connection uint64, peer model.Actor, markdown string) {
	t.Helper()
	pair.leaveTaskABehindWith(t, connection, peer, appendBlocks(t, markdown))
}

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

func (pair processPair) replaceTaskAsHistory(t *testing.T) {
	t.Helper()
	if err := pair.taskA.warmLiveDocument(context.Background(), pair.artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	waitForLandedAppends(t, pair.taskA, pair.artifactID)
	replaceStoredHistory(t, pair.database, pair.artifactID, "First.\n\nSecond.\n\nBob's paragraph.\n")
}
