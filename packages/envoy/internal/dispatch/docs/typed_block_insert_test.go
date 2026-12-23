package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const typedInsertFixture = ":::requirement{#r1}\nThe read succeeds.\n:::\n\n" +
	":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich transport?\n\n- NATS\n- HTTP\n:::\n\n" +
	":::check{#k1 serves=\"dispatch://CORE-1/spec#b-r1\" surface=\"cli\" run=\"go test ./...\"}\nThe read returns 200.\n:::\n\n" +
	":::callout{#c1 kind=\"note\"}\n- one\n- two\n:::\n\n" +
	"After.\n"

func TestAnInsertLandsInsideTheTypedBlockHoldingItsAnchor(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		op       func(t *testing.T, tree *pmdoc.Node) model.EditOp
		old, new string
	}{
		{
			name: "after a requirement's paragraph, by its block",
			op: func(t *testing.T, tree *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", After: "block:" + blockIDOfText(t, tree, "The read succeeds."), Markdown: "Within a second."}
			},
			old: "The read succeeds.\n:::\n", new: "The read succeeds.\n\nWithin a second.\n:::\n",
		},
		{
			name: "before a requirement's paragraph, by its block",
			op: func(t *testing.T, tree *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", Before: "block:" + blockIDOfText(t, tree, "The read succeeds."), Markdown: "First."}
			},
			old: "{#r1}\nThe read succeeds.\n", new: "{#r1}\nFirst.\n\nThe read succeeds.\n",
		},
		{
			name: "after a requirement's paragraph, by a quote of it",
			op: func(*testing.T, *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", After: "read succeeds", Markdown: "Within a second."}
			},
			old: "The read succeeds.\n:::\n", new: "The read succeeds.\n\nWithin a second.\n:::\n",
		},
		{
			name: "after an ask's question",
			op: func(t *testing.T, tree *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", After: "block:" + blockIDOfText(t, tree, "Which transport?"), Markdown: "The one the daemon holds."}
			},
			old: "Which transport?\n\n- NATS", new: "Which transport?\n\nThe one the daemon holds.\n\n- NATS",
		},
		{
			name: "an option after an ask's option",
			op: func(t *testing.T, tree *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", After: "block:" + blockIDOfText(t, tree, "NATS"), Markdown: "- gRPC"}
			},
			old: "- NATS\n- HTTP\n", new: "- NATS\n- gRPC\n- HTTP\n",
		},
		{
			name: "after a check's paragraph",
			op: func(t *testing.T, tree *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", After: "block:" + blockIDOfText(t, tree, "The read returns 200."), Markdown: "Within a second."}
			},
			old: "The read returns 200.\n:::\n", new: "The read returns 200.\n\nWithin a second.\n:::\n",
		},
		{
			name: "a paragraph after the text of an item of a callout's list",
			op: func(t *testing.T, tree *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", After: "block:" + blockIDOfText(t, tree, "one"), Markdown: "Noted."}
			},
			old: "- one\n- two\n:::\n", new: "- one\n\n  Noted.\n- two\n:::\n",
		},
		{
			name: "after a paragraph at the document's level",
			op: func(t *testing.T, tree *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", After: "block:" + blockIDOfText(t, tree, "After."), Markdown: "Closing."}
			},
			old: "After.\n", new: "After.\n\nClosing.\n",
		},
		{
			name: "after a requirement's own block",
			op: func(*testing.T, *pmdoc.Node) model.EditOp {
				return model.EditOp{Op: "insert", After: "block:r1", Markdown: "Beside it."}
			},
			old: "The read succeeds.\n:::\n\n", new: "The read succeeds.\n:::\n\nBeside it.\n\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(typedInsertFixture)
			if err != nil {
				t.Fatal(err)
			}
			before, err := renderTree(tree)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(before, test.old) {
				t.Fatalf("the fixture renders %q, which holds no %q", before, test.old)
			}
			out, err := applyAlone(tree, test.op(t, tree))
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := renderTree(out)
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Replace(before, test.old, test.new, 1); markdown != want {
				t.Fatalf("after the insert = %q, want %q", markdown, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAnInsertATypedBlocksRuleCannotHoldIsRefused(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, text, markdown, holder string
		before, list                 bool
		rule                         pmdoc.BlockContentRule
		broken, says                 string
	}{
		{
			name: "a heading in a requirement", text: "The read succeeds.", markdown: "## Latency",
			holder: "r1", rule: pmdoc.BlockContentParagraphs, broken: "a heading",
			says: `lands inside the requirement block "r1", whose content rule, paragraph+, cannot hold a heading there; write what that rule holds there, or anchor the insert on the requirement block itself (after: "block:r1") to write the markdown beside it`,
		},
		{
			name: "a list in a check", text: "The read returns 200.", markdown: "- one more", before: true,
			holder: "k1", rule: pmdoc.BlockContentParagraphs, broken: "a bullet list",
			says: `(before: "block:k1")`,
		},
		{
			name: "a paragraph after an ask's options", text: "HTTP", list: true, markdown: "Pick one by Friday.",
			holder: "a1", rule: pmdoc.BlockContentParagraphsOptionalBulletList, broken: "a paragraph after its options",
			says: `cannot hold a paragraph after its options there`,
		},
		{
			name: "a second option list after an ask's question", text: "Which transport?", markdown: "- gRPC",
			holder: "a1", rule: pmdoc.BlockContentParagraphsOptionalBulletList, broken: "a second bullet list",
			says: `cannot hold a second bullet list there`,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(typedInsertFixture)
			if err != nil {
				t.Fatal(err)
			}
			anchor := "block:" + blockIDOfText(t, tree, test.text)
			if test.list {
				anchor = "block:" + listIDOfText(t, tree, test.text)
			}
			op := model.EditOp{Op: "insert", After: anchor, Markdown: test.markdown}
			field := "after"
			if test.before {
				op, field = model.EditOp{Op: "insert", Before: anchor, Markdown: test.markdown}, "before"
			}
			_, err = applyAlone(tree, op)
			var refusal *ErrInsertDoesNotFit
			if !errors.As(err, &refusal) {
				t.Fatalf("insert of %q at %q: error = %v, want ErrInsertDoesNotFit", test.markdown, test.text, err)
			}
			if refusal.Field != field || refusal.Anchor != anchor || refusal.HolderID != test.holder || refusal.Rule != test.rule || refusal.Broken != test.broken {
				t.Fatalf("refusal = %+v, want %s %q in %q under %s, broken by %s", refusal, field, anchor, test.holder, test.rule, test.broken)
			}
			if !isEditRefusal(err) {
				t.Fatalf("isEditRefusal(%v) = false: the route would bury the refusal", err)
			}
			if !strings.Contains(err.Error(), test.says) || !strings.Contains(err.Error(), "insert "+field+" "+`"`+anchor+`"`) {
				t.Fatalf("refusal = %q, want it to name the anchor and say %q", err.Error(), test.says)
			}
		})
	}
}

const readingFixture = "Moved.\n\n::::decision{#d1}\nWe ship on Friday.\n\n" +
	":::reading{#r1}\nThe agent reads it as Friday.\n:::\n\n:::reading{#r2}\nThe agent reads it as Monday.\n:::\n::::\n\n" +
	"::::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich day?\n\n- Friday\n- Monday\n\n:::reading{#r3}\nThe agent reads it as Sunday.\n:::\n::::\n\n" +
	"After.\n"

const readingHeadingFixture = "## Latency\n\n::::decision{#d1}\nWe ship on Friday.\n\n" +
	":::reading{#r1}\nThe agent reads it as Friday.\n:::\n\n:::reading{#r2}\nThe agent reads it as Monday.\n:::\n::::\n"

const freeTextAskFixture = "::::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich day?\n\n" +
	":::reading{#r4}\nThe agent reads it as Friday.\n:::\n\n:::reading{#r5}\nThe agent reads it as Monday.\n:::\n::::\n"

const nestedDecisionFixture = ":::::decision{#d1}\nOuter.\n\n::::decision{#d8}\nWe ship on Friday.\n\n" +
	":::reading{#r1}\nThe agent reads it as Friday.\n:::\n\n:::reading{#r2}\nThe agent reads it as Monday.\n:::\n::::\n:::::\n"

func readingOutline(blocks []*pmdoc.Node) string {
	parts := make([]string, len(blocks))
	for index, block := range blocks {
		switch block.Type {
		case "paragraph":
			parts[index] = pmdoc.TextContent(block)
		case "heading":
			parts[index] = "# " + pmdoc.TextContent(block)
		case "bullet_list":
			items := make([]string, len(block.Children))
			for at, item := range block.Children {
				items[at] = "- " + pmdoc.TextContent(item)
			}
			parts[index] = strings.Join(items, " ")
		default:
			parts[index] = block.ID() + "[" + readingOutline(block.Children) + "]"
		}
	}
	return strings.Join(parts, " | ")
}

func readingAnswer(tree *pmdoc.Node, err error) string {
	var doesNotFit *ErrInsertDoesNotFit
	var invalid *ErrInvalidOp
	switch {
	case err == nil:
		return readingOutline(tree.Children)
	case errors.As(err, &doesNotFit):
		return "INSERT_DOES_NOT_FIT"
	case errors.As(err, &invalid):
		return "INVALID_OP"
	}
	return err.Error()
}

var namedAnchor = regexp.MustCompile(`\((after|before): "block:([^"]*)"\)`)

// If this test fails because it is brittle, delete it.
func TestAWriteIntoABlockClosingWithReadingsIsWeighedOverItsContent(t *testing.T) {
	t.Parallel()
	tree, err := pmdoc.ParseRendering(readingFixture)
	if err != nil {
		t.Fatal(err)
	}
	decisionText := "block:" + blockIDOfText(t, tree, "We ship on Friday.")
	firstReadingText := "block:" + blockIDOfText(t, tree, "The agent reads it as Friday.")
	lastReadingText := "block:" + blockIDOfText(t, tree, "The agent reads it as Monday.")
	askReadingText := "block:" + blockIDOfText(t, tree, "The agent reads it as Sunday.")
	question := "block:" + blockIDOfText(t, tree, "Which day?")
	movedBlock := blockIDOfText(t, tree, "Moved.")
	headed, err := pmdoc.ParseRendering(readingHeadingFixture)
	if err != nil {
		t.Fatal(err)
	}
	headingBlock := blockIDOfText(t, headed, "Latency")
	headedReadingText := "block:" + blockIDOfText(t, headed, "The agent reads it as Monday.")
	freeText, err := pmdoc.ParseRendering(freeTextAskFixture)
	if err != nil {
		t.Fatal(err)
	}
	withAsk, err := pmdoc.ParseRendering(readingHeadingFixture + "\n" + freeTextAskFixture)
	if err != nil {
		t.Fatal(err)
	}
	enclosed, err := pmdoc.ParseRendering(nestedDecisionFixture)
	if err != nil {
		t.Fatal(err)
	}
	enclosed.Children[0].Children[1].SetID("d1")
	long := strings.Repeat("a", contracts.DispatchEventBodyMax)
	longFirst, err := pmdoc.ParseRendering(long + "\n\n" + freeTextAskFixture)
	if err != nil {
		t.Fatal(err)
	}
	longBlock := blockIDOfText(t, longFirst, long)
	const limit = contracts.DispatchEventBodyMax
	longAsk := AskWordingUnits("Which day?\n\n"+long, nil)
	const (
		moved, decided, asked, options, closing = "Moved.", "We ship on Friday.", "Which day?", "- Friday - Monday", "After."
		r1, r2, r3                              = "r1[The agent reads it as Friday.]", "r2[The agent reads it as Monday.]", "r3[The agent reads it as Sunday.]"
		r4, r5, r9                              = "r4[The agent reads it as Friday.]", "r5[The agent reads it as Monday.]", "r9[The agent reads it as Tuesday.]"
		said, kept, heading, sunday             = "And say so.", "Kept.", "# Latency", "- Sunday"
		reading                                 = ":::reading{#r9}\nThe agent reads it as Tuesday.\n:::"
		askRule                                 = pmdoc.BlockContentParagraphsOptionalBulletList
	)
	outline := func(blocks ...string) string { return strings.Join(blocks, " | ") }
	d1 := func(children ...string) string { return "d1[" + outline(children...) + "]" }
	a1 := func(children ...string) string { return "a1[" + outline(children...) + "]" }
	a2 := func(children ...string) string { return "a2[" + outline(children...) + "]" }
	decision, theAsk, freeTextAsk := d1(decided, r1, r2), a1(asked, options, r3), a2(asked, r4, r5)
	const (
		repeatsAsk, ownID = ":::callout{#a2 kind=\"note\"}\nRepeated.\n:::", ":::callout{#c9 kind=\"note\"}\nRepeated.\n:::"
		outer, callout    = "Outer.", "c9[Repeated.]"
	)
	type followed struct {
		field, block, want string
	}
	for _, test := range []struct {
		name                  string
		tree                  *pmdoc.Node
		ops                   []model.EditOp
		want, main, why       string
		holder                string
		rule                  pmdoc.BlockContentRule
		broken, says, saysNot string
		follow                []followed
	}{
		{
			name: "a paragraph after the decision's paragraph",
			ops:  []model.EditOp{{Op: "insert", After: decisionText, Markdown: said}},
			want: outline(moved, d1(decided, said, r1, r2), theAsk, closing),
			main: outline(moved, decision, said, theAsk, closing),
			why:  "main writes the paragraph beside the decision, at the document's level; R3 lands it beside the decision's paragraph, inside the decision, ahead of its readings",
		},
		{
			name: "a paragraph before the decision's first reading",
			ops:  []model.EditOp{{Op: "insert", Before: "block:r1", Markdown: said}},
			want: outline(moved, d1(decided, said, r1, r2), theAsk, closing),
			main: outline(moved, said, decision, theAsk, closing),
			why:  "main writes the paragraph before the decision, at the document's level; R3 lands it beside the first reading, inside the decision, ahead of its readings",
		},
		{
			name: "a paragraph after the decision's first reading, between its readings",
			ops:  []model.EditOp{{Op: "insert", After: "block:r1", Markdown: said}},
			want: "INSERT_DOES_NOT_FIT", main: outline(moved, decision, said, theAsk, closing),
			why:    "main writes the paragraph beside the decision, where the anchor on the decision the refusal names writes it too; R3 lands it in the decision, whose rule cannot hold it after a reading",
			holder: "d1", rule: pmdoc.BlockContentBlocks, broken: "a reading",
			says: `insert after "block:r1" lands inside the decision block "d1", after its reading "r1", and the readings it closes with stand last, after its content; anchor the insert on that reading (before: "block:r1") to write the markdown ahead of them, or anchor the insert on the decision block itself (after: "block:d1") to write the markdown beside it`,
			follow: []followed{
				{field: "before", block: "r1", want: outline(moved, d1(decided, said, r1, r2), theAsk, closing)},
				{field: "after", block: "d1", want: outline(moved, decision, said, theAsk, closing)},
			},
		},
		{
			name: "a paragraph after the decision's last reading",
			ops:  []model.EditOp{{Op: "insert", After: "block:r2", Markdown: said}},
			want: "INSERT_DOES_NOT_FIT", main: outline(moved, decision, said, theAsk, closing),
			why:    "main writes the paragraph beside the decision, where the anchor on the decision the refusal names writes it too; R3 lands it in the decision, whose rule cannot hold it after a reading",
			holder: "d1", rule: pmdoc.BlockContentBlocks, broken: "a reading",
			says: `insert after "block:r2" lands inside the decision block "d1", after its reading "r1", and the readings it closes with stand last, after its content; anchor the insert on that reading (before: "block:r1") to write the markdown ahead of them, or anchor the insert on the decision block itself (after: "block:d1") to write the markdown beside it`,
			follow: []followed{
				{field: "before", block: "r1", want: outline(moved, d1(decided, said, r1, r2), theAsk, closing)},
				{field: "after", block: "d1", want: outline(moved, decision, said, theAsk, closing)},
			},
		},
		{
			name: "a reading after the decision's first reading, between its readings",
			ops:  []model.EditOp{{Op: "insert", After: "block:r1", Markdown: reading}},
			want: outline(moved, d1(decided, r1, r9, r2), theAsk, closing), main: "INVALID_OP",
			why: "main reads the reading at the document's level, where it writes the insert, and refuses it there; R3 lands it beside the first reading, inside the decision, among the readings it closes with",
		},
		{
			name: "a reading before the decision's first reading",
			ops:  []model.EditOp{{Op: "insert", Before: "block:r1", Markdown: reading}},
			want: outline(moved, d1(decided, r9, r1, r2), theAsk, closing), main: "INVALID_OP",
			why: "main reads the reading at the document's level, where it writes the insert, and refuses it there; R3 lands it beside the first reading, inside the decision, first of the readings it closes with",
		},
		{
			name: "a reading after the decision's last reading",
			ops:  []model.EditOp{{Op: "insert", After: "block:r2", Markdown: reading}},
			want: outline(moved, d1(decided, r1, r2, r9), theAsk, closing), main: "INVALID_OP",
			why: "main reads the reading at the document's level, where it writes the insert, and refuses it there; R3 lands it beside the last reading, inside the decision, last of the readings it closes with",
		},
		{
			name: "a reading after the decision's paragraph",
			ops:  []model.EditOp{{Op: "insert", After: decisionText, Markdown: reading}},
			want: outline(moved, d1(decided, r9, r1, r2), theAsk, closing), main: "INVALID_OP",
			why: "main reads the reading at the document's level, where it writes the insert, and refuses it there; R3 lands it beside the decision's paragraph, inside the decision, at the end of its content, ahead of its readings",
		},
		{
			name: "a paragraph and a reading after the decision's first reading",
			ops:  []model.EditOp{{Op: "insert", After: "block:r1", Markdown: said + "\n\n" + reading}},
			want: "INSERT_DOES_NOT_FIT", main: "INVALID_OP",
			why:    "main reads the reading at the document's level and refuses it there; R3 lands both in the decision, whose rule cannot hold the paragraph after a reading, and names only the anchor before the first reading, since no anchor outside the decision writes a reading",
			holder: "d1", rule: pmdoc.BlockContentBlocks, broken: "a reading",
			says:    `insert after "block:r1" lands inside the decision block "d1", after its reading "r1", and the readings it closes with stand last, after its content; anchor the insert on that reading (before: "block:r1") to write the markdown ahead of them`,
			saysNot: `(after: "block:d1")`,
			follow:  []followed{{field: "before", block: "r1", want: outline(moved, d1(decided, said, r9, r1, r2), theAsk, closing)}},
		},
		{
			name: "a reading before the decision's paragraph",
			ops:  []model.EditOp{{Op: "insert", Before: decisionText, Markdown: reading}},
			want: "INSERT_DOES_NOT_FIT", main: "INVALID_OP",
			why:    "main reads the reading at the document's level and refuses it there; R3 lands it in the decision, whose rule cannot hold a reading ahead of its content, and names no anchor, since no anchor outside the decision writes a reading",
			holder: "d1", rule: pmdoc.BlockContentBlocks, broken: "a reading",
			says:    `lands inside the decision block "d1", whose content rule, block+, cannot hold a reading there; write what that rule holds there; a reading stands only at the end of the decision block, after its content, and nowhere outside it`,
			saysNot: `(before: "block:d1")`,
		},
		{
			name: "a heading beside the decision",
			ops:  []model.EditOp{{Op: "insert", After: "block:d1", Markdown: "## Latency"}},
			want: outline(moved, decision, heading, theAsk, closing), main: outline(moved, decision, heading, theAsk, closing),
		},
		{
			name: "a heading inside the decision's last reading",
			ops:  []model.EditOp{{Op: "insert", After: lastReadingText, Markdown: "## Latency"}},
			want: "INSERT_DOES_NOT_FIT", main: outline(moved, decision, heading, theAsk, closing),
			why:    "main writes the heading beside the decision, where the anchor the refusal names writes it too; R3 lands it in the reading, which holds paragraphs alone",
			holder: "r2", rule: pmdoc.BlockContentParagraphs, broken: "a heading",
			says:   `lands inside the reading block "r2", whose content rule, paragraph+, cannot hold a heading there; write what that rule holds there, or anchor the insert on the decision block holding it (after: "block:d1") to write the markdown beside that block`,
			follow: []followed{{field: "after", block: "d1", want: outline(moved, decision, heading, theAsk, closing)}},
		},
		{
			name: "a heading moved into the decision's last reading",
			tree: headed,
			ops:  []model.EditOp{{Op: "move", Block: headingBlock, After: headedReadingText}},
			want: "INSERT_DOES_NOT_FIT", main: outline(decision, heading),
			why:    "main lands the heading beside the decision, where the anchor the refusal names lands it too; R3 lands it in the reading, which holds paragraphs alone",
			holder: "r2", rule: pmdoc.BlockContentParagraphs, broken: "a heading",
			says:   `lands inside the reading block "r2", whose content rule, paragraph+, cannot hold a heading there; anchor the move on the decision block holding it (after: "block:d1") to land the block beside that block`,
			follow: []followed{{field: "after", block: "d1", want: outline(decision, heading)}},
		},
		{
			name: "a block moved before the decision's first reading",
			ops:  []model.EditOp{{Op: "move", Block: movedBlock, Before: "block:r1"}},
			want: outline(d1(decided, moved, r1, r2), theAsk, closing), main: outline(moved, decision, theAsk, closing),
			why: "main lands the block before the decision, where it already stands; R3 lands it beside the first reading, inside the decision, ahead of its readings",
		},
		{
			name: "a block moved after the decision's first reading, between its readings",
			ops:  []model.EditOp{{Op: "move", Block: movedBlock, After: "block:r1"}},
			want: "INSERT_DOES_NOT_FIT", main: outline(decision, moved, theAsk, closing),
			why:    "main lands the block beside the decision, where the anchor on the decision the refusal names lands it too; R3 lands it in the decision, whose rule cannot hold it after a reading",
			holder: "d1", rule: pmdoc.BlockContentBlocks, broken: "a reading",
			says: `move after "block:r1" lands inside the decision block "d1", after its reading "r1", and the readings it closes with stand last, after its content; anchor the move on that reading (before: "block:r1") to land the block ahead of them, or anchor the move on the decision block itself (after: "block:d1") to land the block beside it`,
			follow: []followed{
				{field: "before", block: "r1", want: outline(d1(decided, moved, r1, r2), theAsk, closing)},
				{field: "after", block: "d1", want: outline(decision, moved, theAsk, closing)},
			},
		},
		{
			name: "a block moved after the decision's last reading",
			ops:  []model.EditOp{{Op: "move", Block: movedBlock, After: "block:r2"}},
			want: "INSERT_DOES_NOT_FIT", main: outline(decision, moved, theAsk, closing),
			why:    "main lands the block beside the decision, where the anchor on the decision the refusal names lands it too; R3 lands it in the decision, whose rule cannot hold it after a reading",
			holder: "d1", rule: pmdoc.BlockContentBlocks, broken: "a reading",
			says: `move after "block:r2" lands inside the decision block "d1", after its reading "r1", and the readings it closes with stand last, after its content; anchor the move on that reading (before: "block:r1") to land the block ahead of them, or anchor the move on the decision block itself (after: "block:d1") to land the block beside it`,
			follow: []followed{
				{field: "before", block: "r1", want: outline(d1(decided, moved, r1, r2), theAsk, closing)},
				{field: "after", block: "d1", want: outline(decision, moved, theAsk, closing)},
			},
		},
		{
			name: "a move of the decision's reading",
			ops:  []model.EditOp{{Op: "move", Block: "r1", After: "block:r2"}},
			want: "INVALID_OP", main: "INVALID_OP",
			says: `invalid document operation field "block": outside Proof schema: reading "r1" moves only with the decision "d1" holding it; move that decision`,
		},
		{
			name: "the delete of the decision's first reading after an insert into it",
			ops:  []model.EditOp{{Op: "insert", After: firstReadingText, Markdown: kept}, {Op: "delete", Block: "r1"}},
			want: outline(moved, d1(decided, kept, r2), theAsk, closing), main: outline(moved, d1(decided, r2), kept, theAsk, closing),
			why: "main writes the paragraph beside the decision, so the delete takes the reading alone; R3 writes it in the reading, and the delete keeps it where the reading stood, ahead of the other reading",
		},
		{
			name: "the delete of the decision's last reading after an insert into it",
			ops:  []model.EditOp{{Op: "insert", After: lastReadingText, Markdown: kept}, {Op: "delete", Block: "r2"}},
			want: "INVALID_OP", main: outline(moved, d1(decided, r1), kept, theAsk, closing),
			why:  "main writes the paragraph beside the decision, so the delete takes the reading alone; R3 writes it in the reading, and the delete would keep it after the other reading, where the decision's rule cannot hold it",
			says: `they would stand in the decision "d1", after its reading "r1", and the readings it closes with stand last, after its content`,
		},
		{
			name: "the delete of the decision after an insert of a reading into it",
			ops:  []model.EditOp{{Op: "insert", Into: "block:d1", Markdown: reading}, {Op: "delete", Block: "d1"}},
			want: "INVALID_OP", main: outline(moved, theAsk, closing),
			why:     "main's delete takes the decision with the reading the insert wrote into it; this change's delete keeps where the decision stood the blocks an earlier insert of the edit wrote inside it, and a reading stands nowhere outside a decision or an ask",
			says:    `typed block "reading" "r9" stands only at the end of a decision or an ask, after that block's own content; delete those blocks by an operation of their own`,
			saysNot: "write them outside that block",
		},
		{
			name: "a second option list after the ask's question",
			ops:  []model.EditOp{{Op: "insert", After: question, Markdown: sunday}},
			want: "INSERT_DOES_NOT_FIT", main: outline(moved, decision, theAsk, sunday, closing),
			why:    "main writes the list beside the ask, where the anchor the refusal names writes it too; R3 lands it in the ask, whose rule cannot hold a second list",
			holder: "a1", rule: askRule, broken: "a second bullet list",
			says:   `lands inside the ask block "a1", whose content rule, paragraph+ bullet_list?, cannot hold a second bullet list there; write what that rule holds there, or anchor the insert on the ask block itself (after: "block:a1") to write the markdown beside it`,
			follow: []followed{{field: "after", block: "a1", want: outline(moved, decision, theAsk, sunday, closing)}},
		},
		{
			name: "a paragraph after the ask's reading",
			ops:  []model.EditOp{{Op: "insert", After: "block:r3", Markdown: said}},
			want: "INSERT_DOES_NOT_FIT", main: outline(moved, decision, theAsk, said, closing),
			why:    "main writes the paragraph beside the ask, where the anchor the refusal names writes it too; R3 lands it in the ask, whose rule cannot hold a paragraph after its options, ahead of its reading or after it",
			holder: "a1", rule: askRule, broken: "a paragraph after its options",
			says:   `insert after "block:r3" lands inside the ask block "a1", whose content rule, paragraph+ bullet_list?, cannot hold a paragraph after its options there; write what that rule holds there, or anchor the insert on the ask block itself (after: "block:a1") to write the markdown beside it`,
			follow: []followed{{field: "after", block: "a1", want: outline(moved, decision, theAsk, said, closing)}},
		},
		{
			name: "an option list after the ask's reading",
			ops:  []model.EditOp{{Op: "insert", After: "block:r3", Markdown: sunday}},
			want: "INSERT_DOES_NOT_FIT", main: outline(moved, decision, theAsk, sunday, closing),
			why:    "main writes the list beside the ask, where the anchor the refusal names writes it too; R3 lands it in the ask, whose rule cannot hold a second list, ahead of its reading or after it",
			holder: "a1", rule: askRule, broken: "a second bullet list",
			says:   `insert after "block:r3" lands inside the ask block "a1", whose content rule, paragraph+ bullet_list?, cannot hold a second bullet list there; write what that rule holds there, or anchor the insert on the ask block itself (after: "block:a1") to write the markdown beside it`,
			follow: []followed{{field: "after", block: "a1", want: outline(moved, decision, theAsk, sunday, closing)}},
		},
		{
			name: "a paragraph before the ask's reading",
			ops:  []model.EditOp{{Op: "insert", Before: "block:r3", Markdown: said}},
			want: "INSERT_DOES_NOT_FIT", main: outline(moved, decision, said, theAsk, closing),
			why:    "main writes the paragraph before the ask, where the anchor the refusal names writes it too; R3 lands it in the ask, whose rule cannot hold a paragraph after its options",
			holder: "a1", rule: askRule, broken: "a paragraph after its options",
			says:   `insert before "block:r3" lands inside the ask block "a1", whose content rule, paragraph+ bullet_list?, cannot hold a paragraph after its options there; write what that rule holds there, or anchor the insert on the ask block itself (before: "block:a1") to write the markdown beside it`,
			follow: []followed{{field: "before", block: "a1", want: outline(moved, decision, said, theAsk, closing)}},
		},
		{
			name: "an option list before the ask's reading",
			ops:  []model.EditOp{{Op: "insert", Before: "block:r3", Markdown: sunday}},
			want: "INSERT_DOES_NOT_FIT", main: outline(moved, decision, sunday, theAsk, closing),
			why:    "main writes the list before the ask, where the anchor the refusal names writes it too; R3 lands it in the ask, whose rule cannot hold a second list",
			holder: "a1", rule: askRule, broken: "a second bullet list",
			says:   `insert before "block:r3" lands inside the ask block "a1", whose content rule, paragraph+ bullet_list?, cannot hold a second bullet list there; write what that rule holds there, or anchor the insert on the ask block itself (before: "block:a1") to write the markdown beside it`,
			follow: []followed{{field: "before", block: "a1", want: outline(moved, decision, sunday, theAsk, closing)}},
		},
		{
			name: "a paragraph after the last reading of an ask with no options",
			tree: freeText,
			ops:  []model.EditOp{{Op: "insert", After: "block:r5", Markdown: said}},
			want: "INSERT_DOES_NOT_FIT", main: outline(freeTextAsk, said),
			why:    "main writes the paragraph beside the ask, where the anchor on the ask the refusal names writes it too; R3 lands it in the ask, whose rule cannot hold it after a reading",
			holder: "a2", rule: askRule, broken: "a reading",
			says: `insert after "block:r5" lands inside the ask block "a2", after its reading "r4", and the readings it closes with stand last, after its content; anchor the insert on that reading (before: "block:r4") to write the markdown ahead of them, or anchor the insert on the ask block itself (after: "block:a2") to write the markdown beside it`,
			follow: []followed{
				{field: "before", block: "r4", want: a2(asked, said, r4, r5)},
				{field: "after", block: "a2", want: outline(freeTextAsk, said)},
			},
		},
		{
			name: "a paragraph over the ask's length limit after the last reading of an ask with no options",
			tree: freeText,
			ops:  []model.EditOp{{Op: "insert", After: "block:r5", Markdown: long}},
			want: "INSERT_DOES_NOT_FIT", main: outline(freeTextAsk, long),
			why:    "main writes the paragraph beside the ask, where the anchor on the ask the refusal names writes it too; R3 lands it in the ask, whose rule cannot hold it after a reading, and the ask's length limit cannot hold it ahead of its readings",
			holder: "a2", rule: askRule, broken: "a reading",
			says: fmt.Sprintf(`insert after "block:r5" lands inside the ask block "a2", after its reading "r4", and the readings it closes with stand last, after its content; ahead of them, ask block "a2" is %d characters over the %d-character limit on its question and options (%d/%d); anchor the insert on the ask block itself (after: "block:a2") to write the markdown beside it`,
				longAsk-limit, limit, longAsk, limit),
			saysNot: `(before: "block:r4")`,
			follow:  []followed{{field: "after", block: "a2", want: outline(freeTextAsk, long)}},
		},
		{
			name: "a paragraph over the ask's length limit moved after the last reading of an ask with no options",
			tree: longFirst,
			ops:  []model.EditOp{{Op: "move", Block: longBlock, After: "block:r5"}},
			want: "INSERT_DOES_NOT_FIT", main: outline(freeTextAsk, long),
			why:    "main lands the paragraph beside the ask, where the anchor on the ask the refusal names lands it too; R3 lands it in the ask, whose rule cannot hold it after a reading, and the ask's length limit cannot hold it ahead of its readings",
			holder: "a2", rule: askRule, broken: "a reading",
			says: fmt.Sprintf(`move after "block:r5" lands inside the ask block "a2", after its reading "r4", and the readings it closes with stand last, after its content; ahead of them, ask block "a2" is %d characters over the %d-character limit on its question and options (%d/%d); anchor the move on the ask block itself (after: "block:a2") to land the block beside it`,
				longAsk-limit, limit, longAsk, limit),
			saysNot: `(before: "block:r4")`,
			follow:  []followed{{field: "after", block: "a2", want: outline(freeTextAsk, long)}},
		},
		{
			name: "a block moved before the ask's reading",
			ops:  []model.EditOp{{Op: "move", Block: movedBlock, Before: "block:r3"}},
			want: "INSERT_DOES_NOT_FIT", main: outline(decision, moved, theAsk, closing),
			why:    "main lands the block before the ask, where the anchor the refusal names lands it too; R3 lands it in the ask, whose rule cannot hold a paragraph after its options",
			holder: "a1", rule: askRule, broken: "a paragraph after its options",
			says:   `move before "block:r3" lands inside the ask block "a1", whose content rule, paragraph+ bullet_list?, cannot hold a paragraph after its options there; anchor the move on the ask block itself (before: "block:a1") to land the block beside it`,
			follow: []followed{{field: "before", block: "a1", want: outline(decision, moved, theAsk, closing)}},
		},
		{
			name: "a block moved after the ask's reading",
			ops:  []model.EditOp{{Op: "move", Block: movedBlock, After: "block:r3"}},
			want: "INSERT_DOES_NOT_FIT", main: outline(decision, theAsk, moved, closing),
			why:    "main lands the block beside the ask, where the anchor the refusal names lands it too; R3 lands it in the ask, whose rule cannot hold a paragraph after its options, ahead of its reading or after it",
			holder: "a1", rule: askRule, broken: "a paragraph after its options",
			says:   `move after "block:r3" lands inside the ask block "a1", whose content rule, paragraph+ bullet_list?, cannot hold a paragraph after its options there; anchor the move on the ask block itself (after: "block:a1") to land the block beside it`,
			follow: []followed{{field: "after", block: "a1", want: outline(decision, theAsk, moved, closing)}},
		},
		{
			name: "a move of the ask's reading",
			ops:  []model.EditOp{{Op: "move", Block: "r3", Before: question}},
			want: "INVALID_OP", main: "INVALID_OP",
			says: `invalid document operation field "block": outside Proof schema: reading "r3" moves only with the ask "a1" holding it; move that ask`,
		},
		{
			name: "the delete of the ask's reading after an insert into it",
			ops:  []model.EditOp{{Op: "insert", After: askReadingText, Markdown: kept}, {Op: "delete", Block: "r3"}},
			want: "INVALID_OP", main: outline(moved, decision, a1(asked, options), kept, closing),
			why:  "main writes the paragraph beside the ask, so the delete takes the reading alone; R3 writes it in the reading, and the delete would keep it after the ask's options, where its rule cannot hold it",
			says: `they would stand in the ask "a1", whose content rule, paragraph+ bullet_list?, cannot hold a paragraph after its options there`,
		},
		{
			name: "a callout repeating the ask's id after the decision's first reading",
			tree: withAsk,
			ops:  []model.EditOp{{Op: "insert", After: "block:r1", Markdown: repeatsAsk}},
			want: "INVALID_OP", main: "INSERT_DOES_NOT_FIT",
			why:  "main refuses the callout as one the decision cannot hold after a reading, naming the anchor before its first reading and the anchor on the decision itself, and the same edit sent on either is refused for the repeated id; an id the document carries is refused wherever the markdown lands, so the edit refuses it before it weighs the anchor, and names no anchor",
			says: `invalid document operation field "markdown": block id "a2" would name two blocks; give one of them another id, or omit {#a2} to have one minted`,
		},
		{
			name: "a callout under an id of its own after the decision's first reading",
			tree: withAsk,
			ops:  []model.EditOp{{Op: "insert", After: "block:r1", Markdown: ownID}},
			want: "INSERT_DOES_NOT_FIT", main: "INSERT_DOES_NOT_FIT",
			holder: "d1", rule: pmdoc.BlockContentBlocks, broken: "a reading",
			says: `insert after "block:r1" lands inside the decision block "d1", after its reading "r1", and the readings it closes with stand last, after its content; anchor the insert on that reading (before: "block:r1") to write the markdown ahead of them, or anchor the insert on the decision block itself (after: "block:d1") to write the markdown beside it`,
			follow: []followed{
				{field: "before", block: "r1", want: outline(heading, d1(decided, callout, r1, r2), freeTextAsk)},
				{field: "after", block: "d1", want: outline(heading, decision, callout, freeTextAsk)},
			},
		},
		{
			name: "a reading beside the reading of a decision inside a decision carrying its id",
			tree: enclosed,
			ops:  []model.EditOp{{Op: "insert", After: "block:r1", Markdown: reading}},
			want: d1(outer, d1(decided, r1, r9, r2)), main: d1(decided, r1, r9, r2),
			why: "main writes the reading into the first decision carrying the id of the decision it lands in, the outer one, whose text and inner decision it drops, and its read-back does not catch it; the edit writes it among the children of the decision the anchor's reading stands in, found by its place in the tree, and keeps the outer decision's text",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree := cmp.Or(test.tree, tree)
			if test.want != test.main && test.why == "" {
				t.Fatalf("want %q is not main's answer %q, and the row says no why", test.want, test.main)
			}
			batch, err := applyOperations(tree, test.ops)
			if got := readingAnswer(batch.tree, err); got != test.want {
				t.Fatalf("%+v answers %s (%v), want %s", test.ops, got, err, test.want)
			}
			if err == nil {
				return
			}
			var named []followed
			for _, anchor := range namedAnchor.FindAllStringSubmatch(err.Error(), -1) {
				ops := slices.Clone(test.ops)
				last := &ops[len(ops)-1]
				last.After, last.Before = "", ""
				if anchor[1] == "after" {
					last.After = "block:" + anchor[2]
				} else {
					last.Before = "block:" + anchor[2]
				}
				again, refused := applyOperations(tree, ops)
				if refused == nil {
					refused = validateEditedAskBlocks(tree, again.tree)
				}
				if refused != nil {
					t.Errorf("the refusal names %s: %q, and the edit sent again on it is refused: %v", anchor[1], "block:"+anchor[2], refused)
				}
				named = append(named, followed{field: anchor[1], block: anchor[2], want: readingAnswer(again.tree, refused)})
			}
			if !slices.Equal(named, test.follow) {
				t.Errorf("the anchors the refusal names, followed, answer %+v, want %+v; the refusal: %v", named, test.follow, err)
			}
			if !strings.Contains(err.Error(), test.says) {
				t.Errorf("refusal = %q, want it to say %q", err.Error(), test.says)
			}
			if test.saysNot != "" && strings.Contains(err.Error(), test.saysNot) {
				t.Errorf("refusal = %q, want it not to say %q", err.Error(), test.saysNot)
			}
			var refusal *ErrInsertDoesNotFit
			if errors.As(err, &refusal) && (refusal.HolderID != test.holder || refusal.Rule != test.rule || refusal.Broken != test.broken) {
				t.Errorf("refusal = %+v, want it in %q under %s, broken by %s", refusal, test.holder, test.rule, test.broken)
			}
		})
	}
}

func listIDOfText(t *testing.T, tree *pmdoc.Node, text string) string {
	t.Helper()
	var id string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if (node.Type == "bullet_list" || node.Type == "ordered_list") && strings.Contains(pmdoc.TextContent(node), text) {
			id = node.ID()
		}
		return true
	})
	if id == "" {
		t.Fatalf("no list holding %q carries an id", text)
	}
	return id
}

