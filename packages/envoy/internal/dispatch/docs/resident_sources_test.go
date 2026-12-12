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
// with no render and no new build.
func TestAResidentReadServesTheSourcesAndAnchorTimesOfTheRenderingItReuses(t *testing.T) {
	// Not parallel: countRenders installs documentRenders.
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "source ranges")
	service := newTestServiceOnTo(t, database, nil)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	state, markdown := markedReadState(t, 3)
	appendUpdates(t, NewPgVersioned(database), artifactID, state)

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
	if len(rendered) != 0 {
		t.Errorf("the resident reads rendered %d times, want 0: the load's rendering carries the sources:\n%s", len(rendered), renderedList(rendered))
	}
	if built := builds() - before; built != 1 {
		t.Errorf("the resident reads built %d entries, want 1: a margin record moves only the anchor times", built)
	}
}

// A browser keystroke is spliced into the room's rendering, which records no source ranges. A
// plain read reuses the splice and renders nothing. The first read that serves sources finds that
// entry without them and renders once, with them, and the read after it renders nothing more.
func TestAPlainReadReusesASpliceAndASourcesReadRendersItOnce(t *testing.T) {
	// Not parallel: countRenders installs documentRenders.
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "spliced source ranges")
	service := newTestServiceOnTo(t, database, nil)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	state, _ := markedReadState(t, 2)
	appendUpdates(t, NewPgVersioned(database), artifactID, state)
	peer := newRoomPeer(t, service, artifactID, 1, reuseBob, nil)
	text := peer.text("Before")
	peer.send(func(txn *crdt.Transaction) { text.Insert(txn, 0, "Now ", nil) })

	const first, second = "Now Before marked words after.", "Before marked words after."
	markdown := first + "\n\n" + second + "\n"
	builds := residentReadBuildCounter(t, service)
	before := builds()
	renders := countRenders(t)
	blocks, err := service.Blocks(t.Context(), artifactID)
	if err != nil || len(blocks) != 2 || blocks[1].From != len(first)+2 {
		t.Fatalf("the plain read = %+v, error %v; want two blocks, the second at byte %d", blocks, err, len(first)+2)
	}
	if rendered := renders(); len(rendered) != 0 {
		t.Fatalf("the plain read rendered %d times, want 0: it takes the splice as it is:\n%s", len(rendered), renderedList(rendered))
	}

	ctx := WithTextSources(t.Context())
	for _, what := range []string{"the first read that serves sources", "the second"} {
		got, err := service.TextWithAsks(ctx, artifactID, true)
		if err != nil || got.Markdown != markdown {
			t.Fatalf("%s = %q, error %v; want %q", what, got.Markdown, err, markdown)
		}
		wantTop := []int{0, len(first) + 2}
		wantAnchors := []struct {
			from int
			at   string
		}{{len("Now Before "), sourceCreatedAt}, {len(first) + 2 + len("Before "), sourceLegacyAt}}
		if len(got.Sources.TopLevel) != 2 || len(got.Sources.Anchors) != 2 {
			t.Fatalf("%s returned %d top-level ranges and %d anchor segments, want 2 of each", what, len(got.Sources.TopLevel), len(got.Sources.Anchors))
		}
		for index, block := range got.Sources.TopLevel {
			if block.From != wantTop[index] {
				t.Errorf("%s: top-level child %d starts at %d, want %d", what, index, block.From, wantTop[index])
			}
			anchor, want := got.Sources.Anchors[index], wantAnchors[index]
			wantRange := pmdoc.RenderSourceRange{From: want.from, To: want.from + len("marked words"), OK: true}
			if anchor.Mark.Attrs.ID().Value() != fmt.Sprintf("comment-%06d", index) || anchor.Range != wantRange || anchor.CreatedAt == nil || *anchor.CreatedAt != want.at {
				t.Errorf("%s: anchor %d = %#v with time %v, want comment-%06d over bytes %v with time %q", what, index, anchor, anchor.CreatedAt, index, wantRange, want.at)
			}
		}
		if rendered := renders(); len(rendered) != 1 {
			t.Errorf("after %s the reads rendered %d times, want 1: only the first read that serves sources renders:\n%s", what, len(rendered), renderedList(rendered))
		}
	}
	if built := builds() - before; built != 2 {
		t.Errorf("the reads built %d entries, want 2: the plain read's, and the one that records the sources", built)
	}
}

