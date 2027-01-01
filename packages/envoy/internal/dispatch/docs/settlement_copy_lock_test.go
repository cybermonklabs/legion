//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// A project document's settlement takes its project's copy lock (project-copies) on two paths:
// when it reads the sources of an ask block that no ask indexes (copiedAskSources), and when it
// finds the copies of an open ask whose block it removed (owedCopiesOf). It never waits for that
// lock while it holds the document's room. Here a transaction takes the copy lock, and once the
// settlement holds the document's room it asks for that room, on each path, once with every block
// of the document identified and once with a block the settlement stamps with an id: both
// transactions commit, neither answers 40P01, the room does not fail, the stored tree is the live
// room's, and a browser in the room receives the stamped id in exactly one update. Awareness can
// pass held document frames, so it cannot fence this count. A later document edit cannot pass them:
// ygo keeps document messages behind earlier held messages in the peer's ordered queue. Reading
// that edit's update at the browser therefore fences every earlier document update, even one
// store-before-delivery held. No sync request follows the initial sync, whose replies could carry
// the id too. A settlement that waited for the copy lock under its room would deadlock with that
// transaction; one that restarted without its stamp, or failed its room, would leave either wrong.
func TestASettlementThatNeedsTheCopyLockUnderItsRoomNeverWaitsForIt(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name    string
		prepare func(t *testing.T, service *Service) (document string, settled func(t *testing.T))
	}{
		{
			name: "the sources of an unindexed ask block",
			prepare: func(t *testing.T, service *Service) (string, func(t *testing.T)) {
				original := createProjectDocument(t, service.store, "# Original")
				asks := copiedAskSource(t, service, original)
				copied := createProjectDocument(t, service.store, "# Copy")
				seedServiceText(t, service, copied, copiedAsksDocument)
				editLiveTree(t, service, copied, replaceRun("Context", "Context, copied"))
				return copied, func(t *testing.T) {
					if count := asksOn(t, service, copied); count != 0 {
						t.Fatalf("the settled copy opened %d asks of its own, want none: it shows its sources' asks", count)
					}
					requireCopiedStates(t, service, copied, copiedSourceStates(t, service, original, asks)...)
				}
			},
		},
		{
			name: "an open ask whose block is removed",
			prepare: func(t *testing.T, service *Service) (string, func(t *testing.T)) {
				asking := createProjectDocument(t, service.store, "# Asking")
				seedServiceText(t, service, asking, "Context\n\n:::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n")
				settleCurrentGeneration(t, service, asking)
				if open := openAsksUnder(t, service, "region"); len(open) != 1 {
					t.Fatalf("the settled document holds open asks %v at its block, want one", open)
				}
				editLiveTree(t, service, asking, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children = tree.Children[:1]
					return tree
				})
				return asking, func(t *testing.T) {
					if open := openAsksUnder(t, service, "region"); len(open) != 0 {
						t.Fatalf("the ask whose block the settlement removed is still open: %v", open)
					}
				}
			},
		},
	} {
		for _, stamped := range []bool{false, true} {
			name := path.name
			if stamped {
				name += ", with a block to stamp"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				service, _ := newTestService(t)
				service.settle = time.Hour
				ctx := testwait.Context(t)
				document, settledWell := path.prepare(t, service)
				if stamped {
					editAsPeer(t, service, document, appendUnidentifiedBlocks(t, "Typed while no one was connected.\n"))
				}
				browser := connectWriter(t, newTestServer(t, service).URL, document, "alice")
				testwait.Receive(t, "the browser's initial document sync", browser.Answers)
				if err := browser.AwaitText(t, peerMarkdown, roomMarkdown(t, service, document)); err != nil {
					t.Fatalf("the browser never held the room's document: %v", err)
				}
				browser.RecordUpdates()
				generation := roomGeneration(t, service, document)
				before := liveRoomTree(t, service, document)
				if repairs := pmdoc.BlockIDRepairCount(before); (repairs > 0) != stamped {
					t.Fatalf("the room has %d blocks to stamp, want some: %t", repairs, stamped)
				}

				holder, err := service.store.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the copy lock's holder: %v", err)
				}
				defer func() { _ = holder.Rollback(context.Background()) }()
				if _, err := advisorystore.LockProjectCopies("DOC").Exec(ctx, holder); err != nil {
					t.Fatalf("take DOC's copy lock: %v", err)
				}

				locked, proceed := make(chan struct{}), make(chan struct{})
				release := sync.OnceFunc(func() { close(proceed) })
				testcleanup.Add(t, release)
				var first sync.Once
				service.afterSettleLock = func(room string) {
					if room == document {
						first.Do(func() {
							close(locked)
							<-proceed
						})
					}
				}
				settled := make(chan settleOutcome, 1)
				go func() { settled <- service.settleRoomWithin(context.Background(), document, generation, false) }()
				testwait.Receive(t, "the settlement to hold the document's room", locked)

				held := make(chan error, 1)
				go func() {
					_, err := advisorystore.LockDocumentRoom(document, advisorystore.Exclusive, advisorystore.Transaction).Exec(ctx, holder)
					if err == nil {
						err = holder.Commit(ctx)
					}
					held <- err
				}()
				waitForLockWait(t, ctx, service.store, waitingOn(advisorystore.LockDocumentRoom(document, advisorystore.Exclusive, advisorystore.Transaction)), held)
				release()

				outcomes := map[string]error{
					"the holder of the copy lock, waiting for the room": testwait.Receive(t, "the holder to take the room and commit", held),
					"the settlement": testwait.Receive(t, "the settlement to end", settled).err,
				}
				for what, err := range outcomes {
					switch {
					case store.ReadSQLState(err).Is(pgerrcode.DeadlockDetected):
						t.Errorf("%s answered 40P01: %v", what, err)
					case err != nil:
						t.Errorf("%s failed: %v", what, err)
					}
				}
				if service.roomFailed(document) {
					t.Error("the settlement failed the document's room")
				}
				if t.Failed() {
					return
				}
				if pending := settlementsPendingOf(t, service, document); pending != 0 {
					t.Fatalf("the document still owes %d settlements, want none", pending)
				}
				settledWell(t)

				live := liveRoomTree(t, service, document)
				storedTree, err := StoredTreeForTest(ctx, service.store, document)
				if err != nil {
					t.Fatalf("read the stored tree: %v", err)
				}
				if !storedTree.EqualWithBlockIDs(live) {
					t.Fatalf("the stored tree is not the live room's: stored blocks %q, live blocks %q", topBlockIDs(storedTree), topBlockIDs(live))
				}
				stampedIDs := newBlockIDs(before, live)
				if !stamped {
					if len(stampedIDs) != 0 {
						t.Fatalf("the settlement gave ids %q, want none: every block had one", stampedIDs)
					}
					return
				}
				if len(stampedIDs) != 1 {
					t.Fatalf("the settlement gave the live room's blocks ids %q, want one for the block typed without one", stampedIDs)
				}
				id := []byte(stampedIDs[0])
				testwait.Until(t, "the browser to receive the stamped id", func() (int, bool) {
					holding := updatesHolding(browser, id)
					return holding, holding > 0
				})
				fence := sendDocumentDeliveryFence(t, service, document)
				awaitDocumentDeliveryFence(t, browser, fence)
				if holding := updatesHolding(browser, id); holding != 1 {
					t.Fatalf("the browser read the stamped id %s in %d of the room's update frames, want one", id, holding)
				}
			})
		}
	}
}

