package docs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	kind      MarkKind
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
	between := func(body string) string { return "Before.\n\n" + body + "\n\nAfter.\n" }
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
			name: "replace, the whole paragraph, with itself, where the quote stands twice", markdown: "Before.\n\nThe baker wakes. The baker lights the oven.\n\nAfter.\n", quote: "The baker",
			ops: replace("The baker wakes. The baker lights the oven.", "The baker wakes. The baker lights the oven."),
		},
		{
			name: "replace, the whole paragraph, with itself and an image right behind it, where the quote stands twice", markdown: between("cat cat"), quote: "cat",
			ops: replace("cat cat", "cat cat![A cat](cat.png)"),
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
			ops: replace("The kettle boils at dawn. ", "The pot sings.\n\nThe cat sleeps."),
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
			name: "replace, with the paragraph again and the quote a second time behind it", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: replace(bakery, bakery+" The kettle boils at dawn."), orphaned: true,
		},
		{
			name: "replace, with the quote as a part of a longer word and as a word of its own", markdown: bakeryAfter, quote: "oven",
			ops: replace(bakery, "The ovens are cold, and the oven is old."),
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
			name: "two replaces in the paragraph, the first takes the quote out and the second writes it at the end", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{
				{Op: "replace", Find: "The kettle boils at dawn. The baker", With: "The baker"},
				{Op: "replace", Find: "the loaves rise.", With: "the loaves rise. The kettle boils at dawn."},
			},
		},
		{
			name: "two replaces in the paragraph, the first writes the quote at the end and the second takes it out at the start", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{
				{Op: "replace", Find: "the loaves rise.", With: "the loaves rise. The kettle boils at dawn."},
				{Op: "replace", Find: "The kettle boils at dawn. The baker", With: "The baker"},
			},
		},
		{
			name: "three replaces in the paragraph, one of which moves the quote", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{
				{Op: "replace", Find: "the loaves rise.", With: "the rolls rise."},
				{Op: "replace", Find: "The kettle boils at dawn. The baker lights the oven,", With: "The baker lights the oven. The kettle boils at dawn."},
				{Op: "replace", Find: "The baker lights", With: "The cook opens"},
			},
		},
		{
			name: "two replaces in the paragraph, the first changes a word of the quote and the second writes the old words at the end", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{
				{Op: "replace", Find: "boils", With: "sings"},
				{Op: "replace", Find: "the loaves rise.", With: "the loaves rise. The kettle boils at dawn."},
			},
			holds: "The kettle sings at dawn.",
		},
		{
			name: "two replaces, the first takes the quote out and the second writes it in another paragraph", markdown: bakeryAfter, quote: "The kettle boils at dawn.",
			ops: []model.EditOp{
				{Op: "replace", Find: "The kettle boils at dawn. The baker", With: "The baker"},
				{Op: "replace", Find: "After.", With: "After. The kettle boils at dawn."},
			},
			orphaned: true,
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
		{
			name: "a comment goes to its word in another sentence", markdown: between("You must register."), quote: "must",
			ops: replace("You must register.", "You should register. Guests must leave."),
		},
		{
			name: "a suggestion does not go to its word in another sentence", kind: MarkSuggestion, markdown: between("You must register."), quote: "must",
			ops: replace("You must register.", "You should register. Guests must leave."), orphaned: true,
		},
		{
			name: "a suggestion, with the same words beside it in another sentence", kind: MarkSuggestion, markdown: between("All guests must leave by noon."), quote: "must",
			ops: replace("All guests must leave by noon.", "All guests may stay. Only the day guests must leave by noon."), orphaned: true,
		},
		{
			name: "a suggestion, with its sentence between two others", kind: MarkSuggestion, markdown: between("You must register."), quote: "must",
			ops: replace("You must register.", "Welcome! You must register. Guests leave."), orphaned: true,
		},
		{
			name: "a suggestion, with another sentence before its own", kind: MarkSuggestion, markdown: between("Doctors must sign."), quote: "must",
			ops: replace("Doctors must sign.", "Nobody reads this rule any more. Doctors must sign."), orphaned: true,
		},
		{
			name: "a suggestion, with another word before a point inside its sentence", kind: MarkSuggestion, markdown: between("Ship order No. 5 today. The truck waits."), quote: "5",
			ops: replace("Ship order No. 5 today. The truck waits.", "Cancel order No. 5 today. The truck waits."), orphaned: true,
		},
		{
			name: "a suggestion, with another address of the link beside it", kind: MarkSuggestion, markdown: between("Approve [this request](/a)."), quote: "Approve",
			ops: replace("Approve [this request](/a).", "Approve [this request](/b)."), orphaned: true,
		},
		{
			name: "a suggestion, with its paragraph written again", kind: MarkSuggestion, markdown: between("You must register."), quote: "must",
			ops: replace("You must register.", "You must register."),
		},
		{
			name: "a suggestion, with a point inside a word of its sentence", kind: MarkSuggestion, markdown: between("Release 1.5 must ship."), quote: "must",
			ops: replace("Release 1.5 must ship.", "Release 2.5 must ship."), orphaned: true,
		},
		{
			name: "a suggestion in a heading, which has no point", kind: MarkSuggestion, markdown: between("## Guests must leave"), quote: "must",
			ops: replace("## Guests must leave", "## Guests may leave, staff must stay"), orphaned: true,
		},
		{
			name: "a suggestion, with its sentence in another paragraph", kind: MarkSuggestion, markdown: between("You must register."), quote: "must",
			ops: replace("You must register.", "Welcome.\n\nYou must register."), orphaned: true,
		},
		{
			name: "a suggestion on a whole cell, with its word in another column", kind: MarkSuggestion,
			markdown: between("| Who | Signed | Paid |\n| --- | --- | --- |\n| Ann | Yes | Open |"), quote: "Yes",
			ops: []model.EditOp{{Op: "delete", Find: "Yes"}, {Op: "replace", Find: "Open", With: "Yes"}}, orphaned: true,
		},
		{
			name: "a suggestion on a whole cell that a replace writes anew, with its word in another column", kind: MarkSuggestion,
			markdown: between("| Who | Signed | Paid |\n| --- | --- | --- |\n| Ann | Yes | Open |"), quote: "Yes",
			ops: []model.EditOp{{Op: "replace", Find: "Yes", With: "Later"}, {Op: "replace", Find: "Open", With: "Yes"}}, holds: "Later",
		},
		{
			name: "a suggestion, the first of two replaces takes its word out and the second writes it in another sentence", kind: MarkSuggestion,
			markdown: between("You must register."), quote: "must",
			ops: []model.EditOp{{Op: "replace", Find: "You must", With: "You"}, {Op: "replace", Find: "register.", With: "register. Guests must leave."}}, orphaned: true,
		},
		{
			name: "a suggestion, the first of two replaces takes its word out and the second writes its paragraph again", kind: MarkSuggestion,
			markdown: between("You must register."), quote: "must",
			ops: []model.EditOp{{Op: "replace", Find: "You must", With: "You"}, {Op: "replace", Find: "You register.", With: "You must register."}},
		},
		{
			name: "a suggestion, beside an accepted one that writes its word in another sentence", kind: MarkSuggestion, markdown: between("You must register."), quote: "must",
			suggested: "You must register.", accepted: "You should register. Guests must leave.", orphaned: true,
		},
		{
			name: "a suggestion, beside an accepted one that writes its sentence again behind another", kind: MarkSuggestion, markdown: between("You must register."), quote: "must",
			suggested: "You must register.", accepted: "Welcome. You must register.", orphaned: true,
		},
		{
			name: "a suggestion, beside an accepted one that writes its paragraph again", kind: MarkSuggestion, markdown: between("You must register."), quote: "must",
			suggested: "You must register.", accepted: "You must register.",
		},
		{
			name: "a comment, with letters of several bytes before and in the quote", markdown: between("Äpfel. Die Köchin 🍞 backt."), quote: "Köchin 🍞",
			ops: replace("Äpfel. Die Köchin 🍞 backt.", "Süße Äpfel. Die Köchin 🍞 backt."),
		},
		{
			name: "a suggestion, with letters of several bytes before and in the quote", kind: MarkSuggestion, markdown: between("Äpfel. Die Köchin 🍞 backt."), quote: "Köchin 🍞",
			ops: replace("Äpfel. Die Köchin 🍞 backt.", "Äpfel. Die Köchin 🍞 backt."),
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
			const commentID = "00000000-0000-4000-8000-000000000002"
			kind := cmp.Or(trial.kind, MarkComment)
			before := anchorWithID(t, service, artifactID, commentID, kind, trial.quote, 0)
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
			_, marked, found := pmdoc.FindMark(live, string(kind), commentID)
			anchor := loadAnchor(t, service, anchorTableOf(kind), commentID)
			names, _ := anchorBlockAndClear(t, service, anchorTableOf(kind), commentID)
			t.Logf("RESULT orphaned=%t | %s", anchor.Orphaned, trial.name)
			if trial.orphaned {
				if !anchor.Orphaned || found || anchor.Quote != trial.quote {
					t.Errorf("the mark stands on %q (found %t) and its row is %+v, want an orphan that quotes %q", marked, found, anchor, trial.quote)
				}
				return
			}
			want := trial.quote
			if trial.holds != "" {
				want = trial.holds
			}
			if !found || marked != want || anchor.Orphaned || anchor.Quote != want {
				t.Errorf("the mark stands on %q (found %t) and its row is %+v, want it on %q", marked, found, anchor, want)
				return
			}
			after := markedBlockID(t, service, artifactID, string(kind), commentID)
			if names != after || (after == before) == trial.moved {
				t.Errorf("the mark stands in the block %q and its row names %q, before the edit it was %q, want another block: %t", after, names, before, trial.moved)
			}
		})
	}
}

