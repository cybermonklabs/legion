package docs

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A settlement whose read another write's commit outdates three times, each while it spells,
// starts again twice, counting each retry, and after its third spelling defers its version: it
// loses no edit, and its next run versions the document with every write's text.
func TestASettlementOutdatedThreeTimesDefersAndSettlesAtItsNextRun(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	// The writes the hook makes spell within places of their own while the settlement holds one.
	service.SetSpellPlacesForTest(4, holdBound)
	seedRoom(t, service, artifactID, craftedDocument, nil)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	editAsPeer(t, service, artifactID, appendParagraph("Typed."))
	waitForLandedAppends(t, service, artifactID)
	var commits atomic.Int32
	service.afterSettleReadBeforeLock = func(room string) {
		number := commits.Add(1)
		if number > 3 {
			return
		}
		if err := joinedWrite(service, func(ctx context.Context) error {
			ops := []model.EditOp{{Op: "insert", After: "end", Markdown: fmt.Sprintf("Written %d.", number)}}
			if _, err := service.ApplyOps(ctx, room, ops, spellRunAuthor, nil); err != nil {
				return err
			}
			_, err := service.SnapshotVersion(ctx, room, spellRunAuthor)
			return err
		}); err != nil {
			t.Errorf("write the document while its settlement spells: %v", err)
		}
	}

	settleCurrentGeneration(t, service, artifactID)
	counts := spellingEventCounts(t, registry)
	if counts[spellingEventDeferral] != 1 || counts[spellingEventRetry] != 2 {
		t.Fatalf("the series counts %v, want 2 retries and 1 deferral", counts)
	}
	if owed, err := settlementPending(context.Background(), service.store.Pool, artifactID); err != nil || !owed {
		t.Fatalf("the document owes a settlement: %v (%v), want it owing one after the deferral", owed, err)
	}

	settleCurrentGeneration(t, service, artifactID)
	stored := latestVersionMarkdown(t, service, artifactID)
	for _, text := range []string{"Typed.", "Written 1.", "Written 2.", "Written 3."} {
		if !strings.Contains(stored, text) {
			t.Fatalf("the version stores %q, want %q among it", stored, text)
		}
	}
	if owed, err := settlementPending(context.Background(), service.store.Pool, artifactID); err != nil || owed {
		t.Fatalf("the document owes a settlement: %v (%v), want none once its next run versioned it", owed, err)
	}
}

// A settlement whose room moves past its read on every try, with no live writer open, starts
// again each time and at its bound defers its version and arms a settlement of its own, which
// versions the edit once the room holds still.
func TestASettlementWhoseRoomMovesOnEveryTryDefersWithASettlementScheduled(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	seedRoom(t, service, artifactID, craftedDocument, nil)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	editAsPeer(t, service, artifactID, appendParagraph("Typed."))
	waitForLandedAppends(t, service, artifactID)
	stopEditTimerBeforeResumption(service, artifactID)
	state := service.room(artifactID)
	state.mu.Lock()
	edited := state.settle
	state.mu.Unlock()
	before := latestVersionNumber(t, service, artifactID)
	var moving atomic.Bool
	moving.Store(true)
	var tries atomic.Int32
	service.afterSettleReadBeforeLock = func(room string) {
		if room != artifactID || !moving.Load() {
			return
		}
		tries.Add(1)
		state.mu.Lock()
		state.supersede = service.nextRoomGeneration()
		state.mu.Unlock()
	}

	settleCurrentGeneration(t, service, artifactID)
	moving.Store(false)
	if counts := spellingEventCounts(t, registry); counts[spellingEventDeferral] != 1 || tries.Load() < maxSpellingTries {
		t.Fatalf("the settlement made %d tries and the series counts %v, want at least %d tries and 1 deferral", tries.Load(), counts, maxSpellingTries)
	}
	if latest := latestVersionNumber(t, service, artifactID); latest != before {
		t.Fatalf("latest version = %d, want %d: a settlement whose every read the room moved past versions none of them", latest, before)
	}
	state.mu.Lock()
	scheduled := state.settle != edited && service.isSettleTimerArmed(state.settle)
	state.mu.Unlock()
	if !scheduled {
		t.Fatal("the deferred settlement armed no settlement of its own: the edit it did not version would wait for the next one")
	}

	settleCurrentGeneration(t, service, artifactID)
	if stored := latestVersionMarkdown(t, service, artifactID); !strings.Contains(stored, "Typed.") {
		t.Fatalf("the version stores %q, want the typed paragraph among it", stored)
	}
}