func TestADocumentFenceIncludesADuplicateHeldAfterAnAwarenessEcho(t *testing.T) {
	t.Parallel()
	rig := newStoreHoldRig(t)
	service, document := rig.service, rig.artifactID
	editLiveTree(t, service, document, appendUnidentifiedBlocks(t, "A block that needs an id.\n"))
	before := liveRoomTree(t, service, document)
	browser := connectWriter(t, rig.serverURL, document, "alice")
	testwait.Receive(t, "the browser's initial document sync", browser.Answers)
	if err := browser.AwaitText(t, peerMarkdown, roomMarkdown(t, service, document)); err != nil {
		t.Fatalf("the browser never held the room's document: %v", err)
	}
	browser.RecordUpdates()
	settleCurrentGeneration(t, service, document)
	ids := newBlockIDs(before, liveRoomTree(t, service, document))
	if len(ids) != 1 {
		t.Fatalf("the settlement stamped ids %q, want one", ids)
	}
	id := []byte(ids[0])
	testwait.Until(t, "the browser to receive the original stamp", func() (int, bool) {
		holding := updatesHolding(browser, id)
		return holding, holding > 0
	})
	if holding := updatesHolding(browser, id); holding != 1 {
		t.Fatalf("the browser read %d stamp frames before the duplicate, want one", holding)
	}
	var stamp []byte
	for _, update := range browser.ReceivedUpdates() {
		if bytes.Contains(update, id) {
			stamp = update
			break
		}
	}
	release := holdDuplicateForDelivery(t, service, document, stamp)
	const client uint64 = 4004
	state := map[string]string{"settled": document}
	setAwareness(t, browser, client, state)
	if err := browser.AwaitAwareness(t, holdsAwareness(client, state)); err != nil {
		t.Fatalf("the awareness echo did not pass the held duplicate: %v", err)
	}
	if holding := updatesHolding(browser, id); holding != 1 {
		t.Fatalf("the awareness fence saw %d stamp frames, want one while the duplicate is held", holding)
	}
	fence := sendDocumentDeliveryFence(t, service, document)
	state["settled"] = "the document fence is queued"
	setAwareness(t, browser, client, state)
	if err := browser.AwaitAwareness(t, holdsAwareness(client, state)); err != nil {
		t.Fatalf("the awareness echo did not pass the held document fence: %v", err)
	}
	if holding := updatesHolding(browser, fence); holding != 0 {
		t.Fatalf("the browser read %d document fences while the earlier duplicate was held, want none", holding)
	}
	if holding := updatesHolding(browser, id); holding != 1 {
		t.Fatalf("the browser read %d stamp frames before the store was released, want one", holding)
	}
	release()
	awaitDocumentDeliveryFence(t, browser, fence)
	if holding := updatesHolding(browser, id); holding != 2 {
		t.Fatalf("the document fence saw %d stamp frames, want two: the exact-one assertion must detect the delayed duplicate", holding)
	}
	stamps, fenceAt := []int{}, -1
	for index, update := range browser.ReceivedUpdates() {
		if bytes.Contains(update, id) {
			stamps = append(stamps, index)
		}
		if bytes.Contains(update, fence) {
			fenceAt = index
		}
	}
	if len(stamps) != 2 || fenceAt <= stamps[1] {
		t.Fatalf("the browser received stamps at %v and the document fence at %d, want both stamps before the fence", stamps, fenceAt)
	}
	t.Log("the awareness fence counted one stamp; the document fence counted two, in client delivery order")
}