const listAndQuoteFixture = "- one\n- two\n\n> Quoted.\n\nAfter.\n"

func TestAnInsertLandsInsideTheListItemOrQuoteHoldingItsAnchor(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, text, markdown string
		before               bool
		old, new             string
	}{
		{
			name: "a paragraph after an item's text", text: "one", markdown: "Noted.",
			old: "- one\n- two\n", new: "- one\n\n  Noted.\n- two\n",
		},
		{
			name: "a paragraph before an item's text", text: "two", markdown: "First.", before: true,
			old: "- one\n- two\n", new: "- one\n- First.\n\n  two\n",
		},
		{
			name: "a paragraph after a quote's paragraph", text: "Quoted.", markdown: "Noted.",
			old: "> Quoted.\n", new: "> Quoted.\n>\n> Noted.\n",
		},
		{
			name: "list content after an item's text joins its list", text: "one", markdown: "- three",
			old: "- one\n- two\n", new: "- one\n- three\n- two\n",
		},
		{
			name: "list content after a quote's paragraph lands in the quote", text: "Quoted.", markdown: "- three",
			old: "> Quoted.\n", new: "> Quoted.\n>\n> - three\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(listAndQuoteFixture)
			if err != nil {
				t.Fatal(err)
			}
			before, err := renderTree(tree)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(before, test.old) {
				t.Fatalf("the fixture renders %q, which holds no %q", before, test.old)
			}
			op := model.EditOp{Op: "insert", After: "block:" + blockIDOfText(t, tree, test.text), Markdown: test.markdown}
			if test.before {
				op.After, op.Before = "", op.After
			}
			out, err := applyAlone(tree, op)
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := renderTree(out)
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Replace(before, test.old, test.new, 1); markdown != want {
				t.Fatalf("after the insert = %q, want %q", markdown, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAnInsertAListItemCannotHoldIsRefused(t *testing.T) {
	t.Parallel()
	tree, err := parseInput(listAndQuoteFixture)
	if err != nil {
		t.Fatal(err)
	}
	anchor := "block:" + blockIDOfText(t, tree, "two")
	_, err = applyAlone(tree, model.EditOp{Op: "insert", Before: anchor, Markdown: "## Heading"})
	var refusal *ErrInsertDoesNotFit
	if !errors.As(err, &refusal) {
		t.Fatalf("insert of a heading before %q: error = %v, want ErrInsertDoesNotFit", anchor, err)
	}
	if refusal.Field != "before" || refusal.Anchor != anchor || refusal.HolderType != "list_item" || refusal.HolderID == "" ||
		refusal.Rule != "paragraph block*" || refusal.Broken != "a heading before its text" {
		t.Fatalf("refusal = %+v, want before %q in a list item under paragraph block*, broken by a heading before its text", refusal, anchor)
	}
	if !isEditRefusal(err) {
		t.Fatalf("isEditRefusal(%v) = false: the route would bury the refusal", err)
	}
	says := `insert before "` + anchor + `" lands inside the list item "` + refusal.HolderID + `", whose content rule, paragraph block*, cannot hold a heading before its text there; write what that rule holds there, or anchor the insert on the list item itself (before: "block:` + refusal.HolderID + `") to write the markdown before the list holding it`
	if !strings.Contains(err.Error(), says) {
		t.Fatalf("refusal = %q, want it to say %q", err.Error(), says)
	}
}

func TestABlockInsertedAfterAListItemsTextWritesNoEmptyParagraph(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, markdown, firstLine, blockType string
	}{
		{name: "a heading", markdown: "## Heading", firstLine: "## Heading", blockType: "heading"},
		{name: "a code block", markdown: "```\ncode here\n```", firstLine: "```", blockType: "code_block"},
		{name: "a quote", markdown: "> Quoted aside.", firstLine: "> Quoted aside.", blockType: "blockquote"},
		{name: "a table", markdown: "| a | b |\n|---|---|\n| 1 | 2 |", firstLine: "| a", blockType: "table"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(listAndQuoteFixture)
			if err != nil {
				t.Fatal(err)
			}
			op := model.EditOp{Op: "insert", After: "block:" + blockIDOfText(t, tree, "one"), Markdown: test.markdown}
			out, err := applyAlone(tree, op)
			if err != nil {
				t.Fatalf("insert of %s after the item's text: %v", test.name, err)
			}
			item := firstNodeOfType(out, "list_item")
			if item == nil {
				t.Fatal("the document holds no list item after the insert")
			}
			var kinds []string
			empty := false
			for _, child := range item.Children {
				kinds = append(kinds, child.Type)
				empty = empty || (child.Type == "paragraph" && strings.TrimSpace(pmdoc.TextContent(child)) == "")
			}
			if empty {
				t.Errorf("the item holds an empty paragraph: its children are %v", kinds)
			}
			if len(kinds) != 2 || kinds[0] != "paragraph" || kinds[1] != test.blockType {
				t.Errorf("the item's children are %v, want [paragraph %s]", kinds, test.blockType)
			}
			markdown, err := renderTree(out)
			if err != nil {
				t.Fatal(err)
			}
			for _, line := range strings.Split(markdown, "\n") {
				if line != "" && strings.TrimSpace(line) == "" {
					t.Errorf("the stored markdown holds a line of indentation alone: %q", markdown)
					break
				}
			}
			if !strings.Contains(markdown, "\n  "+test.firstLine) {
				t.Errorf("the stored markdown %q does not hold %q inside the item", markdown, test.firstLine)
			}
			reread, err := parseInput(markdown)
			if err != nil {
				t.Fatal(err)
			}
			if again, err := renderTree(reread); err != nil || again != markdown {
				t.Errorf("a read of the stored markdown renders %q, %v; want the same %q", again, err, markdown)
			}
		})
	}
}

const insertParentsFixture = ":::callout{#c1 kind=\"note\"}\nFirst.\n\nSecond.\n:::\n\n" +
	":::requirement{#r1}\nThe read succeeds.\n\nWithin a second.\n:::\n\n" +
	"- one\n\n  more\n- two\n\n" +
	"> Quoted.\n>\n> Again.\n\n" +
	"After.\n"

func TestAnInsertIntoATypedBlockAListItemOrAQuoteWritesOnlyItsBlocks(t *testing.T) {
	t.Parallel()
	parents := []struct {
		name     string
		children [2]string
		broken   func(index int, noun string) string
	}{
		{name: "a callout", children: [2]string{"First.", "Second."}, broken: func(int, string) string { return "" }},
		{name: "a requirement", children: [2]string{"The read succeeds.", "Within a second."}, broken: func(_ int, noun string) string { return noun }},
		{name: "a list item", children: [2]string{"one", "more"}, broken: func(index int, noun string) string {
			if index > 0 || noun == "" {
				return ""
			}
			return noun + " before its text"
		}},
		{name: "a blockquote", children: [2]string{"Quoted.", "Again."}, broken: func(int, string) string { return "" }},
	}
	blocks := []struct {
		name, markdown string
		kinds          []string
		noun           string
	}{
		{name: "a paragraph", markdown: "Noted.", kinds: []string{"paragraph"}},
		{name: "a heading", markdown: "## Heading", kinds: []string{"heading"}, noun: "a heading"},
		{name: "a code block", markdown: "```\ncode here\n```", kinds: []string{"code_block"}, noun: "a code block"},
		{name: "a quote", markdown: "> Quoted aside.", kinds: []string{"blockquote"}, noun: "a blockquote"},
		{name: "a table", markdown: "| a | b |\n|---|---|\n| 1 | 2 |", kinds: []string{"table"}, noun: "a table"},
		{name: "a heading and a paragraph", markdown: "## Heading\n\nNoted.", kinds: []string{"heading", "paragraph"}, noun: "a heading"},
	}
	places := []struct {
		name         string
		child, index int
		after        bool
	}{
		{name: "before the first child", child: 0, index: 0},
		{name: "after the first child", child: 0, index: 1, after: true},
		{name: "after a later child", child: 1, index: 2, after: true},
	}
	for _, parent := range parents {
		for _, place := range places {
			for _, block := range blocks {
				t.Run(parent.name+", "+place.name+", "+block.name, func(t *testing.T) {
					tree, err := parseInput(insertParentsFixture)
					if err != nil {
						t.Fatal(err)
					}
					childID := blockIDOfText(t, tree, parent.children[place.child])
					anchor, holderID := "block:"+childID, parentIDOfBlock(t, tree, childID)
					var kinds []string
					for _, child := range blockByID(tree, holderID).Children {
						kinds = append(kinds, child.Type)
					}
					if len(kinds) != 2 {
						t.Fatalf("%s holds %v in the fixture, want two paragraphs", parent.name, kinds)
					}
					op, field := model.EditOp{Op: "insert", Before: anchor, Markdown: block.markdown}, "before"
					if place.after {
						op, field = model.EditOp{Op: "insert", After: anchor, Markdown: block.markdown}, "after"
					}
					out, err := applyAlone(tree, op)
					if broken := parent.broken(place.index, block.noun); broken != "" {
						var refusal *ErrInsertDoesNotFit
						if !errors.As(err, &refusal) {
							t.Fatalf("insert of %s: error = %v, want ErrInsertDoesNotFit", block.name, err)
						}
						if refusal.Field != field || refusal.Anchor != anchor || refusal.HolderID != holderID || refusal.Broken != broken {
							t.Fatalf("refusal = %+v, want %s %q in %q, broken by %s", refusal, field, anchor, holderID, broken)
						}
						return
					}
					if err != nil {
						t.Fatalf("insert of %s: %v", block.name, err)
					}
					want := append(append(append([]string(nil), kinds[:place.index]...), block.kinds...), kinds[place.index:]...)
					holder := blockByID(out, holderID)
					if holder == nil {
						t.Fatalf("the document holds no block %q after the insert", holderID)
					}
					var got []string
					for _, child := range holder.Children {
						got = append(got, child.Type)
					}
					if !slices.Equal(got, want) {
						t.Errorf("%s holds %v after the insert, want %v: its %d children and the %d blocks the markdown holds", parent.name, got, want, len(kinds), len(block.kinds))
					}
					empty := false
					pmdoc.Walk(out, func(node *pmdoc.Node) bool {
						empty = empty || node.Type == "paragraph" && strings.TrimSpace(pmdoc.TextContent(node)) == ""
						return !empty
					})
					if empty {
						t.Errorf("the document holds an empty paragraph: %s holds %v", parent.name, got)
					}
					markdown, err := renderTree(out)
					if err != nil {
						t.Fatal(err)
					}
					for _, line := range strings.Split(markdown, "\n") {
						if line != "" && strings.TrimSpace(line) == "" {
							t.Errorf("the stored markdown holds a line of indentation alone: %q", markdown)
							break
						}
					}
					reread, err := parseInput(markdown)
					if err != nil {
						t.Fatal(err)
					}
					if again, err := renderTree(reread); err != nil || again != markdown {
						t.Errorf("a read of the stored markdown renders %q, %v; want the same %q", again, err, markdown)
					}
				})
			}
		}
	}
}

func firstNodeOfType(node *pmdoc.Node, kind string) *pmdoc.Node {
	if node.Type == kind {
		return node
	}
	for _, child := range node.Children {
		if found := firstNodeOfType(child, kind); found != nil {
			return found
		}
	}
	return nil
}

func parentIDOfBlock(t *testing.T, tree *pmdoc.Node, childID string) string {
	t.Helper()
	var id string
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		for _, child := range node.Children {
			if child.ID() == childID {
				id = node.ID()
			}
		}
		return id == ""
	})
	if id == "" {
		t.Fatalf("no block carrying an id holds the block %q", childID)
	}
	return id
}

