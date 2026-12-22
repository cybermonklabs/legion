package docs

import (
	"context"
	"errors"
	"fmt"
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

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// craftedDocument holds a link whose title holds a line break, a node of the five writers, so
// every write of it spells its tree.
const craftedDocument = "see [x](https://u.test \"a&#10;b\")\n\nFirst.\n"

// insertOneBlock is an edit batch inserting one new block at the document's end.
var insertOneBlock = []model.EditOp{{Op: "insert", After: "end", Markdown: "Inserted."}}

var spellRunAuthor = model.Actor{Kind: "user", ID: "alice"}

// spellingEventCounts is each event of SpellingEventsMetric registry serves, as /metrics scrapes it.
func spellingEventCounts(t *testing.T, registry *metrics.Registry) map[string]int {
	t.Helper()
	recorder := httptest.NewRecorder()
	registry.Handler().ServeHTTP(recorder, httptest.NewRequest("GET", "/metrics", nil))
	counts := map[string]int{}
	for line := range strings.Lines(recorder.Body.String()) {
		rest, held := strings.CutPrefix(line, SpellingEventsMetric+`{event="`)
		if !held {
			continue
		}
		event, value, _ := strings.Cut(rest, `"} `)
		count, err := strconv.Atoi(strings.TrimSpace(value))
		if err != nil {
			t.Fatalf("read the series line %q: %v", line, err)
		}
		counts[event] = count
	}
	return counts
}

// editInTry is one try of an edit request (SpellingTries' try): ops applied and versioned in a
// transaction of its own under ctx's run, and committed.
func editInTry(ctx context.Context, service *Service, artifactID string, ops []model.EditOp) error {
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	if _, err := service.ApplyOps(joined, artifactID, ops, spellRunAuthor, nil); err != nil {
		return err
	}
	if _, err := service.SnapshotVersion(joined, artifactID, spellRunAuthor); err != nil {
		return err
	}
	return ledger.Commit(ctx)
}

// editRequest runs ops as an edit request does (api's applyEdits): built and spelled before its
// lock, then tried until a try finds its tree spelled. beforeTry runs ahead of each try, with the
// try's number from 1, and its run.
func editRequest(t *testing.T, service *Service, artifactID string, ops []model.EditOp, beforeTry func(try int, run *spellRun)) (tries int) {
	t.Helper()
	ctx := context.Background()
	var tryErr error
	err := service.SpellingTries(ctx, func(ctx context.Context) {
		service.SpellEditBeforeLock(ctx, artifactID, ops, nil)
	}, func(ctx context.Context) {
		tries++
		if beforeTry != nil {
			beforeTry(tries, spellRunFrom(ctx))
		}
		tryErr = editInTry(ctx, service, artifactID, ops)
	})
	if err != nil || tryErr != nil {
		t.Fatalf("the edit request ended with %v, its last try with %v, want it stored", err, tryErr)
	}
	return tries
}

// appendParagraph is a browser's edit that adds text as the document's last paragraph, under an id
// the browser minted, as its editor writes a new block, so no settlement stamps one into it.
func appendParagraph(text string) func(*pmdoc.Node) *pmdoc.Node {
	return func(tree *pmdoc.Node) *pmdoc.Node {
		paragraph := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
		pmdoc.EnsureBlockIDs(paragraph)
		next := *tree
		next.Children = append(append([]*pmdoc.Node(nil), tree.Children...), paragraph)
		return &next
	}
}

// A request whose tree changes under its lock three times, as a person typing in the room makes
// it, lets go and spells again twice before its lock, then spells once under the lock on its
// third try, and is stored, never refused: the series counts three retries and one spelling under
// the lock, whose line says how long it took.
func TestARequestWhoseTreeChangesThreeTimesSpellsOnceUnderItsLock(t *testing.T) {
	t.Parallel()
	service, artifactID, logs := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	seedRoom(t, service, artifactID, craftedDocument, nil)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}

	tries := editRequest(t, service, artifactID, insertOneBlock, func(try int, _ *spellRun) {
		editAsPeer(t, service, artifactID, appendParagraph(fmt.Sprintf("Typed %d.", try)))
	})

	if tries != 3 {
		t.Fatalf("the request ran %d tries, want 3: two that let go and the third under its lock", tries)
	}
	counts := spellingEventCounts(t, registry)
	if counts[spellingEventRetry] != 3 || counts[spellingEventUnderLock] != 1 {
		t.Fatalf("the series counts %v, want 3 retries and 1 spelling under the lock", counts)
	}
	lines := linesHolding(logs.String(), underLockMessage)
	if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, " duration_ms=") || !strings.Contains(lines, " path=edit") {
		t.Fatalf("the under-lock lines are %q, want one, naming the edit and its duration_ms", lines)
	}
	stored := latestVersionMarkdown(t, service, artifactID)
	if !strings.Contains(stored, "Inserted.") || !strings.Contains(stored, "Typed 3.") {
		t.Fatalf("the version stores %q, want the inserted block beside the room's last typing", stored)
	}
}