type placeRow struct {
	kind     MarkKind
	quote    string
	closed   bool
	orphaned bool
	moved    bool
	holds    string
	torn     string
}

func TestEachRowOnTheWordsOfAnEditKeepsItsOwnPlace(t *testing.T) {
	t.Parallel()
	const oven, loaves = "The baker lights the oven,", "the oven, and the loaves rise."
	replace := func(find, with string) model.EditOp { return model.EditOp{Op: "replace", Find: find, With: with} }
	type trial struct {
		name     string
		rows     []placeRow
		op       model.EditOp
		accepted string
	}
	trials := []trial{
		{
			name: "two comments on the same words, which stand again", op: replace(bakery, bakery+" The cat sleeps."),
			rows: []placeRow{{kind: MarkComment, quote: oven}, {kind: MarkComment, quote: oven}},
		},
		{
			name: "two comments on the same words, which are gone", op: replace(bakery, "Nothing of it."),
			rows: []placeRow{{kind: MarkComment, quote: oven, orphaned: true}, {kind: MarkComment, quote: oven, orphaned: true}},
		},
		{
			name: "two comments that overlap, and the words of both stand again", op: replace(bakery, "At last. "+bakery),
			rows: []placeRow{{kind: MarkComment, quote: oven}, {kind: MarkComment, quote: loaves}},
		},
		{
			name: "two comments that overlap, and the words of one stand again", op: replace(bakery, "The baker lights the oven, but the dough falls."),
			rows: []placeRow{{kind: MarkComment, quote: oven}, {kind: MarkComment, quote: loaves, orphaned: true}},
		},
		{
			name: "a comment inside another", op: replace(bakery, "At noon. "+bakery),
			rows: []placeRow{{kind: MarkComment, quote: oven}, {kind: MarkComment, quote: "baker"}},
		},
		{
			name: "a comment, an ask and a suggestion on the same words", op: replace(bakery, "At noon. "+bakery),
			rows: []placeRow{{kind: MarkComment, quote: oven}, {kind: MarkAsk, quote: oven}, {kind: MarkSuggestion, quote: oven, orphaned: true}},
		},
		{
			name: "a comment, an ask and a suggestion on the same words, and the same text again", op: replace(bakery, bakery),
			rows: []placeRow{{kind: MarkComment, quote: oven}, {kind: MarkAsk, quote: oven}, {kind: MarkSuggestion, quote: oven}},
		},
	}
	coded := replace(bakery, "The pot sings.\n\n```\n"+oven+" and waits\n```")
	trials = append(
		trials,
		trial{name: "a replace that writes the words of a comment in a code block", op: coded, rows: []placeRow{{kind: MarkComment, quote: oven, moved: true}}},
		trial{name: "a replace that writes the words of an ask in a code block, which holds no ask", op: coded, rows: []placeRow{{kind: MarkAsk, quote: oven, orphaned: true}}},
	)
	for _, kind := range []MarkKind{MarkComment, MarkAsk, MarkSuggestion} {
		trials = append(
			trials,
			trial{name: "a replace around the " + string(kind), op: replace(bakery, bakery+" The cat sleeps."), rows: []placeRow{{kind: kind, quote: oven, orphaned: kind == MarkSuggestion}}},
			trial{
				name: "a replace over the end of the " + string(kind), op: replace(loaves, "the oven, and the rolls rise."),
				rows:     []placeRow{{kind: kind, quote: oven, torn: map[MarkKind]string{MarkSuggestion: "The baker lights "}[kind]}},
				accepted: map[MarkKind]string{MarkSuggestion: "The kettle boils at dawn. The cook heats it, and the rolls rise."}[kind],
			},
			trial{
				name: "a replace over the start of the " + string(kind), op: replace("at dawn. The baker", "at noon. The baker"),
				rows:     []placeRow{{kind: kind, quote: oven, torn: map[MarkKind]string{MarkSuggestion: " lights the oven,"}[kind]}},
				accepted: map[MarkKind]string{MarkSuggestion: "The kettle boils at noon. The cook heats it, and the loaves rise."}[kind],
			},
			trial{name: "a replace that writes another end of the " + string(kind), op: replace(loaves, "a fire, and the loaves rise."), rows: []placeRow{{kind: kind, quote: oven, holds: "The baker lights "}}},
			trial{name: "a replace that writes the words of the " + string(kind) + " twice", op: replace(bakery, oven+" and again. "+oven), rows: []placeRow{{kind: kind, quote: oven, orphaned: true}}},
			trial{name: "a replace that takes the words of the " + string(kind) + " out", op: replace(bakery, "Nothing of it."), rows: []placeRow{{kind: kind, quote: oven, orphaned: true}}},
		)
	}
	for _, kind := range []MarkKind{MarkComment, MarkAsk} {
		trials = append(
			trials,
			trial{name: "a replace around the closed " + string(kind), op: replace(bakery, bakery+" The cat sleeps."), rows: []placeRow{{kind: kind, quote: oven, closed: true}}},
			trial{name: "a replace that takes the words of the closed " + string(kind) + " out", op: replace(bakery, "Nothing of it."), rows: []placeRow{{kind: kind, quote: oven, closed: true, orphaned: true}}},
		)
	}
	for _, trial := range trials {
		t.Run(trial.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, bakeryAfter)
			ids := make([]string, len(trial.rows))
			for index, row := range trial.rows {
				ids[index] = fmt.Sprintf("00000000-0000-4000-8000-0000000000a%d", index)
				anchorWithID(t, service, artifactID, ids[index], row.kind, row.quote, 0)
				if !row.closed {
					continue
				}
				closing := `update comments set resolved = true, resolved_by = '{"kind":"user","id":"alice"}', resolved_at = now() where id = $1`
				if row.kind == MarkAsk {
					closing = `update asks set state = 'answered', answer = '{"text":"Yes."}' where id = $1`
				}
				if _, err := service.store.Pool.Exec(context.Background(), closing, ids[index]); err != nil {
					t.Fatalf("close the %s: %v", row.kind, err)
				}
			}
			block := markedBlockID(t, service, artifactID, string(trial.rows[0].kind), ids[0])
			if _, err := joinedApplyOps(service, artifactID, []model.EditOp{trial.op}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
				t.Fatalf("edit: %v", err)
			}
			live := liveTree(t, service, artifactID)
			for index, row := range trial.rows {
				_, marked, found := pmdoc.FindMark(live, string(row.kind), ids[index])
				anchor := loadAnchor(t, service, anchorTableOf(row.kind), ids[index])
				t.Logf("RESULT orphaned=%t marked=%t | %s, row %d", anchor.Orphaned, found, trial.name, index)
				if row.orphaned {
					if found || !anchor.Orphaned || anchor.Quote != row.quote {
						t.Errorf("row %d stands on %q (found %t) and holds %+v, want an orphan that quotes %q", index, marked, found, anchor, row.quote)
					}
					continue
				}
				want := cmp.Or(row.holds, row.quote)
				if !found || marked != cmp.Or(row.torn, want) || anchor.Orphaned || anchor.Quote != want {
					t.Errorf("row %d stands on %q (found %t) and holds %+v, want it on %q and the mark on %q", index, marked, found, anchor, want, cmp.Or(row.torn, want))
					continue
				}
				if now := markedBlockID(t, service, artifactID, string(row.kind), ids[index]); (now != block) != row.moved {
					t.Errorf("row %d stands in the block %q, before the edit it was %q, want another block: %t", index, now, block, row.moved)
				}
			}
			if trial.accepted == "" {
				return
			}
			if err := joinedWrite(service, func(ctx context.Context) error {
				return service.AcceptSuggestion(ctx, artifactID, ids[0], ids[0], "The cook heats it,", model.Actor{Kind: "user", ID: "alice"})
			}); err != nil {
				t.Fatalf("accept the suggestion: %v", err)
			}
			if left := pmdoc.TextContent(liveTree(t, service, artifactID).Children[1]); left != trial.accepted {
				t.Errorf("the accept leaves %q, want %q: it replaces all the words that the row quotes", left, trial.accepted)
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

func TestABlockWithoutTextInPlaceOfCommentedWordsIsRefusedInALaterOperation(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, bakeryAfter)
	const commentID = "00000000-0000-4000-8000-000000000002"
	anchorWithID(t, service, artifactID, commentID, MarkComment, "The baker lights the oven,", 0)
	before := drawnTree(liveTree(t, service, artifactID))
	_, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "replace", Find: bakery, With: bakery + " The cat sleeps."},
		{Op: "replace", Find: "The baker lights the oven,", With: "---"},
	}, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil)
	var invalid *ErrInvalidOp
	if !errors.As(err, &invalid) || !strings.HasPrefix(invalid.Error(), "operation 1: ") || !strings.Contains(invalid.Reason, "open comment or ask") {
		t.Errorf("a rule in place of the commented words = %v, want the second operation refused", err)
	}
	if after := drawnTree(liveTree(t, service, artifactID)); after != before {
		t.Errorf("the refused edit left\n%s\nwant\n%s", after, before)
	}
}

