package docs

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A resident room's text read serves the sources of the one rendering it reuses - the room load's
// here - with the anchor times of the state its tree was read from, and renders nothing for them.
// A later margin record changes no rendering: the next read answers the record's time, still
// with no render and no new build. The load holds its rendering only weakly (keepReplica), so the
// collector stays paused until the reads are done.
func TestAResidentReadServesTheSourcesAndAnchorTimesOfTheRenderingItReuses(t *testing.T) {
	// Not parallel: countRenders installs documentRenders, and pauseCollections sets the
	// process's debug.SetGCPercent.
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "source ranges")
	service := newTestServiceOnTo(t, database, nil)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	state, markdown := markedReadState(t, 3)
	appendUpdates(t, NewPgVersioned(database), artifactID, state)

	resume := pauseCollections(t)
	peer := newRoomPeer(t, service, artifactID, 1, reuseBob, nil)
	builds := residentReadBuildCounter(t, service)
	before := builds()
	renders := countRenders(t)
	ctx := WithTextSources(t.Context())
	read := func(what string, wantTimes []*string) {
		t.Helper()
		got, err := service.TextWithAsks(ctx, artifactID, true)
		if err != nil || got.Markdown != markdown {
			t.Fatalf("%s = %q, error %v; want %q", what, got.Markdown, err, markdown)
		}
		if len(got.Sources.TopLevel) != 3 || len(got.Sources.Anchors) != 3 {
			t.Fatalf("%s returned %d top-level ranges and %d anchor segments, want 3 of each", what, len(got.Sources.TopLevel), len(got.Sources.Anchors))
		}
		for index, block := range got.Sources.TopLevel {
			if block.ID == "" || block.ID != got.Blocks[index].ID || block.From != index*len("Before marked words after.\n\n") {
				t.Errorf("%s: top-level child %d = %#v, want the paragraph's ID and byte range", what, index, block)
			}
			anchor := got.Sources.Anchors[index]
			from := block.From + len("Before ")
			wantRange := pmdoc.RenderSourceRange{From: from, To: from + len("marked words"), OK: true}
			if anchor.Mark.Attrs.ID().Value() != fmt.Sprintf("comment-%06d", index) || anchor.Range != wantRange || !reflect.DeepEqual(anchor.CreatedAt, wantTimes[index]) {
				t.Errorf("%s: anchor %d = %#v, want comment-%06d over bytes %v with time %v", what, index, anchor, index, wantRange, wantTimes[index])
			}
		}
	}
	read("the first resident read", []*string{new(sourceCreatedAt), new(sourceLegacyAt), nil})
	read("the second resident read", []*string{new(sourceCreatedAt), new(sourceLegacyAt), nil})

	const later = "2026-12-03T12:34:56.123Z"
	marks := peer.doc.GetMap(marksMapName)
	peer.send(func(txn *crdt.Transaction) {
		marks.Set(txn, "comment-000001", map[string]any{"createdAt": later})
	})
	read("the read after a margin record", []*string{new(sourceCreatedAt), new(later), nil})

	rendered := renders()
	resume()
	if len(rendered) != 0 {
		t.Errorf("the resident reads rendered %d times, want 0: the load's rendering carries the sources:\n%s", len(rendered), renderedList(rendered))
	}
	if built := builds() - before; built != 1 {
		t.Errorf("the resident reads built %d entries, want 1: a margin record moves only the anchor times", built)
	}
}

// The upload's rendering crosses writtenRendering's tree-identity check before the published
// rendering can supply a resident entry. It keeps anchor sources as well as markdown and layout.
func TestAnUploadsResidentReadKeepsItsAnchorSourcesWithoutAnotherRender(t *testing.T) {
	// Not parallel: countRenders installs the process-wide documentRenders recorder.
	state, markdown := markedReadState(t, 1)
	doc := newDocumentCopy()
	if err := decodeStoredState(doc, state); err != nil {
		t.Fatal(err)
	}
	tree, err := pmdoc.ReadUnshared(doc.GetXmlFragment(fragmentName))
	if err != nil {
		t.Fatal(err)
	}
	renders := countRenders(t)
	upload, err := renderTreeWithLayout(tree.Node())
	if err != nil {
		t.Fatal(err)
	}
	// A distinct read of the fork proves reuse depends on tree identity, not pointer identity.
	fork, err := pmdoc.ReadUnshared(doc.GetXmlFragment(fragmentName))
	if err != nil {
		t.Fatal(err)
	}
	written, err := writtenRendering(&upload, true, fork)
	if err != nil || written.sources == nil || written.sources != upload.sources {
		t.Fatalf("the upload's equal fork lost its sources: upload %p, fork %p, error %v", upload.sources, written.sources, err)
	}
	rendered := wholeReplicaRendering(written.markdown, written.offsets, written.layout, written.sources)
	read, fallback, _, err := buildResidentEntry(residentEntryBuild{
		snapshot: fork.Node(), rendered: rendered, times: readAnchorTimes(doc, fork.Node()),
	})
	if err != nil || fallback != nil || read == nil {
		t.Fatalf("the upload's resident entry: read %v, fallback %v, error %v", read, fallback, err)
	}
	if read.markdown != markdown || len(read.sources.TopLevel) != 1 || len(read.sources.Anchors) != 1 {
		t.Fatalf("the upload's resident entry = %q with sources %#v, want %q and its block and anchor", read.markdown, read.sources, markdown)
	}
	anchor := read.sources.Anchors[0]
	want := pmdoc.RenderSourceRange{From: len("Before "), To: len("Before marked words"), OK: true}
	if anchor.Range != want || anchor.CreatedAt == nil || *anchor.CreatedAt != sourceCreatedAt {
		t.Errorf("the resident anchor = %#v, want range %v and creation time %q", anchor, want, sourceCreatedAt)
	}
	if upload.sources.Anchors[0].CreatedAt != nil {
		t.Error("the resident entry wrote its anchor times into the upload's shared rendering")
	}
	if got := renders(); len(got) != 1 {
		t.Errorf("the upload and its resident read rendered %d times, want 1:\n%s", len(got), renderedList(got))
	}
}