// An edit that lands in the room while a settlement spells is no part of that settlement's
// version, and starts no try of it again: the settlement makes one try, and versions the tree it
// read at the position of the read's last stored update, whether or not the room's persistence
// stored the edit before the settlement took its lock. That holds whether the read's updates were
// stored before the read or while the settlement spelled, and whether or not a write held a
// suppression slot of the room at the read. The edit is the one update stored past that
// position, the stored history replays to the version there, the room keeps no watch of the read,
// and the document still owes a settlement, which versions the edit, whether the same process
// runs it or a process started after this one ended without settling.
func TestAnEditLandingWhileASettlementSpellsIsVersionedByALaterSettlement(t *testing.T) {
	t.Parallel()
	const (
		storedBefore = "the read stored before it"
		storedDuring = "the read stored while it spells"
		slotAtRead   = "a write's slot queued at the read"
	)
	for _, read := range []string{storedBefore, storedDuring, slotAtRead} {
		for _, editStored := range []bool{true, false} {
			for _, restart := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/edit stored before the lock=%v/restarted=%v", read, editStored, restart), func(t *testing.T) {
					t.Parallel()
					ctx := context.Background()
					service, artifactID, _ := roundTripService(t)
					if !editStored {
						service.hooks = newTestHooks()
						testcleanup.Add(t, func() { service.hooks.releaseFlushHold(artifactID) })
					}
					registry := metrics.New()
					service.RegisterSpellingEvents(registry)
					seedRoom(t, service, artifactID, craftedDocument, nil)
					if err := service.warmLiveDocument(ctx, artifactID); err != nil {
						t.Fatalf("load the document's room: %v", err)
					}
					head := func(what string) int64 {
						var version int64
						if err := service.store.Pool.QueryRow(ctx, `select max(version) from doc_updates where artifact_id = $1`, artifactID).Scan(&version); err != nil {
							t.Errorf("read the head %s: %v", what, err)
						}
						return version
					}
					// beforeEdit lets go of whatever holds the read's updates or the room's
					// persistence at the read, once the settlement has read and spelled the room.
					beforeEdit := func() {}
					switch read {
					case storedDuring:
						// The room's persistence takes Before. and waits at its flush, so the read
						// holds it unstored.
						taken, release := make(chan struct{}), make(chan struct{})
						var holding atomic.Bool
						service.beforeFlushMeasure = func(room string) {
							if room == artifactID && holding.CompareAndSwap(false, true) {
								close(taken)
								<-release
							}
						}
						editAsPeer(t, service, artifactID, appendParagraph("Before."))
						testwait.Receive(t, "the room's persistence to take Before.", taken)
						beforeEdit = func() { close(release) }
					case slotAtRead:
						// A catch-up that applies nothing holds such a slot and cancels it
						// (applyRemoteBatch).
						editAsPeer(t, service, artifactID, appendParagraph("Before."))
						waitForLandedAppends(t, service, artifactID)
						slot := service.prepareSuppressedPersistence(artifactID)
						beforeEdit = func() { service.cancelSuppressedPersistence(artifactID, slot) }
					default:
						editAsPeer(t, service, artifactID, appendParagraph("Before."))
						waitForLandedAppends(t, service, artifactID)
					}
					var tries atomic.Int32
					var headBeforeEdit int64
					service.afterSettleReadBeforeLock = func(room string) {
						if tries.Add(1) > 1 {
							return
						}
						beforeEdit()
						waitForLandedAppends(t, service, room)
						headBeforeEdit = head("before the edit")
						if !editStored {
							// The edit's append waits until the settlement has committed.
							if err := service.HoldRoomPersistenceUntilFlush(room, time.Hour); err != nil {
								t.Errorf("hold the room's persistence: %v", err)
							}
						}
						editAsPeer(t, service, room, appendParagraph("During."))
						if editStored {
							waitForLandedAppends(t, service, room)
						}
					}

					settleNow(service, artifactID)
					service.hooks.releaseFlushHold(artifactID)
					waitForLandedAppends(t, service, artifactID)
					if counts := spellingEventCounts(t, registry); tries.Load() != 1 || counts[spellingEventRetry] != 0 || counts[spellingEventDeferral] != 0 {
						t.Fatalf("the settlement made %d tries and the series counts %v, want one try, no retry and no deferral", tries.Load(), counts)
					}
					cursor := service.cursorOf(service.srv.GetDoc(artifactID))
					cursor.mu.Lock()
					watched := len(cursor.reads)
					cursor.mu.Unlock()
					if watched != 0 {
						t.Fatalf("the room keeps %d watches of reads after the settlement ended, want none", watched)
					}
					stored := latestVersionMarkdown(t, service, artifactID)
					if !strings.Contains(stored, "Before.") || strings.Contains(stored, "During.") {
						t.Fatalf("the settlement versioned %q, want the read, with Before. and without During.", stored)
					}
					var position int64
					if err := service.store.Pool.QueryRow(ctx, `
						select doc_update_version from artifact_versions where artifact_id = $1 order by number desc limit 1
					`, artifactID).Scan(&position); err != nil {
						t.Fatalf("read the version's position: %v", err)
					}
					if headAfterEdit := head("after the edit"); position != headBeforeEdit || headAfterEdit <= position {
						t.Fatalf("the version records position %d, want %d, where the read's updates were stored, with the edit alone past it through %d", position, headBeforeEdit, headAfterEdit)
					}
					if report, err := CheckStoredOrder(ctx, service.store.Pool, artifactID, time.Time{}); err != nil || !report.Clean() {
						t.Fatalf("the stored history replays as %+v (%v), want every version the fold through its position", report, err)
					}
					if owed, err := settlementPending(ctx, service.store.Pool, artifactID); err != nil || !owed {
						t.Fatalf("the document owes a settlement: %v (%v), want it owing the edit", owed, err)
					}

					settler := service
					if restart {
						settler = New(Deps{Store: service.store, Events: events.NewBroker(), Settle: 20 * time.Millisecond})
						testcleanup.Add(t, func() {
							if err := settler.Shutdown(context.Background()); err != nil {
								t.Errorf("shut the restarted service down: %v", err)
							}
						})
						if err := settler.resumeOwedSettlements(ctx, 0); err != nil {
							t.Fatalf("resume the document's settlement: %v", err)
						}
						waitFor(t, 30*time.Second, "the resumed settlement to commit", func() bool {
							owed, err := settlementPending(ctx, service.store.Pool, artifactID)
							return err == nil && !owed
						})
					} else {
						settleCurrentGeneration(t, service, artifactID)
					}
					if stored := latestVersionMarkdown(t, settler, artifactID); !strings.Contains(stored, "During.") {
						t.Fatalf("the later settlement versioned %q, want the edit that landed while the first spelled", stored)
					}
					if report, err := CheckStoredOrder(ctx, service.store.Pool, artifactID, time.Time{}); err != nil || !report.Clean() {
						t.Fatalf("the stored history replays as %+v (%v) after the later settlement", report, err)
					}
				})
			}
		}
	}
}

