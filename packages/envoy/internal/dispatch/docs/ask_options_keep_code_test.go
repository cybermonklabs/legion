package docs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// An option sent back as its stored line, inline code included, is that option unchanged, so the
// edit that adds another option beside it succeeds, keeps the line's code and leaves the ask open,
// since an option an agent adds retracts no ask; a question an ask edit writes keeps its inline
// code as code; and a question sent back as its stored text, inline code included, is that
// question unchanged, so the edit writes nothing and the question keeps its block ids, and the
// anchors in it (INFRA-4345 R4, from dispatch://INFRA-2374: the option was refused as a rewrite
// of a line holding markup, and the question stored each backtick escaped).
func TestAnAskEditKeepsInlineCodeInItsOptionsAndItsQuestion(t *testing.T) {
	t.Parallel()
	const switchLine = "Switch only: `coqc` and `rocqchk` take a switch"
	seed := ":::ask{#ask-lists urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich build?\n\n- " + switchLine + "\n- Hold: Wait\n:::\n"

	t.Run("an option sent as its stored line, beside a new one", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, seed)
		settleCurrentGeneration(t, service, artifactID)
		options := []model.AskOption{
			{Label: "Switch only", Description: "`coqc` and `rocqchk` take a switch"},
			{Label: "Hold", Description: "Wait"},
			{Label: "Both", Description: "Do both"},
		}
		if err := sendAskOptions(service, artifactID, AskBlockEdit{Options: &options}); err != nil {
			t.Fatalf("the edit adding an option beside one sent as its stored line = %v, want it applied", err)
		}
		markdown := liveMarkdownOf(t, service, artifactID)
		if !strings.Contains(markdown, "- "+switchLine+"\n") || !strings.Contains(markdown, "- Both: Do both\n") {
			t.Fatalf("the ask reads\n%s\nwant the stored line with its code and the new option", markdown)
		}
		settleCurrentGeneration(t, service, artifactID)
		state, _, held := blockAskRow(t, service, artifactID, "ask-lists")
		if state != "open" || !slices.Equal(held, []model.AskOption{
			{Label: "Switch only", Description: "coqc and rocqchk take a switch"},
			{Label: "Hold", Description: "Wait"},
			{Label: "Both", Description: "Do both"},
		}) {
			t.Fatalf("the ask row is %q listing %#v, want it still open listing the three options", state, held)
		}
	})

	t.Run("a question holding inline code", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, seed)
		settleCurrentGeneration(t, service, artifactID)
		question := "Which build runs `coqc` first?"
		if err := sendAskOptions(service, artifactID, AskBlockEdit{Question: &question}); err != nil {
			t.Fatal(err)
		}
		markdown := liveMarkdownOf(t, service, artifactID)
		if !strings.Contains(markdown, "\nWhich build runs `coqc` first?\n") || strings.Contains(markdown, "\\`") {
			t.Fatalf("the ask reads\n%s\nwant its question's code as code, with no escaped backtick", markdown)
		}
	})

	t.Run("a question sent back as its stored text, inline code included", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		const question = "Which build runs `coqc` first?"
		seedServiceText(t, service, artifactID, strings.Replace(seed, "Which build?", question, 1))
		settleCurrentGeneration(t, service, artifactID)
		held := firstAsk(liveTree(t, service, artifactID))
		versions := latestVersionNumber(t, service, artifactID)
		sent := question
		if err := sendAskOptions(service, artifactID, AskBlockEdit{Question: &sent}); err != nil {
			t.Fatalf("the edit sending the question back as it is stored = %v, want it applied", err)
		}
		if ask := firstAsk(liveTree(t, service, artifactID)); !ask.EqualWithBlockIDs(held) {
			t.Fatal("the edit sending the question back as it is stored rewrote the ask, " +
				"want the very nodes the document held, its question's block ids among them")
		}
		settleCurrentGeneration(t, service, artifactID)
		if latest := latestVersionNumber(t, service, artifactID); latest != versions {
			t.Fatalf("the document stands at version %d after the edit, want the %d it stood at", latest, versions)
		}
	})

	t.Run("an option a doc-edit inserts into the open ask", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, seed)
		settleCurrentGeneration(t, service, artifactID)
		alice := model.Actor{Kind: "user", ID: "alice"}
		if err := joinedWrite(service, func(ctx context.Context) error {
			_, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "insert", After: "Hold: Wait", Markdown: "- Both: Do both"}}, alice, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		settleCurrentGeneration(t, service, artifactID)
		state, _, held := blockAskRow(t, service, artifactID, "ask-lists")
		if state != "open" || !slices.Equal(held, []model.AskOption{
			{Label: "Switch only", Description: "coqc and rocqchk take a switch"},
			{Label: "Hold", Description: "Wait"},
			{Label: "Both", Description: "Do both"},
		}) {
			t.Fatalf("the ask row is %q listing %#v, want it open listing the three options", state, held)
		}
	})

	t.Run("a doc-edit moving an option out of the open ask", func(t *testing.T) {
		tree, err := parseInput("Intro.\n\n" + seed)
		if err != nil {
			t.Fatal(err)
		}
		_, err = applyAlone(tree, model.EditOp{Op: "move", Block: blockIDOfText(t, tree, "Hold: Wait"), Before: "Intro."})
		var invalid *ErrInvalidOp
		if !errors.As(err, &invalid) || !strings.Contains(err.Error(), `open ask "ask-lists"`) {
			t.Fatalf("the move answered %v, want a refusal naming the ask", err)
		}
	})
}

