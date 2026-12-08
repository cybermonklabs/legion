package docs

import (
	"fmt"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

// A margin commit overtakes an in-flight build's times without changing its fragment. The first
// reader keeps its snapshot, but a reader starting after the commit must take the new time.
func TestAResidentReadAfterAMarginCommitDoesNotJoinAnEarlierBuild(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "source ranges")
	service := newTestServiceOnTo(t, database, nil)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	state, _ := markedReadState(t, 1)
	appendUpdates(t, NewPgVersioned(database), artifactID, state)

	peer := newRoomPeer(t, service, artifactID, 1, reuseBob, nil)

	buildsBefore := service.ResidentReadBuildsForTest()
	joinsBefore := service.ResidentReadJoinsForTest()
	held, proceed := make(chan struct{}), make(chan struct{})
	unhold := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, unhold)
	var holding atomic.Bool
	holding.Store(true)
	service.BeforeResidentReadBuildForTest(func() {
		if holding.CompareAndSwap(true, false) {
			close(held)
			<-proceed
		}
	})
	type answer struct {
		text AskedText
		err  error
	}
	ctx := WithTextSources(t.Context())
	read := func(done chan<- answer) {
		text, err := service.TextWithAsks(ctx, artifactID, true)
		done <- answer{text, err}
	}
	first := make(chan answer, 1)
	go read(first)
	testwait.Until(t, "the first resident build to start", func() (int64, bool) {
		builds := service.ResidentReadBuildsForTest() - buildsBefore
		return builds, builds == 1
	})
	testwait.Receive(t, "the first leader to release its live view and reach the build hook", held)

	const later = "2026-12-03T12:34:56.123Z"
	marks := peer.doc.GetMap(marksMapName)
	// The leader has read its old anchor times and released the live view. Only that leader's
	// build is held, so applying and persisting this margin commit can finish before read two.
	peer.send(func(txn *crdt.Transaction) {
		marks.Set(txn, "comment-000000", map[string]any{"createdAt": later})
	})
	waitForLandedAppends(t, service, artifactID)
	second := make(chan answer, 1)
	go read(second)
	// With the fix the second read leads a new build; without it the read joins the old flight.
	// Either fact proves it reached residentRead before the leader is released.
	testwait.Until(t, "both reads to lead or join a build", func() (int64, bool) {
		entered := service.ResidentReadBuildsForTest() - buildsBefore + service.ResidentReadJoinsForTest() - joinsBefore
		return entered, entered == 2
	})
	unhold()

	for _, row := range []struct {
		name string
		done <-chan answer
		time string
	}{
		{"the first read", first, sourceCreatedAt},
		{"the read after the margin commit", second, later},
	} {
		got := testwait.Receive(t, row.name+" to answer", row.done)
		if got.err != nil {
			t.Fatalf("%s: %v", row.name, got.err)
		}
		if len(got.text.Sources.Anchors) != 1 {
			t.Fatalf("%s returned %d anchors, want 1", row.name, len(got.text.Sources.Anchors))
		}
		anchor := got.text.Sources.Anchors[0]
		if anchor.Mark.Attrs.ID().Value() != "comment-000000" || anchor.CreatedAt == nil || *anchor.CreatedAt != row.time {
			t.Errorf("%s returned anchor %#v with time %v, want comment-000000 with time %q", row.name, anchor, anchor.CreatedAt, row.time)
		}
	}
}

// An upload's parsed target has no anchors. An open comment is re-marked only in the scratch
// write, so its fork takes a new render; an unanchored fork reuses the target's. Both published
// renderings must carry their sources through the warm room to the next resident read.
func TestAnUploadsResidentReadKeepsItsAnchorSourcesWithoutAnotherRender(t *testing.T) {
	// Not parallel: countRenders installs documentRenders, and pauseCollections changes the GC.
	for _, anchored := range []bool{false, true} {
		t.Run(fmt.Sprintf("anchored=%t", anchored), func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			holdRoomsResident(t, service)
			resume := pauseCollections(t)
			seedServiceText(t, service, artifactID, "The quick brown fox.\n")
			settleCurrentGeneration(t, service, artifactID)
			alice := model.Actor{Kind: "user", ID: "alice"}
			if _, err := joinedReplaceText(service, artifactID, "The quick brown fox jumps.\n", alice); err != nil {
				t.Fatalf("warm the room with a first upload: %v", err)
			}
			var commentID string
			if anchored {
				commentID = insertAnchoredComment(t, service, artifactID, "quick brown")
				if err := joinedProjectMark(service, artifactID, commentID, MarkRecord{
					Kind: "comment", By: "user:alice", CreatedAt: sourceCreatedAt, Text: "Anchored comment",
				}, alice); err != nil {
					t.Fatalf("project the comment's creation time: %v", err)
				}
			}

			const uploadedText = "The quick brown dog.\n\nA second **paragraph**.\n"
			uploaded, err := joinedReplaceText(service, artifactID, uploadedText, alice)
			if err != nil || uploaded != uploadedText {
				t.Fatalf("upload the replacement = %q, error %v; want %q", uploaded, err, uploadedText)
			}
			waitForLandedAppends(t, service, artifactID)
			live := service.srv.GetDoc(artifactID)
			if live == nil {
				t.Fatal("the upload left no resident room")
			}
			snapshot, err := snapshotDocument(live)
			if err != nil {
				t.Fatalf("snapshot the uploaded document: %v", err)
			}
			tree, err := treeOf(snapshot)
			if err != nil {
				t.Fatalf("read the uploaded tree for a fresh render: %v", err)
			}
			markdown, _, want, err := renderTextSources(tree)
			if err != nil || markdown != uploadedText || len(want.TopLevel) != 2 {
				t.Fatalf("fresh render = %q, sources %#v, error %v; want the uploaded text and two ranges", markdown, want, err)
			}
			want.takeMarginTimes(snapshot)
			if anchored {
				if len(want.Anchors) != 1 {
					t.Fatalf("the uploaded document has %d anchors, want the open comment", len(want.Anchors))
				}
				anchor := want.Anchors[0]
				wantRange := pmdoc.RenderSourceRange{From: len("The "), To: len("The quick brown"), OK: true}
				if anchor.Mark.Attrs.ID().Value() != commentID || anchor.Range != wantRange || anchor.CreatedAt == nil || *anchor.CreatedAt != sourceCreatedAt {
					t.Fatalf("the uploaded comment = %#v, want %s over %v with time %q", anchor, commentID, wantRange, sourceCreatedAt)
				}
			} else if len(want.Anchors) != 0 {
				t.Fatalf("the unanchored upload has %d anchors, want 0", len(want.Anchors))
			}

			buildsBefore := service.ResidentReadBuildsForTest()
			renders := countRenders(t)
			got, err := service.TextWithAsks(WithTextSources(t.Context()), artifactID, true)
			rendered := renders()
			resume()
			if err != nil || got.Markdown != markdown {
				t.Fatalf("the resident read = %q, error %v; want %q", got.Markdown, err, markdown)
			}
			if !reflect.DeepEqual(got.Sources.TopLevel, want.TopLevel) || !reflect.DeepEqual(got.Sources.Anchors, want.Anchors) {
				t.Errorf("the resident sources = %#v, want the fresh render's %#v", got.Sources, want)
			}
			if len(rendered) != 0 {
				t.Errorf("the resident read rendered %d times, want 0:\n%s", len(rendered), renderedList(rendered))
			}
			if builds := service.ResidentReadBuildsForTest() - buildsBefore; builds != 1 {
				t.Errorf("the resident read built %d entries, want 1 from the upload's rendering", builds)
			}
		})
	}
}
