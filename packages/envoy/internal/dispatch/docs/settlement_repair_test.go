package docs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSettlementRepairKeepsAnEditMadeAfterItsRead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext before.\n")
	service.settleRoom(artifactID, 0)
	answer := answerBlockAsk(t, service, artifactID)

	var edited atomic.Bool
	service.afterSettleReconcile = func(room string) {
		if room == artifactID && edited.CompareAndSwap(false, true) {
			editAsPeer(t, service, artifactID, replaceRun("Context before.", "Context after."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if !edited.Load() {
		t.Fatal("settlement never reached the window between its read and its repair")
	}

	want := ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"" +
		answer.At.Format(time.RFC3339Nano) + "\"}\nShip it?\n:::\n\nContext after.\n"
	waitForDocumentText(t, service, artifactID, want)
	waitForPersistedProofText(t, service.store, artifactID, want)
	requireLatestVersionMarkdown(t, service, artifactID, want)
}

func TestSettlementStampVersionKeepsAnEditMadeAfterItsRead(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "added"))

	var edited atomic.Bool
	service.afterSettleReconcile = func(room string) {
		if room == artifactID && edited.CompareAndSwap(false, true) {
			editAsPeer(t, service, artifactID, replaceRun("before", "before, edited"))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if !edited.Load() {
		t.Fatal("settlement never reached the window between its stamp and its version")
	}

	const want = "before, edited\n\nadded\n"
	waitForDocumentText(t, service, artifactID, want)
	requireNoSuppressedSlots(t, service, artifactID, "after the stamp")
	waitForPersistedProofText(t, service.store, artifactID, want)
	requireLatestVersionMarkdown(t, service, artifactID, want)
}

func TestSettlementWhoseRoomWasReplacedLeavesTheDocumentToTheReplacement(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	load := service.srv.OnLoadDocument
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if ledger := ledgerFrom(ctx); ledger != nil && ledger.writes != nil {
			t.Error("the settlement loaded its document again while its transaction held the document's lock")
		}
		return load(ctx, room, doc)
	}
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext before.\n")
	service.settleRoom(artifactID, 0)
	answer := answerBlockAsk(t, service, artifactID)
	editAsPeer(t, service, artifactID, replaceRun("Context before.", "Context after."))

	held := service.srv.GetDoc(artifactID)
	var replaced atomic.Bool
	service.afterSettleReconcile = func(room string) {
		if room != artifactID || !replaced.CompareAndSwap(false, true) {
			return
		}
		setSettleFailures(service, room, maxSettleFailures-1)
		go func() { _ = service.srv.Server.CloseRoom(room, true) }()
		if !testwait.Holds(5*time.Second, testwait.Poll, func() bool { return service.srv.GetDoc(room) != held }) {
			t.Error("the room was never closed")
		}
	}
	waitForLandedAppends(t, service, artifactID)
	service.settle = 20 * time.Millisecond
	service.scheduleSettle(artifactID)
	waitFor(t, roomWait(t), "the document whose room closed before its settlement's repair to settle", func() bool {
		owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
		return err == nil && !owed
	})
	if !replaced.Load() {
		t.Fatal("settlement never reached the window between its read and its repair")
	}
	if err := service.roomFailure(artifactID); err != nil {
		t.Fatalf("the document's room failed: %v", err)
	}

	want := ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"" +
		answer.At.Format(time.RFC3339Nano) + "\"}\nShip it?\n:::\n\nContext after.\n"
	waitForDocumentText(t, service, artifactID, want)
	waitForPersistedProofText(t, service.store, artifactID, want)
	requireLatestVersionMarkdown(t, service, artifactID, want)
}

func TestSettlementRepairCreditsTheAuthorOfAnEditItsVersionHolds(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext before.\n")
	service.settleRoom(artifactID, 0)
	answerBlockAsk(t, service, artifactID)
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)

	var edited atomic.Bool
	service.afterSettleReconcile = func(room string) {
		if room == artifactID && edited.CompareAndSwap(false, true) {
			editAsPeer(t, service, artifactID, replaceRun("Context before.", "Context after."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if !edited.Load() {
		t.Fatal("settlement never reached the window between its read and its repair")
	}
	versioned := latestVersionNumber(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Contains(authors, bob) {
		t.Fatalf("version %d authors = %#v, want bob, whose edit it holds", versioned, authors)
	}

	service.afterSettleReconcile = nil
	settleCurrentGeneration(t, service, artifactID)
	if latest := latestVersionNumber(t, service, artifactID); latest != versioned {
		t.Fatalf("latest version = %d, want %d: the edit's own settlement versioned it again", latest, versioned)
	}
}

func TestSettlementRepairCreditsNoAuthorOfAnEditMadeWhileItsVersionRenders(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext before.\n")
	service.settleRoom(artifactID, 0)
	answer := answerBlockAsk(t, service, artifactID)
	bob := model.Actor{Kind: "user", ID: "bob"}
	service.addConnection(artifactID, 1, bob)

	var edited atomic.Bool
	service.afterSettleVersionRead = func(room string) {
		if room == artifactID && edited.CompareAndSwap(false, true) {
			editAsPeer(t, service, artifactID, replaceRun("Context before.", "Context after."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if !edited.Load() {
		t.Fatal("settlement never reached the window between its version's read and its render")
	}
	repaired := ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"" +
		answer.At.Format(time.RFC3339Nano) + "\"}\nShip it?\n:::\n\n"
	requireLatestVersionMarkdown(t, service, artifactID, repaired+"Context before.\n")
	repairVersion := latestVersionNumber(t, service, artifactID)
	if authors := latestVersionAuthors(t, service, artifactID); slices.Contains(authors, bob) {
		t.Fatalf("version %d authors = %#v, want no bob, whose edit it lacks", repairVersion, authors)
	}

	service.afterSettleVersionRead = nil
	settleCurrentGeneration(t, service, artifactID)
	requireLatestVersionMarkdown(t, service, artifactID, repaired+"Context after.\n")
	editVersion := latestVersionNumber(t, service, artifactID)
	if editVersion != repairVersion+1 {
		t.Fatalf("latest version = %d, want %d, the edit's own", editVersion, repairVersion+1)
	}
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Contains(authors, bob) {
		t.Fatalf("version %d authors = %#v, want bob, whose edit it holds", editVersion, authors)
	}
}

func latestVersionAuthors(t *testing.T, service *Service, artifactID string) []model.Actor {
	t.Helper()
	var raw []byte
	if err := service.store.Pool.QueryRow(context.Background(), `
		select authors from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&raw); err != nil {
		t.Fatalf("read the latest document version's authors: %v", err)
	}
	var authors []model.Actor
	if err := json.Unmarshal(raw, &authors); err != nil {
		t.Fatalf("decode the latest document version's authors: %v", err)
	}
	return authors
}

func TestSettlementStoresAnEditItsRepairedVersionHoldsBeforeTheRepair(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext before.\n")
	service.settleRoom(artifactID, 0)
	answer := answerBlockAsk(t, service, artifactID)

	var edited atomic.Bool
	service.afterSettleReconcile = func(room string) {
		if room == artifactID && edited.CompareAndSwap(false, true) {
			editAsPeer(t, service, artifactID, replaceRun("Context before.", "Context after."))
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	service.afterSettleReconcile = nil
	if !edited.Load() {
		t.Fatal("settlement never reached the window between its read and its repair")
	}
	want := ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"" +
		answer.At.Format(time.RFC3339Nano) + "\"}\nShip it?\n:::\n\nContext after.\n"
	requireLatestVersionMarkdown(t, service, artifactID, want)
	versioned := latestVersionNumber(t, service, artifactID)
	assertStoredOrder(t, service, artifactID)

	settleCurrentGeneration(t, service, artifactID)
	waitForPersistedProofText(t, service.store, artifactID, want)
	if latest := latestVersionNumber(t, service, artifactID); latest != versioned {
		t.Fatalf("latest version = %d, want %d, which already held the edit", latest, versioned)
	}
}

func requireLatestVersionMarkdown(t *testing.T, service *Service, artifactID, want string) {
	t.Helper()
	var markdown string
	if err := service.store.Pool.QueryRow(context.Background(), `
		select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&markdown); err != nil {
		t.Fatalf("read the latest document version: %v", err)
	}
	if markdown != want {
		t.Fatalf("latest version markdown = %q, want %q", markdown, want)
	}
}

func TestSettlementRepairOfAnAskAPeerDeletedWritesNothing(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n\nContext.\n")
	service.settleRoom(artifactID, 0)
	answerBlockAsk(t, service, artifactID)
	versionsBefore := latestVersionNumber(t, service, artifactID)

	var deleted atomic.Bool
	service.afterSettleReconcile = func(room string) {
		if room == artifactID && deleted.CompareAndSwap(false, true) {
			editAsPeer(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children = tree.Children[1:]
				return tree
			})
		}
	}
	settleCurrentGeneration(t, service, artifactID)
	if !deleted.Load() {
		t.Fatal("settlement never reached the window between its read and its repair")
	}

	waitForDocumentText(t, service, artifactID, "Context.\n")
	requireNoSuppressedSlots(t, service, artifactID, "after the repair")
	waitForPersistedProofText(t, service.store, artifactID, "Context.\n")
	if versions := latestVersionNumber(t, service, artifactID); versions != versionsBefore {
		t.Fatalf("latest version = %d, want %d: the settlement versioned the ask block the peer deleted", versions, versionsBefore)
	}
}

func latestVersionNumber(t *testing.T, service *Service, artifactID string) int {
	t.Helper()
	var latest int
	if err := service.store.Pool.QueryRow(context.Background(), `
		select coalesce(max(number), 0) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&latest); err != nil {
		t.Fatalf("read the latest document version: %v", err)
	}
	return latest
}

// If this test fails because it is brittle, delete it.
func TestSettlementReleasesTheSlotOfAStampTheDocumentNoLongerNeeds(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)

	var stampFirst atomic.Bool
	service.afterSettleRead = func(room string) {
		if room == artifactID && stampFirst.CompareAndSwap(true, false) {
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				pmdoc.EnsureBlockIDs(tree)
				return tree
			})
		}
	}
	want := "before\n"
	for round := range 5 {
		paragraph := fmt.Sprintf("round %d", round)
		editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, paragraph))
		want += "\n" + paragraph + "\n"
		stampFirst.Store(true)
		settleCurrentGeneration(t, service, artifactID)
		if stampFirst.Load() {
			t.Fatalf("round %d: settlement never reached the window between its read and its stamp", round)
		}
		requireNoSuppressedSlots(t, service, artifactID, fmt.Sprintf("round %d", round))
	}
	waitForPersistedProofText(t, service.store, artifactID, want)
}

func TestBackfillStoresNothingForAStampTheDocumentNoLongerNeeds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		if err := service.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	alignLatestVersionWithUpdates(t, service, artifactID)

	var stampedFirst atomic.Bool
	service.afterBackfillRead = func(room string) {
		if room == artifactID && stampedFirst.CompareAndSwap(false, true) {
			editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
				pmdoc.EnsureBlockIDs(tree)
				return tree
			})
		}
	}
	reports, err := service.BackfillBlockIDs(context.Background())
	if err != nil {
		t.Fatalf("backfill documents: %v", err)
	}
	if !stampedFirst.Load() {
		t.Fatal("the backfill never reached the window between its read and its stamp")
	}
	if len(reports) != 1 || reports[0].Err != nil || reports[0].Stamped != 0 {
		t.Fatalf("backfill reports = %#v, want the one document, stamping nothing", reports)
	}
	requireNoSuppressedSlots(t, service, artifactID, "after the backfill")

	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0].Attrs.BlockID = pmdoc.Some("marker")
		return tree
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := service.waitForPendingUpdates(ctx, artifactID); err != nil {
		t.Fatalf("wait for the room's updates to reach persistence: %v", err)
	}
	if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
		t.Fatalf("wait for the room's updates to become durable: %v", err)
	}
	if rows := contentRowsPastLatestVersion(t, database, artifactID); rows != 0 {
		t.Fatalf("the backfill left %d content-class rows past the latest version's cursor; it wrote nothing", rows)
	}
}

// If this test fails because it is brittle, delete it.
func TestSettlementThatStampsAndRepairsReleasesItsSlots(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, ":::ask{#ask-block urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n")
	service.settleRoom(artifactID, 0)
	for round := range 3 {
		answerBlockAsk(t, service, artifactID)
		paragraph := fmt.Sprintf("round %d", round)
		editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[0].Attrs.Block["state"] = "open"
			return appendUnidentifiedBlocks(t, paragraph)(tree)
		})
		settleCurrentGeneration(t, service, artifactID)
		if repairs := pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)); repairs != 0 {
			t.Fatalf("round %d: settlement left %d unstamped blocks, so it never stamped", round, repairs)
		}
		if state := liveTree(t, service, artifactID).Children[0].Attrs.Block["state"]; state != "answered" {
			t.Fatalf("round %d: ask block state = %v, so settlement never repaired it", round, state)
		}
		requireNoSuppressedSlots(t, service, artifactID, fmt.Sprintf("round %d", round))
		reopenBlockAsk(t, service, artifactID)
	}
}

//nolint:paralleltest // closeWaitsForRepair reads every goroutine's stack in the process, where a close of another test's service would count as its own.
func TestARoomThatFailsWhileASettlementCommitsIntoItRecovers(t *testing.T) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	pause := pauseRepairCommits(service)
	generation := owedStamp(t, service, artifactID)
	ageUpdatesThrough(t, service.store, artifactID, everyVersion, time.Hour)

	settled := settleUnderPause(t, service, pause, artifactID, generation)
	service.failRoom(artifactID, errors.New("injected room failure"))
	waitFor(t, 10*time.Second, "the failed room's eviction to retire its worker or wait for the repair's commit", func() bool {
		return closeWaitsForRepair() || lockWaits(t, context.Background(), service.store, "select pg_advisory_xact_lock(%") > 0
	})
	pause.let()
	testcleanup.Add(t, func() {
		if t.Failed() {
			endRoomLockHolders(t, service)
		}
	})
	testwait.Receive(t, "the settlement to return once its room failed under its commit", settled)
	awaitRecovered(t, service, artifactID)

	requireNextSettlementStamps(t, service, artifactID, "before\n\nadded\n")
}

//nolint:paralleltest // closeWaitsForRepair and the consumeSuppressedPersistence probe read every goroutine's stack in the process, where another test's goroutines would count as its own.
func TestASecondWriterIntoARoomClosingUnderASettlementsRepairReturns(t *testing.T) {
	for _, closer := range []struct {
		name   string
		close  func(service *Service, artifactID string) error
		kept   string
		stamps bool
	}{
		{"Evict", func(service *Service, artifactID string) error {
			return service.Evict(context.Background(), artifactID)
		}, "before, edited\n\nadded\n", true},
		{"an issue's close", func(service *Service, artifactID string) error {
			service.setRoomIssueOpen(context.Background(), artifactID, issueRead{open: false, at: time.Now()}, true)
			return nil
		}, "before, edited\n\nadded\n", false},
		{"Shutdown with an editor connected", func(service *Service, artifactID string) error {
			service.addConnection(artifactID, 1, model.Actor{Kind: "user", ID: "editor"})
			return service.Shutdown(context.Background())
		}, "", false},
	} {
		t.Run(closer.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			pause := pauseRepairCommits(service)
			generation := owedStamp(t, service, artifactID)
			held := service.srv.GetDoc(artifactID)
			if held == nil {
				t.Fatal("document room is not resident")
			}

			settled := settleUnderPause(t, service, pause, artifactID, generation)
			testcleanup.Add(t, func() {
				if t.Failed() {
					service.purgeSuppressedPersistence(artifactID)
					endRoomLockHolders(t, service)
				}
			})
			var closeErr error
			closed := make(chan struct{})
			go func() {
				defer close(closed)
				closeErr = closer.close(service, artifactID)
			}()
			awaitCloseWaitingForRepair(t, service, closed)

			_, update := peerEdit(t, held, replaceRun("before", "before, edited"))
			var writeErr error
			written := make(chan struct{})
			go func() {
				defer close(written)
				writeErr = crdt.ApplyUpdateV1(held, update, "peer")
			}()
			waitFor(t, 10*time.Second, "the second writer's commit to reach the room's persistence", func() bool {
				return goroutinesIn("consumeSuppressedPersistence") > 0
			})
			pause.let()
			for _, step := range []struct {
				name string
				done <-chan struct{}
			}{{"the settlement", settled}, {"the second writer", written}, {"the room's close", closed}} {
				testwait.Receive(t, step.name+" to return once the room closed under the settlement's repair commit", step.done)
			}
			if closeErr != nil || writeErr != nil {
				t.Fatalf("close = %v, second writer = %v", closeErr, writeErr)
			}
			requireNoSuppressedSlots(t, service, artifactID, "after the close")
			if closer.kept != "" {
				waitForPersistedProofText(t, service.store, artifactID, closer.kept)
			}
			if closer.stamps {
				requireNextSettlementStamps(t, service, artifactID, closer.kept)
			}
			if gates := closeGates(service); gates != 0 {
				t.Fatalf("%d close gates kept once nothing closes or repairs the room", gates)
			}
		})
	}
}

func owedStamp(t *testing.T, service *Service, artifactID string) uint64 {
	t.Helper()
	seedServiceText(t, service, artifactID, "before")
	settleCurrentGeneration(t, service, artifactID)
	editLiveTree(t, service, artifactID, appendUnidentifiedBlocks(t, "added"))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := service.waitForPendingUpdates(ctx, artifactID); err != nil {
		t.Fatalf("wait for the edit to reach persistence: %v", err)
	}
	if err := service.waitForDurableAppends(ctx, artifactID); err != nil {
		t.Fatalf("wait for the edit to become durable: %v", err)
	}
	state := service.room(artifactID)
	state.mu.Lock()
	defer state.mu.Unlock()
	return state.roomGeneration
}

func requireNextSettlementStamps(t *testing.T, service *Service, artifactID, want string) {
	t.Helper()
	settleCurrentGeneration(t, service, artifactID)
	requireNoSuppressedSlots(t, service, artifactID, "after the next settlement")
	waitForPersistedProofText(t, service.store, artifactID, want)
	if repairs := pmdoc.BlockIDRepairCount(persistedProofTree(t, service.store, artifactID)); repairs != 0 {
		t.Fatalf("the next settlement left %d unstamped blocks", repairs)
	}
}

func settleUnderPause(t *testing.T, service *Service, pause *repairCommitPause, artifactID string, generation uint64) <-chan struct{} {
	t.Helper()
	testcleanup.Add(t, pause.let)
	pause.armed.Store(true)
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		service.settleRoom(artifactID, generation)
	}()
	testwait.Until(t, "the settlement's repair commit to reach the room", func() (string, bool) {
		select {
		case <-settled:
			t.Fatal("the settlement returned without committing into the room")
		default:
		}
		select {
		case <-pause.held:
			return "the repair commit is held", true
		default:
			return "the repair commit has not reached its hold", false
		}
	})
	return settled
}

func endRoomLockHolders(t *testing.T, service *Service) {
	t.Helper()
	if _, err := service.store.Pool.Exec(context.Background(), `
		select pg_terminate_backend(pid) from pg_locks
		where locktype = 'advisory' and granted and pid <> pg_backend_pid()
		  and database = (select oid from pg_database where datname = current_database())
	`); err != nil {
		t.Errorf("end the sessions holding the document's lock: %v", err)
	}
}

func closeWaitsForRepair() bool {
	for _, stack := range goroutinetest.Traces() {
		if strings.Contains(stack, "sync.(*RWMutex).Lock") &&
			(strings.Contains(stack, "(*roomServer).closeWhenFree") || strings.Contains(stack, "(*roomServer).closeInstance")) {
			return true
		}
	}
	return false
}

func awaitCloseWaitingForRepair(t *testing.T, service *Service, closed <-chan struct{}) {
	t.Helper()
	testcleanup.Add(t, func() {
		if t.Failed() {
			describeCloseWait(t, service)
		}
	})
	testwait.Until(t, "the room's close to wait for the repair's commit", func() (string, bool) {
		select {
		case <-closed:
			t.Fatal("the room's close returned without waiting for the repair's commit")
		default:
		}
		waiting := closeWaitsForRepair() || lockWaits(t, context.Background(), service.store, "select pg_advisory_xact_lock(%") > 0
		return fmt.Sprintf("close waits for repair: %t", waiting), waiting
	})
}

func describeCloseWait(t *testing.T, service *Service) {
	t.Helper()
	buffer := make([]byte, 1<<24)
	for _, stack := range strings.Split(string(buffer[:runtime.Stack(buffer, true)]), "\n\n") {
		for _, frame := range []string{"(*Service).Shutdown", "(*roomServer).close", "(*Service).settleRoom", "(*Service).waitForDurableAppends", "settlementPending", "(*PgVersioned)"} {
			if strings.Contains(stack, frame) {
				t.Logf("goroutine in %s:\n%s", frame, stack)
				break
			}
		}
	}
	rows, err := service.store.Pool.Query(context.Background(), `
		select a.pid, a.state, coalesce(a.wait_event_type, ''), coalesce(a.wait_event, ''),
		       left(a.query, 160), coalesce(string_agg(l.objid::text, ',') filter (where l.granted), '')
		from pg_stat_activity a
		left join pg_locks l on l.pid = a.pid and l.locktype = 'advisory'
		where a.datname = current_database() and a.pid <> pg_backend_pid()
		group by a.pid, a.state, a.wait_event_type, a.wait_event, a.query
	`)
	if err != nil {
		t.Logf("read the database's sessions: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var pid int
		var state, waitType, waitEvent, query, held string
		if err := rows.Scan(&pid, &state, &waitType, &waitEvent, &query, &held); err != nil {
			t.Logf("scan a database session: %v", err)
			return
		}
		t.Logf("session %d %s wait=%s/%s advisory_held=[%s] query=%q", pid, state, waitType, waitEvent, held, query)
	}
}

type repairCommitPause struct {
	armed   atomic.Bool
	held    chan struct{}
	proceed chan struct{}
	release sync.Once
}

func pauseRepairCommits(service *Service) *repairCommitPause {
	pause := &repairCommitPause{held: make(chan struct{}), proceed: make(chan struct{})}
	load := service.srv.OnLoadDocument
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if err := load(ctx, room, doc); err != nil {
			return err
		}
		doc.OnUpdate(func(_ []byte, origin any) {
			if _, repair := origin.(*identityClosureOrigin); repair && pause.armed.CompareAndSwap(true, false) {
				close(pause.held)
				<-pause.proceed
			}
		})
		return nil
	}
	return pause
}

func (pause *repairCommitPause) let() {
	pause.release.Do(func() { close(pause.proceed) })
}

func answerBlockAsk(t *testing.T, service *Service, artifactID string) model.AskAnswer {
	t.Helper()
	answer := model.AskAnswer{User: "alice", Selected: []string{}, At: time.Now().UTC()}
	change := asks.Answered(answer)
	change.Who, change.At = model.Actor{Kind: "user", ID: "alice"}, answer.At
	settleTheDocumentsAsk(t, service, artifactID, change)
	return answer
}

func reopenBlockAsk(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	change := asks.Reopened()
	change.Who, change.At = model.Actor{Kind: "user", ID: "alice"}, time.Now().UTC()
	settleTheDocumentsAsk(t, service, artifactID, change)
}

func settleTheDocumentsAsk(t *testing.T, service *Service, artifactID string, change asks.Change) {
	t.Helper()
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the answer state's write: %v", err)
	}
	defer tx.Rollback(ctx)
	rows, err := tx.Query(ctx, `select id::text from asks where block_artifact_id = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the document's asks: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) != 1 {
		t.Fatalf("the document holds asks %v (%v), want its one", ids, err)
	}
	if _, err := asks.SettleAtOnce(ctx, tx, ids[0], change); err != nil {
		t.Fatalf("write the answer state of ask %s: %v", ids[0], err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the answer state's write: %v", err)
	}
}

func TestASettlementThatStoresItsBlockIDsAloneKeepsTheAuthorOfANewQuestion(t *testing.T) {
	t.Parallel()
	const (
		question  = "Which region goes first?"
		later     = "Which region goes last?"
		opening   = ":::ask{urgency=\"med\" multiple=\"false\"}\n"
		malformed = "\n:::ask{#malformed urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Ship: Release it\n- Hold: Wait\n:::\n"
	)
	bob, alice := model.Actor{Kind: "user", ID: "bob"}, model.Actor{Kind: "user", ID: "alice"}
	for _, test := range []struct {
		name       string
		edits      int
		withoutIDs int
		arm        func(service *Service, edit func())
	}{
		{"an edit lands after each count of its repair", itemCountAttempts, 2, func(service *Service, edit func()) {
			counts := 0
			service.afterSettleItemsCounted = func() {
				if counts++; counts > 1 && counts <= 1+itemCountAttempts {
					edit()
				}
			}
		}},
		{"an edit overtakes the settlement", 1, 0, func(service *Service, edit func()) {
			overtake := sync.OnceFunc(edit)
			service.afterSettleRead = func(string) { overtake() }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "Kept.\n")
			settleCurrentGeneration(t, service, artifactID)
			editAsBrowserPeer(t, service, artifactID, 1, bob, func(tree *pmdoc.Node) *pmdoc.Node {
				broken := appendBlocks(t, malformed)(&pmdoc.Node{Type: "doc"}).Children[0]
				broken.Children[1].Children[0].Children[0].Children = nil
				tree.Children = append(tree.Children, broken)
				return appendUnidentifiedBlocks(t, opening+question+"\n:::\n")(tree)
			})
			waitForLandedAppends(t, service, artifactID)
			versions := latestVersionNumber(t, service, artifactID)
			edits := 0
			test.arm(service, func() {
				edits++
				typed := appendBlocks(t, fmt.Sprintf("Alice's line %d.\n", edits))
				if edits == 1 {
					typed = appendUnidentifiedBlocks(t, opening+later+"\n:::\n")
				}
				service.addConnection(artifactID, 2, alice)
				editAsPeer(t, service, artifactID, typed)
				service.removeConnection(artifactID, 2)
			})

			settleCurrentGeneration(t, service, artifactID)
			waitForLandedAppends(t, service, artifactID)
			if edits != test.edits {
				t.Fatalf("alice edited %d times during the settlement, want %d", edits, test.edits)
			}
			if err := service.roomFailure(artifactID); err != nil {
				t.Fatalf("the settlement failed the room: %v", err)
			}
			if repairs := pmdoc.BlockIDRepairCount(persistedProofTree(t, service.store, artifactID)); repairs != test.withoutIDs {
				t.Errorf("the stored document holds %d blocks without an id, want %d", repairs, test.withoutIDs)
			}
			if asked, now := asksOn(t, service, artifactID), latestVersionNumber(t, service, artifactID); asked != 0 || now != versions {
				t.Errorf("the settlement opened %d asks and left the document at version %d, want no ask and version %d", asked, now, versions)
			}
			if owed, err := settlementPending(t.Context(), service.store.Pool, artifactID); err != nil || !owed {
				t.Errorf("the document owes a settlement: %t (%v), want true", owed, err)
			}

			settleCurrentGeneration(t, service, artifactID)
			if author := askAuthorByQuestion(t, service, artifactID, question); author != bob {
				t.Errorf("the question's author is %+v, want bob, who typed it, and not alice, who edited after", author)
			}
			if author := askAuthorByQuestion(t, service, artifactID, later); author != alice {
				t.Errorf("the later question's author is %+v, want alice, who typed it after the settlement's read", author)
			}
			if now := latestVersionNumber(t, service, artifactID); now != versions+1 {
				t.Errorf("the next settlement left the document at version %d, want %d", now, versions+1)
			}
			for block, author := range recordedAskAuthors(t, service.store, artifactID) {
				if block != "malformed" {
					t.Errorf("the settled block %s still has the recorded author %+v", block, author)
				}
			}
		})
	}
}

func TestASettlementWhoseContextEndsAfterItsCountLeavesTheRoomOpen(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	generation := owedStamp(t, service, artifactID)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	service.afterSettleItemsCounted = cancel

	outcome := service.settleRoomWithin(ctx, artifactID, generation, false)

	if outcome.next != settleOutOfBudget || !errors.Is(outcome.err, context.Canceled) {
		t.Errorf("the settlement ended with %d (%v), want %d and its context's end", outcome.next, outcome.err, settleOutOfBudget)
	}
	if err := service.roomFailure(artifactID); err != nil {
		t.Errorf("the settlement failed the room: %v", err)
	}
	if owed, err := settlementPending(t.Context(), service.store.Pool, artifactID); err != nil || !owed {
		t.Errorf("the document owes a settlement: %t (%v), want true", owed, err)
	}
	service.afterSettleItemsCounted = nil
	requireNextSettlementStamps(t, service, artifactID, "before\n\nadded\n")
}

func TestOnlyAQuestionTheFirstReadHeldGetsThatReadsAuthor(t *testing.T) {
	t.Parallel()
	bob := model.Actor{Kind: "user", ID: "bob"}
	question := func(id, words string) *pmdoc.Node {
		block := &pmdoc.Node{Type: "ask", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: words}}}}}
		if id != "" {
			block.Attrs.BlockID = pmdoc.Some(id)
		}
		return block
	}
	tree := func(blocks ...*pmdoc.Node) *pmdoc.Node { return &pmdoc.Node{Type: "doc", Children: blocks} }
	minted := []stampedAsk{{minted: "first"}, {minted: "second"}}
	for _, test := range []struct {
		name       string
		read, live *pmdoc.Node
		want       []string
	}{
		{"both", tree(question("", "One?"), question("", "Two?")), tree(question("first", "One?"), question("second", "Two?")), []string{"first", "second"}},
		{"two with the same words", tree(question("", "One?"), question("", "One?")), tree(question("first", "One?"), question("second", "One?")), []string{"first", "second"}},
		{"one before a later question", tree(question("", "One?")), tree(question("first", "One?"), question("second", "Two?")), []string{"first"}},
		{"one before a later question with its words", tree(question("", "One?")), tree(question("first", "One?"), question("second", "One?")), nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			authors := stampedAskAuthorsOfRead(minted, test.read, test.live, bob)
			if credited := slices.Sorted(maps.Keys(authors)); !slices.Equal(credited, test.want) {
				t.Errorf("the questions %v are the first read's author's, want %v", credited, test.want)
			}
		})
	}
}

func appendUnidentifiedBlocks(t *testing.T, markdown string) func(*pmdoc.Node) *pmdoc.Node {
	t.Helper()
	parsed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse appended blocks: %v", err)
	}
	removeBlockIDs(parsed)
	return func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = append(tree.Children, parsed.Children...)
		return tree
	}
}

func requireNoSuppressedSlots(t *testing.T, service *Service, room, when string) {
	t.Helper()
	testcleanup.Add(t, func() {
		if t.Failed() {
			service.purgeSuppressedPersistence(room)
		}
	})
	testwait.Until(t, when+": the room's suppression slots to drain", func() (int, bool) {
		service.suppressMu.Lock()
		defer service.suppressMu.Unlock()
		queued := len(service.suppressed[room])
		return queued, queued == 0
	})
}

func editAsPeer(t *testing.T, service *Service, artifactID string, edit func(*pmdoc.Node) *pmdoc.Node) *crdt.Doc {
	t.Helper()
	room := service.srv.GetDoc(artifactID)
	if room == nil {
		t.Fatal("document room is not resident")
	}
	peer, update := peerEdit(t, room, edit)
	if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
		t.Fatalf("apply the peer's edit to the room: %v", err)
	}
	return peer
}

func peerEdit(t *testing.T, room *crdt.Doc, edit func(*pmdoc.Node) *pmdoc.Node) (*crdt.Doc, []byte) {
	t.Helper()
	peer, update, err := peerEditUpdate(room, edit)
	if peer == nil {
		t.Fatal(err)
	}
	if err != nil {
		t.Error(err)
	}
	return peer, update
}

func peerEditUpdate(room *crdt.Doc, edit func(*pmdoc.Node) *pmdoc.Node) (*crdt.Doc, []byte, error) {
	peer := crdt.New()
	if err := crdt.ApplyUpdateV1(peer, crdt.EncodeStateAsUpdateV1(room, nil), nil); err != nil {
		return nil, nil, fmt.Errorf("sync peer from the room: %w", err)
	}
	synced := peer.StateVector()
	tree, err := treeOf(peer)
	if err != nil {
		return nil, nil, fmt.Errorf("read peer document: %w", err)
	}
	fragment := peer.GetXmlFragment(fragmentName)
	peer.Transact(func(txn *crdt.Transaction) {
		err = pmdoc.Update(txn, fragment, edit(tree))
	})
	update := crdt.EncodeStateAsUpdateV1(peer, synced)
	if err != nil {
		return peer, update, fmt.Errorf("edit peer document: %w", err)
	}
	return peer, update, nil
}
