//go:build testhooks

package docs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/stacktest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A page deletes the root of a legacy tree nested far past the read's depth bound. The chain is
// stored before the room loads, not inserted by the page, whose insertion would be refused.
// The pinned fork walks deletion iteratively rather than using one stack frame per child.
//
// The cap below is far under Go's one-gigabyte default, so the chain stays cheap to build: a frame
// of the recursive delete is 208 bytes, so at this depth it needs about 40 MiB, two and a half
// times the cap.
//
//nolint:paralleltest // under the race detector this test grows the binary by about 1.3 GB (envoy-go-race-docs job 137302424274, whose memory sampler ran it alone), and beside the package's other tests that took the binary past the step's RACE_MEM_LIMIT_KB.
func TestDeletingADeeplyNestedLiveTreeNeedsNoStackPerLevel(t *testing.T) {
	stacktest.Under(t, 16<<20, func(t *testing.T) {
		const levels = 200_000
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "before")
		if err := service.srv.CloseRoom(artifactID, true); err != nil && !errors.Is(err, websocket.ErrRoomNotFound) {
			t.Fatal(err)
		}
		var opening []byte
		// Admission reads the valid seed first. The append below makes that preload stale
		// before the room loads, so takePreload's head comparison discards it. This keeps the
		// page admitted before the content becomes outside-schema, as a legacy page can be.
		service.afterSocketPreload = func(room string, _ *persistence.LoadResult) {
			if room != artifactID {
				return
			}
			if err := AppendStoredChangeForTest(context.Background(), service.store, room, func(tx *crdt.Transaction, fragment *crdt.YXmlFragment) error {
				fragment.InsertElement(tx, 0, crdt.NewYXmlElement("blockquote"))
				return nil
			}); err != nil {
				t.Error(err)
				return
			}
			loaded, err := service.persistence.Load(context.Background(), room)
			if err != nil {
				t.Error(err)
				return
			}
			opening = loaded.Update
			if err := AppendStoredChangeForTest(context.Background(), service.store, room, func(tx *crdt.Transaction, fragment *crdt.YXmlFragment) error {
				parent := fragment.Children()[0].(*crdt.YXmlElement)
				for range levels - 1 {
					child := crdt.NewYXmlElement("blockquote")
					parent.InsertElement(tx, 0, child)
					parent = child
				}
				return nil
			}); err != nil {
				t.Error(err)
			}
		}
		httpServer := httptest.NewServer(http.HandlerFunc(service.ServeHTTP))
		testcleanup.Add(t, httpServer.Close)
		peer := connectWriter(t, httpServer.URL, artifactID, "alice")
		if roomBehind(t, service, artifactID) {
			t.Fatal("the live room does not hold the stored 200,000-level chain")
		}
		if _, err := service.Text(context.Background(), artifactID); !errors.Is(err, ErrDocSchema) {
			t.Fatalf("the room holding the chain reads as %v, want %v", err, ErrDocSchema)
		}

		deleter := crdt.New()
		testcleanup.Add(t, deleter.Destroy)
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

		waitFor(t, 30*time.Second, "the room to read back as the document it was", func() bool {
			text, err := service.Text(context.Background(), artifactID)
			return err == nil && strings.TrimSpace(text) == "before"
		})
		state := service.room(artifactID)
		state.mu.Lock()
		defer state.mu.Unlock()
		if state.failed != nil {
			t.Fatalf("the delete failed the live room: %v", state.failed)
		}
	})
}
