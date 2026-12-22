package docs

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// misreadTitle is a link title whose first choice reads back as another tree, which a later rung of
// its ladder spells (pmdoc's spelling cost tests draw a thousand of them).
const misreadTitle = "a\n<span>\n+ b"

// misreadingParagraph is a paragraph holding a link titled misreadTitle: a block that does not read
// back at its first reading, which markdown spells.
func misreadingParagraph() *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
		{Type: "text", Text: "see "},
		{Type: "text", Text: "x", Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some(misreadTitle)}}}}},
	}}
}

// plainParagraph is a paragraph of text, which reads back at its first reading.
func plainParagraph(text string) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: text}}}
}

// readRuleService is a service whose document holds two plain paragraphs, settled and resident in a
// room that keeps its rendering, its lines written to logs, and no settlement armed.
func readRuleService(t *testing.T) (*Service, string, *storetest.LockedLog) {
	t.Helper()
	logs, logger := testLogger(slog.LevelInfo)
	service, artifactID := newTestServiceTo(t, logger)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Intro.\n\nPlain.\n")
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	if !roomKeepsRendering(t, service, artifactID) {
		t.Fatal("the room of a document whose blocks read back keeps no rendering")
	}
	return service, artifactID, logs
}

// misreadInRoom writes, through the room as a browser does, a block that does not read back at its
// first reading in place of the document's second paragraph.
func misreadInRoom(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[1] = misreadingParagraph()
		return tree
	})
	waitForLandedAppends(t, service, artifactID)
}

// roomRenderingOf is artifactID's resident room's rendering state.
func roomRenderingOf(t *testing.T, service *Service, artifactID string) (*crdt.Doc, *roomRendering) {
	t.Helper()
	live := service.srv.GetDoc(artifactID)
	if live == nil {
		t.Fatal("the document has no resident room")
	}
	rendering := service.renderingOf(live)
	if rendering == nil {
		t.Fatal("the resident room has no rendering state")
	}
	return live, rendering
}

// roomKeepsRendering reports whether artifactID's resident room keeps a rendering of its state.
func roomKeepsRendering(t *testing.T, service *Service, artifactID string) bool {
	t.Helper()
	live, rendering := roomRenderingOf(t, service, artifactID)
	var kept bool
	live.View(func(*crdt.ApplyView) { kept = rendering.rendering != nil })
	return kept
}

// requireReadsAsRoom fails unless text reads back as the room's tree.
func requireReadsAsRoom(t *testing.T, service *Service, artifactID, text string) {
	t.Helper()
	back, err := pmdoc.ParseRendering(text)
	if err != nil {
		t.Fatalf("the read's text %q does not read: %v", text, err)
	}
	if room := pmdoc.StripAnchorMarks(liveTree(t, service, artifactID)); !back.Equal(room) {
		got, _ := back.JSON()
		want, _ := room.JSON()
		t.Fatalf("the read's text %q reads as %s, want the room's tree %s", text, got, want)
	}
}

// A browser's commit that changes a block into one that does not read back at its first reading
// leaves the room with no rendering, its note reading back no block the commit did not change and
// searching nothing; a read of the room then spells the tree within a place, once for the version,
// and its text reads back as the room's tree.
func TestACommitWhoseChangedBlockMisreadsKeepsNoRenderingAndAReadSpellsTheRoom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID, _ := readRuleService(t)
	unkept := service.renderPaths.noteUnkept.Load()
	misreadInRoom(t, service, artifactID)
	if roomKeepsRendering(t, service, artifactID) {
		t.Fatal("the note kept a rendering of a commit whose changed block does not read back at its first reading")
	}
	if service.renderPaths.noteUnkept.Load() == unkept {
		t.Fatal("no note counted the commit it kept no rendering of")
	}
	spelled := service.renderPaths.readSpellings.Load()
	text, err := service.Text(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the room: %v", err)
	}
	if got := service.renderPaths.readSpellings.Load() - spelled; got != 1 {
		t.Fatalf("the read of a room that keeps no rendering ran %d spellings within a place, want 1", got)
	}
	requireReadsAsRoom(t, service, artifactID, text)
	again, err := service.Text(ctx, artifactID)
	if err != nil || again != text {
		t.Fatalf("the next read of the version answered %q, %v, want %q", again, err, text)
	}
	if got := service.renderPaths.readSpellings.Load() - spelled; got != 1 {
		t.Fatalf("the next read of the version spelled again: %d spellings, want 1", got)
	}
}

// A room's load and a socket's admission render with no search and read every block back at its
// first reading: they keep the rendering of a document whose blocks all read back, and none of a
// document holding a block that does not, whose room's verdict is still inside the schema.
func TestALoadAndAnAdmissionKeepARenderingOnlyWhereEveryBlockReadsBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		second   *pmdoc.Node
		misreads bool
	}{
		{"every block reads back", plainParagraph("Plain."), false},
		{"a block misreads at its first reading", misreadingParagraph(), true},
	} {
		markdown, err := pmdoc.Render(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{plainParagraph("Intro."), row.second}})
		if err != nil {
			t.Fatalf("render the %s document: %v", row.name, err)
		}
		t.Run(row.name+", a load", func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, markdown)
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			if kept := roomKeepsRendering(t, service, artifactID); kept == row.misreads {
				t.Fatalf("the load kept a rendering: %t, want %t", kept, !row.misreads)
			}
			if _, rendering := roomRenderingOf(t, service, artifactID); schemaVerdict(rendering.verdict.Load()) != verdictInsideSchema {
				t.Fatalf("the loaded room's verdict is %s, want inside the schema", schemaVerdict(rendering.verdict.Load()))
			}
		})
		t.Run(row.name+", an admission", func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, markdown)
			if service.srv.GetDoc(artifactID) != nil {
				t.Fatal("the seed left a room resident, so the admission is not cold")
			}
			withdraw, _, err := service.admitDocument(context.Background(), artifactID)
			if err != nil {
				t.Fatalf("admit a socket: %v", err)
			}
			defer withdraw()
			value, offered := service.preloads.Load(artifactID)
			if !offered {
				t.Fatal("the cold admission offered its room no preload")
			}
			rendered := value.(*preloadedDocument).rendered
			if kept := rendered.rendering != nil; kept == row.misreads || rendered.unread != row.misreads {
				t.Fatalf("the admission kept a rendering: %t and found a block unread: %t, want %t and %t", kept, rendered.unread, !row.misreads, row.misreads)
			}
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			if kept := roomKeepsRendering(t, service, artifactID); kept == row.misreads {
				t.Fatalf("the load that took the admission's preload kept a rendering: %t, want %t", kept, !row.misreads)
			}
		})
	}
}