// A settlement whose read holds shapes no markdown spells repairs its room with the spelling it
// made before its lock: nothing spells from its read on, and so nothing spells inside the room's
// lock, which the repair's transaction holds.
//
//nolint:paralleltest // it records every spelling the package makes (documentSpellings).
func TestASettlementsRepairSpellsNothingInsideTheRoomsLock(t *testing.T) {
	service, artifactID, _ := roundTripService(t)
	seedRoom(t, service, artifactID, "Start.\n", roundTripLossyRoom())
	record := recordSpellings(t)
	var beforeLock, insideRepair int
	service.afterSettleReadBeforeLock = func(string) { beforeLock = len(record.rendered()) }
	service.afterSettleRepairChecked = func(string) { insideRepair = len(record.rendered()) }
	rounds := service.spellingRepairs.rounds.Load()

	settleBrowserWrite(t, service, artifactID)

	if service.spellingRepairs.rounds.Load() == rounds {
		t.Fatal("the settlement wrote no repair, want one into its room")
	}
	if after := len(record.rendered()); beforeLock != 1 || insideRepair != beforeLock || after != beforeLock {
		t.Fatalf("spellings: %d by the read before the lock, %d inside the repair, %d after the settlement; want one, none more", beforeLock, insideRepair, after)
	}
	requireStored(t, service, artifactID, roundTripSpelledRoom, nil)
}

