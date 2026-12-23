package docs

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldRefusal struct {
	parkedRefusal
	text     string
	releases *atomic.Int32
}

type heldRefusalOptions struct {
	beforeRefusal func(t *testing.T, held *heldRefusal)
	keystroke     func(t *testing.T, alice *docstest.Peer)
}

func holdRefusal(t *testing.T, refusal stateRefusal, opts heldRefusalOptions) heldRefusal {
	t.Helper()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	service, server := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "before")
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
		typeOver(t, alice, "before", refusedKeystrokeText)
	}
	testwait.Receive(t, "the worker's refused append to give back the room's lock", parked)
	return held
}

func (h heldRefusal) awaitReleases(t *testing.T, want int32, what string) {
	t.Helper()
	testwait.Until(t, what, func() (int32, bool) {
		n := h.releases.Load()
		return n, n >= want
	})
}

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

// Every live write of a document - an edit, a mark, an upload, an ask's state kept in step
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

			writer := model.Actor{Kind: "user", ID: "carol"}
			// Made at the document's count once the refusal is lifted: 1 after the delete and
			// restore, 0 for the closed issue.
			precondition := madeAtCurrent(t, held.database, held.artifactID)
			if err := joinedWrite(held.service, func(ctx context.Context) error {
				_, err := held.service.ApplyOps(ctx, held.artifactID,
					[]model.EditOp{{Op: "insert", After: "end", Markdown: "Written once the refusal was lifted.\n"}}, writer, precondition)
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

				actor := model.Actor{Kind: "user", ID: "carol"}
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
// (storeParkedEntry, AppendParkedUpdate): they wait for an edit the room has not received, and they
// can as well build on an update the gate refused. storeParkedEntry reads the instance's mark before it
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
