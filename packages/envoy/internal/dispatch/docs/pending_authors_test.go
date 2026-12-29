package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func pendingAuthorRows(t *testing.T, database *store.Store, artifactID string) []model.Actor {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select actor from doc_pending_authors where artifact_id = $1 order by actor_kind, actor_id
	`, artifactID)
	if err != nil {
		t.Fatalf("read the document's pending authors: %v", err)
	}
	defer rows.Close()
	var actors []model.Actor
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan a pending author: %v", err)
		}
		var actor model.Actor
		if err := json.Unmarshal(raw, &actor); err != nil {
			t.Fatalf("decode a pending author: %v", err)
		}
		actors = append(actors, actor)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the document's pending authors: %v", err)
	}
	return actors
}

func commitNamedVersion(t *testing.T, service *Service, artifactID string, actor model.Actor) model.Version {
	t.Helper()
	result, err := namedVersion(t, service, artifactID, actor.ID+"'s version", actor)
	if err != nil {
		t.Fatalf("name %s's version: %v", actor.ID, err)
	}
	return result.Version
}

func editAsConnectedPeer(t *testing.T, service *Service, artifactID string, connection uint64, actor model.Actor, edit func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("warm the room for %s's edit: %v", actor.ID, err)
	}
	service.addConnection(artifactID, connection, actor)
	editAsPeer(t, service, artifactID, edit)
	service.removeConnection(artifactID, connection)
}

func editAsBrowserPeer(t *testing.T, service *Service, artifactID string, connection uint64, actor model.Actor, edit func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	ctx := context.Background()
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("warm the room for %s's edit: %v", actor.ID, err)
	}
	service.addConnection(artifactID, connection, actor)
	peer := editAsPeer(t, service, artifactID, edit)
	service.removeConnection(artifactID, connection)
	resendUntilStored(t, service, artifactID, connection, actor, peer)
}

func resendUntilStored(t *testing.T, service *Service, artifactID string, connection uint64, actor model.Actor, peer *crdt.Doc) {
	t.Helper()
	ctx := context.Background()
	state := crdt.EncodeStateAsUpdateV1(peer, nil)
	for range 5 {
		quiet, cancel := context.WithTimeout(ctx, roomWait(t))
		_ = service.waitForPendingUpdates(quiet, artifactID)
		_ = service.waitForDurableAppends(quiet, artifactID)
		cancel()
		if storedHoldsPeerEdit(t, service.store, artifactID, peer) {
			return
		}
		if err := service.awaitRoomRecovery(ctx, artifactID); err != nil {
			t.Fatalf("wait for the room %s's browser was closed from: %v", actor.ID, err)
		}
		if err := service.warmLiveDocument(ctx, artifactID); err != nil {
			t.Fatalf("reload the room for %s's resent edit: %v", actor.ID, err)
		}
		service.addConnection(artifactID, connection, actor)
		var applyErr error
		if err := service.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, _ func(func(*crdt.Transaction))) {
			applyErr = crdt.ApplyUpdateV1(doc, state, "peer")
		}); err != nil && !errors.Is(err, websocket.ErrNoChanges) {
			t.Fatalf("resend %s's edit to the reloaded room: %v", actor.ID, err)
		}
		service.removeConnection(artifactID, connection)
		if applyErr != nil {
			t.Fatalf("apply %s's resent edit: %v", actor.ID, applyErr)
		}
	}
	t.Fatalf("%s's edit never reached the store, resent five times", actor.ID)
}

func storedHoldsPeerEdit(t *testing.T, database *store.Store, artifactID string, peer *crdt.Doc) bool {
	t.Helper()
	loaded, err := NewPgVersioned(database).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load the stored document: %v", err)
	}
	stored := newDocumentCopy()
	if len(loaded.Update) > 0 {
		if err := crdt.ApplyUpdateV1(stored, loaded.Update, nil); err != nil {
			t.Fatalf("decode the stored document: %v", err)
		}
	}
	have := stored.StateVector()
	for client, clock := range peer.StateVector() {
		if have[client] < clock {
			return false
		}
	}
	return true
}

func waitForLandedAppends(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	awaitRoomAppends(t, service, artifactID, "reach persistence", service.waitForPendingUpdates)
	awaitRoomAppends(t, service, artifactID, "become durable", service.waitForDurableAppends)
}

func awaitAppendLandedOrQueued(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	ctx := context.Background()
	waitFor(t, roomWait(t), "the room's update to land or wait for the document lock", func() bool {
		return !service.hasPendingUpdates(artifactID) &&
			(!service.hasDurableAppend(artifactID) || lockWaits(t, ctx, service.store, "%pg_advisory_xact_lock(hashtext%") > 0)
	})
}

func countVersionAuthor(t *testing.T, database *store.Store, artifactID string, actor model.Actor) int {
	t.Helper()
	listed := 0
	for number := 2; number < nextVersionNumber(t, database, artifactID); number++ {
		if slices.Contains(versionAuthors(t, database, artifactID, number), actor) {
			listed++
		}
	}
	return listed
}

func TestASettlementsListedEditIsNotOwedAgainWhenItsHeldAppendLands(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	bob := model.Actor{Kind: "session", ID: "bob-session"}
	writeThroughLedger(t, service, artifactID, agent, "Agent's paragraph.\n", withoutVersion)
	waitForLandedAppends(t, service, artifactID)
	service.addConnection(artifactID, 1, alice)
	release := holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, appendBlocks(t, "Alice's paragraph.\n"))

	before := latestVersionNumber(t, service, artifactID)
	settleNow(service, artifactID)
	settled := latestVersionNumber(t, service, artifactID)
	if settled != before+1 {
		t.Fatalf("latest version = %d, want %d, the settlement's", settled, before+1)
	}
	if authors := versionAuthors(t, service.store, artifactID, settled); !slices.Equal(authors, []model.Actor{agent, alice}) {
		t.Fatalf("the settlement's version lists %+v, want %+v and %+v", authors, agent, alice)
	}
	stored := storedUpdateCount(t, service.store, artifactID)
	release()
	waitForLandedAppends(t, service, artifactID)
	if after := storedUpdateCount(t, service.store, artifactID); after != stored {
		t.Fatalf("alice's held append left %d stored updates, want %d: the settlement stored her edit", after, stored)
	}
	service.removeConnection(artifactID, 1)

	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict the room: %v", err)
	}
	restarted, _ := newTestServiceInstance(t, service.store)
	writeThroughLedger(t, restarted, artifactID, bob, "Bob's paragraph.\n", withNamedVersion)
	if authors := latestVersionAuthors(t, restarted, artifactID); !slices.Equal(authors, []model.Actor{bob}) {
		t.Fatalf("the restarted process's version lists %+v, want %+v alone: version %d listed alice", authors, bob, settled)
	}
	if owed := pendingAuthorRows(t, service.store, artifactID); len(owed) != 0 {
		t.Fatalf("pending authors = %+v, want none", owed)
	}
}

func TestABrowserEditBeforeAVersionCommitsLeavesOnlyItsOwnAuthorOwed(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	versioner := model.Actor{Kind: "session", ID: "versioner-session"}
	editAsConnectedPeer(t, service, artifactID, 1, alice, appendBlocks(t, "Alice's paragraph.\n"))
	waitForLandedAppends(t, service, artifactID)

	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the named version: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	named, err := service.NamedVersion(joined, artifactID, "versioner's version", versioner)
	if err != nil {
		t.Fatalf("name the version: %v", err)
	}
	if !slices.Contains(named.Version.Authors, alice) {
		t.Fatalf("the named version lists %+v, want alice", named.Version.Authors)
	}
	editAsConnectedPeer(t, service, artifactID, 2, bob, appendBlocks(t, "Bob's paragraph.\n"))
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the named version: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)

	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionNumber(t, service, artifactID); latest != named.Version.Number+1 {
		t.Fatalf("latest version = %d, want %d, the settlement's", latest, named.Version.Number+1)
	}
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Equal(authors, []model.Actor{bob}) {
		t.Fatalf("the settlement's version lists %+v, want %+v alone: alice was listed on version %d", authors, bob, named.Version.Number)
	}
}

func TestTwoProcessesListEveryEditorOnExactlyOneVersionForSeedsThatFailed(t *testing.T) {
	t.Parallel()
	for _, seed := range []int64{1792831380700443036, 1792844341416325912, 1793084442294211495} {
		t.Run(strconv.FormatInt(seed, 10), func(t *testing.T) { playTwoProcesses(t, seed) })
	}
}

func playTwoProcesses(t *testing.T, seed int64) {
	t.Helper()
	random := rand.New(rand.NewPCG(uint64(seed), 0))

	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA, _ := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, database)
	seedServiceText(t, taskA, artifactID, "First.\n\nSecond.\n")
	tasks := []*Service{taskA, taskB}
	names := []string{"A", "B"}

	var peers []model.Actor
	var connection atomic.Uint64
	const steps = 24
	for step := range steps {
		index := random.IntN(2)
		task, name := tasks[index], names[index]
		switch op := random.IntN(6); {
		case op < 3:
			peer := model.Actor{Kind: "user", ID: fmt.Sprintf("peer-%02d", len(peers))}
			peers = append(peers, peer)
			t.Logf("step %d: %s edits on task %s", step, peer.ID, name)
			editAsBrowserPeer(t, task, artifactID, connection.Add(1), peer, appendBlocks(t, peer.ID+"'s paragraph.\n"))
			waitForLandedAppends(t, task, artifactID)
		case op == 3:
			t.Logf("step %d: task %s names a version", step, name)
			commitNamedVersion(t, task, artifactID, model.Actor{Kind: "session", ID: "versioner-" + name})
		case op == 4:
			t.Logf("step %d: task %s settles", step, name)
			settleCurrentGeneration(t, task, artifactID)
		default:
			t.Logf("step %d: task %s evicts its room", step, name)
			if err := task.Evict(context.Background(), artifactID); err != nil {
				t.Fatalf("step %d: evict task %s's room: %v", step, name, err)
			}
		}
	}
	for index, task := range tasks {
		commitNamedVersion(t, task, artifactID, model.Actor{Kind: "session", ID: "sweeper-" + names[index]})
	}

	for _, peer := range peers {
		if listed := countVersionAuthor(t, database, artifactID, peer); listed != 1 {
			t.Errorf("%s is listed on %d versions, want exactly one", peer.ID, listed)
		}
	}
	if owed := pendingAuthorRows(t, database, artifactID); len(owed) != 0 {
		t.Errorf("pending authors after the last versions = %+v, want none", owed)
	}
}

func arrangeNoVersionSettlement(t *testing.T, service *Service, artifactID string, alice model.Actor) {
	t.Helper()
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	before := latestVersionNumber(t, service, artifactID)
	editAsConnectedPeer(t, service, artifactID, 1, alice, appendBlocks(t, "x\n"))
	editAsConnectedPeer(t, service, artifactID, 1, alice, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:len(tree.Children)-1]
		return tree
	})
	waitForLandedAppends(t, service, artifactID)
	service.settle = 0
	service.ScheduleSettlement(artifactID)
	waitFor(t, 30*time.Second, "the no-version settlement to commit", func() bool {
		owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
		return err == nil && !owed
	})
	if latest := latestVersionNumber(t, service, artifactID); latest != before {
		t.Fatalf("latest version = %d after alice typed and deleted, want %d: the settlement wrote one", latest, before)
	}
}

func TestAnAuthorANoVersionSettlementDidNotListSurvivesARestart(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "session", ID: "bob-session"}
	arrangeNoVersionSettlement(t, service, artifactID, alice)

	restarted, _ := newTestServiceInstance(t, service.store)
	writeThroughLedger(t, restarted, artifactID, bob, "Bob's paragraph.\n", withNamedVersion)
	if authors := latestVersionAuthors(t, restarted, artifactID); !slices.Equal(authors, []model.Actor{bob, alice}) {
		t.Fatalf("the restarted process's version lists %+v, want %+v and %+v", authors, bob, alice)
	}
}

// If this test fails because it is brittle, delete it.
func TestARoomWhoseSettlementWroteNoVersionIsReleasedWhenIdle(t *testing.T) {
	t.Parallel()
	service, database := newRoomReleaseService(t)
	artifactID := createDocument(t, database, "# First")
	arrangeNoVersionSettlement(t, service, artifactID, model.Actor{Kind: "user", ID: "alice"})

	waitFor(t, 30*time.Second, "the idle room to be evicted", func() bool {
		sweepIdleRoomsNow(service)
		return service.srv.GetDoc(artifactID) == nil && !slices.Contains(service.srv.Rooms(), artifactID)
	})
	waitFor(t, 10*time.Second, "the evicted room's state to be released", func() bool {
		_, held := service.rooms.Load(artifactID)
		return !held
	})
}

func TestAnAuthorAnotherProcessLandedIsListedOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA, _ := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, database)
	seedServiceText(t, taskA, artifactID, "First.\n\nSecond.\n")
	alice := model.Actor{Kind: "user", ID: "alice"}
	editAsConnectedPeer(t, taskB, artifactID, 1, alice, appendBlocks(t, "Alice's paragraph.\n"))
	waitForLandedAppends(t, taskB, artifactID)

	onA := commitNamedVersion(t, taskA, artifactID, model.Actor{Kind: "session", ID: "versioner-A"})
	if !slices.Contains(onA.Authors, alice) {
		t.Fatalf("task A's version lists %+v, want alice, whose edit landed", onA.Authors)
	}
	onB := commitNamedVersion(t, taskB, artifactID, model.Actor{Kind: "session", ID: "versioner-B"})
	if slices.Contains(onB.Authors, alice) {
		t.Fatalf("task B's next version lists %+v, want no alice: task A's version %d listed her", onB.Authors, onA.Number)
	}
}

func TestALoadNeverWaitsForTheDocumentLock(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	writeThroughLedger(t, service, artifactID, model.Actor{Kind: "session", ID: "writer-session"}, "Writer's paragraph.\n", withoutVersion)
	if owed, err := settlementPending(context.Background(), service.store.Pool, artifactID); err != nil || !owed {
		t.Fatalf("the document owes a settlement = %v (%v), want true", owed, err)
	}
	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict the room: %v", err)
	}

	ctx := context.Background()
	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the lock holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, artifactID); err != nil {
		t.Fatalf("hold the document lock: %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
	testcleanup.Add(t, server.Close)
	browser := connectPeer(t, server.URL, artifactID, "reader")
	if err := browser.AskForDocument(); err != nil {
		t.Fatalf("ask the room for its document: %v", err)
	}
	select {
	case <-browser.Answers:
	case <-browser.Ended:
		t.Fatal("the socket closed before the room sent its document")
	case <-testwait.Context(t).Done():
		t.Fatal("the cold room did not load by the test's give-up while another transaction held the document lock")
	}
}

func TestAnUploadClearsOnlyTheEditsItsForkHeld(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	uploader := model.Actor{Kind: "session", ID: "uploader-session"}
	editAsConnectedPeer(t, service, artifactID, 1, bob, appendBlocks(t, "Bob's paragraph.\n"))
	waitForLandedAppends(t, service, artifactID)

	edited := false
	service.afterForkRead = func(room string) {
		if room != artifactID || edited {
			return
		}
		edited = true
		editAsConnectedPeer(t, service, artifactID, 2, alice, appendBlocks(t, "Alice's paragraph.\n"))
		awaitAppendLandedOrQueued(t, service, artifactID)
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the upload: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	const uploaded = "First.\n\nSecond, uploaded.\n"
	if _, err := service.ReplaceText(joined, artifactID, uploaded, uploader, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("upload the replacement: %v", err)
	}
	service.afterForkRead = nil
	if !edited {
		t.Fatal("the upload's fork never read the room")
	}
	number := nextVersionNumber(t, service.store, artifactID)
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, $4)
	`, artifactID, number, uploaded, []model.Actor{uploader}); err != nil {
		t.Fatalf("insert the upload's version: %v", err)
	}
	ledger.WroteVersion(artifactID, model.Version{Number: number, Authors: []model.Actor{uploader}})
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the upload: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	if owed := pendingAuthorRows(t, service.store, artifactID); slices.Contains(owed, bob) {
		t.Fatalf("pending authors after the upload = %+v, want no bob: his edit was in its fork", owed)
	}

	next := commitNamedVersion(t, service, artifactID, model.Actor{Kind: "session", ID: "versioner-session"})
	if !slices.Contains(next.Authors, alice) || slices.Contains(next.Authors, bob) {
		t.Fatalf("the version after the upload lists %+v, want alice and not bob", next.Authors)
	}
}