const typedMoveFixture = "Moved.\n\n" +
	":::requirement{#r1}\nThe read succeeds.\n:::\n\n" +
	":::plan_task{#t1 steps=\"implementer reviewer\"}\nDo the change.\n:::\n\n" +
	"After.\n"

func anchorOnBlock(text string) func(*testing.T, *pmdoc.Node) string {
	return func(t *testing.T, tree *pmdoc.Node) string {
		t.Helper()
		return "block:" + blockIDOfText(t, tree, text)
	}
}

func anchorAs(anchor string) func(*testing.T, *pmdoc.Node) string {
	return func(*testing.T, *pmdoc.Node) string { return anchor }
}

func TestAMoveLandsInsideTheTypedBlockHoldingItsAnchor(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		anchor   func(*testing.T, *pmdoc.Node) string
		before   bool
		old, new string
	}{
		{
			name: "after a requirement's paragraph, by its block", anchor: anchorOnBlock("The read succeeds."),
			old: "The read succeeds.\n:::\n", new: "The read succeeds.\n\nMoved.\n:::\n",
		},
		{
			name: "before a requirement's paragraph, by its block", anchor: anchorOnBlock("The read succeeds."), before: true,
			old: "{#r1}\nThe read succeeds.\n", new: "{#r1}\nMoved.\n\nThe read succeeds.\n",
		},
		{
			name: "after a requirement's paragraph, by a quote of it", anchor: anchorAs("read succeeds"),
			old: "The read succeeds.\n:::\n", new: "The read succeeds.\n\nMoved.\n:::\n",
		},
		{
			name: "before a requirement's paragraph, by a quote of it", anchor: anchorAs("read succeeds"), before: true,
			old: "{#r1}\nThe read succeeds.\n", new: "{#r1}\nMoved.\n\nThe read succeeds.\n",
		},
		{
			name: "after a plan task's paragraph, by its block", anchor: anchorOnBlock("Do the change."),
			old: "Do the change.\n:::\n", new: "Do the change.\n\nMoved.\n:::\n",
		},
		{
			name: "before a plan task's paragraph, by its block", anchor: anchorOnBlock("Do the change."), before: true,
			old: "}\nDo the change.\n", new: "}\nMoved.\n\nDo the change.\n",
		},
		{
			name: "after a plan task's paragraph, by a quote of it", anchor: anchorAs("the change"),
			old: "Do the change.\n:::\n", new: "Do the change.\n\nMoved.\n:::\n",
		},
		{
			name: "before a plan task's paragraph, by a quote of it", anchor: anchorAs("the change"), before: true,
			old: "}\nDo the change.\n", new: "}\nMoved.\n\nDo the change.\n",
		},
		{
			name: "after a paragraph at the document's level", anchor: anchorOnBlock("After."),
			old: "After.\n", new: "After.\n\nMoved.\n",
		},
		{
			name: "after a requirement's own block", anchor: anchorAs("block:r1"),
			old: "The read succeeds.\n:::\n\n", new: "The read succeeds.\n:::\n\nMoved.\n\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(typedMoveFixture)
			if err != nil {
				t.Fatal(err)
			}
			before, err := renderTree(tree)
			if err != nil {
				t.Fatal(err)
			}
			rest, ok := strings.CutPrefix(before, "Moved.\n\n")
			if !ok || !strings.Contains(rest, test.old) {
				t.Fatalf("the fixture renders %q, which opens with no Moved. or holds no %q", before, test.old)
			}
			op := model.EditOp{Op: "move", Block: blockIDOfText(t, tree, "Moved."), After: test.anchor(t, tree)}
			if test.before {
				op.After, op.Before = "", op.After
			}
			out, err := applyAlone(tree, op)
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := renderTree(out)
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Replace(rest, test.old, test.new, 1); markdown != want {
				t.Fatalf("after the move = %q, want %q", markdown, want)
			}
		})
	}
}

