//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A project document's settlement takes its project's copy lock (project-copies) on two paths:
// when it reads the sources of an ask block that no ask indexes (copiedAskSources), and when it
// finds the copies of an open ask whose block it removed (owedCopiesOf). It never waits for that
// lock while it holds the document's room. Here a transaction takes the copy lock, and once the
// settlement holds the document's room it asks for that room, on each path, once with every block
// of the document identified and once with a block the settlement stamps with an id: both
// transactions commit, neither answers 40P01, the room does not fail, the document gains one
// version, the stored tree is the live room's, and a browser in the room receives the stamped id in
// exactly one update. Awareness can pass held document frames, so it cannot fence this count. A
// later document edit cannot pass them: ygo keeps document messages behind earlier held messages in
// the peer's ordered queue. Reading that edit's update at the browser therefore fences every
// earlier document update, even one store-before-delivery held. No sync request follows the initial
// sync, whose replies could carry the id too. A settlement that waited for the copy lock under its
// room would deadlock with that transaction; one that restarted without its stamp, or failed its
// room, would leave either wrong.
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
				versions, _ := documentRowCounts(t, service, document)
				before := liveRoomTree(t, service, document)
				if repairs := pmdoc.BlockIDRepairCount(before); (repairs > 0) != stamped {
					t.Fatalf("the room has %d blocks to stamp, want some: %t", repairs, stamped)
				}
				settled, held := settleBesideACopyLockHolder(t, service, document, generation)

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
				if got, _ := documentRowCounts(t, service, document); got != versions+1 {
					t.Errorf("the settlement left %d versions, want %d: the restart that takes the copy lock first stores one", got, versions+1)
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
					if waiting := lockWaits(t, ctx, service.store, copyLockWait); waiting > 0 {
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
	attempt := &settlement{settledRoom: settledRoom{service: service, room: document, parent: ctx}, tx: first}
	if outcome := attempt.again().stoppedShort(errors.New("begin document transaction: refused")); outcome.next != settleEnded || outcome.err != nil {
		t.Fatalf("the restart of a removed document's settlement stopped with next %v and error %v, want it ended", outcome.next, outcome.err)
	}
}

// A settlement that meets its project's copy lock held when it needs that lock under its room stores
// the block ids it gave alone, lets go of the room, and starts again. Here a removal of the document
// waits for the document's owner while that first attempt stores its ids, and takes the owner as the
// first attempt commits, so the restart waits for the owner behind it. The removal's close of the
// room, which holds the owner while it waits for the room to be free, returns at once and leaves no
// room resident; the removal commits, the restart ends on it with no version stored, and the
// deleting process's close returns. A restart that kept the first attempt's room would wait for the
// owner while the close waited its whole minute for that room, and the close would fail.
func TestARestartForTheCopyLockNeverHoldsTheCloseOfItsRemovedDocument(t *testing.T) {
	t.Parallel()
	service, _ := newTestService(t)
	service.settle = time.Hour
	ctx := testwait.Context(t)
	document := documentWithARemovedOpenAsk(t, service, "Context\n", "Typed while no one was connected.")
	generation := roomGeneration(t, service, document)
	versions, _ := documentRowCounts(t, service, document)
	committing, proceed := make(chan struct{}), make(chan struct{})
	notify := sync.OnceFunc(func() { close(committing) })
	resume := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, resume)
	service.beforeSettleCommit = func(room string) {
		if room == document {
			notify()
			<-proceed
		}
	}

	settled, held := settleBesideACopyLockHolder(t, service, document, generation)
	testwait.Receive(t, "the first attempt to store its block ids alone", committing)
	removal, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the removal: %v", err)
	}
	testcleanup.Add(t, func() { _ = removal.Rollback(context.Background()) })
	owned := make(chan error, 1)
	go func() {
		_, _, err := lockArtifactOwner(ctx, removal, document)
		owned <- err
	}()
	waitForOwnerLockWaiters(t, service, 2)
	resume()
	if err := testwait.Receive(t, "the removal to take the document's owner as the first attempt commits", owned); err != nil {
		t.Fatalf("take the document's owner for its removal: %v", err)
	}
	if err := testwait.Receive(t, "the holder to take the room and commit", held); err != nil {
		t.Fatalf("the holder of the copy lock failed: %v", err)
	}
	waitForOwnerLockWaiters(t, service, 1)

	if err := LockDocumentRoom(ctx, removal, document); err != nil {
		t.Fatalf("take the room's lock for the removal: %v", err)
	}
	if _, err := removal.Exec(ctx, `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count) values ($1, now(), '{"kind":"user","id":"alice"}', 1)
	`, document); err != nil {
		t.Fatalf("remove the document: %v", err)
	}
	owner, _, err := lockArtifactOwner(ctx, removal, document)
	if err != nil || !owner.Removed {
		t.Fatalf("the removal reads the document's owner as %+v (%v), want it removed", owner, err)
	}
	if err := service.closeDeletedRoomLocked(ctx, removal, document, owner, nil); err != nil {
		t.Fatalf("close the room of the document removed during its settlement: %v", err)
	}
	if service.srv.GetDoc(document) != nil {
		t.Error("the removed document's room is still resident after its close")
	}
	if err := removal.Commit(ctx); err != nil {
		t.Fatalf("commit the removal: %v", err)
	}
	if outcome := testwait.Receive(t, "the settlement to end", settled); outcome.next != settleEnded || outcome.err != nil {
		t.Errorf("the settlement ended with next %v and error %v, want it ended on the removal", outcome.next, outcome.err)
	}
	if got, _ := documentRowCounts(t, service, document); got != versions {
		t.Errorf("the settlement left %d versions, want the %d before it: its first attempt stores the ids alone and its restart ends on the removal", got, versions)
	}
	if err := service.CloseDeletedRoom(ctx, document); err != nil {
		t.Errorf("the deleting process's close of the removed document answered %v, want it closed", err)
	}
}