// Ten reads at once of a room version that keeps no rendering share one spelling: the first waits
// for the only place, which a write holds, and the nine others join it. The room then keeps that
// spelling: a later commit splices into it, and the read after spells nothing.
func TestTenReadsOfARoomVersionThatKeepsNoRenderingRunOneSpelling(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID, _ := readRuleService(t)
	service.places = newSpellPlaces(1, holdBound, time.Now)
	misreadInRoom(t, service, artifactID)
	if roomKeepsRendering(t, service, artifactID) {
		t.Fatal("the room kept a rendering of a block that does not read back at its first reading")
	}
	write, err := service.places.take(ctx, false)
	if err != nil {
		t.Fatalf("take the only place: %v", err)
	}
	spelled := service.renderPaths.readSpellings.Load()
	joins := service.renderPaths.residentReadJoins.Load()
	texts := make([]string, 10)
	errs := make([]error, 10)
	var reads sync.WaitGroup
	for index := range texts {
		reads.Go(func() { texts[index], errs[index] = service.Text(ctx, artifactID) })
	}
	testwait.Until(t, "nine reads to join the first's spelling", func() (uint64, bool) {
		joined := service.renderPaths.residentReadJoins.Load() - joins
		return joined, joined == 9
	})
	write.release()
	reads.Wait()
	for index, text := range texts {
		if errs[index] != nil || text != texts[0] {
			t.Fatalf("read %d answered %q, %v, want the first read's %q", index, text, errs[index], texts[0])
		}
	}
	if got := service.renderPaths.readSpellings.Load() - spelled; got != 1 {
		t.Fatalf("ten reads of one room version ran %d spellings, want 1", got)
	}
	requireReadsAsRoom(t, service, artifactID, texts[0])
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		tree.Children[0] = plainParagraph("Intro, edited.")
		return tree
	})
	waitForLandedAppends(t, service, artifactID)
	if !roomKeepsRendering(t, service, artifactID) {
		t.Fatal("the commit after the reads kept no rendering: the room did not keep the reads' spelling to splice into")
	}
	text, err := service.Text(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the room after the commit: %v", err)
	}
	if got := service.renderPaths.readSpellings.Load() - spelled; got != 1 {
		t.Fatalf("the read after the commit spelled again: %d spellings, want 1", got)
	}
	requireReadsAsRoom(t, service, artifactID, text)
}

// A read of a crafted room whose spelling runs past the hold bound (slowed by the test switch, the
// bound cut to a fraction of a second) answers the hold path's rendering within the hold path's
// bound, logs the hold in the line the alert reads with cause=hold-bound, counts it, and that
// rendering answers the next read of the version, which spells nothing.
//
//nolint:paralleltest // it slows every spelling of the process within a place (pmdoc.SlowSpellingsForTest).
func TestAReadPastTheHoldBoundServesTheHoldPathsRendering(t *testing.T) {
	ctx := context.Background()
	service, artifactID, logs := readRuleService(t)
	registry := metrics.New()
	service.RegisterSpellingEvents(registry)
	const hold = 300 * time.Millisecond
	service.places = newSpellPlaces(1, hold, time.Now)
	misreadInRoom(t, service, artifactID)
	restore := pmdoc.SlowSpellingsForTest(10 * hold)
	defer restore()
	spelled := service.renderPaths.readSpellings.Load()
	start := time.Now()
	text, err := service.Text(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the room: %v", err)
	}
	if took := time.Since(start); took > hold+holdPathBound {
		t.Fatalf("the read took %s, past the hold bound %s and the hold path's %s", took, hold, holdPathBound)
	}
	if _, err := pmdoc.ParseRendering(text); err != nil {
		t.Fatalf("the hold path's rendering %q does not read: %v", text, err)
	}
	lines := linesHolding(logs.String(), "dispatch: a write took the hold path at the hold bound")
	if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, "artifact="+artifactID) || !strings.Contains(lines, "path=read") || !strings.Contains(lines, "cause=hold-bound") {
		t.Fatalf("the read logged %q, want one hold-bound line of the read naming the document", lines)
	}
	if counted := string(registry.Text(SpellingEventsMetric)); !strings.Contains(counted, `event="hold-bound"} 1`) {
		t.Fatalf("the series counts %s, want one hold-bound event", counted)
	}
	again, err := service.Text(ctx, artifactID)
	if err != nil || again != text {
		t.Fatalf("the next read of the version answered %q, %v, want the hold path's %q", again, err, text)
	}
	if got := service.renderPaths.readSpellings.Load() - spelled; got != 1 {
		t.Fatalf("the next read of the version spelled again: %d spellings, want 1", got)
	}
}