// A project document's settlement that reads no copied ask's sources, removes no open ask's block
// and restores no decided wording takes no copy lock, though the document holds an indexed open
// ask block, which it keeps: it settles while another session holds its project's copy lock and
// waits on nothing of it, and while it is held before its commit another session takes that lock
// without waiting.
func TestASettlementThatReconcilesNoCopiedAskTakesNoCopyLock(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name   string
		settle func(t *testing.T, ctx context.Context, service *Service, document string, generation uint64) error
	}{
		{
			name: "another session holds the copy lock",
			settle: func(t *testing.T, ctx context.Context, service *Service, document string, generation uint64) error {
				statement, args := advisorystore.LockProjectCopies("DOC").SQL()
				hold := lockstep.HoldRow(t, service.store, &lockstep.Hold{Name: "DOC's copy lock"}, statement, args...)
				defer hold.Release()
				settled := make(chan error, 1)
				go func() { settled <- service.settleRoomWithin(context.Background(), document, generation, false).err }()
				return testwait.Until(t, "the settlement to end while DOC's copy lock is held", func() (error, bool) {
					select {
					case err := <-settled:
						return err, true
					default:
					}
					if waiting := lockWaits(t, ctx, service.store, settlementCopyLockWait); waiting > 0 {
						t.Fatalf("%d statements wait for %s while the settlement of a document that reconciles no copied ask runs", waiting, hold.Name)
					}
					return nil, false
				})
			},
		},
		{
			name: "the settlement is held before its commit",
			settle: func(t *testing.T, ctx context.Context, service *Service, document string, generation uint64) error {
				committing, proceed := make(chan struct{}), make(chan struct{})
				notify := sync.OnceFunc(func() { close(committing) })
				release := sync.OnceFunc(func() { close(proceed) })
				testcleanup.Add(t, release)
				service.beforeSettleCommit = func(room string) {
					if room == document {
						notify()
						<-proceed
					}
				}
				settled := make(chan error, 1)
				go func() { settled <- service.settleRoomWithin(context.Background(), document, generation, false).err }()
				testwait.Receive(t, "the settlement to reach its commit", committing)
				other, err := service.store.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin another session's transaction: %v", err)
				}
				granted, err := advisorystore.TryProjectCopies("DOC").Try(ctx, other)
				_ = other.Rollback(context.Background())
				if err != nil {
					t.Fatalf("try DOC's copy lock: %v", err)
				}
				if !granted {
					t.Error("another session could not take DOC's copy lock without waiting while the settlement was held before its commit")
				}
				release()
				return testwait.Receive(t, "the settlement to end", settled)
			},
		},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			service, _ := newTestService(t)
			service.settlementLimits.giveWay = time.Millisecond
			service.settle = time.Hour
			ctx := testwait.Context(t)
			document := createProjectDocument(t, service.store, "# Asking")
			seedServiceText(t, service, document, "Context\n\n:::ask{#kept urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n")
			settleCurrentGeneration(t, service, document)
			if open := openAsksUnder(t, service, "kept"); len(open) != 1 {
				t.Fatalf("the settled document holds open asks %v at its block, want one", open)
			}
			editLiveTree(t, service, document, replaceRun("Context", "Context, revisited"))
			generation := roomGeneration(t, service, document)

			if err := order.settle(t, ctx, service, document, generation); err != nil {
				t.Fatalf("the settlement failed: %v", err)
			}
			if pending := settlementsPendingOf(t, service, document); pending != 0 {
				t.Fatalf("the document still owes %d settlements, want none", pending)
			}
			if open := openAsksUnder(t, service, "kept"); len(open) != 1 {
				t.Fatalf("the settlement left open asks %v at the kept block, want the one it held", open)
			}
		})
	}
}