const refusedMoveFixture = "## Latency\n\n:::requirement{#r1}\nThe read succeeds.\n:::\n\n- one\n- two\n"

// If this test fails because it is brittle, delete it.
func TestAMovedBlockATypedBlocksRuleCannotHoldIsRefused(t *testing.T) {
	t.Parallel()
	requirement := func(*testing.T, *pmdoc.Node) string { return "r1" }
	for _, test := range []struct {
		name             string
		anchor           func(*testing.T, *pmdoc.Node) string
		before           bool
		holder           func(*testing.T, *pmdoc.Node) string
		holderType, noun string
		rule             pmdoc.BlockContentRule
		broken, outside  string
	}{
		{
			name: "a heading after a requirement's paragraph, by its block", anchor: anchorOnBlock("The read succeeds."),
			holder: requirement, holderType: "requirement", noun: "requirement block",
			rule: pmdoc.BlockContentParagraphs, broken: "a heading", outside: "beside it",
		},
		{
			name: "a heading before a requirement's paragraph, by a quote of it", anchor: anchorAs("read succeeds"), before: true,
			holder: requirement, holderType: "requirement", noun: "requirement block",
			rule: pmdoc.BlockContentParagraphs, broken: "a heading", outside: "beside it",
		},
		{
			name: "a heading before a list item's text", anchor: anchorOnBlock("two"), before: true,
			holder:     func(t *testing.T, tree *pmdoc.Node) string { return listItemBlockID(t, tree, "two") },
			holderType: "list_item", noun: "list item",
			rule: "paragraph block*", broken: "a heading before its text", outside: "before the list holding it",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(refusedMoveFixture)
			if err != nil {
				t.Fatal(err)
			}
			before, err := renderTree(tree)
			if err != nil {
				t.Fatal(err)
			}
			anchor, holder := test.anchor(t, tree), test.holder(t, tree)
			op, field := model.EditOp{Op: "move", Block: blockIDOfText(t, tree, "Latency"), After: anchor}, "after"
			if test.before {
				op.After, op.Before, field = "", anchor, "before"
			}
			batch, err := applyOperations(tree, []model.EditOp{op})
			var refusal *ErrInsertDoesNotFit
			if !errors.As(err, &refusal) {
				t.Fatalf("move of a heading %s %q: error = %v, want ErrInsertDoesNotFit", field, anchor, err)
			}
			if refusal.Op != "move" || refusal.Field != field || refusal.Anchor != anchor || refusal.HolderType != test.holderType ||
				refusal.HolderID != holder || refusal.Rule != test.rule || refusal.Broken != test.broken {
				t.Fatalf("refusal = %+v, want move %s %q in the %s %q under %s, broken by %s", refusal, field, anchor, test.holderType, holder, test.rule, test.broken)
			}
			if !isEditRefusal(err) {
				t.Fatalf("isEditRefusal(%v) = false: the route would bury the refusal", err)
			}
			want := fmt.Sprintf("operation 0: move %s %q lands inside the %s %q, whose content rule, %s, cannot hold %s there; anchor the move on the %s itself (%s: %q) to land the block %s",
				field, anchor, test.noun, holder, test.rule, test.broken, test.noun, field, "block:"+holder, test.outside)
			if err.Error() != want {
				t.Fatalf("refusal = %q, want %q", err.Error(), want)
			}
			if batch.tree != nil {
				t.Fatalf("the refused batch wrote a tree")
			}
			if after, err := renderTree(tree); err != nil || after != before {
				t.Fatalf("the refused move left the document %q, %v; want %q", after, err, before)
			}
		})
	}
}