// An edit inserting one new block into a crafted document spells once, before its lock: the build
// under the lock mints the new block's id afresh, and the spelling made before the lock is carried
// to it (carriedSpelling), so no try lets go and none spells under the lock. It holds whether the
// document's room is resident in this process or only in another one, whose room the write's
// fork reads from the store once that process has flushed it.
func TestAnEditInsertingOneBlockSpellsOnceBeforeItsLock(t *testing.T) {
	// Not parallel: it records every spelling the package makes (documentSpellings).
	check := func(t *testing.T, writer *Service, artifactID string) {
		t.Helper()
		registry := metrics.New()
		writer.RegisterSpellingEvents(registry)
		record := recordSpellings(t)
		tries := editRequest(t, writer, artifactID, insertOneBlock, nil)
		spelled := record.rendered()
		if tries != 1 || len(spelled) != 1 {
			t.Fatalf("the edit ran %d tries and %d spellings, want one of each:\n%s", tries, len(spelled), renderedList(spelled))
		}
		if counts := spellingEventCounts(t, registry); counts[spellingEventRetry] != 0 || counts[spellingEventUnderLock] != 0 {
			t.Fatalf("the series counts %v, want no retry and no spelling under the lock", counts)
		}
		if stored := latestVersionMarkdown(t, writer, artifactID); !strings.Contains(stored, "Inserted.") {
			t.Fatalf("the version stores %q, want the inserted block", stored)
		}
	}
	t.Run("the room resident in this process", func(t *testing.T) {
		service, artifactID, _ := roundTripService(t)
		seedRoom(t, service, artifactID, craftedDocument, nil)
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		check(t, service, artifactID)
	})
	t.Run("the room resident in another process", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "# First")
		writer, _ := newTestServiceInstance(t, database)
		holder, _ := newTestServiceInstance(t, storetest.SecondProcess(t, database))
		writer.settle, holder.settle = time.Hour, time.Hour
		seedServiceText(t, writer, artifactID, craftedDocument)
		settleCurrentGeneration(t, writer, artifactID)
		if err := writer.Evict(context.Background(), artifactID); err != nil {
			t.Fatalf("evict the writer's room: %v", err)
		}
		if err := holder.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the other process's room: %v", err)
		}
		if writer.srv.GetDoc(artifactID) != nil {
			t.Fatal("the writer holds a room of the document, want it in the other process alone")
		}
		check(t, writer, artifactID)
	})
}

// An edit inserting a block after the 300-node paragraph, whose spelling stops at the work bound,
// is stored in one try, as the release before stores it: the judgement of the text the edit stores
// reads the stopped paragraph as its spelling stores it (boundedAsStored), so the block after it
// reads back as written and nothing is refused.
func TestAnInsertAfterAParagraphTheWorkBoundStopsIsStored(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	seedRoom(t, service, artifactID, "Start.\n", pmdoctest.CraftedDocument())

	if tries := editRequest(t, service, artifactID, insertOneBlock, nil); tries != 1 {
		t.Fatalf("the edit ran %d tries, want one", tries)
	}
	if counts := spellingEventCounts(t, registry); counts[spellingEventWorkBound] != 1 || counts[spellingEventRetry] != 0 || counts[spellingEventUnderLock] != 0 {
		t.Fatalf("the series counts %v, want one stop at the work bound, no retry and no spelling under the lock", counts)
	}
	back, err := pmdoc.ParseRendering(latestVersionMarkdown(t, service, artifactID))
	if err != nil {
		t.Fatalf("the version does not read: %v", err)
	}
	if last := back.Children[len(back.Children)-1]; last.Type != "paragraph" || pmdoc.TextContent(last) != "Inserted." {
		t.Fatalf("the version's last block reads %s %q, want the inserted paragraph", last.Type, pmdoc.TextContent(last))
	}
}