func TestAnUploadOnOneProcessClearsTheAuthorItReadFromTheStore(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA, _ := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, database)
	seedServiceText(t, taskA, artifactID, "First.\n\nSecond.\n")
	ctx := context.Background()
	if err := taskA.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	uploader := model.Actor{Kind: "session", ID: "uploader-on-task-a"}
	editAsConnectedPeer(t, taskB, artifactID, 1, bob, appendBlocks(t, "Bob's paragraph.\n"))
	waitForLandedAppends(t, taskB, artifactID)
	if owed := pendingAuthorRows(t, database, artifactID); !slices.Contains(owed, bob) {
		t.Fatalf("pending authors before the upload = %+v, want bob, whose edit landed on task B", owed)
	}

	const uploaded = "First.\n\nSecond, uploaded on task A.\n"
	uploadOn(t, taskA, artifactID, uploaded, uploader)
	if owed := pendingAuthorRows(t, database, artifactID); len(owed) != 0 {
		t.Fatalf("pending authors after task A's upload = %+v, want none: the stored document it replaced held his edit", owed)
	}
	if stored := storedMarkdown(t, database, artifactID); stored != uploaded {
		t.Fatalf("the stored document after the upload = %q, want %q", stored, uploaded)
	}

	taskC, _ := newTestServiceInstance(t, database)
	commitNamedVersion(t, taskC, artifactID, model.Actor{Kind: "session", ID: "versioner-on-task-c"})
	if listed := countVersionAuthor(t, database, artifactID, bob); listed != 0 {
		t.Fatalf("bob is listed on %d versions, want none: the upload that replaced his paragraph took his row", listed)
	}
}

