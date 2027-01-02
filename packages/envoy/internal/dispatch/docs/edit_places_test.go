package docs

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	bakery      = "The kettle boils at dawn. The baker lights the oven, and the loaves rise."
	bakeryAfter = "Before.\n\n" + bakery + "\n\nAfter.\n"
	bakeryTable = "| Who | What |\n| --- | --- |\n| The baker | " + bakery + " |\n| The miller | Grinds the rye. |\n| The cook | Salts the soup. |\n"
)

type placeTrial struct {
	name      string
	markdown  string
	quote     string
	ops       []model.EditOp
	suggested string
	accepted  string
	orphaned  bool
	holds     string
	moved     bool
}

func placeTrials() []placeTrial {
	typed := func(body string) string { return ":::callout{#note kind=\"note\"}\n" + body + "\n:::" }
	replace := func(find, with string) []model.EditOp {
		return []model.EditOp{{Op: "replace", Find: find, With: with}}
	}
	return []placeTrial{
		{
			name: "replace, the whole paragraph, with text added behind the quote", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: replace(bakery, bakery+" The cat sleeps."),
		},
		{
			name: "replace, the whole paragraph, with text added before the quote", markdown: bakeryAfter, quote: "the loaves rise.",
			ops: replace(bakery, "The cat sleeps. "+bakery),
		},
		{
			name: "replace, the whole paragraph, with other words on both sides of the quote", markdown: bakeryAfter, quote: "The baker lights the oven,",
			ops: replace(bakery, "The pot sings at noon. The baker lights the oven, but the dough falls."),
		},
		{
			name: "replace, the whole paragraph, with the quote at another place in it", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: replace(bakery, "The baker lights the oven, and the loaves rise. The kettle boils at dawn."),
		},
		{
			name: "replace, the whole paragraph, with itself", markdown: bakeryAfter, quote: "The baker lights the oven,",
			ops: replace(bakery, bakery),
		},
		{
			name: "replace, the whole paragraph, with a word of the quote in bold", markdown: bakeryAfter, quote: "The baker lights the oven,",
			ops: replace(bakery, "The kettle boils at dawn. The **baker** lights the oven, and all is well."),
		},
		{
			name: "replace, over the quote's start, with its words again", markdown: bakeryAfter, quote: "The baker lights the oven,",
			ops: replace("at dawn. The baker", "at noon. The baker"),
		},
		{
			name: "replace, over the quote's end, with its words again", markdown: bakeryAfter, quote: "The baker lights the oven,",
			ops: replace("the oven, and the loaves", "the oven, and the rolls"),
		},
		{
			name: "replace, beside the quote", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: replace("the loaves rise.", "the rolls rise."),
		},
		{
			name: "replace, a word inside the quote", markdown: bakeryAfter, quote: "The baker lights the oven,",
			ops: replace("lights", "opens"), holds: "The baker opens the oven,",
		},
		{
			name: "replace, the whole paragraph, with two paragraphs and the quote in the first", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: replace(bakery, "The kettle boils at dawn. The cat sleeps.\n\nThe baker lights the oven."),
		},
		{
			name: "replace, the whole paragraph, with two paragraphs and the quote in the second", markdown: bakeryAfter, quote: "The baker lights the oven,",
			ops: replace(bakery, "The kettle boils at noon.\n\nThe baker lights the oven, and all is well."), moved: true,
		},
		{
			name: "replace, the whole paragraph, with a list and the quote in an item", markdown: bakeryAfter, quote: "The baker lights the oven,",
			ops: replace(bakery, "- The kettle boils at noon.\n- The baker lights the oven, and all is well."), moved: true,
		},
		{
			name: "replace, the text before the quote, with a paragraph of its own", markdown: bakeryAfter, quote: "the loaves rise.",
			ops: replace("The kettle boils at dawn. ", "The pot sings.\n\nThe cat sleeps."), moved: true,
		},
		{
			name: "replace, the quote and more than it, with the quote in the second of two paragraphs", markdown: bakeryAfter, quote: bakery,
			ops: replace(bakery, "The pot sings at noon.\n\n"+bakery), moved: true,
		},
		{
			name: "replace, a heading", markdown: "Before.\n\n## Dawn at the bakery\n\nAfter.\n", quote: "Dawn at the",
			ops: replace("## Dawn at the bakery", "## Dawn at the mill"),
		},
		{
			name: "replace, a list item", markdown: "Before.\n\n- One.\n- " + bakery + "\n- Three.\n\nAfter.\n", quote: "The kettle boils at dawn.",
			ops: replace(bakery, bakery+" The cat sleeps."),
		},
		{
			name: "replace, a quoted paragraph", markdown: "Before.\n\n> " + bakery + "\n\nAfter.\n", quote: "The kettle boils at dawn.",
			ops: replace(bakery, bakery+" The cat sleeps."),
		},
		{
			name: "replace, a table cell", markdown: "Before.\n\n" + bakeryTable + "\nAfter.\n", quote: "The kettle boils at dawn.",
			ops: replace(bakery, bakery+" The cat sleeps."),
		},
		{
			name: "replace, a code block", markdown: "Before.\n\n```\nkettle = boil(dawn)\noven = light()\n```\n\nAfter.\n", quote: "kettle = boil(dawn)",
			ops: replace("kettle = boil(dawn)\noven = light()", "kettle = boil(dawn)\noven = light(now)"),
		},
		{
			name: "replace, the paragraph of a typed block", markdown: "Before.\n\n" + typed(bakery) + "\n\nAfter.\n", quote: "The kettle boils at dawn.",
			ops: replace(bakery, bakery+" The cat sleeps."),
		},
		{
			name: "replace, the paragraph of a typed block, with the typed block written anew", markdown: "Before.\n\n" + typed(bakery) + "\n\nAfter.\n", quote: "The kettle boils at dawn.",
			ops: replace(bakery, typed(bakery+" The cat sleeps.\n\nThe dog barks.")), moved: true,
		},
		{
			name: "replace, with the quote twice in the new text", markdown: bakeryAfter, quote: "The baker",
			ops: replace(bakery, "The baker wakes. The kettle boils. The baker lights the oven."), orphaned: true,
		},
		{
			name: "replace, with the quote twice in the old text and once in the new", markdown: "Before.\n\nThe baker wakes. The baker lights the oven.\n\nAfter.\n", quote: "The baker",
			ops: replace("The baker wakes. The baker lights the oven.", "The cook wakes. The baker sleeps."), orphaned: true,
		},
		{
			name: "replace, with a part of the quote alone in the new text", markdown: bakeryAfter, quote: "The baker lights the oven,",
			ops: replace(bakery, "The kettle boils at dawn. The baker opens the oven, and the loaves rise."), orphaned: true,
		},
		{
			name: "replace, with no word of the quote in the new text", markdown: bakeryAfter, quote: "The baker lights the oven,",
			ops: replace(bakery, "Nothing of it."), orphaned: true,
		},
		{
			name: "replace, with the quote as a part of a longer word in the new text", markdown: bakeryAfter, quote: "oven",
			ops: replace(bakery, "The ovens are cold."), orphaned: true,
		},
		{
			name: "replace, with the quote in another block alone", markdown: bakeryAfter + "\nThe kettle boils at dawn. Again.\n", quote: "The kettle boils at dawn. The",
			ops: replace(bakery, "Nothing of it."), orphaned: true,
		},
		{
			name: "two replaces of the paragraph in one call", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{
				{Op: "replace", Find: bakery, With: bakery + " The cat sleeps."},
				{Op: "replace", Find: bakery + " The cat sleeps.", With: "At last. " + bakery},
			},
		},
		{
			name: "a retype of the typed block and a replace in it in one call", markdown: "Before.\n\n" + typed(bakery) + "\n\nAfter.\n", quote: "The kettle boils at dawn.",
			ops: []model.EditOp{
				{Op: "retype", Block: "note", Type: "callout", Attributes: map[string]json.RawMessage{"kind": json.RawMessage(`"warning"`)}},
				{Op: "replace", Find: bakery, With: bakery + " The cat sleeps."},
			},
		},
		{
			name: "insert, behind the block", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "insert", After: "the loaves rise.", Markdown: "One.\n\n- Two.\n- Three."}},
		},
		{
			name: "insert, before the block, of the same words", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "insert", Before: "the loaves rise.", Markdown: bakery}},
		},
		{
			name: "insert, in the list of the item", markdown: "- One.\n- " + bakery + "\n- Three.\n", quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "insert", After: "the loaves rise.", Markdown: "- Two and a half."}},
		},
		{
			name: "insert, of a row in the table", markdown: bakeryTable, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "insert", After: "Grinds the rye.", Markdown: "| The smith | Shoes the horse. |"}},
		},
		{
			name: "insert, in the typed block", markdown: typed(bakery) + "\n", quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "insert", After: "the loaves rise.", Markdown: "The dog barks."}},
		},
		{
			name: "delete, beside the quote", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "delete", Find: " The baker lights the oven,"}},
		},
		{
			name: "delete, a word inside the quote", markdown: bakeryAfter, quote: "The baker lights the oven,",
			ops: []model.EditOp{{Op: "delete", Find: "baker "}}, holds: "The lights the oven,",
		},
		{
			name: "delete, one of two texts that read as the quote", markdown: "Before.\n\nThe baker wakes. The baker lights the oven.\n\nAfter.\n", quote: "The baker",
			ops: []model.EditOp{{Op: "delete", Find: "The baker wakes. "}}, orphaned: true,
		},
		{
			name: "delete, the block beside", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "delete", Block: "paragraph:After."}},
		},
		{
			name: "delete, the block of the quote", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "delete", Block: "paragraph:" + bakery}}, orphaned: true,
		},
		{
			name: "delete, the block of the quote, and insert its text", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "delete", Block: "paragraph:" + bakery}, {Op: "insert", After: "Before.", Markdown: bakery}}, orphaned: true,
		},
		{
			name: "move, the block of the quote", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "move", Block: "paragraph:" + bakery, After: "end"}},
		},
		{
			name: "move, the list item of the quote", markdown: "- One.\n- " + bakery + "\n- Three.\n", quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "move", Block: "list_item:" + bakery, After: "Three."}},
		},
		{
			name: "retype, the paragraph of the quote to a typed block", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "retype", Block: "paragraph:" + bakery, Type: "callout"}}, moved: true,
		},
		{
			name: "retype, the typed block of the quote to another type", markdown: typed(bakery) + "\n", quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "retype", Block: "note", Type: "plan_task"}},
		},
		{
			name: "delete_row, another row", markdown: bakeryTable, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "delete_row", Block: "table:", Index: json.RawMessage("2")}},
		},
		{
			name: "delete_column, another column", markdown: bakeryTable, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{{Op: "delete_column", Block: "table:", Index: json.RawMessage("0")}},
		},
		{
			name: "accept, of a suggestion around the quote", markdown: bakeryAfter, quote: "The baker lights the oven,",
			suggested: bakery, accepted: bakery + " The cat sleeps.",
		},
		{
			name: "accept, of a suggestion over the quote's end", markdown: bakeryAfter, quote: "The baker lights the oven,",
			suggested: "the oven, and the loaves rise.", accepted: "the oven, and the rolls rise.",
		},
		{
			name: "accept, of a suggestion inside the quote", markdown: bakeryAfter, quote: "The baker lights the oven,",
			suggested: "baker", accepted: "cook", holds: "The cook lights the oven,",
		},
		{
			name: "accept, of a suggestion beside the quote", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			suggested: "the loaves rise.", accepted: "the rolls rise.",
		},
		{
			name: "accept, of a suggestion that removes the quote", markdown: bakeryAfter, quote: "The baker lights the oven,",
			suggested: bakery, accepted: "Nothing of it.", orphaned: true,
		},
	}
}