// An edit inserting a block after the 300-node paragraph whose tries are forced to find their tree
// unspelled spells it once under its lock, slowed past H, so the hold path stores it, and is
// stored: the judgement of the text it stores reads that held rendering as the hold path stores
// it, not in the release before's bytes, which a search past H would write every candidate in.
func TestAnInsertSpelledUnderItsLockPastTheHoldBoundIsStored(t *testing.T) {
	// Not parallel: it slows every spelling the package makes within a place
	// (pmdoc.SlowSpellingsForTest).
	service, artifactID, _ := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	service.SetSpellPlacesForTest(2, 50*time.Millisecond)
	seedRoom(t, service, artifactID, "Start.\n", pmdoctest.CraftedDocument())
	forgotten := service.ForgetSpellingsForTest(maxSpellingTries)
	restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(200 * time.Millisecond))
	testcleanup.Add(t, restore)

	tries := editRequest(t, service, artifactID, insertOneBlock, nil)
	restore()

	if forgotten() != maxSpellingTries || tries != maxSpellingTries {
		t.Fatalf("the request made %d tries, %d of them forced, want %d, each forced", tries, forgotten(), maxSpellingTries)
	}
	if counts := spellingEventCounts(t, registry); counts[spellingEventUnderLock] != 1 || counts[spellingEventHoldBound] != 1 {
		t.Fatalf("the series counts %v, want one spelling under the lock, stopped at the hold bound", counts)
	}
	back, err := pmdoc.ParseRendering(latestVersionMarkdown(t, service, artifactID))
	if err != nil {
		t.Fatalf("the version does not read: %v", err)
	}
	if last := back.Children[len(back.Children)-1]; last.Type != "paragraph" || pmdoc.TextContent(last) != "Inserted." {
		t.Fatalf("the version's last block reads %s %q, want the inserted paragraph", last.Type, pmdoc.TextContent(last))
	}
}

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
func TestASettlementsRepairSpellsNothingInsideTheRoomsLock(t *testing.T) {
	// Not parallel: it records every spelling the package makes (documentSpellings).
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

// The places never run more spellings at once than their capacity, however many writes take one,
// and every write that waits gets one. Each write holds its place until all eight have taken one or
// wait for one, so every write meets the places full.
func TestSpellPlacesRunNoMoreSpellingsThanTheirCapacity(t *testing.T) {
	t.Parallel()
	places := newSpellPlaces(2, time.Hour, time.Now)
	var running, most atomic.Int32
	held := make(chan struct{})
	var wait sync.WaitGroup
	for range 8 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			place, err := places.take(context.Background(), false)
			if err != nil {
				t.Errorf("take a place: %v", err)
				return
			}
			now := running.Add(1)
			for seen := most.Load(); now > seen && !most.CompareAndSwap(seen, now); seen = most.Load() {
			}
			<-held
			running.Add(-1)
			place.release()
		}()
	}
	testwait.Eventually(t, "each of the eight writes spelling or waiting for a place", func() bool {
		places.mu.Lock()
		waiting := len(places.writes)
		places.mu.Unlock()
		return int(running.Load())+waiting == 8
	})
	close(held)
	wait.Wait()
	if most.Load() > 2 {
		t.Fatalf("%d spellings ran at once, want at most the 2 places", most.Load())
	}
}

