//go:build testhooks

package docs

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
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