//nolint:paralleltest // alone under the race detector it holds 547 MB of live heap after a collection (build-cluster run legion-race-docssoak-1); with the detector's shadow of it that is about three times as much, so beside the package's other tests it would take the binary past the memory its race targets reserve (resources:memory in BUILD.bazel).
func TestARoomsHeldUpdatesStayBoundedAcrossManyAppendsAndAnUpload(t *testing.T) {
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA, _ := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, database)
	seedServiceText(t, taskA, artifactID, "First.\n\nSecond.\n")
	if err := taskA.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	live := taskA.srv.GetDoc(artifactID)
	instance := taskA.instanceOf(live)
	if instance == nil {
		t.Fatal("task A's room lists no record of the updates it holds")
	}
	hold := &instance.hold
	keepResident := func() {
		t.Helper()
		if err := taskA.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("keep task A's room resident: %v", err)
		}
		if taskA.srv.GetDoc(artifactID) != live {
			t.Fatal("task A's room was evicted and reloaded during the appends")
		}
	}
	alice := model.Actor{Kind: "user", ID: "alice-on-task-a"}
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	const appends = 1_000
	for index := range appends {
		credited := creditOf(nil)
		switch index {
		case appends / 2:
			credited = nil
		case appends * 3 / 4:
			credited = creditOf(&alice, alice)
		}
		appendCreditedTo(t, taskA, artifactID, credited, instance)
		if index%200 == 0 {
			keepResident()
		}
	}
	keepResident()
	t.Logf("before the upload: %d held entries past the loaded head", heldEntries(hold))

	uploadOn(t, taskA, artifactID, "First.\n\nSecond, uploaded on task A.\n", model.Actor{Kind: "session", ID: "uploader-on-task-a"})
	held := heldEntries(hold)
	t.Logf("after the upload: %d held entries past the loaded head", held)
	if held > 1 {
		t.Fatalf("task A's room holds %d entries past its loaded head after the upload, want at most 1", held)
	}
	if owed := pendingAuthorRows(t, database, artifactID); len(owed) != 0 {
		t.Fatalf("pending authors after the upload = %+v, want none: the upload's room held every one of their appends", owed)
	}
	appendCreditedTo(t, taskB, artifactID, creditOf(&bob, bob), nil)
	if owed := pendingAuthorRows(t, database, artifactID); !slices.Equal(owed, []model.Actor{bob}) {
		t.Fatalf("pending authors after task B's append = %+v, want bob alone", owed)
	}
}