func TestAMoveLandsInsideTheListItemOrQuoteHoldingItsAnchor(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, text string
		before     bool
		old, new   string
	}{
		{name: "after an item's text", text: "one", old: "- one\n- two\n", new: "- one\n\n  Moved.\n- two\n"},
		{name: "before an item's text", text: "two", before: true, old: "- one\n- two\n", new: "- one\n- Moved.\n\n  two\n"},
		{name: "after a quote's paragraph", text: "Quoted.", old: "> Quoted.\n", new: "> Quoted.\n>\n> Moved.\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput("Moved.\n\n" + listAndQuoteFixture)
			if err != nil {
				t.Fatal(err)
			}
			before, err := renderTree(tree)
			if err != nil {
				t.Fatal(err)
			}
			rest, ok := strings.CutPrefix(before, "Moved.\n\n")
			if !ok || !strings.Contains(rest, test.old) {
				t.Fatalf("the fixture renders %q, which opens with no Moved. or holds no %q", before, test.old)
			}
			op := model.EditOp{Op: "move", Block: blockIDOfText(t, tree, "Moved."), After: "block:" + blockIDOfText(t, tree, test.text)}
			if test.before {
				op.After, op.Before = "", op.After
			}
			out, err := applyAlone(tree, op)
			if err != nil {
				t.Fatal(err)
			}
			markdown, err := renderTree(out)
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Replace(rest, test.old, test.new, 1); markdown != want {
				t.Fatalf("after the move = %q, want %q", markdown, want)
			}
			if err := pmdoc.RefuseMisreadWrite(tree, out); err != nil {
				t.Fatalf("the moved document reads back otherwise: %v", err)
			}
		})
	}
}

