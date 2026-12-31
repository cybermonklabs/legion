//go:build testhooks

package docs

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const editedOnce = "Intro.\n\nBody text.\n\n| h |\n| --- |\n| row-cell |\n\n- kept\n- too\n\nBeside.\n"

var editsParsedOnce = []struct {
	name   string
	ops    []model.EditOp
	moved  string
	blocks []string
	parses int64
	stored string
}{
	{
		name:   "an added row",
		ops:    []model.EditOp{{Op: "insert", After: "row-cell", Markdown: "| s |"}},
		blocks: []string{"row-cell"},
		parses: 1,
		stored: "Intro.\n\nBody text.\n\n| h |\n| --- |\n| row-cell |\n| s |\n\n- kept\n- too\n\nBeside.\n",
	},
	{
		name:   "an added paragraph",
		ops:    []model.EditOp{{Op: "insert", After: "Intro.", Markdown: "Added."}},
		blocks: []string{"Intro."},
		parses: 1,
		stored: "Intro.\n\nAdded.\n\nBody text.\n\n| h |\n| --- |\n| row-cell |\n\n- kept\n- too\n\nBeside.\n",
	},
	{
		name:   "a paragraph replaced by two",
		ops:    []model.EditOp{{Op: "replace", Find: "Body text.", With: "One.\n\nTwo."}},
		blocks: []string{"Body text."},
		parses: 1,
		stored: "Intro.\n\nOne.\n\nTwo.\n\n| h |\n| --- |\n| row-cell |\n\n- kept\n- too\n\nBeside.\n",
	},
	{
		name:   "a paragraph replaced by a list whose spacing agrees",
		ops:    []model.EditOp{{Op: "replace", Find: "Body text.", With: "- one\n- two"}},
		blocks: []string{"Body text."},
		parses: 1,
		stored: "Intro.\n\n- one\n- two\n\n| h |\n| --- |\n| row-cell |\n\n- kept\n- too\n\nBeside.\n",
	},
	{
		name:   "a paragraph beside a list replaced by a list",
		ops:    []model.EditOp{{Op: "replace", Find: "Beside.", With: "- one\n- two"}},
		blocks: []string{"Beside."},
		parses: 1,
		stored: "Intro.\n\nBody text.\n\n| h |\n| --- |\n| row-cell |\n\n- kept\n- too\n\n* one\n* two\n",
	},
	{
		name:   "an item's paragraph replaced by blocks that spread the item, whose spacing the server settles",
		ops:    []model.EditOp{{Op: "replace", Find: "kept", With: "One.\n\nTwo.\n\n- three"}},
		blocks: []string{"kept"},
		parses: 2,
		stored: "Intro.\n\nBody text.\n\n| h |\n| --- |\n| row-cell |\n\n- One.\n\n  Two.\n\n  - three\n- too\n\nBeside.\n",
	},
	{
		name:   "an item moved before the one above it",
		ops:    []model.EditOp{{Op: "move", Before: "kept"}},
		moved:  "too",
		blocks: []string{"kept", "too"},
		parses: 1,
		stored: "Intro.\n\nBody text.\n\n| h |\n| --- |\n| row-cell |\n\n- too\n- kept\n\nBeside.\n",
	},
	{
		name:   "an added paragraph, then a changed word",
		ops:    []model.EditOp{{Op: "insert", After: "Intro.", Markdown: "Added."}, {Op: "replace", Find: "Body", With: "Changed"}},
		blocks: []string{"Intro.", "Body text."},
		parses: 2,
		stored: "Intro.\n\nAdded.\n\nChanged text.\n\n| h |\n| --- |\n| row-cell |\n\n- kept\n- too\n\nBeside.\n",
	},
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestAnEditParsesTheSameMarkdownOnce(t *testing.T) {
	for _, test := range editsParsedOnce {
		for _, guarded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, guarded=%v", test.name, guarded), func(t *testing.T) {
				service, artifactID := newTestService(t)
				service.settle = time.Hour
				seedServiceText(t, service, artifactID, editedOnce)
				settleCurrentGeneration(t, service, artifactID)
				ops := slices.Clone(test.ops)
				if test.moved != "" {
					ops[0].Block = blockIDOfText(t, liveTree(t, service, artifactID), test.moved)
				}
				var guard *model.EditPrecondition
				if guarded {
					guard = &model.EditPrecondition{}
					tree := liveTree(t, service, artifactID)
					named := make([]string, 0, len(test.blocks))
					for _, text := range test.blocks {
						named = append(named, blockIDOfText(t, tree, text))
					}
					pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
						if slices.Contains(named, node.ID()) {
							token, err := nodeToken(node)
							if err != nil {
								t.Fatal(err)
							}
							guard.Blocks = append(guard.Blocks, model.EditBlockPrecondition{ID: node.ID(), Token: token})
						}
						return true
					})
					if len(guard.Blocks) != len(named) {
						t.Fatalf("the guard covers %d blocks, want %d", len(guard.Blocks), len(named))
					}
				}
				var parses atomic.Int64
				testcleanup.Add(t, pmdoc.CountReadBacksForTest(func(int) { parses.Add(1) }))

				outcome, err := joinedApplyOps(service, artifactID, ops, editingSession, guard)

				if err != nil || !outcome.Changed {
					t.Fatalf("the edit answered %+v, %v", outcome, err)
				}
				if got := parses.Load(); got != test.parses {
					t.Errorf("the edit parsed a whole document %d times to compare it, want %d", got, test.parses)
				}
				if stored := documentText(t, service, artifactID); stored != test.stored {
					t.Errorf("the document is stored as %q, want %q", stored, test.stored)
				}
			})
		}
	}
}

