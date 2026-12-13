package docs

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"
	"github.com/sjawhar/envoy/dispatchwire"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An update the append gate refused is never stored by any path: the refusal and the mark it
// leaves on the room instance (roomCursor.refusalDropped) are taken under the document's advisory
// lock, before the room's append gives that lock back, and the gate reads the mark under the
// same lock for every run of that instance it judges (gateAppend), whichever writer stores it.
// The rows of this file race each of those writers against the refusal in the one window a late
// mark leaves: the room's persistence worker has given back everything its refused append held
// (PgVersioned.afterAppendRelease) and has not returned, so the refused update is still in the
// room's queue and the worker's own caller has
// not yet acted on the refusal. A writer that takes the document's lock then, once the refusal
// is lifted (the restore, the reopen), must find the mark; one that finds none stores the refused
// update, which the lifted gate admits.
//
// A writer that renders from the room reads the mark first, to choose what it renders from
// (readFork, captureLiveTextAndAuthors, settlement.roomRefusedUpdate), and the rows of those
// writers hold while that read does as well as the gate's; without it the gate refuses the
// writer's appends (errRoomDroppedRefusal) and stores nothing of the room all the same. The
// block-id backfill and the bytes a commit parked have no such read: they reach the gate alone,
// and their rows fail when the gate's read is taken out.
//
// The writers are the ones the row names: a live write (a restore's ask states, an edit), a
// version's capture, a settlement, the block-id backfill, and the bytes a commit parked. The
// room's own worker is not among them: it makes one call at a time, so the next update it takes
// begins after the refused call returned, whenever the mark was taken in it
// (TestARoomThatDroppedARefusedUpdateStoresNoLaterOne).

// heldRefusal is a room whose browser append the gate refused, with the room's persistence worker
// held after that append gave back the document's lock and its connection and before the call
// returned (holdRefusal).
type heldRefusal struct {
	parkedRefusal
	// text is the document's stored text when the refusal was committed.
	text string
	// releases counts the room's appends that have given back everything they held; the worker's
	// refused one is the first, which is held.
	releases *atomic.Int32
}

// heldRefusalOptions says what holdRefusal sets up besides the refusal.
type heldRefusalOptions struct {
	// asks seeds the document with an ask block, indexed and written into the document with the
	// fleet serving two builds, so a write of the ask's state has something to write
	// (WriteDocumentAskStates). The refused keystroke types over the paragraph before it.
	asks bool
	// beforeRefusal runs once alice's browser is connected and the hold is armed, before the
	// refusal commits.
	beforeRefusal func(t *testing.T, held *heldRefusal)
	// keystroke is what alice types once the refusal has committed; nil types over the
	// document's first paragraph.
	keystroke func(t *testing.T, alice *docstest.Peer)
}

// holdRefusal opens a document of issue DOC-1 in alice's browser, commits refusal's refuse and has
// alice type: the room takes the keystroke, its worker's append is refused and marks the instance,
// and the worker is held after the append gave back what it held, before its call returns (the
// close the refusal starts has not started). The hold is released by held.let, which a cleanup
// calls too, registered after the service's shutdown and so run before it, so a row that fails
// while the worker is held leaves no shutdown waiting on it. The close begins only after held.let,
// and held.waitForClose waits for it to have begun before it waits for it to have run.
func holdRefusal(t *testing.T, refusal stateRefusal, opts heldRefusalOptions) heldRefusal {
	t.Helper()
	database := storetest.Open(t)
	seed, first := "before", "before"
	if opts.asks {
		serveTwoBuilds(t, database)
		seed, first = "Context\n\n"+regionBlock, "Context"
	}
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, seed)
	if opts.asks {
		// Settlement indexes the ask and writes its state into the block, so what the store
		// holds from here on is what alice's browser connects on.
		settleCurrentGeneration(t, service, artifactID)
	}
	waitForLandedAppends(t, service, artifactID)
	text := storedMarkdown(t, database, artifactID)
	alice := connectWithScope(t, server.URL, artifactID, "alice", "read-write", text)
	appends, ok := service.persistence.(*PgVersioned)
	if !ok {
		t.Fatalf("the service appends through %T, which has no hook after an append gave its locks back", service.persistence)
	}
	parked, release := make(chan struct{}), make(chan struct{})
	let := sync.OnceFunc(func() { close(release) })
	testcleanup.Add(t, let)
	var releases atomic.Int32
	appends.afterAppendRelease = func(room string) {
		if room == artifactID && releases.Add(1) == 1 {
			close(parked)
			<-release
		}
	}
	// The refusal's close begins only once the worker has returned from the hold above and the
	// room's append failure has taken the refusal (appendFailed), so a row that waits for the
	// close (parkedRefusal.waitForClose) waits for this first.
	begun := make(chan struct{})
	var begin sync.Once
	service.beforeRefusedAppendClose = func(room string) {
		if room == artifactID {
			begin.Do(func() { close(begun) })
		}
	}
	held := heldRefusal{
		parkedRefusal: parkedRefusal{refusal: refusal, database: database, service: service, serverURL: server.URL,
			artifactID: artifactID, alice: alice, let: let, begun: begun},
		text:     text,
		releases: &releases,
	}
	if opts.beforeRefusal != nil {
		opts.beforeRefusal(t, &held)
	}

	refusal.refuse(t, database, artifactID)
	if opts.keystroke != nil {
		opts.keystroke(t, alice)
	} else {
		typeOver(t, alice, first, refusedKeystrokeText)
	}
	testwait.Receive(t, "the worker's refused append to give back the room's lock", parked)
	return held
}