func documentWithARemovedOpenAsk(t *testing.T, service *Service, kept, typed string) string {
	t.Helper()
	document := createProjectDocument(t, service.store, "# Asking")
	seedServiceText(t, service, document, kept+"\n:::ask{#region urgency=\"med\" multiple=\"false\"}\nWhich region?\n:::\n")
	settleCurrentGeneration(t, service, document)
	if open := openAsksUnder(t, service, "region"); len(open) != 1 {
		t.Fatalf("the settled document holds open asks %v at its block, want one", open)
	}
	editLiveTree(t, service, document, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children = tree.Children[:len(tree.Children)-1]
		return tree
	})
	editAsPeer(t, service, document, appendUnidentifiedBlocks(t, typed+"\n"))
	if pmdoc.BlockIDRepairCount(liveRoomTree(t, service, document)) == 0 {
		t.Fatal("the room has no block to stamp, want the typed one, whose id the first attempt stores alone")
	}
	return document
}

func settleBesideACopyLockHolder(t *testing.T, service *Service, document string, generation uint64) (settled <-chan settleOutcome, held <-chan error) {
	t.Helper()
	ctx := testwait.Context(t)
	holder, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the copy lock's holder: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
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
	ended := make(chan settleOutcome, 1)
	go func() { ended <- service.settleRoomWithin(context.Background(), document, generation, false) }()
	testwait.Receive(t, "the settlement to hold the document's room", locked)
	committed := make(chan error, 1)
	go func() {
		_, err := advisorystore.LockDocumentRoom(document, advisorystore.Exclusive, advisorystore.Transaction).Exec(ctx, holder)
		if err == nil {
			err = holder.Commit(ctx)
		}
		committed <- err
	}()
	waitForLockWait(t, ctx, service.store, waitingOn(advisorystore.LockDocumentRoom(document, advisorystore.Exclusive, advisorystore.Transaction)), committed)
	release()
	return ended, committed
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