// A doc-edit moving an option out of the options of its owner is refused, naming the owner, where
// the owner is open: the nearest waiting block above the option, with a bullet list between them.
// A move within the owner's options stands, and so does a move of an option whose owner is answered
// or resolved. Each row but one sets the blocks' states on the parsed tree, since a parse of written
// markdown keeps no state, the server's attribute; a block with no state yet is open, as no
// settlement has answered it.
//   - Flat: under a manifest where poll waits and ask does not, an open poll block, an answered one,
//     a resolved one and an ask block; under one where ask and poll both wait, ask first, an open
//     block of each. The whole option list is the block's options too.
//   - Nested, a waiting block in an option of another: the inner block owns its options, whatever
//     the outer block's state or either type; an answered inner block's option moves freely; the
//     outer block owns its own options, the paragraph beside the inner block among them, and the
//     inner block's question, which is that option's content; a non-waiting block in an option is
//     that option's content; a sub-item under an option is the option's.
//   - A direct option stays one: the ask record lists only the direct items of the option list, so
//     an option moved into a sub-list under another option of the same open block, by its
//     paragraph or by its own list item, is refused, whichever option it is, and so is a batch that
//     moves the whole option list under one of its options; an option moved among the direct options
//     stands, and so does a sub-item promoted to one.
//
//nolint:paralleltest // installs pmdoc's process-wide block schema. Both manifests are built from the shipped one before either is installed.
func TestAnOptionMovedOutOfAnOpenBlockOfAWaitingTypeIsRefused(t *testing.T) {
	pollWaits := pmdoctest.WaitingCopySchema("poll")
	bothWait := pmdoctest.WaitingCopySchema("poll")
	at := slices.IndexFunc(bothWait.Types, func(typ pmdoc.BlockTypeSchema) bool { return typ.Name == "ask" })
	bothWait.Types[at].WaitsOnPerson = true
	flat := func(typ string) string {
		return ":::" + typ + "{#lists urgency=\"med\" multiple=\"false\"}\nWhich build?\n\n- Yes: Ship it\n- Hold: Wait\n:::\n"
	}
	nested := func(outer, inner string) string {
		return "::::" + outer + "{#outer urgency=\"med\" multiple=\"false\"}\nWhich store?\n\n- Outer: Kept\n\n  Outer note.\n\n  :::" + inner +
			"{#inner urgency=\"med\" multiple=\"false\"}\n  Which shelf?\n\n  Shelf note.\n\n  - In: Target\n  - In: Other\n  :::\n- Outer: Second\n::::\n"
	}
	subList := ":::ask{#lists urgency=\"med\" multiple=\"false\"}\nWhich build?\n\n- Yes: Ship it\n\n  - detail: A\n  - detail: B\n- Hold: Wait\n:::\n"
	threeOptions := ":::ask{#lists urgency=\"med\" multiple=\"false\"}\nWhich build?\n\n- First: A\n\n  - first: x\n- Middle: B\n- Last: C\n\n  - last: x\n  - last: y\n:::\n"
	open, answered := map[string]string{"lists": "open"}, map[string]string{"lists": "answered"}
	bothOpen := map[string]string{"outer": "open", "inner": "open"}
	type row struct {
		name, markdown string
		states         map[string]string
		// move is the text of the moved block; lift moves instead the nearest node of that type
		// holding it, its list item or its list.
		move   string
		lift   string
		before string
		// refused is the block the refusal names, "" for a move that stands.
		refused string
	}
	for _, manifest := range []struct {
		name    string
		schema  *pmdoc.BlockSchema
		waiting []string
		rows    []row
	}{
		{name: "shipped", waiting: []string{"ask"}, rows: []row{
			{name: "ask in ask, an inner option into the outer list", markdown: nested("ask", "ask"), states: bothOpen, move: "In: Target", before: "Outer: Kept", refused: "inner"},
			{name: "ask in ask, the inner question moved out of both", markdown: nested("ask", "ask"), states: bothOpen, move: "Which shelf?", before: "Intro.", refused: "outer"},
			{name: "ask in ask, the inner question's note moved within the inner block", markdown: nested("ask", "ask"), states: bothOpen, move: "Shelf note.", before: "Which shelf?"},
			{name: "an open ask's option list moved out", markdown: flat("ask"), states: open, move: "Yes: Ship it", lift: "bullet_list", before: "Intro.", refused: "lists"},
			{name: "a sub-item of an option moved out", markdown: subList, states: open, move: "detail: B", before: "Intro.", refused: "lists"},
			{name: "a sub-item of an option moved within it", markdown: subList, states: open, move: "detail: B", before: "detail: A"},
			{name: "an option moved into a sub-list under another option", markdown: subList, states: open, move: "Hold: Wait", before: "detail: A", refused: "lists"},
			{name: "an option moved by its own list item into a sub-list under another option", markdown: subList, states: open, move: "Hold: Wait", lift: "list_item", before: "detail: A", refused: "lists"},
			{name: "an option moved among the direct options", markdown: subList, states: open, move: "Hold: Wait", before: "Yes: Ship it"},
			{name: "a sub-item promoted to a direct option", markdown: subList, states: open, move: "detail: B", before: "Hold: Wait"},
			{name: "the first of three options, with its sub-list, moved under the last option's sub-list", markdown: threeOptions, states: open, move: "First: A", lift: "list_item", before: "last: x", refused: "lists"},
		}},
		{name: "poll waits", schema: &pollWaits, waiting: []string{"poll"}, rows: []row{
			{name: "an open poll's option moved out", markdown: flat("poll"), states: open, move: "Hold: Wait", before: "Intro.", refused: "lists"},
			{name: "an open poll's option list moved out", markdown: flat("poll"), states: open, move: "Yes: Ship it", lift: "bullet_list", before: "Intro.", refused: "lists"},
			{name: "a poll with no state yet, its option moved out", markdown: flat("poll"), move: "Hold: Wait", before: "Intro.", refused: "lists"},
			{name: "an answered poll's option moved out", markdown: flat("poll"), states: answered, move: "Hold: Wait", before: "Intro."},
			{name: "a resolved poll's option moved out", markdown: flat("poll"), states: map[string]string{"lists": "resolved"}, move: "Hold: Wait", before: "Intro."},
			{name: "an open poll's option moved within", markdown: flat("poll"), states: open, move: "Hold: Wait", before: "Yes: Ship it"},
			{name: "an ask's option moved out", markdown: flat("ask"), states: open, move: "Hold: Wait", before: "Intro."},
			{name: "an ask in a poll's option, its option moved out", markdown: nested("poll", "ask"), states: bothOpen, move: "In: Target", before: "Intro.", refused: "outer"},
		}},
		{name: "ask and poll wait", schema: &bothWait, waiting: []string{"ask", "poll"}, rows: []row{
			{name: "an open ask's option moved out", markdown: flat("ask"), states: open, move: "Hold: Wait", before: "Intro.", refused: "lists"},
			{name: "an open poll's option moved out", markdown: flat("poll"), states: open, move: "Hold: Wait", before: "Intro.", refused: "lists"},
			{name: "an open ask's option moved within", markdown: flat("ask"), states: open, move: "Hold: Wait", before: "Yes: Ship it"},
			{name: "an open poll's option moved within", markdown: flat("poll"), states: open, move: "Hold: Wait", before: "Yes: Ship it"},
			{name: "ask in poll, an inner option into the outer list", markdown: nested("poll", "ask"), states: bothOpen, move: "In: Target", before: "Outer: Kept", refused: "inner"},
			{name: "poll in ask, an inner option into the outer list", markdown: nested("ask", "poll"), states: bothOpen, move: "In: Target", before: "Outer: Kept", refused: "inner"},
			{name: "ask in poll, an inner option moved within", markdown: nested("poll", "ask"), states: bothOpen, move: "In: Other", before: "In: Target"},
			{name: "ask in poll, the outer option's paragraph beside it moved out", markdown: nested("poll", "ask"), states: bothOpen, move: "Outer note.", before: "Intro.", refused: "outer"},
			{name: "ask in poll, an outer option into the inner list", markdown: nested("poll", "ask"), states: bothOpen, move: "Outer: Second", before: "In: Target", refused: "outer"},
			{name: "an answered ask in an open poll, its option moved out", markdown: nested("poll", "ask"), states: map[string]string{"outer": "open", "inner": "answered"}, move: "In: Target", before: "Intro."},
			{name: "an answered ask in an open poll, its option into the outer list", markdown: nested("poll", "ask"), states: map[string]string{"outer": "open", "inner": "answered"}, move: "In: Target", before: "Outer: Kept"},
			{name: "an open ask in an answered poll, its option into the outer list", markdown: nested("poll", "ask"), states: map[string]string{"outer": "answered", "inner": "open"}, move: "In: Target", before: "Outer: Kept", refused: "inner"},
		}},
	} {
		t.Run(manifest.name, func(t *testing.T) {
			if manifest.schema != nil {
				pmdoctest.UseBlockSchema(t, *manifest.schema)
			}
			if types := pmdoc.WaitingTypes(); !slices.Equal(types, manifest.waiting) {
				t.Fatalf("the waiting types are %q, want %q", types, manifest.waiting)
			}
			for _, row := range manifest.rows {
				tree, err := parseInput("Intro.\n\n" + row.markdown)
				if err != nil {
					t.Fatalf("%s: %v", row.name, err)
				}
				for id, state := range row.states {
					held := typedBlockWithID(tree, id)
					if held == nil {
						t.Fatalf("%s: the parsed tree holds no block %s", row.name, id)
					}
					pmdoc.AskOf(held).SetState(pmdoc.AskState(state))
				}
				moved := blockIDOfText(t, tree, row.move)
				if row.lift != "" {
					path, err := pmdoc.BlockPathOf(tree, moved)
					if err != nil {
						t.Fatalf("%s: %v", row.name, err)
					}
					at := len(path.Path) - 1
					for at >= 0 && path.Path[at].Type != row.lift {
						at--
					}
					if at < 0 || path.Path[at].ID == "" {
						t.Fatalf("%s: no %s with an id holds %q", row.name, row.lift, row.move)
					}
					moved = path.Path[at].ID
				}
				_, err = applyAlone(tree, model.EditOp{Op: "move", Block: moved, Before: row.before})
				var invalid *ErrInvalidOp
				switch {
				case row.refused != "" && (!errors.As(err, &invalid) || !strings.Contains(err.Error(), fmt.Sprintf("open ask %q", row.refused))):
					t.Errorf("%s: the move answered %v, want a refusal naming the block %s", row.name, err, row.refused)
				case row.refused == "" && err != nil:
					t.Errorf("%s: the move answered %v, want it applied", row.name, err)
				}
			}
		})
	}
	// A batch can keep the owner at each move and still take its direct options away: the second
	// question paragraph retyped to a callout, Beta's sub-list moved before it, into the ask, then
	// the whole option list moved under that sub-list's first item, which leaves the ask only the
	// sub-list's items as options.
	t.Run("the option list moved under one of its own sub-items in a batch", func(t *testing.T) {
		tree, err := parseInput("Intro.\n\n:::ask{#lists urgency=\"med\" multiple=\"false\"}\nQuestion one.\n\nQuestion two.\n\n- Alpha: Keep\n- Beta: Keep\n\n  - detail: A\n  - detail: B\n- Gamma: Drop\n:::\n")
		if err != nil {
			t.Fatal(err)
		}
		pmdoc.AskOf(typedBlockWithID(tree, "lists")).SetState(pmdoc.AskStateOpen)
		detail := blockIDOfText(t, tree, "detail: A")
		path, err := pmdoc.BlockPathOf(tree, detail)
		if err != nil {
			t.Fatal(err)
		}
		var lists []string
		for _, entry := range path.Path {
			if entry.Type == "bullet_list" {
				lists = append(lists, entry.ID)
			}
		}
		if len(lists) != 2 {
			t.Fatalf("detail: A stands in lists %q, want the option list and Beta's sub-list", lists)
		}
		question := blockIDOfText(t, tree, "Question two.")
		_, err = applyOperations(tree, []model.EditOp{
			{Op: "retype", Block: question, Type: "callout", Attributes: map[string]any{"kind": "warning"}},
			{Op: "move", Block: lists[1], Before: "block:" + question},
			{Op: "move", Block: lists[0], After: "block:" + detail},
			{Op: "move", Block: question, Before: "Intro."},
		})
		var invalid *ErrInvalidOp
		if !errors.As(err, &invalid) || !strings.Contains(err.Error(), "operation 2:") || !strings.Contains(err.Error(), `open ask "lists"`) {
			t.Fatalf("the batch answered %v, want its third operation refused naming the block lists", err)
		}
	})
}