// awaitReleases waits until the room's appends that have given back everything they held number
// at least want, the held refused one included: another append of the room has returned.
func (h heldRefusal) awaitReleases(t *testing.T, want int32, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int32, bool) {
		n := h.releases.Load()
		return n, n >= want
	})
}

// requireNoVersionHolds fails if any stored version of artifactID holds text.
func requireNoVersionHolds(t *testing.T, database *store.Store, artifactID, text string) {
	t.Helper()
	var holding int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1 and markdown like '%' || $2 || '%'
	`, artifactID, text).Scan(&holding); err != nil {
		t.Fatalf("read the versions of %s that hold %q: %v", artifactID, text, err)
	}
	if holding != 0 {
		t.Fatalf("%d stored versions of %s hold %q, which only the room that took the refused update held", holding, artifactID, text)
	}
}

// sendTreeEdit sends the room the update of one transaction of peer's that edits the tree of its
// document.
func sendTreeEdit(t *testing.T, peer *docstest.Peer, edit func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	fragment := peer.Doc.GetXmlFragment(fragmentName)
	var changeErr error
	if _, err := peer.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		changeErr = pmdoc.Update(txn, fragment, edit(tree))
	}); err != nil || changeErr != nil {
		t.Fatalf("edit the document in the browser: %v %v", err, changeErr)
	}
}

// The restore of a deleted document writes the document's ask states through the live room
// (WriteDocumentAskStates, through joinLiveWrite): it waits for the document's lock while the
// worker holds it, forks the live room once it has it, and stores the room's queued updates
// ahead of its own write (Ledger.flushThrough), with the gate reading the document live,
// restored. Here the worker is held once its append has given everything back
// (afterAppendRelease), a restore with a withdrawn ask commits meanwhile, and the worker is let
// go: nothing alice typed after the delete may be stored, and the text outside the ask's block is
// what it was at the delete.
//
// The row reaches the live write's own read of the mark (readFork, coldFork); that read sends the
// write to the store, so Ledger.flushThrough finds no room point to flush and the gate has no
// instance to judge. A mark taken late fails the row at the first.
func TestARefusedAppendsMarkIsTakenBeforeItsLockIsGivenBack(t *testing.T) {
	t.Parallel()
	held := holdRefusal(t, deletedDocumentRefusal, heldRefusalOptions{asks: true})
	service, artifactID := held.service, held.artifactID
	region := blockAskOn(t, service, artifactID, "region")

	restorer := model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "alice"}}
	restored := make(chan error, 1)
	go func() {
		restored <- joinedWrite(service, func(ctx context.Context) error {
			tx, _ := txFromContext(ctx)
			if err := restoreDocumentIn(ctx, tx, "DOC-1", artifactID); err != nil {
				return err
			}
			withdrawn := withdrawnAsk(region, restorer)
			if err := writeAskRowIn(ctx, tx, withdrawn); err != nil {
				return err
			}
			return service.WriteDocumentAskStates(ctx, artifactID, []model.Ask{withdrawn}, restorer)
		})
	}()
	if err := testwait.Receive(t, "the restore with a withdrawn ask to commit while the worker is held", restored); err != nil {
		t.Fatalf("restore the document with a withdrawn ask: %v", err)
	}

	held.let()
	held.waitForClose(t)
	stored := storedMarkdown(t, held.database, artifactID)
	if !strings.Contains(stored, `state="resolved"`) {
		t.Fatalf("the store renders %q, without the withdrawn ask's state, so the restore wrote nothing through the room and nothing here is tested", stored)
	}
	if rows := storedRowsOf(t, held.database, artifactID, held.alice.Doc.ClientID()); rows != 0 {
		t.Fatalf("%d stored updates of %s hold what alice typed after the delete: a writer that took the lock the refused append had given back stored the update the gate refused", rows, artifactID)
	}
	text, _, _ := strings.Cut(stored, ":::ask")
	want, _, _ := strings.Cut(held.text, ":::ask")
	if text != want {
		t.Fatalf("the store renders %q before the ask's block, want %q, the text at the delete", text, want)
	}
	requireEnds(t, held.alice, "the close of the refused append left alice's browser on the room that took the edit the store refused")
	connectWithScope(t, held.serverURL, artifactID, "bob", "read-write", stored)
}

// Every other live write of a document - an edit, a mark, an upload, an ask's state kept in step
// with its block - opens the same way (applyLive, openLiveOperation) and reads the room through
// the same fork (readFork). Here an edit is made once the refusal is lifted, for the delete and
// for the closed issue, while the worker is held after its append gave back the lock: the edit
// stores its own text and nothing of what alice typed.
func TestALiveWriteWhileTheRefusedAppendIsHeldStoresNothingOfTheRoom(t *testing.T) {
	t.Parallel()
	for _, refusal := range []stateRefusal{deletedDocumentRefusal, closedIssueRefusal} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			held := holdRefusal(t, refusal, heldRefusalOptions{})
			held.lift(t)

			writer := model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "carol"}}
			if err := joinedWrite(held.service, func(ctx context.Context) error {
				_, err := held.service.ApplyOps(ctx, held.artifactID,
					[]model.EditOp{{Op: "insert", After: "end", Markdown: "Written once the refusal was lifted.\n"}}, writer, nil)
				return err
			}); err != nil {
				t.Fatalf("make a live write once the refusal was lifted: %v", err)
			}
			if stored := storedMarkdown(t, held.database, held.artifactID); !strings.Contains(stored, "Written once the refusal was lifted.") {
				t.Fatalf("the store renders %q, without the live write's own text", stored)
			}
			requireNothingOfAliceStored(t, held.parkedRefusal)
		})
	}
}

// A version of the document is captured from the room (captureLiveTextAndAuthors) or from a
// write the transaction joined (captureWrite, through the fork readFork reads), and either stores
// the room's queued updates ahead of the version (Ledger.flushThrough), so that the stored
// updates fold to the text the version records. Here a version is captured once the refusal is
// lifted, while the worker is held after its append gave back the lock: the capture reads the
// stored document and records nothing of what alice typed, in a stored update or in a version.
func TestAVersionCapturedWhileTheRefusedAppendIsHeldStoresNothingOfTheRoom(t *testing.T) {
	t.Parallel()
	for _, refusal := range []stateRefusal{deletedDocumentRefusal, closedIssueRefusal} {
		for _, capture := range []struct {
			name   string
			joined bool
		}{
			{name: "a capture that reads the room"},
			{name: "a capture after a joined write", joined: true},
		} {
			t.Run(refusal.name+", "+capture.name, func(t *testing.T) {
				t.Parallel()
				held := holdRefusal(t, refusal, heldRefusalOptions{})
				held.lift(t)

				actor := model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "carol"}}
				if err := joinedWrite(held.service, func(ctx context.Context) error {
					if capture.joined {
						if err := held.service.JoinWrite(ctx, held.artifactID); err != nil {
							return err
						}
					}
					_, err := held.service.SnapshotVersion(ctx, held.artifactID, actor)
					return err
				}); err != nil {
					t.Fatalf("capture a version once the refusal was lifted: %v", err)
				}
				requireNoVersionHolds(t, held.database, held.artifactID, refusedKeystrokeText)
				requireNothingOfAliceStored(t, held.parkedRefusal)
			})
		}
	}
}

// A settlement stores the room's queued updates through the point it reads the room at, under the
// document's lock, before it writes a version (Ledger.flushThrough, storeRepair), and it reads the
// mark once it holds that lock (readLocked, roomRefusedUpdate): a room whose instance dropped a
// refused update ends the settlement, and the document settles from the store once the room has
// closed. Here a settlement runs once the refusal is lifted, while the worker is held after its
// append gave back the lock, and stores nothing of what alice typed, in a stored update or in a
// version.
func TestASettlementWhileTheRefusedAppendIsHeldStoresNothingOfTheRoom(t *testing.T) {
	t.Parallel()
	for _, refusal := range []stateRefusal{deletedDocumentRefusal, closedIssueRefusal} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			held := holdRefusal(t, refusal, heldRefusalOptions{})
			held.lift(t)

			settleNow(held.service, held.artifactID)

			requireNoVersionHolds(t, held.database, held.artifactID, refusedKeystrokeText)
			requireNothingOfAliceStored(t, held.parkedRefusal)
		})
	}
}

// The block-id backfill stamps the blocks of a room that lack an id and stores the stamp the way
// a settlement does: under the document's lock, every update of the room instance not stored yet
// first (storeRepair, Ledger.flushThrough), then the stamp. Here alice's refused keystroke is a
// block that repeats the first block's id, which is what gives the backfill a stamp to make, and
// the backfill runs once the refusal is lifted, while the worker is held after its append gave
// back the lock: the stamp is in the room, and nothing of the room that took the refused block may
// reach the store.
func TestTheBlockIDBackfillWhileTheRefusedAppendIsHeldStoresNothingOfTheRoom(t *testing.T) {
	t.Parallel()
	for _, refusal := range []stateRefusal{deletedDocumentRefusal, closedIssueRefusal} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			held := holdRefusal(t, refusal, heldRefusalOptions{
				keystroke: func(t *testing.T, alice *docstest.Peer) {
					sendTreeEdit(t, alice, func(tree *pmdoc.Node) *pmdoc.Node {
						id := tree.Children[0].ID()
						return appendBlockWithCraftedID(t, refusedKeystrokeText+"\n", id)(tree)
					})
				},
			})
			held.lift(t)

			report := held.service.backfillBlockIDs(context.Background(), held.artifactID)
			if report.Stamped == 0 {
				t.Fatalf("the backfill stamped nothing (%v), so it never reached the store and nothing here is tested", report.Err)
			}
			requireNoVersionHolds(t, held.database, held.artifactID, refusedKeystrokeText)
			requireNothingOfAliceStored(t, held.parkedRefusal)
		})
	}
}

// What a peer's update could not integrate is stored on its own, as the bytes a commit parked
// (storeParked, AppendParkedUpdate): they wait for an edit the room has not received, and they can
// as well build on an update the gate refused. storeParked reads the instance's mark before it
// appends them, and the gate reads it again once the append holds the document's lock
// (gateAppend, appendRoomTx), which is the read that decides: the refusal that marks the
// instance takes the mark under that lock. Here bob's update parks bytes of another client and
// its store is held
// after the first read, with the mark clear (beforeParkedAppend); then the delete commits, alice's
// keystroke is refused and its worker is held after its append gave back the lock, the restore
// commits, and the parked bytes are let go: nothing of that other client is stored. A mark read
// before the append took the lock, or taken after the refusal gave it back, leaves them stored.
func TestParkedBytesWhileTheRefusedAppendIsHeldStoreNothingOfTheRoom(t *testing.T) {
	t.Parallel()
	const waiting = crdt.ClientID(8)
	for _, refusal := range []stateRefusal{deletedDocumentRefusal, closedIssueRefusal} {
		t.Run(refusal.name, func(t *testing.T) {
			t.Parallel()
			atAppend, releaseBytes := make(chan struct{}), make(chan struct{})
			letBytes := sync.OnceFunc(func() { close(releaseBytes) })
			held := holdRefusal(t, refusal, heldRefusalOptions{
				beforeRefusal: func(t *testing.T, held *heldRefusal) {
					// Registered after the service's shutdown, which waits for the peer's read loop
					// this hold is in, and so run before it.
					testcleanup.Add(t, letBytes)
					var once sync.Once
					held.service.beforeParkedAppend = func(room string) {
						if room != held.artifactID {
							return
						}
						once.Do(func() {
							close(atAppend)
							<-releaseBytes
						})
					}
					bob := connectWithScope(t, held.serverURL, held.artifactID, "bob", "read-write", held.text)
					// Another client's edit that waits for a predecessor the room never received,
					// which the room parks.
					other := crdt.New(crdt.WithClientID(waiting))
					otherText := other.GetText("t")
					other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "base", nil) })
					atBase := other.StateVector()
					other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 4, " later", nil) })
					if err := bob.Write(ygsync.EncodeUpdate(crdt.EncodeStateAsUpdateV1(other, atBase))); err != nil {
						t.Fatalf("send bob's update that parks: %v", err)
					}
					testwait.Receive(t, "the parked bytes to be read clear of the mark and held before their append", atAppend)
				},
			})
			held.lift(t)

			letBytes()
			held.awaitReleases(t, 2, "the append of the parked bytes to return")
			if rows := storedRowsOf(t, held.database, held.artifactID, waiting); rows != 0 {
				t.Fatalf("%d stored updates of %s hold the parked bytes of a room whose instance had dropped the update its gate refused: they were stored although their append took the document's lock after the refusal took the mark", rows, held.artifactID)
			}
			requireNothingOfAliceStored(t, held.parkedRefusal)
		})
	}
}