//nolint:paralleltest // it counts the block work of the whole process (pmdoc.CountBlockWorkForTest).
func TestABatchOfHeaderEditsReadsEachTableBackOnce(t *testing.T) {
	const lead = "Before.\n\n"
	edited := "| One | Two | Three | Four |\n| --- | --- | --- | --- |\n| 1 | 2 | 3 | 4 |\n"
	tree, err := parseInput(edited)
	if err != nil {
		t.Fatal(err)
	}
	pmdoc.EnsureBlockIDs(tree)
	var ops []model.EditOp
	want := []int{len(lead + edited), len(lead + edited)}
	for _, heading := range []string{"One", "Two", "Three", "Four"} {
		ops = append(ops, model.EditOp{Op: "replace", Find: heading, With: heading + " changed"})
		edited = strings.Replace(edited, heading, heading+" changed", 1)
		want = append(want, len(lead+edited), len(lead+edited))
	}
	var counted []int
	testcleanup.Add(t, pmdoc.CountBlockWorkForTest(func(bytes int) { counted = append(counted, bytes) }))

	batch, err := applyOperations(tree, ops)
	if err == nil {
		batch, err = settleBatchTree(batch)
	}

	if err != nil {
		t.Fatalf("edit the header: %v", err)
	}
	slices.Sort(counted)
	if !slices.Equal(counted, want) {
		t.Errorf("%d edits of a table's header did %v bytes of block work, want the render and the parse of each of its %d states once, %v",
			len(ops), counted, len(ops)+1, want)
	}
	if stored, err := renderTree(batch.tree); err != nil || stored != edited {
		t.Errorf("the batch leaves %q (%v), want %q", stored, err, edited)
	}
}

func openDocument(t *testing.T, markdown string) (*Service, string, *roomPeer) {
	t.Helper()
	service, artifactID := newResidentReadService(t, markdown)
	return service, artifactID, newRoomPeer(t, service, artifactID, 7, model.Actor{Kind: "user", ID: "bob"}, nil)
}

func numberedLines(count int) string {
	var text strings.Builder
	for index := range count {
		fmt.Fprintf(&text, "Paragraph %d of the document, which no edit of this test names.\n\n", index)
	}
	return text.String()
}

