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
	"time"

	"github.com/reearth/ygo/crdt"
	ygws "github.com/reearth/ygo/provider/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
// with a fresh read and render of the state its operations left (renderingProblem), and counts
// the calls at each site. The hook can run off the test's goroutine, so what it finds is
// collected and reported by take.
type renderingChecks struct {
	service  *Service
	mu       sync.Mutex
	calls    map[string]int
	failures []string
}

func checkRenderings(service *Service) *renderingChecks {
	checks := &renderingChecks{service: service, calls: map[string]int{}}
	service.checkRendering = checks.check
	return checks
}

func (c *renderingChecks) check(at string, write *liveWrite) {
	problem := renderingProblem(c.service, write)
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

// renderingProblem is what is wrong with write's rendering of the state its operations left, or
// "" when it describes that state exactly - its tree, block ids included, and the tree's
// encoding, its markdown and its block offsets all as a fresh read and render of it make them -
// or it holds none. The write holds no document of its own (writeDocument), so the fresh read
// is a whole read inside a speculation on the document its operations ran on, with the write's
// own updates as priors, which is the state they left.
func renderingProblem(service *Service, write *liveWrite) string {
	if write.tree == nil {
		return ""
	}
	fresh, err := writeStateTreeForCheck(service, write)
	if err != nil {
		return fmt.Sprintf("read the write's state: %v", err)
	}
	if fresh == nil {
		// The room has committed since the write's read point, so the write's state - the read
		// point plus its own updates - is in no document to read. The later-operation step
		// builds it from the write's stored state. Until then there is
		// nothing here to compare the rendering with.
		return ""
	}
	if problem := writeTreeProblem(write.tree, fresh); problem != "" {
		return problem
	}
	markdown, offsets, err := documentMarkdownWithOffsets(fresh)
	if err != nil {
		return fmt.Sprintf("render the write's state: %v", err)
	}
	if write.markdown != markdown {
		return fmt.Sprintf("the write's markdown (%d bytes) is not its state's (%d bytes)", len(write.markdown), len(markdown))
	}
	if !slices.EqualFunc(write.offsets, offsets, sameBlockOffset) {
		return fmt.Sprintf("the write's %d block offsets are not its state's %d", len(write.offsets), len(offsets))
	}
	return ""
}

// writeTreeProblem is what is wrong with held, the tree the write holds of the state its
// operations left, against fresh, a whole read of that state, or "" where it describes it.
//
// An agent edit's batch leaves a sparse tree: the blocks it wrote and the blocks it read are
// nodes of its own, and every other top-level block is a stand-in holding none of its block's
// content. Such a tree is compared block by block - a written
// or filled block against the fresh read's block at the same index, whole and by its encoding,
// and a stand-in by the index it stands for and the ProseMirror positions it takes against the
// fresh block standing there. A tree holding no stand-in is compared whole, as it always was.
func writeTreeProblem(held, fresh *pmdoc.Node) string {
	if !holdsUnreadBlock(held) {
		if !held.EqualWithBlockIDs(fresh) {
			return "the write's tree is not its state's"
		}
		return encodingProblem(held, fresh)
	}
	if fresh == nil || len(held.Children) != len(fresh.Children) {
		return "the write's tree holds another number of blocks than its state's"
	}
	for index, child := range held.Children {
		block := fresh.Children[index]
		if !child.Unfilled() {
			if !child.EqualWithBlockIDs(block) {
				return fmt.Sprintf("the write's block %d is not its state's", index)
			}
			if problem := encodingProblem(child, block); problem != "" {
				return problem
			}
			continue
		}
		stands, ok := child.LiveIndex()
		if !ok || stands != index {
			return fmt.Sprintf("the write's block %d stands for block %d of its state", index, stands)
		}
		if topLevelSize(child) != topLevelSize(block) {
			return fmt.Sprintf("the write's stand-in for block %d takes %d positions and its state's block takes %d",
				index, topLevelSize(child), topLevelSize(block))
		}
	}
	return ""
}

// encodingProblem is what is wrong with the encoding of held against fresh, or "".
func encodingProblem(held, fresh *pmdoc.Node) string {
	first, err := json.Marshal(held)
	if err != nil {
		return fmt.Sprintf("encode the write's tree: %v", err)
	}
	second, err := json.Marshal(fresh)
	if err != nil {
		return fmt.Sprintf("encode the state's tree: %v", err)
	}
	if !bytes.Equal(first, second) {
		return "the write's tree encodes otherwise than its state's"
	}
	return ""
}

// topLevelSize is the ProseMirror positions block takes as a document's own child, which is what
// a stand-in stands for.
func topLevelSize(block *pmdoc.Node) int {
	return pmdoc.Size(&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{block}})
}