// A request that tries twice more than it needs leaves what one that spelled once leaves: its
// version, its authors, the room's history, the document's pending authors, the events it
// appended and the document's anchors. The tries it abandons roll back whole.
func TestARequestRetriedTwiceLeavesWhatOneTryLeaves(t *testing.T) {
	t.Parallel()
	const commentID, markID = "00000000-0000-4000-8000-000000000002", "retried-mark"
	type left struct {
		markdown string
		number   int
		authors  []model.Actor
		updates  int
		owed     int
		events   []appendedEvent
		anchors  []string
	}
	run := func(t *testing.T, retried bool) left {
		t.Helper()
		ctx := context.Background()
		service, artifactID, _ := roundTripService(t)
		seedRoom(t, service, artifactID, craftedDocument, nil)
		if err := service.warmLiveDocument(ctx, artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		// An open comment whose stored quote is stale, so the request's write refreshes its anchor
		// and appends that refresh's event.
		if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkComment, ID: markID, By: spellRunAuthor}, "First", nil); err != nil {
			t.Fatalf("mark the comment's quote: %v", err)
		}
		insertAnchorRow(t, service, artifactID, "comment", commentID, markID, "Firs")
		var before int
		if err := service.store.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&before); err != nil {
			t.Fatalf("count the document's updates: %v", err)
		}
		lastEvent := latestEventID(t, service.store)
		tries := editRequest(t, service, artifactID, insertOneBlock, func(try int, run *spellRun) {
			if retried && try <= 2 {
				// The try finds no spelling of its tree, as one whose pre-read went stale does.
				run.mu.Lock()
				run.spelled = nil
				run.mu.Unlock()
			}
		})
		if want := map[bool]int{false: 1, true: 3}[retried]; tries != want {
			t.Fatalf("the request ran %d tries, want %d", tries, want)
		}
		var got left
		got.markdown = latestVersionMarkdown(t, service, artifactID)
		got.number = latestVersionNumber(t, service, artifactID)
		got.authors = latestVersionAuthors(t, service, artifactID)
		var after int
		if err := service.store.Pool.QueryRow(ctx, `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&after); err != nil {
			t.Fatalf("count the document's updates: %v", err)
		}
		got.updates = after - before
		if err := service.store.Pool.QueryRow(ctx, `select count(*) from doc_pending_authors where artifact_id = $1`, artifactID).Scan(&got.owed); err != nil {
			t.Fatalf("count the document's pending authors: %v", err)
		}
		got.events = eventsAfter(t, service.store, lastEvent)
		got.anchors = documentAnchors(t, service, artifactID)
		return got
	}
	once, retried := run(t, false), run(t, true)
	var differ []string
	for name, same := range map[string]bool{
		"version":         once.markdown == retried.markdown && once.number == retried.number,
		"authors":         fmt.Sprint(once.authors) == fmt.Sprint(retried.authors),
		"history":         once.updates == retried.updates,
		"pending authors": once.owed == retried.owed,
		"events":          fmt.Sprint(once.events) == fmt.Sprint(retried.events),
		"anchors":         fmt.Sprint(once.anchors) == fmt.Sprint(retried.anchors),
	} {
		if !same {
			differ = append(differ, name)
		}
	}
	if len(differ) > 0 {
		slices.Sort(differ)
		t.Fatalf("a request retried twice left other %s than one try: it left %+v, want what one try left, %+v", strings.Join(differ, ", "), retried, once)
	}
	if len(once.events) == 0 || !strings.Contains(fmt.Sprint(once.anchors), `"quote": "First"`) {
		t.Fatalf("one try appended the events %+v and left the anchors %v, want its write to refresh the comment's anchor to its quote and append that refresh's event", once.events, once.anchors)
	}
}

// documentAnchors is each open or closed anchored ask and comment row of artifactID, by its id,
// with its stored anchor less the document's id, which differs between two services' databases.
func documentAnchors(t *testing.T, service *Service, artifactID string) []string {
	t.Helper()
	rows, err := service.store.Pool.Query(context.Background(), `
		select 'ask ' || id::text || ' ' || (anchor - 'artifact_id')::text from asks where anchor->>'artifact_id' = $1
		union all
		select 'comment ' || id::text || ' ' || (anchor - 'artifact_id')::text from comments where anchor->>'artifact_id' = $1
		order by 1
	`, artifactID)
	if err != nil {
		t.Fatalf("read the document's anchors: %v", err)
	}
	anchors, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the document's anchors: %v", err)
	}
	return anchors
}

// uploadRequest runs an upload replacing artifactID's text with markdown as the upload route does
// (api's storeArtifact): spelled before its lock, then tried until a try finds its tree spelled.
// It answers the upload's answer, the markdown it stored.
func uploadRequest(t *testing.T, service *Service, artifactID, markdown string) string {
	t.Helper()
	answer, err := uploadAnswer(t, service, artifactID, markdown)
	if err != nil {
		t.Fatalf("the upload request's last try ended with %v, want it stored", err)
	}
	return answer
}

// uploadAnswer is uploadRequest's upload of markdown, answering the refusal its last try met
// rather than failing on it.
func uploadAnswer(t *testing.T, service *Service, artifactID, markdown string) (string, error) {
	t.Helper()
	var answer string
	var tryErr error
	err := service.SpellingTries(context.Background(), func(ctx context.Context) {
		service.SpellUploadBeforeLock(ctx, artifactID, markdown, false)
	}, func(ctx context.Context) {
		tryErr = func() error {
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if answer, err = service.ReplaceText(joined, artifactID, markdown, spellRunAuthor, nil); err != nil {
				return err
			}
			return ledger.Commit(ctx)
		}()
	})
	if err != nil {
		t.Fatalf("the upload request ended with %v, want its tries run", err)
	}
	return answer, tryErr
}

// A spelling slowed past H takes the hold path and is stored, never refused, logged once with
// cause=hold-bound and counted once, and the document owes no settlement after it. An upload's
// answer and its room hold the parse of the stored bytes; a settlement versions the held bytes
// while its room keeps the tree written into it. Where no rendering of the hold path reads back
// and the release before refuses the write, the write is refused as that release refuses it, and
// its stop is logged and counted once all the same.
func TestASpellingSlowedPastTheHoldBoundIsStoredAndOwesNoSettlement(t *testing.T) {
	// Not parallel: it slows every spelling the package makes within a place
	// (pmdoc.SlowSpellingsForTest), plants a refusal of the hold path's readings
	// (pmdoc.PlantHoldRefusalForTest) and counts the readings past H of the process.
	const hold, slowed = 50 * time.Millisecond, 200 * time.Millisecond
	pastHold := func(t *testing.T) (*Service, string, *storetest.LockedLog, *metrics.Registry) {
		t.Helper()
		service, artifactID, logs := roundTripService(t)
		registry := metrics.New()
		service.RegisterSpellingEvents(registry)
		service.SetSpellPlacesForTest(2, hold)
		return service, artifactID, logs, registry
	}
	requireOneHoldStop := func(t *testing.T, logs *storetest.LockedLog, registry *metrics.Registry, path string) {
		t.Helper()
		if counts := spellingEventCounts(t, registry); counts[spellingEventHoldBound] != 1 {
			t.Fatalf("the series counts %v, want 1 stop at the hold bound", counts)
		}
		lines := linesHolding(logs.String(), holdBoundStopMessage)
		if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, " cause=hold-bound") || !strings.Contains(lines, " path="+path) {
			t.Fatalf("the hold-bound lines are %q, want one, naming the %s", lines, path)
		}
	}
	requireOwesNothing := func(t *testing.T, service *Service, artifactID string) {
		t.Helper()
		owed, err := settlementPending(context.Background(), service.store.Pool, artifactID)
		if err != nil || owed {
			t.Fatalf("the document owes a settlement: %t (%v), want none", owed, err)
		}
	}

	t.Run("an upload", func(t *testing.T) {
		service, artifactID, logs, registry := pastHold(t)
		seedRoom(t, service, artifactID, "Start.\n", nil)
		restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(slowed))
		testcleanup.Add(t, restore)

		answer := uploadRequest(t, service, artifactID, craftedDocument)
		restore()

		requireOneHoldStop(t, logs, registry, "upload")
		back, err := pmdoc.ParseRendering(answer)
		if err != nil {
			t.Fatalf("the upload's answer does not read: %v", err)
		}
		if room := liveTree(t, service, artifactID); !room.Equal(back) {
			t.Fatal("the room holds another tree than the parse of the upload's answer")
		}
		// The upload hands its room the rendering it stored, which the settlement after it
		// versions with no spelling of its own.
		settleBrowserWrite(t, service, artifactID)
		if stored := latestVersionMarkdown(t, service, artifactID); stored != answer {
			t.Fatalf("the settlement after the upload versions %q, want the bytes the upload answered, %q", stored, answer)
		}
		requireOneHoldStop(t, logs, registry, "upload")
		requireOwesNothing(t, service, artifactID)
	})

	t.Run("a settlement", func(t *testing.T) {
		service, artifactID, logs, registry := pastHold(t)
		seedRoom(t, service, artifactID, "Start.\n", parsed(t, craftedDocument))
		written := liveTree(t, service, artifactID)
		number := latestVersionNumber(t, service, artifactID)
		restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(slowed))
		testcleanup.Add(t, restore)

		settleBrowserWrite(t, service, artifactID)
		restore()

		requireOneHoldStop(t, logs, registry, pathSettlement)
		if after := latestVersionNumber(t, service, artifactID); after <= number {
			t.Fatalf("the settlement left version %d as the latest, want a version of the held bytes", after)
		}
		if room := liveTree(t, service, artifactID); !room.EqualWithBlockIDs(written) {
			t.Fatal("the settlement changed the room's tree, want it kept as written")
		}
		requireOwesNothing(t, service, artifactID)
	})

	// An upload holding a block no rendering of the hold path lets the reader take (every reading
	// refused, pmdoc.PlantHoldRefusalForTest), whose title's second line opens a heading, which
	// the release before's bytes read back otherwise: it is refused as that release refuses it
	// (pmdoc.HeldRefusal), the caller's markdown to fix (ErrInvalidMarkdown) as that release's parse
	// of the upload answered it, not the write's own refusal (ErrDocSchema), and stores nothing,
	// logs its stop at the hold bound once, naming every top-level block, and counts it once,
	// retrying nothing; past H it reads the hold path's two readings and the release before's bytes
	// once more (pmdoc.ReadingsPastDeadlineForTest).
	t.Run("an upload whose hold path finds no readable rendering and whose base bytes misread", func(t *testing.T) {
		service, artifactID, logs, registry := pastHold(t)
		seedRoom(t, service, artifactID, "Start.\n", nil)
		number := latestVersionNumber(t, service, artifactID)
		const planted = "Planted."
		markdown := "See [x](https://u.test \"a&#10;# b\").\n\n" + planted + "\n"
		written, err := pmdoc.ParseForWrite(markdown, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, baseErr := pmdoc.BaseOutcome(written)
		if baseErr == nil {
			t.Fatal("control: the release before takes the upload's bytes, so it plants no refusal")
		}
		restorePlant := sync.OnceFunc(pmdoc.PlantHoldRefusalForTest(planted, -1, false))
		testcleanup.Add(t, restorePlant)
		restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(slowed))
		testcleanup.Add(t, restore)
		readings := pmdoc.ReadingsPastDeadlineForTest()

		_, refusal := uploadAnswer(t, service, artifactID, markdown)
		readings = pmdoc.ReadingsPastDeadlineForTest() - readings
		restore()
		restorePlant()

		if refusal == nil || !strings.HasSuffix(refusal.Error(), baseErr.Error()) {
			t.Fatalf("the upload answered %v, want the release before's refusal %v", refusal, baseErr)
		}
		if !errors.Is(refusal, ErrInvalidMarkdown) || errors.Is(refusal, ErrDocSchema) {
			t.Fatalf("the upload answered %v, want it the caller's markdown to fix (ErrInvalidMarkdown), as the release before answered it", refusal)
		}
		requireOneHoldStop(t, logs, registry, "upload")
		line := linesHolding(logs.String(), holdBoundStopMessage)
		if blocks := strings.Split(strings.Trim(lossField(line, "blocks"), `"`), ","); len(blocks) != len(written.Children) {
			t.Fatalf("the hold-bound line names blocks %v, want every top-level block, %d", blocks, len(written.Children))
		}
		if counts := spellingEventCounts(t, registry); counts[spellingEventRetry] != 0 {
			t.Fatalf("the series counts %v, want no retry", counts)
		}
		if readings != 3 {
			t.Fatalf("the upload read %d times past H, want the hold path's two readings and the release before's one", readings)
		}
		if after := latestVersionNumber(t, service, artifactID); after != number {
			t.Fatalf("the refused upload left version %d as the latest, want %d", after, number)
		}
	})

	// A room holding a block no rendering of the hold path lets the reader take, a plan task of
	// size zero: the settlement versions what the release before versions for the room, its bytes
	// with no read-back (pmdoc.BaseBytes), counts its stop at the hold bound once, retries and
	// defers nothing, and owes nothing after. A title whose second line opens a heading is one
	// that release's bytes read back otherwise, which its upload refused (pmdoc.BaseOutcome) and
	// its settlement versioned all the same.
	for _, row := range []struct {
		name, title string
		misread     bool
	}{
		{name: "a settlement whose hold path finds no readable rendering", title: "a\nb"},
		{name: "a settlement whose hold path finds no readable rendering and whose base bytes misread", title: "a\n# b", misread: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, artifactID, logs, registry := pastHold(t)
			doc := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{{Type: "paragraph", Children: []*pmdoc.Node{
				{Type: "text", Text: "see "},
				{Type: "text", Text: "x", Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some(row.title)}}}}},
			}}}}
			pmdoc.EnsureBlockIDs(doc)
			seedRoom(t, service, artifactID, "Start.\n", doc)
			if err := service.srv.Apply(context.Background(), artifactID, func(live *crdt.Doc, transact func(func(*crdt.Transaction))) {
				fragment := live.GetXmlFragment(fragmentName)
				transact(func(tx *crdt.Transaction) { writeSizedTask(tx, fragment, fragment.Len(), "zero-sized", 0) })
			}); err != nil {
				t.Fatalf("plant the zero-sized task: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			written := liveTree(t, service, artifactID)
			if _, err := pmdoc.BaseOutcome(written); (err != nil) != row.misread {
				t.Fatalf("the release before's read-back of the room's tree answers %v, want a refusal: %t", err, row.misread)
			}
			base, err := pmdoc.BaseBytes(written)
			if err != nil {
				t.Fatal(err)
			}
			restore := sync.OnceFunc(pmdoc.SlowSpellingsForTest(slowed))
			testcleanup.Add(t, restore)

			settleBrowserWrite(t, service, artifactID)
			restore()

			requireOneHoldStop(t, logs, registry, pathSettlement)
			if counts := spellingEventCounts(t, registry); counts[spellingEventRetry] != 0 || counts[spellingEventDeferral] != 0 {
				t.Fatalf("the series counts %v, want no retry and no deferral", counts)
			}
			if stored := latestVersionMarkdown(t, service, artifactID); stored != base {
				t.Fatalf("the settlement versioned %q, want the release before's bytes %q", stored, base)
			}
			if room := liveTree(t, service, artifactID); !room.Equal(written) {
				t.Fatal("the settlement changed the room's tree, want it kept as written")
			}
			requireOwesNothing(t, service, artifactID)
		})
	}
}