// typedBlockWithID is the block of tree carrying id, whatever its type, or nil.
func typedBlockWithID(tree *pmdoc.Node, id string) *pmdoc.Node {
	var found *pmdoc.Node
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() == id {
			found = node
		}
		return found == nil
	})
	return found
}

// An ask edit takes every part it keeps as the block holds it. An ask block an older edit wrote,
// whose question and first option hold backticks stored as text (main's edit-ask before INFRA-4345
// R4, dispatch://INFRA-2374), takes an edit that sends those parts back as the row reads them or as
// their stored line; a stored line holding bold, an escape or a link, sent back as stored, is that
// option unchanged. Each edit keeps the line the document held, and an option it adds is added.
func TestAnAskEditKeepsWhatItsBlockAlreadyHolds(t *testing.T) {
	t.Parallel()
	const legacy = ":::ask{#ask-lists urgency=\"med\" multiple=\"false\" state=\"open\"}\n" +
		"Which build runs \\`coqc\\` first?\n\n- Switch only: \\`coqc\\` takes a switch\n- Hold: Wait\n:::\n"
	withLine := func(line string) string {
		return ":::ask{#ask-lists urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich build?\n\n- " + line + "\n- Hold: Wait\n:::\n"
	}
	hold := model.AskOption{Label: "Hold", Description: "Wait"}
	both := model.AskOption{Label: "Both", Description: "Do both"}
	sendOptions := func(options ...model.AskOption) AskBlockEdit {
		return AskBlockEdit{Options: &options}
	}
	question := "Which build runs `coqc` first?"
	for _, test := range []struct {
		name, seed, kept string // kept opens the document's line the edit leaves as it was
		edit             AskBlockEdit
		added            bool
	}{
		{"an option added beside one sent as the row reads it", legacy, "- Switch only:",
			sendOptions(model.AskOption{Label: "Switch only", Description: "`coqc` takes a switch"}, hold, both), true},
		{"an option added beside one sent as its stored line", legacy, "- Switch only:",
			sendOptions(model.AskOption{Label: "Switch only", Description: "\\`coqc\\` takes a switch"}, hold, both), true},
		{"the question sent back as the row reads it", legacy, "Which build runs", AskBlockEdit{Question: &question}, false},
		{"the options sent back as the row reads them", legacy, "- Switch only:",
			sendOptions(model.AskOption{Label: "Switch only", Description: "`coqc` takes a switch"}, hold), false},
		{"a line holding bold and code, sent as stored", withLine("Switch only: **fast** `coqc` takes a switch"), "- Switch only:",
			sendOptions(model.AskOption{Label: "Switch only", Description: "**fast** `coqc` takes a switch"}, hold, both), true},
		{"a line holding an escape, sent as stored", withLine("Price: 5\\*3 each"), "- Price:",
			sendOptions(model.AskOption{Label: "Price", Description: "5\\*3 each"}, hold, both), true},
		{"a line holding a link, sent as stored", withLine("Docs: see [the guide](https://e.test/g)"), "- Docs:",
			sendOptions(model.AskOption{Label: "Docs", Description: "see [the guide](https://e.test/g)"}, hold, both), true},
	} {
		t.Run(test.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, test.seed)
			settleCurrentGeneration(t, service, artifactID)
			before := liveMarkdownOf(t, service, artifactID)
			kept := ""
			for _, line := range strings.SplitAfter(before, "\n") {
				if strings.HasPrefix(line, test.kept) {
					kept = line
				}
			}
			if kept == "" {
				t.Fatalf("the seeded ask reads\n%s\nwith no line opening %q", before, test.kept)
			}
			if err := sendAskOptions(service, artifactID, test.edit); err != nil {
				t.Fatalf("the edit = %v, want it applied", err)
			}
			after := liveMarkdownOf(t, service, artifactID)
			if !strings.Contains(after, kept) || test.added != strings.Contains(after, "- Both: Do both\n") {
				t.Fatalf("the ask reads\n%s\nwant it to keep %q, and to hold the added option: %t", after, kept, test.added)
			}
		})
	}

	t.Run("a backtick its backslash escapes", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, withLine("Switch only: a switch"))
		settleCurrentGeneration(t, service, artifactID)
		literal := model.AskOption{Label: "Literal", Description: "type \\`coqc\\` as is"}
		if err := sendAskOptions(service, artifactID, sendOptions(model.AskOption{Label: "Switch only", Description: "a switch"}, hold, literal)); err != nil {
			t.Fatalf("the edit = %v, want it applied", err)
		}
		settleCurrentGeneration(t, service, artifactID)
		if _, _, held := blockAskRow(t, service, artifactID, "ask-lists"); len(held) != 3 || held[2] != (model.AskOption{Label: "Literal", Description: "type `coqc` as is"}) {
			t.Fatalf("the ask row lists %#v, want the third option to read the backticks as text, without their backslashes", held)
		}
	})
}