func heldEntries(hold *roomHold) int {
	hold.mu.Lock()
	defer hold.mu.Unlock()
	return len(hold.since)
}

// If this test fails because it is brittle, delete it.
func TestUpsertPendingAuthorsRefusesAnAuthorNamedTwiceAtOneUpdate(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	bob := model.Actor{Kind: "user", ID: "bob"}
	carol := model.Actor{Kind: "user", ID: "carol"}
	ctx := context.Background()
	write := func(authors []pendingAuthor) error {
		t.Helper()
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer tx.Rollback(ctx)
		if err := upsertPendingAuthors(ctx, tx, artifactID, authors); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		return nil
	}
	repeated := []pendingAuthor{{actor: carol, writtenThrough: 3}, {actor: bob, writtenThrough: 4}, {actor: bob, writtenThrough: 4}}
	_, err := pendingAuthorsStatement(artifactID, repeated)
	t.Logf("a repeated pair: %v", err)
	if err == nil {
		t.Fatal("the statement for bob twice at update 4 was built, want a refusal before any SQL is sent")
	}
	if strings.Contains(err.Error(), bob.ID) {
		t.Fatalf("the refusal %q names the repeated author's id, which can be a person's login", err)
	}
	err = write(repeated)
	if err == nil {
		t.Fatal("upsert with bob twice at update 4 succeeded, want a refusal")
	}
	if strings.Contains(err.Error(), bob.ID) {
		t.Fatalf("the refusal %q names the repeated author's id, which can be a person's login", err)
	}
	if owed := pendingAuthorRows(t, service.store, artifactID); len(owed) != 0 {
		t.Fatalf("pending authors after the refused upsert = %+v, want none", owed)
	}
	if err := write([]pendingAuthor{{actor: bob, writtenThrough: 4}, {actor: bob, writtenThrough: 5}}); err != nil {
		t.Fatalf("upsert bob at two updates: %v", err)
	}
	if owed := pendingAuthorRows(t, service.store, artifactID); !slices.Equal(owed, []model.Actor{bob, bob}) {
		t.Fatalf("pending authors after bob at two updates = %+v, want his two rows", owed)
	}
}