func TestAMoveOutOfASpreadListItemStoresWhatItsMarkdownReadsBack(t *testing.T) {
	t.Parallel()
	const spreadItem = "- one\n\n  two\n- three\n\n:::requirement{#r1}\nThe read succeeds.\n:::\n\nAfter.\n"
	for _, test := range []struct {
		name, markdown, block, anchor string
		want                          string
	}{
		{
			name: "a spread list's item, into another list", markdown: "- a\n\n- b\n\nMid.\n\n- x\n- y\n", block: "b", anchor: "x",
			want: "- a\n\nMid.\n\n- x\n- b\n- y\n",
		},
		{
			name: "a tight list's item, into a spread list", markdown: "- x\n\n- y\n\nMid.\n\n- a\n- b\n", block: "b", anchor: "x",
			want: "- x\n\n- b\n\n- y\n\nMid.\n\n- a\n",
		},
		{
			name: "an item's second paragraph, after a requirement's paragraph", markdown: spreadItem, anchor: "The read succeeds.",
			want: "- one\n- three\n\n:::requirement{#r1}\nThe read succeeds.\n\ntwo\n:::\n\nAfter.\n",
		},
		{
			name: "an item's second paragraph, after a paragraph at the document's level", markdown: spreadItem, anchor: "After.",
			want: "- one\n- three\n\n:::requirement{#r1}\nThe read succeeds.\n:::\n\nAfter.\n\ntwo\n",
		},
		{
			name: "the only paragraph of a spread list's item, after a paragraph at the document's level", markdown: "- one\n\n- two\n\nAfter.\n", anchor: "After.",
			want: "- one\n\nAfter.\n\ntwo\n",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			block := cmp.Or(test.block, "two")
			out, err := applyAlone(tree, model.EditOp{Op: "move", Block: blockIDOfText(t, tree, block), After: "block:" + blockIDOfText(t, tree, test.anchor)})
			if err != nil {
				t.Fatal(err)
			}
			if markdown, err := renderTree(out); err != nil || markdown != test.want {
				t.Fatalf("after the move = %q, %v; want %q", markdown, err, test.want)
			}
			if err := pmdoc.RefuseMisreadWrite(tree, out); err != nil {
				t.Fatalf("the moved document reads back otherwise: %v", err)
			}
		})
	}
}