// A settlement that puts a decided ask's words back and removes an open ask tries the copy lock once its plan is
// under way. Refused, it starts again: the words go back once, one version and one repair are stored, and a comment on
// an option that comes back is never recorded as orphaned, though the refused run stores the block ids it gave.
func TestASettlementRefusedTheCopyLockPutsDecidedWordsBackOnce(t *testing.T) {
	t.Parallel()
	for name, test := range map[string]struct{ stamped, overtaken bool }{
		"every block has its id":                       {},
		"with a block to stamp":                        {stamped: true},
		"with a block to stamp, and an edit overtakes": {stamped: true, overtaken: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, _ := newTestService(t)
			service.settlementLimits.giveWay = time.Millisecond
			ctx := testwait.Context(t)
			document := createProjectDocument(t, service.store, "# Parcels")
			openParcels(t, service, document, parcelsDocument+"\n"+crewAsk)
			decideParcels(t, service, document, true)
			settleCurrentGeneration(t, service, document)
			blockID := anchorOn(t, service, document, MarkComment, "Leaves at eight", 0)
			typedInto(func(tree *pmdoc.Node) {
				optionsOf(tree).Children = optionsOf(tree).Children[1:]
				detached(tree, "crew")
			})(t, service, document)
			if test.stamped {
				editAsPeer(t, service, document, appendUnidentifiedBlocks(t, "Typed while no one was connected.\n"))
			}
			recorded := func(kind string) (count int) {
				if err := service.store.Pool.QueryRow(ctx, `select count(*) from events where type = $1`, kind).Scan(&count); err != nil {
					t.Fatalf("count the events %s: %v", kind, err)
				}
				return count
			}
			versions, repairs, refreshes := latestVersionNumber(t, service, document), recorded("block.repaired"), recorded("comment.anchor_refreshed")
			awaitRoomAppends(t, service, document, "reach persistence", service.waitForPendingUpdates)
			awaitRoomAppends(t, service, document, "become durable", service.waitForDurableAppends)

			var plans atomic.Int32
			service.afterSettleReconcile = func(room string) {
				if room == document && plans.Add(1) == 1 && test.overtaken {
					service.settle = testServiceDeps(service.store).Settle
					editAsPeer(t, service, document, replaceRun("Evening: Leaves at six.", "Evening: Leaves at seven."))
				}
			}
			holder, err := service.store.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the copy lock's holder: %v", err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := advisorystore.LockProjectCopies("DOC").Exec(ctx, holder); err != nil {
				t.Fatalf("take DOC's copy lock: %v", err)
			}
			settled := make(chan error, 1)
			go func() {
				settleNow(service, document)
				settled <- nil
			}()
			waitForLockWait(t, ctx, service.store, settlementCopyLockWait, settled)
			if planned := plans.Load(); planned != 0 {
				t.Errorf("the refused run finished %d plans, want none", planned)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release DOC's copy lock: %v", err)
			}
			testwait.Receive(t, "the settlement to end", settled)
			testwait.Until(t, "the document to owe no settlement", func() (int, bool) {
				pending := settlementsPendingOf(t, service, document)
				return pending, pending == 0
			})

			want := int32(1)
			if test.overtaken {
				want = 2
			}
			if planned := plans.Load(); planned != want {
				t.Errorf("the settlement planned %d times, want %d", planned, want)
			}
			items := optionsOf(persistedProofTree(t, service.store, document)).Children
			if len(items) != 2 || pmdoc.TextContent(items[0].Children[0]) != "Morning: Leaves at eight from platform two." || pmdoc.TextContent(items[1].Children[0]) != "Evening: Leaves at six." {
				t.Errorf("the settled document reads\n%s\nwant both decided options", storedMarkdown(t, service.store, document))
			}
			requireAnchorRow(t, service, MarkComment, "Leaves at eight", blockID, false)
			if open := openAsksOf(t, service, document); len(open) != 0 {
				t.Errorf("the document's open asks stand on %q, want none: the question was removed", open)
			}
			for what, count := range map[string][2]int{
				"versions":                 {latestVersionNumber(t, service, document) - versions, 1},
				"repairs of a block":       {recorded("block.repaired") - repairs, 1},
				"refreshes of the comment": {recorded("comment.anchor_refreshed") - refreshes, 0},
			} {
				if count[0] != count[1] {
					t.Errorf("the settlement recorded %d %s, want %d", count[0], what, count[1])
				}
			}
			stored, err := StoredTreeForTest(ctx, service.store, document)
			if err != nil {
				t.Fatalf("read the stored tree: %v", err)
			}
			if live := liveRoomTree(t, service, document); !stored.EqualWithBlockIDs(live) {
				t.Errorf("the stored tree is not the live room's: stored blocks %q, live blocks %q", topBlockIDs(stored), topBlockIDs(live))
			}
		})
	}
}