// Settlement's restore of a decided wording writes the decided row's text as text: the row reads a
// code span as its code alone, so a backtick in it was text in the block, and is written so. A
// block whose decided option holds such a backtick, and whose line a person changed, gets its
// decided wording back.
func TestADecidedWordingHoldingABacktickIsWrittenBackAsText(t *testing.T) {
	t.Parallel()
	tree, err := parseInput(":::ask{#ask-lists urgency=\"med\" multiple=\"false\" state=\"open\"}\n" +
		"Which build runs \\`coqc\\` first?\n\n- Switch only: \\`coqc\\` takes a switch\n- Hold: Wait\n:::\n")
	if err != nil {
		t.Fatal(err)
	}
	ask := firstAsk(tree)
	current, err := parseAskBlock(ask)
	if err != nil {
		t.Fatal(err)
	}
	decided := model.Ask{Question: current.question, Options: current.options, Multiple: current.multiple, Urgency: current.urgency}
	if decided.Options[0].Description != "`coqc` takes a switch" {
		t.Fatalf("the decided first option reads %q, want its backticks as text", decided.Options[0].Description)
	}
	changed := 0
	var change func(node *pmdoc.Node)
	change = func(node *pmdoc.Node) {
		if node.Type == "text" && strings.Contains(node.Text, "takes a switch") {
			node.Text = "Switch only: a person changed this"
			changed++
		}
		for _, child := range node.Children {
			change(child)
		}
	}
	change(ask)
	if changed != 1 {
		t.Fatalf("changed %d text nodes, want the one of the first option", changed)
	}
	if wrote, err := writeDecidedWording(testSearches(), ask, decided); err != nil || !wrote {
		t.Fatalf("writeDecidedWording = %t, %v, want the decided wording written back", wrote, err)
	}
	if restored, err := parseAskBlock(ask); err != nil || !restored.asks(model.NewAskEditPrevious(decided)) {
		t.Fatalf("the block reads %#v (%v), want the decided wording", restored.options, err)
	}
}