func TestAJoinedWritesAuthorsAreRecordedByTheAppendsThatCreditedThem(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	first := model.Actor{Kind: "session", ID: "first-session"}
	second := model.Actor{Kind: "session", ID: "second-session"}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the writes: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ReplaceText(joined, artifactID, "First, once.\n\nSecond.\n", first, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("first actor's write: %v", err)
	}
	if _, err := service.ReplaceText(joined, artifactID, "First, once.\n\nSecond, twice.\n", second, joinedDocumentToken(t, joined, service, artifactID)); err != nil {
		t.Fatalf("second actor's write: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	writtenBy := func(actor model.Actor) int64 {
		var version int64
		if err := service.store.Pool.QueryRow(ctx, `
			select written_through from doc_pending_authors where artifact_id = $1 and actor_kind = $2 and actor_id = $3
		`, artifactID, actor.Kind, actor.ID).Scan(&version); err != nil {
			t.Fatalf("read %s's pending row: %v", actor.ID, err)
		}
		return version
	}
	var head int64
	if err := service.store.Pool.QueryRow(ctx, `select max(version) from doc_updates where artifact_id = $1`, artifactID).Scan(&head); err != nil {
		t.Fatalf("read the document's head: %v", err)
	}
	if got := []int64{writtenBy(first), writtenBy(second)}; got[0] != head-1 || got[1] != head {
		t.Fatalf("pending rows written through %v, want [%d %d]: each actor's own append", got, head-1, head)
	}
}

type refusedCommitTx struct {
	pgx.Tx
}

func (tx refusedCommitTx) Commit(ctx context.Context) error {
	if err := tx.Tx.Rollback(ctx); err != nil {
		return err
	}
	return errors.New("injected commit refusal")
}

func beginRefusedAtItsStep(t *testing.T, service *Service) pgx.Tx {
	t.Helper()
	refuse := func(context.Context, pgx.Tx) error { return errors.New("a step refused the transaction") }
	tx, err := service.store.Pool.Begin(store.WithFenceStep(context.Background(), refuse))
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func TestAFailedUploadLeavesItsRoomsHeldUpdatesAsTheyWere(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA, _ := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, database)
	seedServiceText(t, taskA, artifactID, "First.\n\nSecond.\n")
	ctx := context.Background()
	if err := taskA.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load task A's room: %v", err)
	}
	instance := taskA.instanceOf(taskA.srv.GetDoc(artifactID))
	if instance == nil {
		t.Fatal("task A's room lists no record of the updates it holds")
	}
	hold := &instance.hold
	alice := model.Actor{Kind: "user", ID: "alice-on-task-a"}
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	carol := model.Actor{Kind: "user", ID: "carol-on-task-a"}
	appendCreditedTo(t, taskA, artifactID, creditOf(nil), instance)
	appendCreditedTo(t, taskA, artifactID, creditOf(&alice, alice), instance)
	appendCreditedTo(t, taskA, artifactID, nil, instance)
	appendCreditedTo(t, taskA, artifactID, creditOf(&carol, carol), instance)
	before := hold.snapshot()
	if len(before.since) != 1 {
		t.Fatalf("task A's room holds %v past its loaded head %d, want carol's append alone", before.since, before.through)
	}

	tx, err := taskA.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the failing upload: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := taskA.Join(ctx, refusedCommitTx{Tx: tx})
	const uploaded = "First.\n\nSecond, uploaded on task A.\n"
	uploader := model.Actor{Kind: "session", ID: "uploader-on-task-a"}
	if _, err := taskA.ReplaceText(joined, artifactID, uploaded, uploader, liveDocumentToken(t, taskA, artifactID)); err != nil {
		t.Fatalf("upload the replacement: %v", err)
	}
	number := nextVersionNumber(t, taskA.store, artifactID)
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, $4)
	`, artifactID, number, uploaded, []model.Actor{uploader}); err != nil {
		t.Fatalf("insert the upload's version: %v", err)
	}
	ledger.WroteVersion(artifactID, model.Version{Number: number, Authors: []model.Actor{uploader}})
	if err := ledger.Commit(ctx); err == nil {
		t.Fatal("the upload's commit succeeded, want the injected refusal")
	}
	ledger.Discard()
	if after := hold.snapshot(); after.through != before.through || !slices.Equal(after.since, before.since) {
		t.Fatalf("task A's room holds %v past %d after the failed upload, want %v past %d as before it", after.since, after.through, before.since, before.through)
	}
	if owed := pendingAuthorRows(t, database, artifactID); !slices.Equal(owed, []model.Actor{alice, carol}) {
		t.Fatalf("pending authors after the failed upload = %+v, want alice and carol: nothing committed", owed)
	}

	if err := taskA.awaitRoomRecovery(ctx, artifactID); err != nil {
		t.Fatalf("await task A's room's recovery: %v", err)
	}
	appendCreditedTo(t, taskB, artifactID, creditOf(&bob, bob), nil)
	if err := taskA.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("reload task A's room: %v", err)
	}
	dave := model.Actor{Kind: "user", ID: "dave-on-task-b"}
	appendCreditedTo(t, taskB, artifactID, creditOf(&dave, dave), nil)
	uploadOn(t, taskA, artifactID, "First.\n\nSecond, uploaded again on task A.\n", uploader)
	if owed := pendingAuthorRows(t, database, artifactID); len(owed) != 0 {
		t.Fatalf("pending authors after the upload that committed = %+v, want none: it was made on the stored document, which holds every append", owed)
	}
}

// A commit that a step refused before its COMMIT (a *store.BeforeCommitError, as the Legion
// fence's step refuses one) is known to have rolled back, which a commit that failed otherwise is
// not: the room the write was made on does not fail, holds its text, and stands where it stood with
// none of the write's versions in flight, the write's slot is released, and the room still stores
// what a browser types. A commit that failed otherwise still fails the room, which reloads the
// durable document (TestFailedLiveWritesReloadTheDurableDocument).
func TestACommitRefusedBeforeItsCOMMITLeavesItsRoomAsItWas(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fails bool
	}{
		{name: "refused before its COMMIT"},
		{name: "failed at its COMMIT", fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.hooks = newTestHooks()
			seedServiceText(t, service, artifactID, "before")
			ctx := context.Background()
			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			live := service.srv.GetDoc(artifactID)
			cursor := service.cursorOf(live)
			if cursor == nil {
				t.Fatal("the room keeps no cursor")
			}
			through, above := cursor.held()
			var tx pgx.Tx
			if row.fails {
				plain, err := service.store.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the write: %v", err)
				}
				defer func() { _ = plain.Rollback(ctx) }()
				tx = refusedCommitTx{Tx: plain}
			} else {
				tx = beginRefusedAtItsStep(t, service)
			}
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "before", With: "after"}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
				t.Fatalf("apply the write: %v", err)
			}
			write := ledger.live[artifactID]
			if write == nil || write.point.cursor != cursor || len(write.versions) == 0 {
				t.Fatal("the write appended no update on the room's own fork, so its commit advances no cursor of the room")
			}
			err := ledger.Commit(ctx)
			counters, countErr := service.RoomCounters(artifactID)
			if countErr != nil {
				t.Fatalf("read the room's counters: %v", countErr)
			}
			if row.fails {
				if err == nil || errors.As(err, new(*store.BeforeCommitError)) || counters.RoomFailures != 1 {
					t.Fatalf("the commit answered %v and failed %d rooms, want its failure and the room failed", err, counters.RoomFailures)
				}
				return
			}
			if !errors.As(err, new(*store.BeforeCommitError)) {
				t.Fatalf("the commit answered %v, want the step's refusal", err)
			}
			if counters.RoomFailures != 0 {
				t.Fatalf("the refused commit failed %d rooms, want none", counters.RoomFailures)
			}
			if gotThrough, gotAbove := cursor.held(); gotThrough != through || !slices.Equal(gotAbove, above) {
				t.Fatalf("the room's cursor holds every update through %d and %v after the refused commit, want %d and %v as before it",
					gotThrough, gotAbove, through, above)
			}
			if waiting := inFlightVersions(cursor); len(waiting) != 0 {
				t.Fatalf("the room's cursor holds %v in flight after the refused commit, want none", waiting)
			}
			if !write.finished {
				t.Fatal("the refused write still holds its room's slot")
			}
			if service.srv.GetDoc(artifactID) != live {
				t.Fatal("the room was replaced after the refused commit")
			}
			if text, err := service.Text(ctx, artifactID); err != nil || text != "before\n" {
				t.Fatalf("the live document reads %q (%v) after the refused commit, want %q as before it", text, err, "before\n")
			}
			requireRoomStillWrites(t, service, artifactID, 1)
		})
	}
}

// A settlement writes the block ids it gives into its room before its commit. Where a step refuses
// that commit, nothing stored holds them, and a write that waits for the document's lock behind the
// settlement reads the room next. A write that reads the failed room is refused, not stored with the
// ids. The lock goes to its waiters in the order they asked, and it is free before the room has
// failed. So a transaction of the test's asks for it between the two, and lets it go once the refused
// settlement is held right after its commit (holdFailedSettlement), with its room failed. The write
// then answers while that settlement is held there, and the failed room before its eviction
// (holdFailedEviction). The document's next version reads as its stored updates replay. Where the
// commit lands, the queued version is stored and reads as they replay.
func TestAVersionQueuedBehindARefusedSettlementHoldsOnlyWhatIsStored(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		refused bool
	}{
		{name: "the settlement commits"},
		{name: "a step refuses the settlement", refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, service, artifactID := seededChecksDocument(t, "Checks\n\n:::check{#c-first "+firstCheck+"}\n"+firstWords+"\n:::\n")
			service.settle = time.Hour
			copied, err := pmdoc.Parse("A paragraph with the check's id.\n")
			if err != nil {
				t.Fatal(err)
			}
			copied.Children[0].Attrs.BlockID = pmdoc.Some("c-first")
			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			typeInRoom(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "bob"}, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children = slices.Concat(copied.Children, tree.Children)
				return tree
			})
			waitForLandedAppends(t, service, artifactID)
			evicting, reload := holdFailedEviction(t, service, artifactID)
			failing, releaseSettlement := holdFailedSettlement(t, service, artifactID)
			saved, head := savedVersion(t, database, artifactID), storedHead(t, database, artifactID)

			hold, atStep, release := holdFirst(t, artifactID)
			step := func(context.Context, pgx.Tx) error {
				hold(artifactID)
				if row.refused {
					return errors.New("a step refused the transaction")
				}
				return nil
			}
			state := service.lockState(artifactID)
			generation := state.roomGeneration
			service.unlockState(artifactID, state)
			settled := make(chan settleOutcome, 1)
			go func() {
				settled <- service.settleRoomWithin(store.WithFenceStep(ctx, step), artifactID, generation, false)
			}()
			testwait.Receive(t, "the settlement to reach its step", atStep)
			letVersionOn := func() {}
			if row.refused {
				letVersionOn = queueForDocument(t, database, artifactID)
			}
			waiting, _ := storetest.OwnerLockWaiters(t, database)
			named := make(chan error, 1)
			go func() {
				named <- joinedWrite(service, func(ctx context.Context) error {
					_, err := service.NamedVersion(ctx, artifactID, "behind the settlement", model.Actor{Kind: "session", ID: "versioner"})
					return err
				})
			}()
			testwait.Until(t, "the version to wait on the document's lock", func() (int, bool) {
				select {
				case err := <-named:
					t.Fatalf("the version returned (%v) before it waited on the document's lock", err)
				default:
				}
				now, _ := storetest.OwnerLockWaiters(t, database)
				return now, now > waiting
			})
			release()

			if row.refused {
				testwait.Receive(t, "the refused settlement to drop the versions its commit had in flight", failing)
				letVersionOn()
				if err := testwait.Receive(t, "the version queued behind the refused settlement", named); !errors.Is(err, ErrServiceUnavailable) {
					t.Fatalf("the version queued behind the refused settlement answered %v, want the failed room's refusal", err)
				}
				if service.roomFailure(artifactID) == nil {
					t.Fatal("the room is not failed once its refused settlement dropped the versions that hold the ids")
				}
				if number, stored := savedVersion(t, database, artifactID), storedHead(t, database, artifactID); number != saved || stored != head {
					t.Fatalf("after the refusal the document is at version %d and update %d, want %d and %d as before it", number, stored, saved, head)
				}
				releaseSettlement()
				if outcome := testwait.Receive(t, "the refused settlement to end", settled); !errors.As(outcome.err, new(*store.BeforeCommitError)) {
					t.Fatalf("the settlement ended with %v, want the step's refusal", outcome.err)
				}
				testwait.Receive(t, "the failed room to start its eviction", evicting)
				reload()
				testwait.Until(t, "the failed room to reload", func() (error, bool) {
					err := service.warmLiveDocument(ctx, artifactID)
					return err, err == nil
				})
				settleCurrentGeneration(t, service, artifactID)
			} else {
				if err := testwait.Receive(t, "the version queued behind the settlement", named); err != nil {
					t.Fatalf("the version queued behind the settlement answered %v, want it stored", err)
				}
				outcome := testwait.Receive(t, "the settlement to end", settled)
				if failure := service.roomFailure(artifactID); outcome.err != nil || failure != nil {
					t.Fatalf("the settlement ended with %v and the room failed with %v, want it stored and no failure", outcome.err, failure)
				}
				if storedHead(t, database, artifactID) == head {
					t.Fatal("the settlement gave no block an id, so nothing here is tested")
				}
			}
			markdown, through := latestVersionOf(t, database, artifactID)
			if number, stored := savedVersion(t, database, artifactID), storedHead(t, database, artifactID); number == saved || through != stored {
				t.Fatalf("the document is at version %d of update %d, want one after version %d at its last update, %d", number, through, saved, stored)
			}
			if replay := storedMarkdown(t, database, artifactID); markdown != replay {
				t.Fatalf("the version of update %d reads\n%s\nwant what the document's updates replay to\n%s", through, markdown, replay)
			}
		})
	}
}

// queueForDocument asks for the document's lock in a transaction of its own and returns once that
// transaction waits for it. The returned function waits until the transaction has the lock and ends it.
func queueForDocument(t *testing.T, database *store.Store, artifactID string) (letGo func()) {
	t.Helper()
	ctx := context.Background()
	var issueKey *string
	if err := database.Pool.QueryRow(ctx, `select issue_key from artifacts where id = $1`, artifactID).Scan(&issueKey); err != nil {
		t.Fatalf("read the document's owner: %v", err)
	}
	queued, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that queues for the document: %v", err)
	}
	testcleanup.Add(t, func() { _ = queued.Rollback(context.Background()) })
	held := make(chan error, 1)
	go func() { held <- store.LockOwner(ctx, queued, *store.OwnerOf(issueKey, &artifactID)) }()
	if answer, early, _ := storetest.AwaitOwnerLockWaiter(t, database, "the transaction that queues for the document", held); early {
		t.Fatalf("the transaction that queues for the document had its answer (%v) at once, want it behind the settlement", answer)
	}
	return func() {
		t.Helper()
		if err := testwait.Receive(t, "the document's lock to reach the transaction that queued for it", held); err != nil {
			t.Fatalf("queue for the document: %v", err)
		}
		if err := queued.Rollback(ctx); err != nil {
			t.Fatalf("let the document's lock go: %v", err)
		}
	}
}

// A settlement that writes nothing of its own into its room still stores, with its version, the
// browser edits that the room holds unstored (Ledger.flushThrough). Where a step refuses its commit,
// the room holds no more than those edits, so it does not fail: each edit is stored once by its own
// append, and the room goes on writing.
func TestARefusedSettlementThatOnlyFlushedAnEditLeavesItsRoom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.hooks = newTestHooks()
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	if err := service.HoldRoomPersistenceUntilFlush(artifactID, time.Hour); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	testcleanup.Add(t, func() { service.hooks.releaseFlushHold(artifactID) })
	typeInRoom(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's paragraph.\n"))
	testwait.Until(t, "Bob's edit to be handed to the room's persistence and held there", func() (int, bool) {
		return 0, !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
	})
	saved, head := savedVersion(t, service.store, artifactID), storedHead(t, service.store, artifactID)

	var inTransaction int64
	step := func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select max(version) from doc_updates where artifact_id = $1`, artifactID).Scan(&inTransaction); err != nil {
			return err
		}
		return errors.New("a step refused the transaction")
	}
	state := service.lockState(artifactID)
	generation := state.roomGeneration
	service.unlockState(artifactID, state)
	outcome := service.settleRoomWithin(store.WithFenceStep(ctx, step), artifactID, generation, false)
	if !errors.As(outcome.err, new(*store.BeforeCommitError)) {
		t.Fatalf("the settlement ended with %v, want the step's refusal", outcome.err)
	}
	if inTransaction != head+1 {
		t.Fatalf("the refused settlement reached its commit at update %d, want %d: Bob's edit and no repair", inTransaction, head+1)
	}
	if number, stored := savedVersion(t, service.store, artifactID), storedHead(t, service.store, artifactID); number != saved || stored != head {
		t.Fatalf("after the refusal the document is at version %d and update %d, want %d and %d as before it", number, stored, saved, head)
	}

	service.hooks.releaseFlushHold(artifactID)
	waitForLandedAppends(t, service, artifactID)
	counters, err := service.RoomCounters(artifactID)
	if err != nil {
		t.Fatalf("read the room's counters: %v", err)
	}
	if counters.RoomFailures != 0 {
		t.Fatalf("%d rooms failed around the refused settlement, want none", counters.RoomFailures)
	}
	requireRoomStillWrites(t, service, artifactID, 2)
	if stored := storedMarkdown(t, service.store, artifactID); strings.Count(stored, "Bob's paragraph.") != 1 {
		t.Fatalf("the stored document = %q, want Bob's paragraph once", stored)
	}
}