// A settlement that starts again after a refused try of the copy lock judges a stop of its own run
// by its own transaction: once the document is removed, a restart that stops short ends, though
// the first attempt's transaction has ended and can answer nothing.
func TestARestartedSettlementStopsShortOnItsOwnState(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	ctx := testwait.Context(t)
	document := createProjectDocument(t, service.store, "# Removed")
	first, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the first attempt's transaction: %v", err)
	}
	if err := first.Rollback(ctx); err != nil {
		t.Fatalf("end the first attempt's transaction: %v", err)
	}
	if _, err := service.store.Pool.Exec(ctx, `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}', 1)
	`, document); err != nil {
		t.Fatalf("remove the document: %v", err)
	}
	_, limit := service.limitSettlement(ctx)
	defer limit.close()
	attempt := &settlement{settledRoom: settledRoom{service: service, room: document, state: service.room(document), parent: ctx, limit: limit}, settlementTry: settlementTry{tx: first, over: make(chan struct{})}}
	attempt.again()
	if outcome := attempt.stoppedShort(errors.New("begin document transaction: refused")); outcome.next != settleEnded || outcome.err != nil {
		t.Fatalf("the restart of a removed document's settlement stopped with next %v and error %v, want it ended", outcome.next, outcome.err)
	}
}

func settlementsPendingOf(t *testing.T, service *Service, document string) int {
	t.Helper()
	var pending int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from doc_settlements_pending where artifact_id = $1`, document).Scan(&pending); err != nil {
		t.Fatalf("count the settlements %s owes: %v", document, err)
	}
	return pending
}

func liveRoomTree(t *testing.T, service *Service, document string) *pmdoc.Node {
	t.Helper()
	tree, err := service.liveTree(service.srv.GetDoc(document))
	if err != nil {
		t.Fatalf("read the room's tree: %v", err)
	}
	return tree
}

func newBlockIDs(before, after *pmdoc.Node) []string {
	held := map[string]bool{}
	pmdoc.Walk(before, func(node *pmdoc.Node) bool {
		held[node.ID()] = true
		return true
	})
	var added []string
	pmdoc.Walk(after, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" && !held[id] {
			added = append(added, id)
		}
		return true
	})
	return added
}

func updatesHolding(peer *docstest.Peer, value []byte) int {
	count := 0
	for _, update := range peer.ReceivedUpdates() {
		if bytes.Contains(update, value) {
			count++
		}
	}
	return count
}

func sendDocumentDeliveryFence(t *testing.T, service *Service, document string) []byte {
	t.Helper()
	const text = "THE DOCUMENT DELIVERY FENCE"
	editLiveTree(t, service, document, appendedParagraph(t, text))
	return []byte(text)
}

func awaitDocumentDeliveryFence(t *testing.T, browser *docstest.Peer, fence []byte) {
	t.Helper()
	testwait.Until(t, "the browser to receive the later document update", func() (int, bool) {
		holding := updatesHolding(browser, fence)
		return holding, holding > 0
	})
}

func holdDuplicateForDelivery(t *testing.T, service *Service, document string, update []byte) func() {
	t.Helper()
	rig := &storeHoldRig{service: service, database: service.store, artifactID: document}
	rig.holdTheStore(t)
	release := sync.OnceFunc(func() { rig.releaseTheStore(t) })
	testcleanup.Add(t, release)
	editLiveTree(t, service, document, appendedParagraph(t, heldEdit))
	rig.roomHoldsUnstored(t, heldEdit)
	if err := service.srv.BroadcastUpdate(testwait.Context(t), document, update); err != nil {
		t.Fatalf("offer a duplicate stamp while store-before-delivery holds document frames: %v", err)
	}
	return release
}

type heldCopyLock struct {
	service  *Service
	fake     *clocktest.Fake
	document string
	waits    chan struct{}
	release  func()
}

func oweUnderHeldCopyLock(t *testing.T) *heldCopyLock {
	t.Helper()
	ctx := context.Background()
	held := &heldCopyLock{fake: clocktest.New(time.Now()), waits: make(chan struct{}, 8)}
	service := newSlotService(t, storetest.Open(t), held.fake)
	service.settlementLimits.giveWay = time.Millisecond
	holdRoomsResident(t, service)
	document := createProjectDocument(t, service.store, "# Asking")
	seedServiceText(t, service, document, "Context\n\n:::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n")
	settleCurrentGeneration(t, service, document)
	if open := openAsksUnder(t, service, "region"); len(open) != 1 {
		t.Fatalf("the settled document holds open asks %v at its block, want one", open)
	}
	editLiveTree(t, service, document, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:1]
		return tree
	})
	waitForLandedAppends(t, service, document)
	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the copy lock's holder: %v", err)
	}
	held.release = func() { _ = holder.Rollback(ctx) }
	testcleanup.Add(t, held.release)
	if err := storetest.LetSitIdle(ctx, holder); err != nil {
		t.Fatalf("keep the copy lock's holder idle: %v", err)
	}
	if _, err := advisorystore.LockProjectCopies("DOC").Exec(ctx, holder); err != nil {
		t.Fatalf("take DOC's copy lock: %v", err)
	}
	service.awaitingSettlement = func(string) { held.waits <- struct{}{} }
	held.service, held.document = service, document
	return held
}

func (h *heldCopyLock) settle() <-chan error {
	settled := make(chan error, 1)
	go func() {
		settleNow(h.service, h.document)
		settled <- nil
	}()
	return settled
}

func (h *heldCopyLock) closeRoom() <-chan struct{} {
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		ctx := poolguard.WithTransactionTracking(context.Background())
		h.service.closeRoomForIssue(ctx, h.document, h.service.currentLoad(h.document))
	}()
	return closed
}

func (h *heldCopyLock) requireClosedAndSettledLater(t *testing.T, settled <-chan error) {
	t.Helper()
	if roomResident(h.service, h.document) {
		t.Error("the document's room is open after its close")
	}
	h.release()
	testwait.Receive(t, "the settlement that waited to end", settled)
	h.service.SettleNow(h.document)
	awaitNoneOwed(t, h.service.store, []string{h.document})
}

func TestARoomClosesAfterThreeSecondsWhileItsSettlementWaitsAgainForTheCopyLock(t *testing.T) {
	t.Parallel()
	t.Run("the settlement waits again before the close begins", func(t *testing.T) {
		t.Parallel()
		held := oweUnderHeldCopyLock(t)
		settled := held.settle()
		waitForLockWait(t, testwait.Context(t), held.service.store, settlementCopyLockWait, settled)
		closed := held.closeRoom()
		testwait.Receive(t, "the close to wait for the settlement", held.waits)
		held.fake.Advance(issueSettleBudget - time.Nanosecond)
		if !roomResident(held.service, held.document) {
			t.Fatalf("the room closed before %v, while its settlement waited", issueSettleBudget)
		}
		held.fake.Advance(time.Nanosecond)
		testwait.Receive(t, "the close to go on after its three seconds", closed)
		held.requireClosedAndSettledLater(t, settled)
	})
	t.Run("the three seconds end during the first try", func(t *testing.T) {
		t.Parallel()
		held := oweUnderHeldCopyLock(t)
		locked, proceed := make(chan struct{}), make(chan struct{})
		goOn := sync.OnceFunc(func() { close(proceed) })
		testcleanup.Add(t, goOn)
		var first sync.Once
		held.service.afterSettleLock = func(string) {
			first.Do(func() {
				close(locked)
				<-proceed
			})
		}
		settled := held.settle()
		testwait.Receive(t, "the settlement's first try to have its document's lock", locked)
		closed := held.closeRoom()
		testwait.Receive(t, "the close to wait for the first try", held.waits)
		held.fake.Advance(issueSettleBudget)
		testwait.Receive(t, "the close to wait for the end of that try alone", held.waits)
		goOn()
		waitForLockWait(t, testwait.Context(t), held.service.store, settlementCopyLockWait, settled)
		testwait.Receive(t, "the close to go on once the first try ended", closed)
		held.requireClosedAndSettledLater(t, settled)
	})
}

func TestANewerSettlementTakesThePlaceOfOneThatWaitsAgainForTheCopyLock(t *testing.T) {
	t.Parallel()
	held := oweUnderHeldCopyLock(t)
	settled := held.settle()
	waitForLockWait(t, testwait.Context(t), held.service.store, settlementCopyLockWait, settled)
	older := waitingSettlement(held.service, held.document)
	held.service.SettleNow(held.document)
	testwait.Until(t, "a newer settlement to wait in place of the one that waits again", func() (string, bool) {
		state := held.service.lockState(held.document)
		defer held.service.unlockState(held.document, state)
		waiting := state.settlementWaiting
		return fmt.Sprintf("one waits: %t, the older one: %t, a newer one is put off: %t", waiting != nil, waiting == older, state.settleDeferred),
			waiting != nil && waiting != older
	})
	testwait.Receive(t, "the older settlement to end", settled)
	if cause, _ := older.limit.ended(); !errors.Is(cause, errSettlementOvertaken) {
		t.Errorf("the older settlement was ended by %v, want %v", cause, errSettlementOvertaken)
	}
	held.release()
	awaitNoneOwed(t, held.service.store, []string{held.document})
}