// withoutBlockIDs is tree with every block id cleared, as a browser's editor that writes blocks
// with none leaves them.
func withoutBlockIDs(tree *pmdoc.Node) *pmdoc.Node {
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() != "" {
			node.SetID("")
		}
		return true
	})
	return tree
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
func TestASettlementWhoseReadNeedsASpellingRepairTakesOneTryOneSpellingAndOneHold(t *testing.T) {
	// Not parallel: it records every spelling and every owner-lock hold the package makes
	// (documentSpellings, OwnerLockHoldsForTest).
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
	restore := OwnerLockHoldsForTest(func(time.Time, time.Time) { holds.Add(1) })
	testcleanup.Add(t, restore)

	tries := settleCountingTries(t, service, artifactID)
	restore()

	if spellings, held := len(record.rendered()), holds.Load(); spellings != 1 || held != 1 {
		t.Fatalf("the settlement made %d spellings and %d owner-lock holds, want one of each", spellings, held)
	}
	requireVersionedInOneTry(t, service, registry, artifactID, before, tries)
	stored := latestVersionMarkdown(t, service, artifactID)
	back, err := pmdoc.ParseRendering(stored)
	if err != nil || stored != "\\~~~\n\nafter\n" || !back.Equal(liveTree(t, service, artifactID)) {
		t.Fatalf("the version stores %q (%v), want the HTML value written as its text and read back as the repaired room", stored, err)
	}
}