func TestAMoveThatEmptiesTheQuoteItIsAnchoredOnIsRefused(t *testing.T) {
	t.Parallel()
	const (
		atDocumentLevel = "> > Only.\n\nAfter.\n"
		inACallout      = ":::callout{#c1 kind=\"note\"}\n> > Only.\n\nKeep.\n:::\n"
	)
	for _, test := range []struct {
		name, markdown string
		before         bool
	}{
		{name: "after a nested quote at the document's level", markdown: atDocumentLevel},
		{name: "before a nested quote at the document's level", markdown: atDocumentLevel, before: true},
		{name: "after a nested quote in a callout", markdown: inACallout},
		{name: "before a nested quote in a callout", markdown: inACallout, before: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(test.markdown)
			if err != nil {
				t.Fatal(err)
			}
			before, err := renderTree(tree)
			if err != nil {
				t.Fatal(err)
			}
			moved := blockIDOfText(t, tree, "Only.")
			op := model.EditOp{Op: "move", Block: moved, After: "block:" + parentIDOfBlock(t, tree, moved)}
			if test.before {
				op.After, op.Before = "", op.After
			}
			batch, err := applyOperations(tree, []model.EditOp{op})
			var invalid *ErrInvalidOp
			if !errors.As(err, &invalid) || invalid.Field != "block" || !strings.Contains(invalid.Reason, "the anchor block was emptied by moving block") {
				t.Fatalf("move of a nested quote's only paragraph beside that quote: error = %v, want an invalid block naming the emptied anchor", err)
			}
			if !isEditRefusal(err) {
				t.Fatalf("isEditRefusal(%v) = false: the route would bury the refusal", err)
			}
			if batch.tree != nil {
				t.Fatalf("the refused batch wrote a tree")
			}
			if after, err := renderTree(tree); err != nil || after != before {
				t.Fatalf("the refused move left the document %q, %v; want %q", after, err, before)
			}
		})
	}
}

const listMoveFixture = "- alpha\n  - xray\n  - yankee\n- bravo\n\n" +
	":::callout{#c1 kind=\"note\"}\n- one\n- two\n:::\n\n" +
	"After.\n"

func TestAMovedListItemJoinsItsAnchorsList(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		anchor func(*testing.T, *pmdoc.Node) string
		before bool
		edits  [][2]string
	}{
		{
			name: "after a nested item's text, by a quote of it", anchor: anchorAs("xray"),
			edits: [][2]string{{"- alpha\n  - xray\n  - yankee\n- bravo\n", "- alpha\n  - xray\n  - bravo\n  - yankee\n"}},
		},
		{
			name: "before a nested item's text, by its block", anchor: anchorOnBlock("xray"), before: true,
			edits: [][2]string{{"- alpha\n  - xray\n  - yankee\n- bravo\n", "- alpha\n  - bravo\n  - xray\n  - yankee\n"}},
		},
		{
			name: "after the text of an item of a callout's list", anchor: anchorOnBlock("one"),
			edits: [][2]string{
				{"- alpha\n  - xray\n  - yankee\n- bravo\n", "- alpha\n  - xray\n  - yankee\n"},
				{"- one\n- two\n", "- one\n- bravo\n- two\n"},
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			tree, err := parseInput(listMoveFixture)
			if err != nil {
				t.Fatal(err)
			}
			want, err := renderTree(tree)
			if err != nil {
				t.Fatal(err)
			}
			for _, edit := range test.edits {
				if !strings.Contains(want, edit[0]) {
					t.Fatalf("the fixture renders %q, which holds no %q", want, edit[0])
				}
				want = strings.Replace(want, edit[0], edit[1], 1)
			}
			op := model.EditOp{Op: "move", Block: blockIDOfText(t, tree, "bravo"), After: test.anchor(t, tree)}
			if test.before {
				op.After, op.Before = "", op.After
			}
			out, err := applyAlone(tree, op)
			if err != nil {
				t.Fatal(err)
			}
			if markdown, err := renderTree(out); err != nil || markdown != want {
				t.Fatalf("after the move = %q, %v; want %q", markdown, err, want)
			}
		})
	}
}

func TestADeleteKeepsABlockAnEarlierMoveLandedInsideItsTypedBlock(t *testing.T) {
	t.Parallel()
	tree, err := parseInput(typedMoveFixture)
	if err != nil {
		t.Fatal(err)
	}
	before, err := renderTree(tree)
	if err != nil {
		t.Fatal(err)
	}
	const requirement = ":::requirement{#r1}\nThe read succeeds.\n:::\n\n"
	if !strings.HasPrefix(before, "Moved.\n\n"+requirement) {
		t.Fatalf("the fixture renders %q, which opens with no Moved. and requirement", before)
	}
	batch, err := applyOperations(tree, []model.EditOp{
		{Op: "move", Block: blockIDOfText(t, tree, "Moved."), After: "The read succeeds."},
		{Op: "delete", Block: "r1"},
	})
	if err != nil {
		t.Fatalf("move, then delete = %v, want both applied", err)
	}
	want := strings.Replace(before, requirement, "", 1)
	if markdown, err := renderTree(batch.tree); err != nil || markdown != want {
		t.Fatalf("after the move and the delete = %q, %v; want %q", markdown, err, want)
	}
}