//nolint:paralleltest // it counts the read-backs of the whole process (pmdoc.CountReadBacksForTest).
func TestAnEditOfAnOpenDocumentReadsBackTheBlocksItChanges(t *testing.T) {
	service, artifactID, peer := openDocument(t, "First.\n\n"+numberedLines(60)+"Middle.\n\n"+numberedLines(60)+"Last.\n")
	var read []int
	testcleanup.Add(t, pmdoc.CountReadBacksForTest(func(bytes int) { read = append(read, bytes) }))
	whole := func() int { return len(roomMarkdown(t, service, artifactID)) }
	for _, step := range []struct {
		name    string
		browser bool
		op      model.EditOp
		whole   bool
	}{
		{name: "the first edit reads the whole document", op: model.EditOp{Op: "replace", Find: "Middle.", With: "Middle, changed."}, whole: true},
		{name: "the next one reads its own blocks", op: model.EditOp{Op: "replace", Find: "Middle, changed.", With: "Middle, changed again."}},
		{name: "so does one of the first block", op: model.EditOp{Op: "replace", Find: "First.", With: "First, changed."}},
		{name: "so does one that adds blocks", op: model.EditOp{Op: "replace", Find: "Last.", With: "Last, changed."}},
		{name: "one after a browser's edit reads the whole document", browser: true, op: model.EditOp{Op: "replace", Find: "Middle, changed again.", With: "Middle."}, whole: true},
		{name: "and the next one its own blocks again", op: model.EditOp{Op: "replace", Find: "Middle.", With: "The end."}},
	} {
		if step.browser {
			peer.sync()
			peer.editTree(func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children[3].Children[0].Text = "A browser wrote this."
				return tree
			})
		}
		read = nil
		if outcome, err := joinedApplyOps(service, artifactID, []model.EditOp{step.op}, editingSession, nil); err != nil || !outcome.Changed {
			t.Fatalf("%s: the edit answered %+v, %v", step.name, outcome, err)
		}
		longest := 0
		for _, bytes := range read {
			longest = max(longest, bytes)
		}
		if step.whole && !slices.Equal(read, []int{whole()}) {
			t.Errorf("%s: the edit read %v bytes back, want the document's %d once", step.name, read, whole())
		}
		if !step.whole && (len(read) == 0 || longest > whole()/10) {
			t.Errorf("%s: the edit read %v bytes back, want a few blocks of the document's %d", step.name, read, whole())
		}
		text, err := documentMarkdown(persistedProofTree(t, service.store, artifactID))
		if err != nil {
			t.Fatal(err)
		}
		if stored := documentText(t, service, artifactID); stored != text {
			t.Errorf("%s: the document's text is %q, want the whole render %q", step.name, stored, text)
		}
	}
}

func TestAnEditOfAnOpenDocumentWeighsTheWholeOfIt(t *testing.T) {
	t.Parallel()
	const units = 32_000
	heavy := strings.Repeat(")_", units)
	service, artifactID, _ := openDocument(t, heavy+"\n\n"+numberedLines(10)+"Middle.\n\n"+numberedLines(10))
	replace := func(find, with string) error {
		_, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: find, With: with}}, editingSession, nil)
		return err
	}
	if err := replace("Middle.", "Middle, changed."); err != nil {
		t.Fatal(err)
	}
	before := pmdoc.MeasureDocument(roomMarkdown(t, service, artifactID))
	room := (pmdoc.MaxDocumentElements - before.Elements) / 2
	if room < 100 || room > units {
		t.Fatalf("the document makes %d elements, want it a little below the %d one may hold", before.Elements, pmdoc.MaxDocumentElements)
	}
	past := strings.Replace(roomMarkdown(t, service, artifactID), "Middle, changed.", strings.Repeat(")_", room+50), 1)
	want := fmt.Sprintf("make %d elements, past the %d one document may hold (it made %d)", pmdoc.MeasureDocument(past).Elements, pmdoc.MaxDocumentElements, before.Elements)

	if err := replace("Middle, changed.", strings.Repeat(")_", room+50)); !errors.Is(err, ErrDocumentTooLarge) || !strings.Contains(err.Error(), want) {
		t.Errorf("an edit past the limit = %v, want it refused: %s", err, want)
	}
	if err := replace("Middle, changed.", strings.Repeat(")_", room-50)); err != nil {
		t.Errorf("an edit up to the limit = %v, want it taken", err)
	}
}