// An owner lock that a try takes through store itself, as api's create of an issue takes its
// project's, is held for the try's request: its run records one hold, from that take on.
func TestAnOwnerLockATryTakesThroughStoreIsOneHoldOfItsRequest(t *testing.T) {
	// Not parallel: it records every owner-lock hold the package makes (OwnerLockHoldsForTest).
	service, artifactID, _ := roundTripService(t)
	var mu sync.Mutex
	var starts []time.Time
	restore := OwnerLockHoldsForTest(func(start, _ time.Time) {
		mu.Lock()
		starts = append(starts, start)
		mu.Unlock()
	})
	testcleanup.Add(t, restore)
	var beforeTake time.Time
	var tryErr error
	err := service.SpellingTries(context.Background(), nil, func(ctx context.Context) {
		tryErr = func() error {
			tx, err := service.store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			beforeTake = time.Now()
			return store.LockOwner(ctx, tx, store.ArtifactOwner(artifactID))
		}()
	})
	restore()
	if err != nil || tryErr != nil {
		t.Fatalf("the request ended with %v, its try with %v", err, tryErr)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(starts) != 1 || starts[0].Before(beforeTake) {
		t.Fatalf("the request recorded holds starting at %v, want one starting at its take, after %v", starts, beforeTake)
	}
}

// boundFiller is n bytes of paragraphs every build writes as they are, each ending in a blank line.
func boundFiller(n int) string {
	line := strings.Repeat("filler ", 13) + "end"
	paragraphs := n / (len(line) + 2)
	return strings.Repeat(line+"\n\n", paragraphs-1) + line + strings.Repeat("x", n%(len(line)+2)) + "\n\n"
}

// titledLink is a paragraph linking x to https://u.test under title, as markdown writes it.
func titledLink(title string) string { return "see [x](https://u.test \"" + title + "\")\n" }

// The forms of a link title of 200 blank lines: as the tree holds it, which the base's bytes write
// raw; spelled faithfully, much longer; and within the byte bound, each line break a space.
var (
	breaksTitle        = strings.Repeat("a\n\n", 200) + "b"
	spelledBreaksTitle = strings.Repeat("a\n&#10;", 200) + "b"
	spacedBreaksTitle  = strings.Repeat("a  ", 200) + "b"
)

// An upload whose spelling passes the byte bound, where the base's bytes of it fit, spells nothing
// under its lock and is stored within the bound, never refused. Its bytes stay within the bound by
// a reference every build writes inline, and its link title of many line breaks is spelled past
// the bound faithfully and within it with the breaks as spaces.
func TestAnUploadPastTheByteBoundIsStoredWithinItSpellingNothingUnderItsLock(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	seedRoom(t, service, artifactID, "Start.\n", nil)
	target := "https://u.test/" + strings.Repeat("a", 45)
	sent, written := "[r]: "+target+"\n\n"+strings.Repeat("[x][r]\n\n", 40), strings.Repeat("[x]("+target+")\n\n", 40)
	filler := boundFiller(pmdoc.MaxDocumentBytes - 2 - len(written) - len(titledLink(breaksTitle)))
	upload := sent + filler + titledLink(spelledBreaksTitle)
	if len(upload) > pmdoc.MaxDocumentBytes || len(written+filler+titledLink(spelledBreaksTitle)) <= pmdoc.MaxDocumentBytes {
		t.Fatalf("the upload is %d bytes, want it within the bound and its faithful spelling past it", len(upload))
	}

	answer := uploadRequest(t, service, artifactID, upload)

	if counts := spellingEventCounts(t, registry); counts[spellingEventUnderLock] != 0 {
		t.Fatalf("the series counts %v, want no spelling under the lock", counts)
	}
	if want := written + filler + titledLink(spacedBreaksTitle); answer != want {
		t.Fatalf("the upload answers %d bytes, want %d, the title's line breaks spaces within the bound", len(answer), len(want))
	}
	settleBrowserWrite(t, service, artifactID)
	if stored := latestVersionMarkdown(t, service, artifactID); stored != answer {
		t.Fatalf("the version stores %d bytes, want the %d the upload answered", len(stored), len(answer))
	}
}

// An API edit that adds only line feeds to a link title, landed while the room still holds a
// browser's tree its settlement has not versioned, so that this build's rendering passes the byte
// bound while the base's bytes stay within it, spells again within the bound before its lock, as
// one of its tries: it counts one retry and no spelling under the lock, and is stored within the
// bound with the title's line breaks as spaces, beside the browser's text.
func TestAnEditPastTheByteBoundSpellsWithinItBeforeItsLock(t *testing.T) {
	t.Parallel()
	service, artifactID, _ := roundTripService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	const typed = "Typed.\n\n"
	filler := boundFiller(pmdoc.MaxDocumentBytes - 2 - len(typed) - len(titledLink(breaksTitle)))
	seedRoom(t, service, artifactID, filler+titledLink("a"), nil)
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	editLiveTree(t, service, artifactID, appendParagraph("Typed."))
	waitForLandedAppends(t, service, artifactID)
	if len(filler+titledLink(spelledBreaksTitle)+typed) <= pmdoc.MaxDocumentBytes {
		t.Fatal("the title's faithful spelling keeps the document within the bound: this test proves nothing")
	}
	edit := []model.EditOp{{Op: "replace", Find: `[x](https://u.test "a")`, With: `[x](https://u.test "` + spelledBreaksTitle + `")`}}

	editRequest(t, service, artifactID, edit, nil)

	if counts := spellingEventCounts(t, registry); counts[spellingEventRetry] != 1 || counts[spellingEventUnderLock] != 0 {
		t.Fatalf("the series counts %v, want one retry and no spelling under the lock", counts)
	}
	stored := latestVersionMarkdown(t, service, artifactID)
	if len(stored) > pmdoc.MaxDocumentBytes || !strings.Contains(stored, titledLink(spacedBreaksTitle)) || !strings.Contains(stored, "Typed.") {
		t.Fatalf("the version stores %d bytes, want the title's line breaks spaces within the bound and the browser's text", len(stored))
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
