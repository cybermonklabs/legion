package docs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The tests here hold a write transaction's reads of its fork (forkTreeCounts) to what reading the
// fork would have answered: a read joined to the transaction - docTree, a version's capture - and
// a margin write take the write's own rendering in place of reading the fork
// (liveWrite.rendering). Every expected value comes from a read of its own, never from the code
// under test: a rendering the write holds is compared, wherever the service hands it on
// (checkRendering), with a fresh read and render of the fork, and what a write answers is compared
// with the document its store holds once it commits, decoded into a document of the test's own
// (persistedProofTree). Each operation also asserts the exact number of fork reads and renderings
// reused it made, so none passes by reading where it means to reuse, or by reusing where it means
// to read.

// forkReads is a reading of the service's forkTreeCounts.
type forkReads struct {
	read, renderingReused uint64
}

func readForkReads(service *Service) forkReads {
	counts := &service.forkTrees
	return forkReads{
		read:            counts.read.Load(),
		renderingReused: counts.renderingReused.Load(),
	}
}

func (r forkReads) minus(base forkReads) forkReads {
	return forkReads{
		read:            r.read - base.read,
		renderingReused: r.renderingReused - base.renderingReused,
	}
}

// renderingChecks is the service's checkRendering: at each call it compares the write's rendering
// with a fresh read and render of its fork (renderingProblem), and counts the calls at each site.
// The hook can run off the test's goroutine, so what it finds is collected and reported by take.
type renderingChecks struct {
	mu       sync.Mutex
	calls    map[string]int
	failures []string
}

func checkRenderings(service *Service) *renderingChecks {
	checks := &renderingChecks{calls: map[string]int{}}
	service.checkRendering = checks.check
	return checks
}

func (c *renderingChecks) check(at string, write *liveWrite) {
	problem := renderingProblem(write)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls[at]++
	if problem != "" {
		c.failures = append(c.failures, at+": "+problem)
	}
}

// take returns the calls and failures since the last take.
func (c *renderingChecks) take() (map[string]int, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	calls, failures := c.calls, c.failures
	c.calls, c.failures = map[string]int{}, nil
	return calls, failures
}

// requireNoRenderingFailures fails the test for every rendering the hook found not to be its
// fork's since the last take.
func (c *renderingChecks) requireNoRenderingFailures(t *testing.T) {
	t.Helper()
	_, failures := c.take()
	for _, failure := range failures {
		t.Errorf("a write's rendering is not its fork's at %s", failure)
	}
}

// renderingProblem is what is wrong with write's rendering of its fork, or "" when it describes
// the fork exactly - its tree, block ids included, and the tree's encoding, its markdown and its
// block offsets all as a fresh read and render of the fork make them - or it holds none.
func renderingProblem(write *liveWrite) string {
	if write.tree == nil {
		return ""
	}
	if write.fork == nil {
		return "the write holds a rendering but no fork"
	}
	fresh, err := treeOf(write.fork)
	if err != nil {
		return fmt.Sprintf("read the fork: %v", err)
	}
	if !write.tree.EqualWithBlockIDs(fresh) {
		return "the write's tree is not the fork's"
	}
	held, err := json.Marshal(write.tree)
	if err != nil {
		return fmt.Sprintf("encode the write's tree: %v", err)
	}
	read, err := json.Marshal(fresh)
	if err != nil {
		return fmt.Sprintf("encode the fork's tree: %v", err)
	}
	if !bytes.Equal(held, read) {
		return "the write's tree encodes otherwise than the fork's"
	}
	markdown, offsets, err := documentMarkdownWithOffsets(fresh)
	if err != nil {
		return fmt.Sprintf("render the fork: %v", err)
	}
	if write.markdown != markdown {
		return fmt.Sprintf("the write's markdown (%d bytes) is not the fork's (%d bytes)", len(write.markdown), len(markdown))
	}
	if !slices.EqualFunc(write.offsets, offsets, sameBlockOffset) {
		return fmt.Sprintf("the write's %d block offsets are not the fork's %d", len(write.offsets), len(offsets))
	}
	return ""
}

