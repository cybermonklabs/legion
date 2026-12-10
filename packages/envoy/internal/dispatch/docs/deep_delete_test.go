package docs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/stacktest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// deepDeleteDatabaseEnv names, in TestDeletingADeeplyNestedLiveTreeNeedsNoStackPerLevel's child,
// the database its parent cloned for it.
const deepDeleteDatabaseEnv = "DOCS_DEEP_DELETE_DATABASE_URL"

// An authenticated peer grows a nested element chain through the document websocket, in updates
// small enough that none is remarkable on its own, and then sends one ordinary delete of the
// chain's root. Deleting an element deletes everything inside it, and ygo walked those children
// with one stack frame per level (crdt.(*Item).delete), so the stack that delete needed grew with
// the nesting the peer chose; past the goroutine's stack limit that is a fatal error no recover
// sees, in the process serving every other room. The pinned fork walks them iteratively.
//
// The cap is far under Go's one-gigabyte default, so the chain stays cheap to build, and the chain
// is deep enough (levels) that the recursive delete, at 208 bytes a frame, needs two and a half
// times the cap. The cap leaves room for the service's own walks of the tree it reads, which take a
// frame per level down to pmdoc.MaxTreeDepth (pmdoc's readElement and readChildren): under a
// 512 KiB cap they overflowed at 708 levels.
//
// The child is a new process (stacktest.Under), so a storetest.Open of its own would migrate a
// template of its own before it cloned it, which takes longer than the rest of the child's run.
// The parent instead clones the test's database from the template its own process migrates once,
// and hands that database to the child through the child's environment (deepDeleteDatabaseEnv,
// which Under adds to it); the child connects to it and migrates nothing. A child run by hand,
// with no such database named, clones one of its own. The chain is built in the child process,
// so the parent, which holds little, runs beside the other tests.
func TestDeletingADeeplyNestedLiveTreeNeedsNoStackPerLevel(t *testing.T) {
	t.Parallel()
	const (
		// stackCap is the child's goroutine stack cap, in bytes.
		stackCap = 2 << 20
		// recursiveFrame is the stack, in bytes, that each level of ygo's recursive delete took.
		recursiveFrame = 208
		// levels is the chain's depth: the least at which the recursive delete needs two and a
		// half times stackCap.
		levels      = 5*stackCap/(2*recursiveFrame) + 1
		levelsPerUp = 5_000
	)
	databaseURL := os.Getenv(deepDeleteDatabaseEnv)
	if databaseURL == "" {
		databaseURL = storetest.Open(t).Pool.Config().ConnString()
	}
	stacktest.Under(t, stackCap, func(t *testing.T) {
		database := openParentClone(t, deepDeleteDatabaseEnv, databaseURL)
		artifactID := createDocument(t, database, "# First")
		service := newTestServiceOnDatabaseOnClock(t, database, nil, clocktest.Held())
		service.srv.PeerWriteTimeout = socketGiveUp(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "before")
		httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
		testcleanup.Add(t, httpServer.Close)

		peer := connectPeer(t, httpServer.URL, artifactID, "alice")
		// The peer writes on the room's document, as a browser does once the room has sent it, so
		// the chain's root always lands beside the seeded paragraph.
		if err := peer.AwaitText(t, peerMarkdown, "before\n"); err != nil {
			t.Fatal(err)
		}
		fragment := peer.Doc.GetXmlFragment(fragmentName)
		root := crdt.NewYXmlElement("blockquote")
		if _, err := peer.Send(func(txn *crdt.Transaction) { fragment.InsertElement(txn, 0, root) }); err != nil {
			t.Fatalf("send the chain's root: %v", err)
		}
		// The delete is written on the peer's document as it stands here, holding the chain's root
		// and the paragraph beside it but none of the chain, so the peer sends the same delete an
		// ordinary client would and this test process does not walk the chain itself. The root's
		// own update is not enough: it names the paragraph as the root's right origin, so a
		// document holding that update alone parks the root and its delete deletes nothing.
		opening := crdt.EncodeStateAsUpdateV1(peer.Doc, nil)
		deepest := root
		for grown := 1; grown < levels; {
			batch := min(levelsPerUp, levels-grown)
			if _, err := peer.Send(func(txn *crdt.Transaction) {
				for range batch {
					child := crdt.NewYXmlElement("blockquote")
					deepest.InsertElement(txn, 0, child)
					deepest = child
				}
			}); err != nil {
				t.Fatalf("grow the chain: %v", err)
			}
			grown += batch
		}
		// The room takes the peer's updates one at a time, in order, so it holds the whole chain
		// once its clock for the peer's client reaches the peer's own. The delete's wait below
		// then times the delete alone, not the batches still queued ahead of it.
		client := peer.Doc.ClientID()
		sent := peer.Doc.StateVector().Clock(client)
		live := service.srv.GetDoc(artifactID)
		testwait.Until(t, "the room's clock for the peer to reach the peer's own, so the room holds the nested chain", func() (uint64, bool) {
			held := live.StateVector().Clock(client)
			return held, held == sent
		})
		if _, err := service.Text(context.Background(), artifactID); !errors.Is(err, ErrDocSchema) {
			t.Fatalf("the room holding the chain reads as %v, want %v", err, ErrDocSchema)
		}

		deleter := crdt.New()
		if err := crdt.ApplyUpdateV1(deleter, opening, nil); err != nil {
			t.Fatalf("open the deleting document: %v", err)
		}
		deleterFragment := deleter.GetXmlFragment(fragmentName)
		if held := deleterFragment.Len(); held != 2 {
			t.Fatalf("the deleting document holds %d blocks, want the chain's root and the paragraph", held)
		}
		// The delete is checked by what it left: one that deleted nothing would make no update,
		// and the room would be sent nothing to test.
		deletion := docspeer.Transact(deleter, func(txn *crdt.Transaction) {
			deleterFragment.Delete(txn, 0, 1)
		})
		if held := deleterFragment.Len(); held != 1 {
			t.Fatalf("deleting the chain's root left %d blocks, want the paragraph alone", held)
		}
		if err := peer.Write(ygsync.EncodeUpdate(deletion)); err != nil {
			t.Fatalf("send the chain's delete: %v", err)
		}

		// The reading is the room's text, or why it could not be read.
		testwait.Until(t, "the room to read back as the document it was", func() (string, bool) {
			text, err := service.Text(context.Background(), artifactID)
			if err != nil {
				return err.Error(), false
			}
			return text, strings.TrimSpace(text) == "before"
		})
		state := service.room(artifactID)
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.failed != nil {
			t.Fatalf("the delete failed the live room: %v", state.failed)
		}
	}, deepDeleteDatabaseEnv+"="+databaseURL)
}

// openParentClone opens, in a child test process, the database at url that its parent cloned for
// it and handed it under env, which the failure names, and closes the child's pool when t ends.
func openParentClone(t *testing.T, env, url string) *store.Store {
	t.Helper()
	database, err := store.Open(testwait.Context(t), url)
	if err != nil {
		t.Fatalf("open the database the parent cloned, %s: %v", env, err)
	}
	testcleanup.Add(t, func() {
		testwait.Returns(t, "every connection of the child's database pool to come back, so the pool closes", database.Pool.Close)
	})
	return database
}