// A read that serves sources joins no build of a plain read, which records none: it leads a build
// of its own and answers while the plain build is still held, so it waits out one build however
// many plain builds keystrokes start. Its entry is the room's; the held plain build's is not.
func TestASourcesReadLeadsItsOwnBuildBesideAPlainOne(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "a plain build held")
	service := newTestServiceOnTo(t, database, nil)
	service.settle = time.Hour
	holdRoomsResident(t, service)
	state, _ := markedReadState(t, 2)
	appendUpdates(t, NewPgVersioned(database), artifactID, state)
	peer := newRoomPeer(t, service, artifactID, 1, reuseBob, nil)
	text := peer.text("Before")
	peer.send(func(txn *crdt.Transaction) { text.Insert(txn, 0, "Now ", nil) })
	const first = "Now Before marked words after."

	buildsBefore := service.ResidentReadBuildsForTest()
	joinsBefore := service.ResidentReadJoinsForTest()
	held, proceed := make(chan struct{}), make(chan struct{})
	unhold := sync.OnceFunc(func() { close(proceed) })
	testcleanup.Add(t, unhold)
	var holding atomic.Bool
	holding.Store(true)
	service.OnResidentBuildForTest(func(string) {
		if holding.CompareAndSwap(true, false) {
			close(held)
			<-proceed
		}
	})
	type plainAnswer struct {
		blocks []model.ArtifactBlock
		err    error
	}
	plain := make(chan plainAnswer, 1)
	go func() {
		blocks, err := service.Blocks(t.Context(), artifactID)
		plain <- plainAnswer{blocks, err}
	}()
	testwait.Receive(t, "the plain read's build to reach the build hook", held)

	type sourcesAnswer struct {
		text AskedText
		err  error
	}
	sources := make(chan sourcesAnswer, 1)
	go func() {
		text, err := service.TextWithAsks(WithTextSources(t.Context()), artifactID, true)
		sources <- sourcesAnswer{text, err}
	}()
	got := testwait.Receive(t, "the read that serves sources to answer while the plain build is held", sources)
	if got.err != nil || len(got.text.Sources.TopLevel) != 2 || len(got.text.Sources.Anchors) != 2 {
		t.Fatalf("the read that serves sources = %d top-level ranges and %d anchor segments, error %v; want 2 of each", len(got.text.Sources.TopLevel), len(got.text.Sources.Anchors), got.err)
	}
	if from := got.text.Sources.Anchors[0].Range.From; from != len("Now Before ") {
		t.Errorf("the first anchor starts at byte %d, want %d: the sources are the keystroke's version", from, len("Now Before "))
	}
	if builds, joins := service.ResidentReadBuildsForTest()-buildsBefore, service.ResidentReadJoinsForTest()-joinsBefore; builds != 2 || joins != 0 {
		t.Errorf("with the plain build held, the reads built %d entries and joined %d builds, want 2 and 0: the read that serves sources leads its own", builds, joins)
	}

	unhold()
	answer := testwait.Receive(t, "the held plain read to answer", plain)
	if answer.err != nil || len(answer.blocks) != 2 || answer.blocks[1].From != len(first)+2 {
		t.Fatalf("the held plain read = %+v, error %v; want two blocks, the second at byte %d", answer.blocks, answer.err, len(first)+2)
	}
	buildsBefore = service.ResidentReadBuildsForTest()
	again, err := service.TextWithAsks(WithTextSources(t.Context()), artifactID, true)
	if err != nil || len(again.Sources.Anchors) != 2 {
		t.Fatalf("the read after both builds = %d anchor segments, error %v; want 2", len(again.Sources.Anchors), err)
	}
	if builds := service.ResidentReadBuildsForTest() - buildsBefore; builds != 0 {
		t.Errorf("the read after both builds built %d entries, want 0: the room keeps the entry with sources, not the held plain build's", builds)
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
	service.OnResidentBuildForTest(func(string) {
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
	// Not parallel: countRenders installs documentRenders.
	for _, anchored := range []bool{false, true} {
		t.Run(fmt.Sprintf("anchored=%t", anchored), func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			holdRoomsResident(t, service)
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
			var times anchorTimes
			tree, err := service.liveTreeWithTimes(live, &times)
			if err != nil {
				t.Fatalf("read the uploaded tree and its anchor times for a fresh render: %v", err)
			}
			markdown, _, want, err := renderTextSources(tree)
			if err != nil || markdown != uploadedText || len(want.TopLevel) != 2 {
				t.Fatalf("fresh render = %q, sources %#v, error %v; want the uploaded text and two ranges", markdown, want, err)
			}
			want.setTimes(times)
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