// settleCountingTries settles artifactID's room as a browser's write arms it and answers how many
// tries the settlement made: each reads and spells its room before its lock.
func settleCountingTries(t *testing.T, service *Service, artifactID string) int {
	t.Helper()
	var tries atomic.Int32
	service.afterSettleReadBeforeLock = func(string) { tries.Add(1) }
	settleBrowserWrite(t, service, artifactID)
	service.afterSettleReadBeforeLock = nil
	return int(tries.Load())
}

// requireVersionedInOneTry fails unless the settlement made one try and wrote one version over
// before, counting no retry and no deferral and leaving the document owing no settlement.
func requireVersionedInOneTry(t *testing.T, service *Service, registry *metrics.Registry, artifactID string, before, tries int) {
	t.Helper()
	counts := spellingEventCounts(t, registry)
	if tries != 1 || counts[spellingEventRetry] != 0 || counts[spellingEventDeferral] != 0 {
		t.Fatalf("the settlement made %d tries and the series counts %v, want one try, no retry and no deferral", tries, counts)
	}
	if after := latestVersionNumber(t, service, artifactID); after != before+1 {
		t.Fatalf("the latest version is %d, want %d, the settlement's", after, before+1)
	}
	owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
	if err != nil || owed {
		t.Fatalf("the document owes a settlement: %t (%v), want none", owed, err)
	}
}

// A settlement whose read lacks block ids stamps them into its room and versions the stamped tree
// in the same try: it spelled that tree before its lock with the ids the stamp then writes
// (stampBlockIDs), so a stamp into a room unchanged since the read starts nothing again.
func TestASettlementThatStampsBlockIDsVersionsInTheSameTry(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	seedRoom(t, service, artifactID, "Start.\n", withoutBlockIDs(parsed(t, craftedDocument)))
	if pmdoc.BlockIDRepairCount(liveTree(t, service, artifactID)) == 0 {
		t.Fatal("every block of the room holds an id, so the settlement stamps none: this test proves nothing")
	}
	before := latestVersionNumber(t, service, artifactID)

	tries := settleCountingTries(t, service, artifactID)

	requireVersionedInOneTry(t, service, registry, artifactID, before, tries)
	room := liveTree(t, service, artifactID)
	if repairs := pmdoc.BlockIDRepairCount(room); repairs != 0 {
		t.Fatalf("the room still lacks %d block ids, want the stamp written", repairs)
	}
	stored, err := pmdoc.ParseRendering(latestVersionMarkdown(t, service, artifactID))
	if err != nil || !stored.Equal(room) {
		t.Fatalf("the version reads back as another tree than the stamped room (%v)", err)
	}
}