// writeStateTreeForCheck is the whole tree of the state write's operations left, read for the
// hook alone: a speculation on the document they ran on with the write's own updates as priors
// (speculateOperation), which counts nothing, so the counts the cases assert stay the write's
// own (forkTreeCounts). It answers no tree where the room has committed since the read point,
// which leaves the write's state in no document (renderingProblem says what follows): one seen
// before the speculation (releasedSinceReadPoint), and one that lands between that check and the
// speculation's lock (errMovedPastReadPoint).
func writeStateTreeForCheck(service *Service, write *liveWrite) (*pmdoc.Node, error) {
	doc, err := service.speculationDocument(write)
	if err != nil {
		return nil, err
	}
	if service.releasedSinceReadPoint(write, doc) != nil {
		return nil, nil
	}
	var tree *pmdoc.Node
	if _, _, err := service.speculateOperation(write, doc, func(txn *crdt.Transaction) error {
		var readErr error
		tree, readErr = treeOfTransaction(txn, txn.GetXmlFragment(fragmentName))
		return readErr
	}); err != nil {
		if errors.Is(err, errMovedPastReadPoint) {
			return nil, nil
		}
		return nil, err
	}
	return tree, nil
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

// newForkReadsRoom is a service whose settlement waits an hour, holding forkReadsDocument in a
// room one browser edit has written to, durable. Its test hooks are on, so a case can hold a
// write at a pause point (ArmLiveWritePause); a hook nothing arms changes nothing.
func newForkReadsRoom(t *testing.T) (*Service, string) {
	t.Helper()
	service, artifactID := newTestService(t)
	service.hooks = newTestHooks()
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, forkReadsDocument())
	editAsConnectedPeer(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "carol"}, replaceRun("Paragraph 0 opens", "Paragraph 0 first opens"))
	waitForLandedAppends(t, service, artifactID)
	return service, artifactID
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
	if write.cold != m.cold && write.opened {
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

// A MarkQuote reads the fork twice - before its write, and once after it, the tree the write is
// weighed and versioned with and its anchor is read off - and a version later in its transaction
// reads it no more. What it answers is what the committed document's mark anchors to: in a list
// item, a table cell or a callout, the nested block holding the quote; across top-level siblings,
// no block. A refusal leaves no rendering its fork disagrees with, and a version after it takes the
// rendering only where the write kept it: a mark the growth weigh refuses drops the fork with its
// rendering, a mark already written is no change and keeps both, and a document outside the
// schema answers its own refusal, which a read of it answers too.
func TestForkReadsAMarkQuoteAnswersItsAnchorAndAVersionAfterItReusesItsRendering(t *testing.T) {
	t.Parallel()
	service, artifactID := newForkReadsRoom(t)
	checks := checkRenderings(service)
	topLevel := map[string]bool{}
	for _, block := range persistedProofTree(t, service.store, artifactID).Children {
		if id := block.ID(); id != "" {
			topLevel[id] = true
		}
	}
	anchors := map[string][]struct {
		name, quote string
		nested      bool
	}{
		"warm": {
			{"a list item", "Bullet 3 alpha names one requirement", true},
			{"a table cell", "Area 7", true},
			{"a callout", "Callout 5 holds a note", true},
			{"top-level siblings", "subject at hand. Bullet 4 alpha", false},
		},
		"cold": {
			{"a list item", "Bullet 6 alpha names one requirement", true},
			{"a table cell", "Area 9", true},
			{"a callout", "Callout 10 holds a note", true},
			{"top-level siblings", "subject at hand. Bullet 8 alpha", false},
		},
	}
	for _, mode := range forkReadsModes {
		for index, anchor := range anchors[mode.name] {
			t.Run(mode.name+"/"+anchor.name, func(t *testing.T) {
				mode.prepare(t, service, artifactID)
				id := fmt.Sprintf("c-%s-%d", mode.name, index)
				var anchored Anchored
				var version int
				if err := joinedWrite(service, func(ctx context.Context) error {
					base := readForkReads(service)
					var err error
					if anchored, err = service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkComment, ID: id, By: reuseAlice}, anchor.quote, nil); err != nil {
						return err
					}
					requireForkReads(t, "MarkQuote", readForkReads(service).minus(base), forkReads{read: 1})
					if problem := renderingProblem(service, mode.requireForkedAs(t, ctx, artifactID)); problem != "" {
						t.Errorf("after MarkQuote: %s", problem)
					}
					base = readForkReads(service)
					snapshot, err := service.SnapshotVersion(ctx, artifactID, reuseAlice)
					if err != nil {
						return err
					}
					version = snapshot.Version.Number
					requireForkReads(t, "SnapshotVersion after MarkQuote", readForkReads(service).minus(base), forkReads{renderingReused: 1})
					return nil
				}); err != nil {
					t.Fatalf("mark %q: %v", anchor.quote, err)
				}
				checks.requireNoRenderingFailures(t)
				committed := persistedProofTree(t, service.store, artifactID)
				if want := committedAnchor(t, committed, MarkComment, id); anchored != want {
					t.Errorf("MarkQuote answered %+v, the committed mark anchors to %+v", anchored, want)
				}
				if anchored.Quote != anchor.quote {
					t.Errorf("MarkQuote answered the quote %q, want %q", anchored.Quote, anchor.quote)
				}
				switch {
				case anchor.nested && (anchored.BlockID == "" || topLevel[anchored.BlockID]):
					t.Errorf("a quote inside %s anchors to block %q, want the nested block holding it", anchor.name, anchored.BlockID)
				case !anchor.nested && anchored.BlockID != "":
					t.Errorf("a quote across top-level siblings anchors to block %q, want none", anchored.BlockID)
				}
				requireVersionIsTheCommittedDocument(t, service, artifactID, version)
			})
		}
	}

	// Each refusal is the transaction's second MarkQuote, after one that wrote its mark and left
	// the write a rendering, and a version follows it in the same transaction, which commits.
	heavy := model.Actor{Kind: "session", ID: "s" + strings.Repeat("a", maxAnchorBytes)}
	for _, mode := range forkReadsModes {
		for index, refusal := range []struct {
			name string
			mark MarkSpec
			// same marks the first quote again rather than the refusal's own.
			same bool
			// refused judges the refusal's error.
			refused func(t *testing.T, err error)
			reads   forkReads
			// droppedRendering is a refused write whose rendering went with its change: by the
			// abandon rule, that is a write whose read
			// point held pending work the abandon's replay retries, so nothing vouches for a
			// rendering of the state it rebuilds. These read points hold none, so every row
			// here keeps its rendering and the version takes it.
			droppedRendering bool
		}{
			{
				name: "a mark the growth weigh refuses",
				mark: MarkSpec{Kind: MarkComment, ID: "c-heavy", By: heavy},
				refused: func(t *testing.T, err error) {
					if !errors.Is(err, ErrDocumentTooLarge) {
						t.Errorf("got %v, want the growth refusal (ErrDocumentTooLarge)", err)
					}
				},
				reads: forkReads{read: 1},
			},
			{
				name: "a mark already written",
				same: true,
				refused: func(t *testing.T, err error) {
					if !errors.Is(err, ygws.ErrNoChanges) {
						t.Errorf("got %v, want websocket.ErrNoChanges", err)
					}
				},
				reads: forkReads{read: 1},
			},
		} {
			t.Run(mode.name+"/"+refusal.name, func(t *testing.T) {
				mode.prepare(t, service, artifactID)
				first := MarkSpec{Kind: MarkComment, ID: fmt.Sprintf("c-%s-first-%d", mode.name, index), By: reuseAlice}
				// Steps 11 and 12 for the warm write, 21 and 22 for the cold one: each quote unique.
				section := 11 + index
				if mode.cold {
					section += 10
				}
				firstQuote := fmt.Sprintf("Step %d one is taken first", section)
				quote, mark := fmt.Sprintf("Step %d two is taken next", section), refusal.mark
				if refusal.same {
					quote, mark = firstQuote, first
				}
				var version int
				if err := joinedWrite(service, func(ctx context.Context) error {
					if _, err := service.MarkQuote(ctx, artifactID, first, firstQuote, nil); err != nil {
						return fmt.Errorf("the first mark: %w", err)
					}
					write := mode.requireForkedAs(t, ctx, artifactID)
					if write.tree == nil {
						t.Fatal("the first mark left the write no rendering")
					}
					base := readForkReads(service)
					anchored, err := service.MarkQuote(ctx, artifactID, mark, quote, nil)
					if err == nil {
						t.Fatalf("the refused mark was taken: %+v", anchored)
					}
					refusal.refused(t, err)
					if anchored != (Anchored{}) {
						t.Errorf("a refused MarkQuote answered %+v, want nothing", anchored)
					}
					requireForkReads(t, "the refused MarkQuote", readForkReads(service).minus(base), refusal.reads)
					if problem := renderingProblem(service, write); problem != "" {
						t.Errorf("after the refusal: %s", problem)
					}
					if refusal.droppedRendering != (write.tree == nil) {
						t.Errorf("after the refusal the write holds a rendering = %t, want %t", write.tree != nil, !refusal.droppedRendering)
					}
					base = readForkReads(service)
					snapshot, err := service.SnapshotVersion(ctx, artifactID, reuseAlice)
					if err != nil {
						return err
					}
					version = snapshot.Version.Number
					want := forkReads{renderingReused: 1}
					if refusal.droppedRendering {
						want = forkReads{read: 1}
					}
					requireForkReads(t, "SnapshotVersion after the refusal", readForkReads(service).minus(base), want)
					return nil
				}); err != nil {
					t.Fatalf("commit the transaction: %v", err)
				}
				checks.requireNoRenderingFailures(t)
				committed := persistedProofTree(t, service.store, artifactID)
				committedAnchor(t, committed, MarkComment, first.ID)
				if _, _, found := pmdoc.FindMark(committed, string(MarkComment), "c-heavy"); found {
					t.Error("the committed document holds the refused mark")
				}
				requireVersionIsTheCommittedDocument(t, service, artifactID, version)
			})
		}
	}

	// A document outside the schema - one the reader refuses, or only the renderer - answers the
	// refusal of the tree the write started from, the one a read of the document answers.
	readerRefused := func(t *testing.T) (string, string) {
		id := createDocument(t, service.store, "")
		seedServiceText(t, service, id, "Readable text.\n")
		writeSchemaInvalidElement(t, service, id)
		return id, "Readable"
	}
	rendererRefused := func(t *testing.T) (string, string) {
		id := createDocument(t, service.store, "")
		if err := AppendRenderOnlySchemaViolationForTest(context.Background(), service.store, id); err != nil {
			t.Fatal(err)
		}
		return id, "Unreadable"
	}
	mark := MarkSpec{Kind: MarkComment, ID: "c-outside", By: reuseAlice}
	for _, mode := range forkReadsModes {
		for _, outside := range []struct {
			name     string
			document func(t *testing.T) (string, string)
			reads    forkReads
			// abandoned is a refused write that changed the fork, which is dropped.
			abandoned bool
		}{
			{"the reader refuses it", readerRefused, forkReads{read: 1}, false},
			{"only the renderer refuses it", rendererRefused, forkReads{read: 1}, true},
		} {
			t.Run(mode.name+"/outside the schema/"+outside.name, func(t *testing.T) {
				document, quote := outside.document(t)
				mode.prepare(t, service, document)
				_, readErr := service.Text(context.Background(), document)
				var readRefusal *OutsideSchemaError
				if !errors.As(readErr, &readRefusal) {
					t.Fatalf("a read of the document answered %v, want an OutsideSchemaError", readErr)
				}
				err := joinedWrite(service, func(ctx context.Context) error {
					base := readForkReads(service)
					_, err := service.MarkQuote(ctx, document, mark, quote, nil)
					requireForkReads(t, "MarkQuote", readForkReads(service).minus(base), outside.reads)
					write := mode.requireForkedAs(t, ctx, document)
					if problem := renderingProblem(service, write); problem != "" {
						t.Errorf("after the refusal: %s", problem)
					}
					if write.tree != nil {
						t.Error("after the refusal the write holds a rendering, want none")
					}
					return err
				})
				var refusal *OutsideSchemaError
				if !errors.As(err, &refusal) || !errors.Is(err, ErrDocOutsideSchema) || err.Error() != readErr.Error() {
					t.Errorf("got %v, want the document's own refusal, as a read answers it: %v", err, readErr)
				}
				checks.requireNoRenderingFailures(t)
			})
		}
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

// Every rendering a write hands on - to a margin write (applyMargin), to a read joined to its
// transaction (docTree), to a version (capture), at each fork read, and at its commit, which
// hands the fork to the room's shadow - is a fresh read and render of its fork, in each
// transaction the API runs: an anchored comment, a suggestion, an edit and its version, an
// accept, and a transaction a browser commits under, whose fork stands where its one read left
// it, so every rendering after that commit is still reused, whether the room stores the browser's
// commit before the write's publish or after it. Each version records the state its own
// transaction wrote.
func TestForkReadsEveryReuseOfAWritesRenderingDescribesItsFork(t *testing.T) {
	t.Parallel()
	service, artifactID := newForkReadsRoom(t)
	checks := checkRenderings(service)
	markQuote := func(kind MarkKind, id, quote string) forkStep {
		return forkStep{
			name: "MarkQuote " + quote,
			run: func(ctx context.Context) error {
				_, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: kind, ID: id, By: reuseAlice}, quote, nil)
				return err
			},
			reads: forkReads{read: 1},
			sites: map[string]int{"fork": 1},
		}
	}
	// version is SnapshotVersion, or NamedVersion when named, which records its number in number;
	// reused is whether it takes the write's rendering.
	version := func(number *int, named, reused bool) forkStep {
		step := forkStep{name: "SnapshotVersion", reads: forkReads{read: 1}, sites: map[string]int{"fork": 1}}
		if named {
			step.name = "NamedVersion"
		}
		if reused {
			step.reads, step.sites = forkReads{renderingReused: 1}, map[string]int{"fork": 1, "capture": 1}
		}
		step.run = func(ctx context.Context) error {
			var result VersionResult
			var err error
			if named {
				result, err = service.NamedVersion(ctx, artifactID, "Accepted the suggestion", reuseAlice)
			} else {
				result, err = service.SnapshotVersion(ctx, artifactID, reuseAlice)
			}
			*number = result.Version.Number
			return err
		}
		return step
	}
	// suggestionKind is SuggestionKind, which must answer replace; joined is whether the
	// transaction has a write by then, and reused whether it takes that write's rendering.
	suggestionKind := func(id string, joined, reused bool) forkStep {
		step := forkStep{name: "SuggestionKind", sites: map[string]int{}}
		switch {
		case reused:
			step.reads, step.sites = forkReads{renderingReused: 1}, map[string]int{"fork": 1, "docTree": 1}
		case joined:
			step.reads, step.sites = forkReads{read: 1}, map[string]int{"fork": 1}
		}
		step.run = func(ctx context.Context) error {
			kind, err := service.SuggestionKind(ctx, artifactID, id)
			if err == nil && kind != "replace" {
				return fmt.Errorf("the suggestion's kind is %q, want replace", kind)
			}
			return err
		}
		return step
	}
	// projectMark is ProjectMark after a write in the same transaction, whose rendering its margin
	// write takes in place of reading the fork (applyMargin).
	projectMark := func(id string, record MarkRecord) forkStep {
		return forkStep{
			name:  "ProjectMark",
			run:   func(ctx context.Context) error { return service.ProjectMark(ctx, artifactID, id, record, reuseAlice) },
			reads: forkReads{renderingReused: 1},
			sites: map[string]int{"fork": 1, "margin": 1},
		}
	}
	comment := MarkRecord{Kind: "comment", By: "user:alice", CreatedAt: "2026-10-28T00:00:00Z", Text: "note", Replies: []MarkReply{}}
	suggestion := func(content, status string) MarkRecord {
		return MarkRecord{Kind: "replace", By: "user:alice", CreatedAt: "2026-10-28T00:00:00Z", Replies: []MarkReply{}, Content: content, Status: status}
	}

	for _, mode := range forkReadsModes {
		// Steps 41 and 42 for the warm transactions, 51 and 52 for the cold ones.
		section := 41
		if mode.cold {
			section = 51
		}
		t.Run(mode.name+"/an anchored comment", func(t *testing.T) {
			var number int
			id := "c-flow-" + mode.name
			runForkSteps(t, service, artifactID, checks, mode,
				markQuote(MarkComment, id, fmt.Sprintf("Step %d one is taken first", section)),
				version(&number, false, true),
				projectMark(id, comment),
			)
			requireVersionIsTheCommittedDocument(t, service, artifactID, number)
		})
		t.Run(mode.name+"/a suggestion", func(t *testing.T) {
			var number int
			id := "s-flow-" + mode.name
			runForkSteps(t, service, artifactID, checks, mode,
				markQuote(MarkSuggestion, id, fmt.Sprintf("Step %d two is taken next", section)),
				version(&number, false, true),
				suggestionKind(id, true, true),
				projectMark(id, suggestion("taken later", "pending")),
			)
			requireVersionIsTheCommittedDocument(t, service, artifactID, number)
		})
		t.Run(mode.name+"/an edit and its version", func(t *testing.T) {
			var number int
			find := fmt.Sprintf("Step %d one is taken first", section+1)
			runForkSteps(t, service, artifactID, checks, mode,
				forkStep{
					name:  "ApplyOps",
					run:   applyOps(service, artifactID, reuseAgent, model.EditOp{Op: "replace", Find: find, With: find + " and again"}),
					reads: forkReads{read: 1},
					sites: map[string]int{"fork": 1},
				},
				version(&number, false, true),
			)
			if fresh := requireVersionIsTheCommittedDocument(t, service, artifactID, number); !strings.Contains(fresh, find+" and again") {
				t.Error("the committed document does not hold the edit")
			}
		})
	}

	// An accept loads the room for the projection kind it reads first, so it runs warm whatever
	// held the document before.
	t.Run("warm/an accept", func(t *testing.T) {
		const id = "s-accept"
		quote := "Step 43 two is taken next"
		if err := joinedWrite(service, func(ctx context.Context) error {
			if _, err := service.MarkQuote(ctx, artifactID, MarkSpec{Kind: MarkSuggestion, ID: id, By: reuseBob}, quote, nil); err != nil {
				return err
			}
			return service.ProjectMark(ctx, artifactID, id, suggestion("Step 43 two is taken last", "pending"), reuseBob)
		}); err != nil {
			t.Fatalf("suggest: %v", err)
		}
		checks.requireNoRenderingFailures(t)
		var number int
		runForkSteps(t, service, artifactID, checks, forkReadsModes[0],
			suggestionKind(id, false, false),
			forkStep{
				name: "AcceptSuggestion",
				run: func(ctx context.Context) error {
					return service.AcceptSuggestion(ctx, artifactID, id, "Step 43 two is taken last", reuseAlice)
				},
				reads: forkReads{read: 1},
				sites: map[string]int{"fork": 1},
			},
			projectMark(id, suggestion("Step 43 two is taken last", "accepted")),
			version(&number, true, true),
		)
		if fresh := requireVersionIsTheCommittedDocument(t, service, artifactID, number); !strings.Contains(fresh, "Step 43 two is taken last") || strings.Contains(fresh, quote) {
			t.Error("the committed document does not hold the accepted replacement")
		}
	})

	// A browser's commit between two operations never reaches the fork: the transaction read the
	// room once, and its fork stands at that read, so the rendering the first operation left still
	// describes it and the reads after the commit take it. The version is the write's own state,
	// which the browser's edit is not in - it is stored after the write and versioned by the
	// settlement that follows - while the committed document holds both. section is the section
	// the row quotes and edits, id its suggestion's.
	browserCommitBetweenOperations := func(t *testing.T, section int, id string) {
		t.Helper()
		edited, editedTo := fmt.Sprintf("Paragraph %d opens", section), fmt.Sprintf("Paragraph %d then opens", section)
		var number int
		runForkSteps(t, service, artifactID, checks, forkReadsModes[0],
			markQuote(MarkSuggestion, id, fmt.Sprintf("Step %d one is taken first", section)),
			forkStep{
				name: "a browser's edit",
				run: func(context.Context) error {
					editAsConnectedPeer(t, service, artifactID, 2, reuseBob, replaceRun(edited, editedTo))
					return nil
				},
				sites: map[string]int{},
			},
			suggestionKind(id, true, true),
			version(&number, false, true),
		)
		waitForLandedAppends(t, service, artifactID)
		fresh, err := documentMarkdown(persistedProofTree(t, service.store, artifactID))
		if err != nil {
			t.Fatalf("render the committed document: %v", err)
		}
		if !strings.Contains(fresh, editedTo) {
			t.Error("the committed document does not hold the browser's edit")
		}
		// The write's own state is the committed document with the browser's edit taken back out.
		want := strings.Replace(fresh, editedTo, edited, 1)
		if stored := versionMarkdown(t, service.store, artifactID, number); stored != want {
			t.Errorf("version %d records %d bytes of markdown, not the %d bytes the write's own state renders to", number, len(stored), len(want))
		}
	}
	t.Run("warm/a browser commit between operations", func(t *testing.T) {
		browserCommitBetweenOperations(t, 44, "s-moved")
	})
	// The room stores the browser's commit only once the write's commit drops the document's
	// advisory lock, which the transaction holds from its read to its end, and it measures that
	// commit on the room's shadow, whose document is the write's fork (roomShadow.measure): from
	// the write's commit on, the fork can come to hold more than the write. Here the publish is
	// held after the commit (PauseAfterCommit) until the room has stored the browser's commit and
	// the fork holds its text, the order envoy-go-race-docs job 138988277423 met by chance; the
	// write's rendering, checked as the commit hands the fork on, still describes the write's own
	// state, as its version does.
	t.Run("warm/a browser commit the room stores before the publish", func(t *testing.T) {
		const section = 45
		if err := service.ArmLiveWritePause(artifactID, PauseAfterCommit); err != nil {
			t.Fatalf("arm the pause after the commit: %v", err)
		}
		stored := make(chan error, 1)
		go func(wait time.Duration) {
			stored <- storeBeforePublish(service, artifactID, fmt.Sprintf("Paragraph %d then opens", section), wait)
		}(roomWait(t))
		browserCommitBetweenOperations(t, section, "s-stored")
		if err := <-stored; err != nil {
			t.Fatalf("the room did not store the browser's update before the write's publish, so nothing here is tested: %v", err)
		}
	})
}