// sameBlockOffset compares two rendered block offsets whole: their id, type and span, and the
// typed attributes the render carried on them.
func sameBlockOffset(held, read pmdoc.BlockOffset) bool {
	return held.ID == read.ID && held.Type == read.Type && held.From == read.From &&
		held.To == read.To && slices.Equal(held.Attributes, read.Attributes)
}

// forkReadsSection is one section of forkReadsDocument: its number, which every sentence of it
// carries, and whether it holds a callout.
type forkReadsSection struct {
	number  int
	callout bool
}

// forkReadsSections are the sections the cases here quote, each case taking a section of its own
// so no two touch the same text: 0 the room's seeded browser edit; 3 to 10 the anchor placements
// (a list item, a table cell, a callout, and a quote across a paragraph and the list after it),
// warm and cold; 11 to 22 the refusals; 41 to 45 the warm flows and 51 and 52 the cold ones; and
// 61 to 73 the panicked writes (panicked_fork_test.go).
var forkReadsSections = []forkReadsSection{
	{number: 0},
	{number: 3}, {number: 4}, {number: 5, callout: true}, {number: 6}, {number: 8}, {number: 10, callout: true},
	{number: 11}, {number: 12}, {number: 21}, {number: 22},
	{number: 41}, {number: 42}, {number: 43}, {number: 44}, {number: 45}, {number: 51}, {number: 52},
	{number: 61}, {number: 62}, {number: 63}, {number: 71}, {number: 72}, {number: 73},
}

// forkReadsAreas are the rows of the document's one table, among them the cells a case anchors in.
var forkReadsAreas = []int{7, 9}

// forkReadsDocument is the few kilobytes the tests here write on: a heading, one table, and one
// section per case, each holding a paragraph, a bullet list, an ordered list, and a callout where
// a case anchors in one. It is renderReuseDocument's shape in the size each case needs, and not
// renderReuseDocument itself, which generates 400 KB: every operation here reads, renders and
// encodes the whole document, each rendering check renders and marshals it twice more, and each
// cold case loads it from the store again, so these tests cost their document's size many times
// over, and the cases are the same on four hundred kilobytes as on seven.
func forkReadsDocument() string {
	var b strings.Builder
	b.WriteString("# Equivalence specification\n\n")
	b.WriteString("| Area | Owner | State |\n| --- | --- | --- |\n")
	for _, area := range forkReadsAreas {
		fmt.Fprintf(&b, "| Area %d | Team %d | open |\n", area, area%4)
	}
	b.WriteString("\n")
	for _, section := range forkReadsSections {
		fmt.Fprintf(&b, "## Section %d\n\n", section.number)
		fmt.Fprintf(&b, "Paragraph %d opens the section with enough words to read like specification prose about the subject at hand.\n\n", section.number)
		fmt.Fprintf(&b, "- Bullet %d alpha names one requirement of the section.\n- Bullet %d beta names another requirement of the section.\n\n", section.number, section.number)
		fmt.Fprintf(&b, "1. Step %d one is taken first.\n2. Step %d two is taken next.\n\n", section.number, section.number)
		if section.callout {
			fmt.Fprintf(&b, ":::callout{#callout-%d kind=\"note\" title=\"\"}\nCallout %d holds a note the readers of the section need.\n:::\n\n", section.number, section.number)
		}
	}
	return b.String()
}

// forkReadsMode is a write that forks a room (warm), or the store with no room holding the
// document (cold). A cold case closes the room first, and its publish loads none: it arms the
// document's settlement, whose warm-up would load the room as a browser's open would, and this
// service's settlement waits an hour (newForkReadsRoom).
type forkReadsMode struct {
	name string
	cold bool
}

var forkReadsModes = []forkReadsMode{{name: "warm"}, {name: "cold", cold: true}}

func (m forkReadsMode) prepare(t *testing.T, service *Service, artifactID string) {
	t.Helper()
	if !m.cold {
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("load the document's room: %v", err)
		}
		return
	}
	closeDocumentRoom(t, service, artifactID)
	if service.srv.GetDoc(artifactID) != nil {
		t.Fatal("a room still holds the document")
	}
}