// A live write stores the browser edits its room holds unstored in its own transaction
// (Ledger.flushThrough). Where a step refuses that transaction, those edits are not stored, the room
// still holds them and does not fail, so each edit's own append must store it: one that starts after
// the refusal, and one that already waits on the document's advisory lock, which the refusal's
// rollback gives it before the refused write has dropped the version numbers it had in flight, the
// numbers that append then takes.
func TestABrowserEditThatARefusedWriteFlushedIsStoredByItsOwnAppend(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		queued bool
	}{
		{name: "an append that starts after the refusal"},
		{name: "an append queued behind the refused write", queued: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			service.hooks = newTestHooks()
			seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
			ctx := context.Background()
			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			if err := service.HoldRoomPersistenceUntilFlush(artifactID, time.Hour); err != nil {
				t.Fatalf("hold the room's appends: %v", err)
			}
			testcleanup.Add(t, func() { service.hooks.releaseFlushHold(artifactID) })
			typeInRoom(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's paragraph.\n"))
			testwait.Until(t, "Bob's edit to be handed to the room's persistence and held there", func() (int, bool) {
				return 0, !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
			})

			joined, ledger := service.Join(ctx, beginRefusedAtItsStep(t, service))
			defer ledger.Discard()
			if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{
				{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
			}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
				t.Fatalf("an agent's edit into the resident room: %v", err)
			}
			if flush := ledger.flushFor(artifactID); flush == nil || len(flush.versions) == 0 {
				t.Fatal("the agent's write stored no edit of the room with its own, so nothing here is tested")
			}
			if row.queued {
				service.hooks.releaseFlushHold(artifactID)
				waitForLockWait(t, ctx, service.store, "%pg_advisory_xact_lock%", nil)
			}
			if err := ledger.Commit(ctx); !errors.As(err, new(*store.BeforeCommitError)) {
				t.Fatalf("the agent's commit answered %v, want the step's refusal", err)
			}
			if !row.queued {
				if stored := storedMarkdown(t, service.store, artifactID); strings.Contains(stored, "paragraph.") {
					t.Fatalf("the refused write stored %q, want neither its own text nor the edit it flushed", stored)
				}
				service.hooks.releaseFlushHold(artifactID)
			}

			waitForLandedAppends(t, service, artifactID)
			counters, err := service.RoomCounters(artifactID)
			if err != nil {
				t.Fatalf("read the room's counters: %v", err)
			}
			if counters.RoomFailures != 0 {
				t.Fatalf("%d rooms failed around the refused write, want none", counters.RoomFailures)
			}
			stored := storedMarkdown(t, service.store, artifactID)
			if strings.Count(stored, "Bob's paragraph.") != 1 || strings.Contains(stored, "Agent's paragraph.") {
				t.Fatalf("the stored document = %q, want Bob's paragraph once and not the refused write's", stored)
			}
			if waiting := inFlightVersions(residentCursor(t, service, artifactID)); len(waiting) != 0 {
				t.Fatalf("the room's cursor holds %v in flight once its append landed, want none", waiting)
			}
			requireRoomStillWrites(t, service, artifactID, 2)
			if stored := storedMarkdown(t, service.store, artifactID); strings.Count(stored, "Bob's paragraph.") != 1 {
				t.Fatalf("the stored document = %q after the room's next edit, want Bob's paragraph once", stored)
			}
		})
	}
}

