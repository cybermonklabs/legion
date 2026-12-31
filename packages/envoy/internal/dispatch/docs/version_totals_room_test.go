//go:build testhooks

package docs

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // It initializes room totals after a same-version process-wide schema install.
func TestPersistedTotalsRoomLoadStoresContextOnce(t *testing.T) {
	pmdoctest.UseBlockSchema(t, totalsTaskSchema(t, false))
	service, id := newTestService(t)
	seedServiceText(t, service, id, "Target paragraph.\n\n:::plan_task{#held}\nAlready here.\n:::\n")
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.SnapshotVersion(ctx, id, model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	reconcileBlockIndex(t, service, "")
	tree, err := service.storedTree(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	oldMarkdown, oldLayout, wantOld := totalsContextReference(t, tree)
	old := oldLayout.Schema()
	if got, held, err := readStoredTotals(t.Context(), service.store.Pool, id, oldMarkdown, old); err != nil || !held || !reflect.DeepEqual(got, wantOld) {
		t.Fatalf("fixture old-context totals=%+v held=%t error=%v", got, held, err)
	}
	closeDocumentRoom(t, service, id)
	if err := pmdoc.Install(totalsTaskSchema(t, true)); err != nil {
		t.Fatal(err)
	}
	markdown, currentLayout, want := totalsContextReference(t, tree)
	current := currentLayout.Schema()
	if old.Version() != current.Version() || old.Digest() == current.Digest() || wantOld.Uncreatable != 0 || want.Uncreatable != 1 {
		t.Fatal("the fixture did not change its totals at the same declared schema version")
	}
	read, err := readLoadTotals(t.Context(), service.store.Pool, id, markdown, current)
	if err != nil || !read.indexed || read.own != nil || read.latest.totals != nil || !read.ownMismatch {
		t.Fatalf("fixture is not an indexed mismatch: %+v error=%v", read, err)
	}
	type preloadObservation struct {
		doc            *crdt.Doc
		layout         *pmdoc.Layout
		schema         pmdoc.Schema
		held, resident bool
		counted        bool
	}
	preloads := make(chan preloadObservation, 2)
	service.afterSocketPreload = func(room string, _ *persistence.LoadResult) {
		if room != id {
			return
		}
		value, held := service.preloads.Load(room)
		observation := preloadObservation{held: held, resident: service.srv.GetDoc(room) != nil, counted: service.roomLoadedHere(room)}
		if held {
			preload := value.(*preloadedDocument)
			observation.doc = preload.doc
			if preload.rendered.rendering != nil {
				observation.layout, observation.schema = preload.rendered.rendering.layout, preload.rendered.rendering.schema
			}
		}
		preloads <- observation
	}
	type roomLoadObservation struct {
		doc                   *crdt.Doc
		whole, blocks, parses int
		err                   error
	}
	loads := make(chan roomLoadObservation, 2)
	load := service.srv.OnLoadDocument
	service.srv.OnLoadDocument = func(ctx context.Context, room string, doc *crdt.Doc) error {
		if room != id {
			return load(ctx, room, doc)
		}
		observation := roomLoadObservation{doc: doc}
		observation.whole, observation.blocks, observation.parses = pmdoc.RenderActivityForTest(func() {
			observation.err = load(ctx, room, doc)
		})
		loads <- observation
		return observation.err
	}
	server := newTestServer(t, service)
	for attempt := range 2 {
		service.startBlockWork()
		connection := admitSocket(t, server.URL, id, "the socket loading indexed context totals")
		preloaded := testwait.Receive(t, "the socket admission's preload decision", preloads)
		if !preloaded.held {
			t.Fatalf("load %d offered no source-owning preload: resident=%t countedEarlierLoad=%t", attempt+1, preloaded.resident, preloaded.counted)
		}
		observed := testwait.Receive(t, "the actual room load", loads)
		if observed.err != nil || service.srv.GetDoc(id) != observed.doc || preloaded.doc != observed.doc {
			t.Fatalf("load %d did not publish the admission's decoded source: %v", attempt+1, observed.err)
		}
		if preloaded.layout == nil || preloaded.schema.Digest() != current.Digest() {
			t.Fatal("admission supplied no current-context rendering")
		}
		if _, held := preloaded.layout.DocumentTotals(); held {
			t.Fatal("admission initialized totals before the room-queryer boundary")
		}
		var layout *pmdoc.Layout
		var schema pmdoc.Schema
		observed.doc.View(func(*crdt.ApplyView) {
			room := service.renderingOf(observed.doc)
			if room != nil && room.rendering != nil {
				layout, schema = room.rendering.layout, room.rendering.schema
			}
		})
		if layout == nil {
			t.Fatal("resident room retained no rendering")
		}
		if got, held := layout.DocumentTotals(); !held || !reflect.DeepEqual(got, want) || schema.Digest() != current.Digest() || layout.Schema().Digest() != current.Digest() {
			t.Fatalf("room totals=%+v held=%t want=%+v", got, held, want)
		}
		if _, held := service.preloads.Load(id); held {
			t.Fatal("the room did not consume its preload")
		}
		if got, held, err := readStoredTotals(t.Context(), service.store.Pool, id, markdown, current); err != nil || !held || !reflect.DeepEqual(got, want) {
			t.Fatalf("committed room totals=%+v held=%t error=%v", got, held, err)
		}
		var work blockWorkJSON
		if err := json.Unmarshal(service.BlockWorkForTest(), &work); err != nil {
			t.Fatal(err)
		}
		owed := 0
		for _, whole := range work.Whole {
			if whole.Cause == wholeCauseOwedIndex {
				owed++
			}
		}
		if owed != 1-attempt {
			t.Fatalf("load %d recorded %d owed-index paths, want %d: %+v", attempt+1, owed, 1-attempt, work.Whole)
		}
		if attempt == 1 && (observed.whole != 0 || observed.blocks != 0 || observed.parses != 0) {
			t.Fatalf("committed reload repeated measurement: whole=%d blocks=%d parses=%d", observed.whole, observed.blocks, observed.parses)
		}
		leaveDocument(connection)
		closeDocumentRoom(t, service, id)
	}
}
