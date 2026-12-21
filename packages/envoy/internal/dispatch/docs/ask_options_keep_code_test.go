package docs

import (
	"context"
	"errors"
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

// Under a manifest where poll waits on a person and ask does not, a doc-edit moving an option out
// of an open poll block is refused, naming the block, as it is for an open ask block under the
// shipped manifest; a move within the poll block's options stands, and so does a move out of an
// ask block, which waits on nobody there.
func TestAnOptionMovedOutOfAnOpenBlockOfAWaitingTypeIsRefused(t *testing.T) {
	// Not parallel: installs pmdoc's process-wide block schema.
	pmdoctest.UseBlockSchema(t, pmdoctest.WaitingCopySchema("poll"))
	block := func(typ string) string {
		return ":::" + typ + "{#lists urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich build?\n\n- Yes: Ship it\n- Hold: Wait\n:::\n"
	}
	for _, row := range []struct {
		name, typ, before string
		refused           bool
	}{
		{name: "out of the open poll block", typ: "poll", before: "Intro.", refused: true},
		{name: "within the open poll block's options", typ: "poll", before: "Yes: Ship it"},
		{name: "out of an ask block, which waits on nobody", typ: "ask", before: "Intro."},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := parseInput("Intro.\n\n" + block(row.typ))
			if err != nil {
				t.Fatal(err)
			}
			option := blockIDOfText(t, tree, "Hold: Wait")
			out, err := applyAlone(tree, model.EditOp{Op: "move", Block: option, Before: row.before})
			var invalid *ErrInvalidOp
			switch held := blockWithID(out, "lists", row.typ); {
			case row.refused && (!errors.As(err, &invalid) || !strings.Contains(err.Error(), `open ask "lists"`)):
				t.Fatalf("the move answered %v, want a refusal naming the block lists", err)
			case !row.refused && err != nil:
				t.Fatalf("the move answered %v, want it applied", err)
			case !row.refused && row.typ == "poll" && (held == nil || !holdsBlockID(held, option)):
				t.Fatal("the move within the poll block's options left the option outside the block")
			}
		})
	}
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
	if wrote, err := writeDecidedWording(ask, decided); err != nil || !wrote {
		t.Fatalf("writeDecidedWording = %t, %v, want the decided wording written back", wrote, err)
	}
	if restored, err := parseAskBlock(ask); err != nil || !restored.asks(model.NewAskEditPrevious(decided)) {
		t.Fatalf("the block reads %#v (%v), want the decided wording", restored.options, err)
	}
}