func uploadOn(t *testing.T, service *Service, artifactID, markdown string, uploader model.Actor) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the upload: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ReplaceText(joined, artifactID, markdown, uploader, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("upload the replacement: %v", err)
	}
	number := nextVersionNumber(t, service.store, artifactID)
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, $4)
	`, artifactID, number, markdown, []model.Actor{uploader}); err != nil {
		t.Fatalf("insert the upload's version: %v", err)
	}
	ledger.WroteVersion(artifactID, model.Version{Number: number, Authors: []model.Actor{uploader}})
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the upload: %v", err)
	}
}

func TestAnUploadOnARoomLoadedFromACompactedHistoryConsumesExactlyItsRoomsAuthors(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	taskA, _ := newTestServiceInstance(t, database)
	taskB, _ := newTestServiceInstance(t, database)
	seedServiceText(t, taskB, artifactID, "First.\n\nSecond.\n")
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice-on-task-b"}
	bob := model.Actor{Kind: "user", ID: "bob-on-task-b"}
	editAsConnectedPeer(t, taskB, artifactID, 1, alice, appendBlocks(t, "Alice's paragraph.\n"))
	waitForLandedAppends(t, taskB, artifactID)
	compactAged(t, NewPgVersioned(database), database, artifactID)
	if rows := storedUpdateCount(t, database, artifactID); rows != 1 {
		t.Fatalf("stored updates after compaction = %d, want 1", rows)
	}
	if err := taskA.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load task A's room from the compacted history: %v", err)
	}

	uploadOn(t, taskA, artifactID, "First.\n\nSecond, uploaded on task A.\n\nAlice's paragraph.\n", model.Actor{Kind: "session", ID: "uploader-on-task-a"})
	if owed := pendingAuthorRows(t, database, artifactID); len(owed) != 0 {
		t.Fatalf("pending authors after task A's upload = %+v, want none: its room held alice's folded edit", owed)
	}
	editAsBrowserPeer(t, taskB, artifactID, 2, bob, appendBlocks(t, "Bob's paragraph.\n"))
	waitForLandedAppends(t, taskB, artifactID)
	if owed := pendingAuthorRows(t, database, artifactID); !slices.Equal(owed, []model.Actor{bob}) {
		t.Fatalf("pending authors after task B's edit = %+v, want bob alone", owed)
	}
}

func TestAWriteAfterItsOwnTransactionsVersionStaysPending(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ReplaceText(joined, artifactID, "First.\n\nSecond, once.\n", agent, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("first write: %v", err)
	}
	version, err := service.NamedVersion(joined, artifactID, "checkpoint", agent)
	if err != nil || !slices.Contains(version.Version.Authors, agent) {
		t.Fatalf("version = %+v (%v), want one listing the agent", version.Version, err)
	}
	if _, err := service.ReplaceText(joined, artifactID, "First.\n\nSecond, twice.\n", agent, joinedDocumentToken(t, joined, service, artifactID)); err != nil {
		t.Fatalf("write after the version: %v", err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	if owed := pendingAuthorRows(t, service.store, artifactID); !slices.Contains(owed, agent) {
		t.Fatalf("pending authors = %+v, want the agent: no version holds the write after the version", owed)
	}
}

func TestAPlainUploadsSettlementAddsNothingVisible(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	uploader := model.Actor{Kind: "session", ID: "uploader-session"}
	uploadOn(t, service, artifactID, "First.\n\nSecond, uploaded.\n", uploader)
	uploaded := latestVersionNumber(t, service, artifactID)
	if owed := pendingAuthorRows(t, service.store, artifactID); len(owed) != 0 {
		t.Fatalf("pending authors after the upload = %+v, want none", owed)
	}
	owed, lastActor, err := readOwedSettlement(context.Background(), service.store.Pool, artifactID)
	t.Logf("after the upload: settlement owed=%t naming %+v (%v)", owed, lastActor, err)
	var eventsBefore int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from events`).Scan(&eventsBefore); err != nil {
		t.Fatalf("count events: %v", err)
	}
	settleCurrentGeneration(t, service, artifactID)
	latest := latestVersionNumber(t, service, artifactID)
	listed := countVersionAuthor(t, service.store, artifactID, uploader)
	owedAfter, _, err := readOwedSettlement(context.Background(), service.store.Pool, artifactID)
	t.Logf("after the settlement: latest version %d (upload's %d), uploader listed on %d versions, settlement owed=%t (%v)", latest, uploaded, listed, owedAfter, err)
	if latest != uploaded {
		t.Fatalf("latest version after the settlement = %d, want the upload's %d: the settlement wrote a version", latest, uploaded)
	}
	var eventsAfter int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from events`).Scan(&eventsAfter); err != nil {
		t.Fatalf("count events: %v", err)
	}
	t.Logf("events appended by the settlement: %d", eventsAfter-eventsBefore)
	if eventsAfter != eventsBefore {
		t.Fatalf("the settlement appended %d events, want none", eventsAfter-eventsBefore)
	}
	if listed != 1 {
		t.Fatalf("the uploader is listed on %d versions, want 1", listed)
	}
	if owedAfter {
		t.Fatal("the settlement left a settlement owed")
	}
}

func TestADiscardedNamedVersionMarksNothing(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}

	edited := false
	service.afterReadWarm = func(room string) {
		if room != artifactID || edited {
			return
		}
		edited = true
		editAsConnectedPeer(t, service, artifactID, 1, alice, appendBlocks(t, "Alice's paragraph.\n"))
		awaitAppendLandedOrQueued(t, service, artifactID)
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the discarded version: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	discarded, err := service.NamedVersion(joined, artifactID, "discarded", model.Actor{Kind: "session", ID: "discarded-session"})
	service.afterReadWarm = nil
	if err != nil {
		t.Fatalf("name the discarded version: %v", err)
	}
	if !slices.Contains(discarded.Version.Authors, alice) {
		t.Fatalf("the discarded version lists %+v, want alice", discarded.Version.Authors)
	}
	ledger.Discard()
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the discarded version back: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	if owed := pendingAuthorRows(t, service.store, artifactID); !slices.Contains(owed, alice) {
		t.Fatalf("pending authors after the discard = %+v, want alice", owed)
	}

	commitNamedVersion(t, service, artifactID, model.Actor{Kind: "session", ID: "first-versioner"})
	commitNamedVersion(t, service, artifactID, model.Actor{Kind: "session", ID: "second-versioner"})
	if listed := countVersionAuthor(t, service.store, artifactID, alice); listed != 1 {
		t.Fatalf("alice is listed on %d versions, want exactly one", listed)
	}
	if owed := pendingAuthorRows(t, service.store, artifactID); len(owed) != 0 {
		t.Fatalf("pending authors = %+v, want none", owed)
	}
}

func TestAnEvictionDuringAVersionsCommitListsItsAuthorOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}

	edited := false
	service.afterReadWarm = func(room string) {
		if room != artifactID || edited {
			return
		}
		edited = true
		editAsConnectedPeer(t, service, artifactID, 1, alice, appendBlocks(t, "Alice's paragraph.\n"))
		awaitAppendLandedOrQueued(t, service, artifactID)
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the version: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	named, err := service.NamedVersion(joined, artifactID, "evicted", model.Actor{Kind: "session", ID: "versioner-session"})
	service.afterReadWarm = nil
	if err != nil {
		t.Fatalf("name the version: %v", err)
	}
	if !slices.Contains(named.Version.Authors, alice) {
		t.Fatalf("the version lists %+v, want alice", named.Version.Authors)
	}
	closing := make(chan struct{})
	var closingOnce sync.Once
	removeAwareness := service.srv.beforeClose
	service.srv.beforeClose = func(room string) {
		removeAwareness(room)
		if room == artifactID {
			closingOnce.Do(func() { close(closing) })
		}
	}
	evicted := make(chan error, 1)
	go func() { evicted <- service.Evict(context.Background(), artifactID) }()
	testwait.Receive(t, "the eviction to reach the room's close", closing)
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the version: %v", err)
	}
	if err := testwait.Receive(t, "the eviction to finish", evicted); err != nil {
		t.Fatalf("evict the room: %v", err)
	}
	waitFor(t, 30*time.Second, "alice's append to land", func() bool {
		return !service.hasDurableAppend(artifactID) && !service.hasPendingUpdates(artifactID)
	})
	if owed := pendingAuthorRows(t, service.store, artifactID); len(owed) != 0 {
		t.Fatalf("pending authors after the commit = %+v, want none: the version listed alice", owed)
	}
	commitNamedVersion(t, service, artifactID, model.Actor{Kind: "session", ID: "next-versioner"})
	if listed := countVersionAuthor(t, service.store, artifactID, alice); listed != 1 {
		t.Fatalf("alice is listed on %d versions, want exactly one", listed)
	}
}

func TestTwoVersionsBeforeAnAppendAsksForTheLockListItsAuthorOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	entered := make(chan struct{})
	release := make(chan struct{})
	persistence := &blockingFirstAppendStore{VersionedStore: NewPgVersioned(database), entered: entered, release: release}
	service := New(Deps{
		Store:       database,
		Persistence: persistence,
		Events:      events.NewBroker(),
		Identity:    headerIdentity(database),
		Origins:     testOrigins,
		Settle:      time.Hour,
	})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	testcleanup.Add(t, func() {
		if persistence.released.CompareAndSwap(false, true) {
			close(release)
		}
	})
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	bob := model.Actor{Kind: "user", ID: "bob"}
	first := model.Actor{Kind: "session", ID: "first-versioner"}
	second := model.Actor{Kind: "session", ID: "second-versioner"}

	editAsConnectedPeer(t, service, artifactID, 1, bob, appendBlocks(t, "Bob's paragraph.\n"))
	testwait.Receive(t, "bob's append to reach the store", entered)
	v1 := commitNamedVersion(t, service, artifactID, first)
	v2 := commitNamedVersion(t, service, artifactID, second)
	if persistence.released.CompareAndSwap(false, true) {
		close(release)
	}
	waitForLandedAppends(t, service, artifactID)

	if !slices.Contains(v1.Authors, bob) {
		t.Fatalf("the first version lists %+v, want bob", v1.Authors)
	}
	if !slices.Equal(v2.Authors, []model.Actor{second}) {
		t.Fatalf("the second version lists %+v, want %+v alone", v2.Authors, second)
	}
	if owed := pendingAuthorRows(t, database, artifactID); slices.Contains(owed, bob) {
		t.Fatalf("pending authors after bob's append landed = %+v, want no bob", owed)
	}
}