// requireForkedAs fails unless the transaction's write forked as m says.
func (m forkReadsMode) requireForkedAs(t *testing.T, ctx context.Context, artifactID string) *liveWrite {
	t.Helper()
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil {
		t.Fatal("the transaction holds no write")
	}
	if write.cold != m.cold && write.fork != nil {
		t.Fatalf("the write forked cold = %t, want %t", write.cold, m.cold)
	}
	return write
}

// committedAnchor is what the mark id of kind anchors to in tree: the text it covers and the
// lowest identified block holding all of it.
func committedAnchor(t *testing.T, tree *pmdoc.Node, kind MarkKind, id string) Anchored {
	t.Helper()
	r, quote, found := pmdoc.FindMark(tree, string(kind), id)
	if !found {
		t.Fatalf("the committed document holds no %s mark %q", kind, id)
	}
	blockID, err := pmdoc.BlockIDForRange(tree, r)
	if err != nil {
		t.Fatalf("the block holding mark %q: %v", id, err)
	}
	return Anchored{Quote: quote, BlockID: blockID}
}

// requireVersionIsTheCommittedDocument fails unless version number of artifactID records the
// rendering of the document its store holds now, read and rendered afresh.
func requireVersionIsTheCommittedDocument(t *testing.T, service *Service, artifactID string, number int) string {
	t.Helper()
	fresh, err := documentMarkdown(persistedProofTree(t, service.store, artifactID))
	if err != nil {
		t.Fatalf("render the committed document: %v", err)
	}
	if stored := versionMarkdown(t, service.store, artifactID, number); stored != fresh {
		t.Errorf("version %d records %d bytes of markdown, not the committed document's %d bytes", number, len(stored), len(fresh))
	}
	return fresh
}

func requireForkReads(t *testing.T, what string, got, want forkReads) {
	t.Helper()
	if got != want {
		t.Errorf("%s: fork reads %+v, want %+v", what, got, want)
	}
}

// forkStep is one operation of a transaction, the fork reads it makes and the sites it hands the
// write's rendering to checkRendering at.
type forkStep struct {
	name  string
	run   func(ctx context.Context) error
	reads forkReads
	sites map[string]int
}

// runForkSteps runs steps as one committed transaction in mode, asserting each step's fork reads
// and checkRendering sites, then that the commit checked the rendering once, as it hands the fork
// to the room's shadow, and that no check found a rendering its fork disagrees with.
func runForkSteps(t *testing.T, service *Service, artifactID string, checks *renderingChecks, mode forkReadsMode, steps ...forkStep) {
	t.Helper()
	mode.prepare(t, service, artifactID)
	checks.take()
	var failures []string
	if err := joinedWrite(service, func(ctx context.Context) error {
		for _, step := range steps {
			base := readForkReads(service)
			if err := step.run(ctx); err != nil {
				return fmt.Errorf("%s: %w", step.name, err)
			}
			requireForkReads(t, step.name, readForkReads(service).minus(base), step.reads)
			calls, found := checks.take()
			failures = append(failures, found...)
			if !maps.Equal(calls, step.sites) {
				t.Errorf("%s: the rendering was checked at %v, want %v", step.name, calls, step.sites)
			}
			if joinedLiveWrite(ctx, artifactID) != nil {
				mode.requireForkedAs(t, ctx, artifactID)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("commit the transaction: %v", err)
	}
	calls, found := checks.take()
	failures = append(failures, found...)
	if want := map[string]int{"commit": 1}; !maps.Equal(calls, want) {
		t.Errorf("the commit checked the rendering at %v, want %v", calls, want)
	}
	for _, failure := range failures {
		t.Errorf("a write's rendering is not its fork's at %s", failure)
	}
}

// shadowHolds fails unless artifactID's room holds a shadow whose rendering holds text.
func shadowHolds(service *Service, artifactID, text string) error {
	shadow := residentShadow(service, artifactID)
	if shadow == nil {
		return errors.New("the room holds no shadow")
	}
	shadow.mu.Lock()
	defer shadow.mu.Unlock()
	if shadow.markdown == nil || !strings.Contains(*shadow.markdown, text) {
		return fmt.Errorf("the room's shadow does not hold %q", text)
	}
	return nil
}