// storeBeforePublish holds the write of artifactID that parks after its commit
// (PauseAfterCommit) until the room has stored every update it took - the browser's commit the
// transaction's advisory lock held back - and lets it go on. It fails unless the write parked,
// the room's appends landed meanwhile, and the room's shadow, the write's fork, holds text by then
// (roomShadow.measure): the order the caller exists to make.
func storeBeforePublish(service *Service, artifactID, text string, wait time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	err := service.AwaitLiveWriteParked(ctx, artifactID, PauseAfterCommit)
	if err == nil {
		err = service.waitForPendingUpdates(ctx, artifactID)
	}
	if err == nil {
		err = service.waitForDurableAppends(ctx, artifactID)
	}
	if err == nil {
		err = shadowHolds(service, artifactID, text)
	}
	if _, releaseErr := service.ReleaseLiveWritePause(artifactID, PauseAfterCommit); err == nil {
		err = releaseErr
	}
	return err
}

// shadowHolds fails unless artifactID's room holds a shadow standing over the write's window,
// which is what the browser's commit stored here is measured on (roomShadow.measure). The
// shadow keeps no document of its own: each measure rebuilds the state the write left from the
// document's committed rows and drops it again (roomShadow.rebuilt), so what the caller can
// read here is that the shadow stands and has not been released. text names the browser's
// commit the caller waited for, which those rows now hold.
func shadowHolds(service *Service, artifactID, text string) error {
	shadow := residentShadow(service, artifactID)
	if shadow == nil {
		return errors.New("the room holds no shadow")
	}
	shadow.mu.Lock()
	defer shadow.mu.Unlock()
	if shadow.released {
		return fmt.Errorf("the room's shadow was released before the commit holding %q was measured", text)
	}
	return nil
}