// TestAnAgentInsertAmongClosingReadingsSucceedsBesideUntouchedBlocks exercises the live sparse
// service edit path when landInsert calls ValidDocument.SetBlockBody to insert a reading inside a
// decision or an ask while untouched sibling blocks remain unfilled stand-ins.
func TestAnAgentInsertAmongClosingReadingsSucceedsBesideUntouchedBlocks(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		markdown  string
		prepare   func(t *testing.T, service *Service, artifactID string)
		op        model.EditOp
		wantOrder []string
	}{
		{
			name: "decision closing readings beside untouched siblings",
			markdown: "Intro paragraph stays untouched.\n\n" +
				"::::decision{#d1}\nShip on Friday.\n\n" +
				":::reading{#r1}\nFirst reading.\n:::\n\n" +
				":::reading{#r2}\nSecond reading.\n:::\n::::\n\n" +
				"Outro paragraph stays untouched.\n",
			op: model.EditOp{
				Op:       "insert",
				Before:   "block:r2",
				Markdown: ":::reading{#r-mid}\nMiddle reading.\n:::\n",
			},
			wantOrder: []string{
				"Intro paragraph stays untouched.",
				"First reading.",
				"Middle reading.",
				"Second reading.",
				"Outro paragraph stays untouched.",
			},
		},
		{
			name: "ask closing readings beside untouched siblings",
			markdown: "Intro paragraph stays untouched.\n\n" +
				":::ask{#a1 urgency=\"low\" multiple=\"false\"}\nPick a day?\n\n- Friday\n- Monday\n:::\n\n" +
				"Outro paragraph stays untouched.\n",
			prepare: func(t *testing.T, service *Service, artifactID string) {
				t.Helper()
				settleCurrentGeneration(t, service, artifactID)
				answerBlockAs(t, service, artifactID, "a1", "alice", []string{"Friday"})
				if _, err := editCostApply(service, artifactID, []model.EditOp{{
					Op:       "insert",
					Into:     "block:a1",
					Markdown: ":::reading{#r3}\nInitial reading.\n:::\n",
				}}, nil); err != nil {
					t.Fatalf("seed initial reading inside answered ask: %v", err)
				}
			},
			op: model.EditOp{
				Op:       "insert",
				After:    "block:r3",
				Markdown: ":::reading{#r4}\nFollow-up reading.\n:::\n",
			},
			wantOrder: []string{
				"Intro paragraph stays untouched.",
				"Initial reading.",
				"Follow-up reading.",
				"Outro paragraph stays untouched.",
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := editCostCreatedRoom(t, row.markdown)
			if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
				t.Fatalf("warm live document: %v", err)
			}
			if row.prepare != nil {
				row.prepare(t, service, artifactID)
			}
			ids := editIndexTopLevelIDs(t, service, artifactID)
			if len(ids) != 3 {
				t.Fatalf("top-level blocks = %d (%v), want 3 (intro, holder, outro)", len(ids), ids)
			}
			introID, holderID, outroID := ids[0], ids[1], ids[2]
			outcome, err := editCostApply(service, artifactID, []model.EditOp{row.op}, nil)
			if err != nil {
				t.Fatalf("insert reading beside untouched siblings failed: %v", err)
			}
			if !outcome.Changed {
				t.Fatal("expected edit to change the document")
			}
			if !strings.Contains(outcome.Written, holderID) {
				t.Errorf("read-back written markdown does not name changed block %q:\n%s", holderID, outcome.Written)
			}
			if strings.Contains(outcome.Written, "Intro paragraph stays untouched.") || strings.Contains(outcome.Written, "Outro paragraph stays untouched.") {
				t.Errorf("read-back written markdown included untouched siblings:\n%s", outcome.Written)
			}
			stored := documentText(t, service, artifactID)
			prev := -1
			for _, piece := range row.wantOrder {
				at := strings.Index(stored, piece)
				if at < 0 {
					t.Fatalf("stored document missing %q:\n%s", piece, stored)
				}
				if at <= prev {
					t.Fatalf("stored document has %q at %d after %d, want ascending order:\n%s", piece, at, prev, stored)
				}
				prev = at
			}
			work, held := readBlockWork(t, service)
			if !held {
				t.Fatal("document service has no block-work recorder")
			}
			if len(work.Whole) != 0 {
				t.Errorf("sparse reading insert recorded whole work: %+v", work.Whole)
			}
			if work.Read[introID] != 0 || work.Read[outroID] != 0 {
				t.Errorf("sparse reading insert read untouched siblings (intro=%d outro=%d): %+v", work.Read[introID], work.Read[outroID], work.Read)
			}
		})
	}
}

// TestAnAgentRetypeWithAStagedElementUsesTheSparseLayout verifies that retyping a block to a
// staged (uncreatable) element through the live sparse service path consults the sparse layout:
// creating an absent staged element returns the schema refusal (not ErrStandIn), and retyping when
// an untouched sibling already holds that staged element succeeds without reading that sibling.
//
//nolint:paralleltest // pmdoc.UseStagedBlockForTest installs a schema manifest the whole test process reads.
func TestAnAgentRetypeWithAStagedElementUsesTheSparseLayout(t *testing.T) {
	t.Run("absent staged element refused as schema", func(t *testing.T) {
		restore, err := pmdoc.UseStagedBlockForTest("future", false)
		if err != nil {
			t.Fatalf("stage future block: %v", err)
		}
		testcleanup.Add(t, restore)
		service, artifactID := editCostCreatedRoom(t, "Intro paragraph.\n\nTarget paragraph.\n\nOutro paragraph.\n")
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("warm live document: %v", err)
		}
		ids := editIndexTopLevelIDs(t, service, artifactID)
		if len(ids) != 3 {
			t.Fatalf("top-level blocks = %d, want 3", len(ids))
		}
		_, err = editCostApply(service, artifactID, []model.EditOp{{
			Op:    "retype",
			Block: ids[1],
			Type:  "future",
		}}, nil)
		var invalid *ErrInvalidOp
		if !errors.As(err, &invalid) {
			t.Fatalf("retype to absent staged element = %v, want *ErrInvalidOp wrapping schema refusal", err)
		}
		if errors.Is(err, pmdoc.ErrStandIn) {
			t.Fatalf("retype to absent staged element returned ErrStandIn: %v", err)
		}
		if !strings.Contains(err.Error(), "cannot write it yet") {
			t.Errorf("retype refusal = %q, want staged creation refusal wording", err.Error())
		}
	})

	t.Run("staged element held in untouched sibling allowed without reading it", func(t *testing.T) {
		// Seed the document under a manifest that may create "future" (as a newer build wrote it),
		// then switch to a manifest that reads "future" but may not create it yet.
		restoreOriginal, err := pmdoc.UseStagedBlockForTest("future", true)
		if err != nil {
			t.Fatalf("stage creatable future block: %v", err)
		}
		testcleanup.Add(t, restoreOriginal)
		tree, err := pmdoc.Parse("Intro paragraph.\n\nTarget paragraph.\n\n:::future{#held}\nAlready here.\n:::\n")
		if err != nil {
			t.Fatalf("parse staged fixture: %v", err)
		}
		service, artifactID := editCostTreeRoom(t, tree)
		indexSeededVersion(t, service, artifactID)
		stampLatestVersionRenderer(t, service, artifactID, pmdoc.RendererVersion)
		closeDocumentRoom(t, service, artifactID)
		// The seeding manifest declares this build's schema version, which no newer build shares,
		// so the totals the seed's index pass stored under it would read as this build's and count
		// "future" as creatable. A newer build's totals are keyed by its own schema version.
		if _, err := service.store.Pool.Exec(context.Background(), `delete from document_version_totals where artifact_id = $1`, artifactID); err != nil {
			t.Fatalf("drop the seeding manifest's totals: %v", err)
		}

		if _, err := pmdoc.UseStagedBlockForTest("future", false); err != nil {
			t.Fatalf("stage uncreatable future block: %v", err)
		}

		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("warm live document: %v", err)
		}
		// The rendering's totals as this build's index pass records them, counting the staged
		// element the held block holds (pmdoc.DocumentTotals.UncreatableElements), so the
		// retype reads which staged elements the unread blocks hold from them.
		seedVersionTotals(t, service, artifactID)
		ids := editIndexTopLevelIDs(t, service, artifactID)
		if len(ids) != 3 {
			t.Fatalf("top-level blocks = %d, want 3", len(ids))
		}
		introID, targetID, heldID := ids[0], ids[1], ids[2]
		outcome, err := editCostApply(service, artifactID, []model.EditOp{{
			Op:    "retype",
			Block: targetID,
			Type:  "future",
		}}, nil)
		if err != nil {
			t.Fatalf("retype to held staged element failed: %v", err)
		}
		if !outcome.Changed {
			t.Fatal("expected retype to change the document")
		}
		stored := documentText(t, service, artifactID)
		if strings.Count(stored, ":::future{") != 2 {
			t.Fatalf("stored document should hold two future blocks:\n%s", stored)
		}
		work, held := readBlockWork(t, service)
		if !held {
			t.Fatal("document service has no block-work recorder")
		}
		if len(work.Whole) != 0 {
			t.Errorf("retype with held staged element recorded whole work: %+v", work.Whole)
		}
		if work.Read[introID] != 0 || work.Read[heldID] != 0 {
			t.Errorf("retype read untouched siblings (intro=%d held=%d): %+v", work.Read[introID], work.Read[heldID], work.Read)
		}
	})
}
