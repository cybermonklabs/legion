package docs

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestGeneratedTypingFindsItsPhraseInOneTextRun replays, warm and cold, two documents holding a
// paragraph whose first words, read across the whole paragraph and joined by one space, stand in
// none of its Yjs text runs, and has a browser type into that paragraph by the step generatedTyping
// makes. One is generated/case-173 of the generated replay at seed 7430, through the three writes
// the generator plans for it before the step it failed at: the first replaces "Hotel paragraph"
// with "**iris** sage", and the second deletes "sage holds", which leaves two spaces after the bold
// word, so the paragraph's text run reads "iris  amber and reed near Hotel." and does not hold
// "iris amber and", the words a browser types beside before the third. The other is a paragraph
// whose first text run, "Alpha note", ends at a footnote reference, so no run holds "Alpha note
// near"; a browser types into it before a write and between the write's two operations. Each
// browser step finds its phrase in a run and makes an update (browse fails the case otherwise),
// every write of both documents runs, and none reports an operation lost or leaves a typed phrase
// outside its block.
//
//nolint:paralleltest // the edits mint their block ids from pmdoc.SetBlockIDGenerator, which is the process's.
func TestGeneratedTypingFindsItsPhraseInOneTextRun(t *testing.T) {
	database := storetest.Open(t)
	service := newTestServiceOn(t, database)
	service.settle = stagedAhead
	run := &generatedReplay{replayRun: replayRun{database: database, service: service}, kinds: map[string]generatedKindCount{}}
	run.seedOwner(t)
	t.Run("case-173", func(t *testing.T) { run.runCase(t, generatedTypingCase173(t)) })
	t.Run("footnote-reference", func(t *testing.T) { run.runCase(t, generatedTypingBesideAFootnote(t)) })
	if run.rows != 8 {
		t.Errorf("the documents ran %d writes, want 8: three of generated/case-173 and one beside the footnote reference, warm and cold", run.rows)
	}
	if run.endedLost != 0 || run.endedMoved != 0 {
		t.Errorf("%d sequences ended at a write that reported or was refused as lost and %d at a write that left a typed phrase outside its block, want none", run.endedLost, run.endedMoved)
	}
	for kind, want := range map[string]int{"typing before a write": 6, "typing between operations": 2} {
		if got := run.kinds[kind]; got != (generatedKindCount{ran: want, applied: want}) {
			t.Errorf("%d steps of %s ran and %d applied, want %d of each", got.ran, kind, got.applied, want)
		}
	}
}