func TestACommentKeepsItsPlaceInAnEditThatLeavesItsWords(t *testing.T) {
	t.Parallel()
	for _, trial := range placeTrials() {
		t.Run(trial.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, trial.markdown)
			commentID := insertAnchoredComment(t, service, artifactID, trial.quote)
			before := markedBlockID(t, service, artifactID, string(MarkComment), commentID)
			pinAnchorBlock(t, service, "comments", commentID, before)
			if trial.suggested != "" {
				author := model.Actor{Kind: "session", ID: "s1"}
				if _, err := joinedMarkQuote(service, artifactID, MarkSpec{Kind: MarkSuggestion, ID: "s1", By: author}, trial.suggested, nil); err != nil {
					t.Fatalf("mark the suggestion: %v", err)
				}
				if err := joinedAcceptSuggestion(service, artifactID, "s1", trial.accepted, model.Actor{Kind: "user", ID: "alice"}); err != nil {
					t.Fatalf("accept the suggestion: %v", err)
				}
				if _, left, found := pmdoc.FindMark(liveTree(t, service, artifactID), string(MarkSuggestion), "s1"); found {
					t.Errorf("the accepted suggestion still stands on %q", left)
				}
			} else if _, err := joinedApplyOps(service, artifactID, blocksByText(t, liveTree(t, service, artifactID), trial.ops), model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
				t.Fatalf("edit: %v", err)
			}

			live := liveTree(t, service, artifactID)
			_, marked, found := pmdoc.FindMark(live, string(MarkComment), commentID)
			anchor := loadCommentAnchor(t, service, commentID)
			names, _ := anchorBlockAndClear(t, service, "comments", commentID)
			t.Logf("RESULT orphaned=%t | %s", anchor.Orphaned, trial.name)
			if trial.orphaned {
				if !anchor.Orphaned || found || anchor.Quote != trial.quote {
					t.Errorf("the comment stands on %q (found %t) and its row is %+v, want an orphan that quotes %q", marked, found, anchor, trial.quote)
				}
				return
			}
			want := trial.quote
			if trial.holds != "" {
				want = trial.holds
			}
			if !found || marked != want || anchor.Orphaned || anchor.Quote != want {
				t.Errorf("the comment stands on %q (found %t) and its row is %+v, want it on %q", marked, found, anchor, want)
				return
			}
			after := markedBlockID(t, service, artifactID, string(MarkComment), commentID)
			if names != after || (after == before) == trial.moved {
				t.Errorf("the comment stands in the block %q and its row names %q, before the edit it was %q, want another block: %t", after, names, before, trial.moved)
			}
		})
	}
}

func blocksByText(t *testing.T, tree *pmdoc.Node, ops []model.EditOp) []model.EditOp {
	t.Helper()
	named := make([]model.EditOp, len(ops))
	for index, op := range ops {
		if kind, text, described := strings.Cut(op.Block, ":"); described {
			op.Block = ""
			pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
				if op.Block == "" && node.Type == kind && strings.Contains(pmdoc.TextContent(node), text) {
					op.Block = node.ID()
				}
				return true
			})
			if op.Block == "" {
				t.Fatalf("the document holds no %s that reads %q", kind, text)
			}
		}
		named[index] = op
	}
	return named
}