// A settlement that repairs a check block a browser wrote breaking a rule writes the repair into
// its room and versions the room with it in the same try, holding the spelling it made before its
// lock for every block it did not repair: a repair into a room unchanged since the read starts
// nothing again.
func TestASettlementThatReconcilesATypedBlockVersionsInTheSameTry(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	artifactID := writeIndexedDocument(t, database, service, "verification", craftedDocument+"\n"+ciCheckOf("c1", ciCheckKept))
	browserReplaceText(t, service, artifactID, craftedDocument+"\n"+ciCheckOf("c1", `run="go test ./..." `+ciCheckKept), model.Actor{Kind: "user", ID: "bob"})
	waitForLandedAppends(t, service, artifactID)
	typed := liveTree(t, service, artifactID)
	before := latestVersionNumber(t, service, artifactID)

	tries := settleCountingTries(t, service, artifactID)

	room := liveTree(t, service, artifactID)
	if room.EqualWithBlockIDs(typed) || liveCIChecks(t, service, artifactID)["c1"] != "" {
		t.Fatal("the settlement wrote no repair of the check into the room: this test proves nothing")
	}
	requireVersionedInOneTry(t, service, registry, artifactID, before, tries)
	stored, err := pmdoc.ParseRendering(latestVersionMarkdown(t, service, artifactID))
	if err != nil || !stored.Equal(room) {
		t.Fatalf("the version reads back as another tree than the reconciled room (%v)", err)
	}
}

// A settlement whose read holds an HTML value no markdown spells, as a room holding the parse of
// a document's stored bytes can, spells that read once before its lock, writes the repair it spelled
// into its room under the lock and versions the repair's spelling: one try, one spelling and one
// owner-lock hold, and the version reads back as the repaired room.
//
//nolint:paralleltest // it records every spelling and every owner-lock hold the package makes (documentSpellings, OwnerLockHoldsForTest).
func TestASettlementWhoseReadNeedsASpellingRepairTakesOneTryOneSpellingAndOneHold(t *testing.T) {
	service, artifactID, _ := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	lossy := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some("~~~")}}}}},
		{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "after"}}},
	}}
	pmdoc.EnsureBlockIDs(lossy)
	seedRoom(t, service, artifactID, "Start.\n", lossy)
	before := latestVersionNumber(t, service, artifactID)
	record := recordSpellings(t)
	var holds atomic.Int32
	var wrongRun atomic.Bool
	restore := OwnerLockHoldsForTest(func(run OwnerLockRunForTest, _, _ time.Time) {
		holds.Add(1)
		if run.ID == 0 || run.SettlementArtifactID != artifactID {
			wrongRun.Store(true)
		}
	})
	testcleanup.Add(t, restore)

	tries := settleCountingTries(t, service, artifactID)
	restore()

	if spellings, held := len(record.rendered()), holds.Load(); spellings != 1 || held != 1 {
		t.Fatalf("the settlement made %d spellings and %d owner-lock holds, want one of each", spellings, held)
	}
	if wrongRun.Load() {
		t.Fatalf("the settlement recorded an owner-lock hold without its run identity for %s", artifactID)
	}
	requireVersionedInOneTry(t, service, registry, artifactID, before, tries)
	stored := latestVersionMarkdown(t, service, artifactID)
	back, err := pmdoc.ParseRendering(stored)
	if err != nil || stored != "\\~~~\n\nafter\n" || !back.Equal(liveTree(t, service, artifactID)) {
		t.Fatalf("the version stores %q (%v), want the HTML value written as its text and read back as the repaired room", stored, err)
	}
}

// A browser's write of the crafted document, whose paragraph of 300 conflicting nodes stops its
// spelling at the work bound, is versioned by its first settlement: the settlement repairs the room
// with the spelling it made before its lock and versions that spelling, since the room read again
// holds the tree that spelling stores. It makes one try, counts no deferral and leaves the document
// owing no settlement.
func TestTheCraftedDocumentWrittenThroughTheRoomIsVersionedByOneSettlement(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	seedRoom(t, service, artifactID, "Start.\n", pmdoctest.CraftedDocument())
	before := latestVersionNumber(t, service, artifactID)

	tries := settleCountingTries(t, service, artifactID)

	if counts := spellingEventCounts(t, registry); counts[spellingEventWorkBound] != 1 {
		t.Fatalf("the series counts %v, want the spelling stopped at the work bound once: this test proves nothing", counts)
	}
	requireVersionedInOneTry(t, service, registry, artifactID, before, tries)
	stored, err := pmdoc.ParseRendering(latestVersionMarkdown(t, service, artifactID))
	if err != nil || !stored.Equal(liveTree(t, service, artifactID)) {
		t.Fatalf("the version reads back as another tree than the repaired room (%v)", err)
	}
}