func TestALongerBatchKeepsNoMoreOfWhatItReadBack(t *testing.T) {
	t.Parallel()
	for name, markdown := range map[string]string{
		"a row of a table":   "| Who | What |\n| --- | --- |\n| The cook | Salts the soup. |\n| The baker | The kettle is hot. |\n| The miller | Grinds the rye. |\n",
		"a child of a block": ":::callout{#note kind=\"note\"}\nThe cook salts the soup.\n\nThe kettle is hot.\n\nThe miller grinds the rye.\n:::\n",
	} {
		for _, commented := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, commented %t", name, commented), func(t *testing.T) {
				t.Parallel()
				tree, err := pmdoc.ParseWithBlockIDs(markdown, pmdoc.MintBlockID)
				if err != nil {
					t.Fatal(err)
				}
				if commented {
					for _, block := range textblocksOf(tree) {
						if strings.HasPrefix(pmdoc.TextContent(block), "The kettle") {
							tree = withCommentOn(tree, "c1", rangeOfWords(tree, block.ID(), 0, 2))
						}
					}
				}
				comments := len(pmdoc.ListMarks(tree))
				kept := func(operations int) (readings, blocks int) {
					ops := make([]model.EditOp, operations)
					for at := range ops {
						ops[at] = model.EditOp{Op: "replace", Find: "The kettle is hot.", With: "The kettle is cold."}
						if at%2 == 1 {
							ops[at].Find, ops[at].With = ops[at].With, ops[at].Find
						}
					}
					batch, err := runBatch(newBatchTree(tree), ops, nil, newBlockReadBacks(), notInTransaction)
					if err != nil {
						t.Fatal(err)
					}
					if placed := len(pmdoc.ListMarks(batch.tree)); placed != comments {
						t.Fatalf("%d comments have a place after %d operations, want %d", placed, operations, comments)
					}
					return len(batch.backs.read), len(batch.backs.before)
				}
				readings, blocks := kept(3)
				if moreReadings, moreBlocks := kept(61); moreReadings != readings || moreBlocks != blocks {
					t.Errorf("a batch of 61 operations keeps %d readings of %d blocks, want %d of %d as one of 3", moreReadings, moreBlocks, readings, blocks)
				}
			})
		}
	}
}