// generatedTypingCase173 is generated/case-173 of the generated replay at seed 7430: its seed and
// the first three writes generatedPlan makes for it. Before the third, a browser types "Browser
// thistle typed, " into block 4, the paragraph the first two writes left.
func generatedTypingCase173(t *testing.T) generatedReplayCase {
	t.Helper()
	const seed = "> Charlie quote holds fern.\n\n```\nGolf code holds fern\n```\n\n" +
		"Bravo paragraph cites dispatch://REPLAY-1 beside nectar near Bravo.\n\n" +
		"Hotel paragraph holds amber and reed near Hotel.\n\n" +
		"- Foxtrot item one holds dune\n\n- Foxtrot item two holds cedar\n\n"
	const list = "- Inserted iris item of write 0\n- Inserted dune item beside it\n"
	const callout = ":::callout{kind=\"note\" title=\"\"}\nInserted grove callout of write 2.\n:::\n"
	rng := rand.New(rand.NewPCG(generatedReplaySeed+1, 173))
	first := 0
	holding := func(live *pmdoc.Node, text string) int {
		index := slices.IndexFunc(live.Children, func(block *pmdoc.Node) bool { return strings.Contains(readPointTextOf(block), text) })
		if index < 0 || live.Children[index].ID() == "" {
			t.Fatalf("no top-level block with a block id holds %q: the row no longer replays generated/case-173", text)
		}
		return index
	}
	return generatedFixed("case-173", seed, nil,
		func(live *pmdoc.Node) generatedWrite {
			bravo := holding(live, "Bravo paragraph")
			return generatedWrite{
				before: []generatedBrowse{generatedTypingInto(t, rng, live, bravo, "Browser sage typed, ")},
				steps: []generatedStep{
					{
						kind:     "insert at the top level",
						describe: fmt.Sprintf("insert %q after %s", list, generatedBlockOf(live, bravo)),
						ops:      []model.EditOp{{Op: "insert", After: "block:" + live.Children[bravo].ID(), Markdown: list}},
					},
					generatedReplace("Hotel paragraph", "**iris** sage"),
				},
			}
		},
		func(live *pmdoc.Node) generatedWrite {
			const typed = "Browser dune paragraph typed before the write."
			bravo, iris := holding(live, "Bravo paragraph"), holding(live, "sage holds")
			return generatedWrite{
				before: []generatedBrowse{{describe: fmt.Sprintf("a browser types a new paragraph %q", typed), paragraph: typed}},
				steps: []generatedStep{
					{
						kind:     "move of a top-level block",
						describe: fmt.Sprintf("move %s to the start", generatedBlockOf(live, bravo)),
						ops:      []model.EditOp{{Op: "move", Block: live.Children[bravo].ID(), Before: "start"}},
					},
					{
						kind:     "delete of text",
						describe: fmt.Sprintf("delete the text %q of %s", "sage holds", generatedBlockOf(live, iris)),
						ops:      []model.EditOp{{Op: "delete", Find: "sage holds", Occurrence: &first}},
					},
				},
				conditional: true,
			}
		},
		func(live *pmdoc.Node) generatedWrite {
			bravo, iris := holding(live, "Bravo paragraph"), holding(live, "amber and reed")
			dune, golf := holding(live, "Browser dune paragraph"), holding(live, "Golf code holds")
			if text := readPointTextOf(live.Children[iris]); text != "iris  amber and reed near Hotel." {
				t.Fatalf("the paragraph generated/case-173 types into reads %q, not %q: the row no longer replays the case", text, "iris  amber and reed near Hotel.")
			}
			return generatedWrite{
				before: []generatedBrowse{generatedTypingInto(t, rng, live, iris, "Browser thistle typed, ")},
				steps: []generatedStep{
					{
						kind:     "insert at the top level",
						describe: fmt.Sprintf("insert %q after %s", callout, generatedBlockOf(live, iris)),
						ops:      []model.EditOp{{Op: "insert", After: "block:" + live.Children[iris].ID(), Markdown: callout}},
					},
					{
						kind:     "retype",
						describe: fmt.Sprintf("retype %s to a warning callout", generatedBlockOf(live, bravo)),
						ops:      []model.EditOp{{Op: "retype", Block: live.Children[bravo].ID(), Type: "callout", Attributes: map[string]any{"kind": "warning", "title": "Retyped"}}},
					},
					{
						kind:     "move of a top-level block",
						describe: fmt.Sprintf("move %s before %s", generatedBlockOf(live, dune), generatedBlockOf(live, golf)),
						ops:      []model.EditOp{{Op: "move", Block: live.Children[dune].ID(), Before: "block:" + live.Children[golf].ID()}},
					},
				},
			}
		},
	)
}

// generatedTypingBesideAFootnote is a document whose first paragraph's first text run, "Alpha
// note", ends at a footnote reference, and one write before which a browser types into that
// paragraph and between whose two operations a browser types into it again.
func generatedTypingBesideAFootnote(t *testing.T) generatedReplayCase {
	t.Helper()
	const seed = "Alpha note[^n-alpha] near Alpha.\n\nBravo paragraph holds basil near Bravo.\n\n" +
		"Charlie paragraph holds cedar near Charlie.\n\n[^n-alpha]: Alpha note holds amber.\n"
	rng := rand.New(rand.NewPCG(generatedReplaySeed+1, 0))
	return generatedFixed("footnote-reference", seed, nil, func(live *pmdoc.Node) generatedWrite {
		alpha := live.Children[0]
		if len(alpha.Children) != 3 || alpha.Children[0].Text != "Alpha note" || alpha.Children[1].Type != "footnote_reference" {
			t.Fatalf("the first paragraph reads %q in %d inline nodes, not \"Alpha note\" before a footnote reference: the row tests nothing", readPointTextOf(alpha), len(alpha.Children))
		}
		bravo := generatedReplace("Bravo paragraph holds", "Bravo paragraph now holds")
		bravo.browse = []generatedBrowse{generatedTypingInto(t, rng, live, 0, "Browser fern typed in write 0.0, ")}
		return generatedWrite{
			before: []generatedBrowse{generatedTypingInto(t, rng, live, 0, "Browser amber typed, ")},
			steps:  []generatedStep{bravo, generatedReplace("Charlie paragraph holds", "Charlie paragraph now holds")},
		}
	})
}

// generatedTypingInto is the step generatedTyping makes into the top-level block at index, which it
// has alone to choose from, so its draw from rng picks that block whatever rng holds.
func generatedTypingInto(t *testing.T, rng *rand.Rand, live *pmdoc.Node, index int, typed string) generatedBrowse {
	t.Helper()
	touched := make(map[int]bool, len(live.Children))
	for at := range live.Children {
		touched[at] = at != index
	}
	browse, ok := generatedTyping(rng, live, touched, typed)
	if !ok {
		t.Fatalf("generatedTyping made no step into %s", generatedBlockOf(live, index))
	}
	return browse
}
