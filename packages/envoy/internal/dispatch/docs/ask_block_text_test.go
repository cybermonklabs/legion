package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// flipDecision is a decision block whose question holds a link and a picture, as a Legion
// finding's does.
const flipDecision = ":::ask{#flip urgency=\"med\" multiple=\"false\" state=\"open\"}\n" +
	"Should the audit run first? See [the run](https://ci.test/runs/7) ![Flip rate](https://ci.test/flip.png)\n\n" +
	"- Ship: Release it\n- Hold: Wait for review\n:::\n"

// A rewrite's question is markdown (AskBlockEdit.QuestionMarkdown): it is read as the document
// holds it, written back as the document's own markdown, so the block keeps its picture and its
// link, and the row takes the plain text. A rewrite that turns the picture into a bare address
// writes nothing, and the refusal names the picture.
func TestSetAskBlockTextWritesAMarkdownQuestionWithItsPicture(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, flipDecision)
	settleCurrentGeneration(t, service, artifactID)

	question, _, err := AskBlockQuestionMarkdown(liveMarkdownOf(t, service, artifactID), "flip", nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Should the audit run first? See [the run](https://ci.test/runs/7) ![Flip rate](https://ci.test/flip.png)"; question != want {
		t.Fatalf("the block's question is %q, want %q", question, want)
	}

	rewritten := strings.Replace(question, "Should the audit run first?", "Run the audit first?", 1)
	var stored AskBlockText
	if err := joinedWrite(service, func(ctx context.Context) error {
		var err error
		stored, err = service.SetAskBlockText(ctx, artifactID, "flip",
			AskBlockEdit{Question: &rewritten, QuestionMarkdown: true}, model.Actor{Kind: "system", ID: "dispatch-reviewer"})
		return err
	}); err != nil {
		t.Fatalf("the rewrite's write: %v", err)
	}
	markdown := liveMarkdownOf(t, service, artifactID)
	for _, kept := range []string{"Run the audit first?", "[the run](https://ci.test/runs/7)", "![Flip rate](https://ci.test/flip.png)"} {
		if !strings.Contains(markdown, kept) {
			t.Fatalf("the document after the rewrite holds no %q:\n%s", kept, markdown)
		}
	}
	if stored.Question != "Run the audit first? See the run" {
		t.Fatalf("the row takes %q, want the plain text the block reads back as", stored.Question)
	}

	before := liveTree(t, service, artifactID)
	bare := strings.Replace(rewritten, "![Flip rate](https://ci.test/flip.png)", "https://ci.test/flip.png", 1)
	err = sendAskBlockEdit(service, artifactID, "flip", AskBlockEdit{Question: &bare, QuestionMarkdown: true})
	var unrepresentable *ErrAskBlockUnrepresentable
	if !errors.As(err, &unrepresentable) || unrepresentable.Reason != `it drops the picture "https://ci.test/flip.png"` {
		t.Fatalf("a rewrite dropping the picture: err = %v, want the refusal naming the picture", err)
	}
	if !liveTree(t, service, artifactID).EqualWithBlockIDs(before) {
		t.Fatal("a refused rewrite changed the document")
	}
}

// A decision block a newer build wrote may close with a reading (pmdoc.TypedContent), which is no
// part of its question: the question a rewrite reads (AskBlockQuestionMarkdown) leaves it out, its
// link with it, so a rewrite neither weighs the reading's words as the question's nor writes them
// into the question it writes back.
func TestAskBlockQuestionMarkdownLeavesOutTheReadingsABlockClosesWith(t *testing.T) {
	t.Parallel()
	markdown := "::::ask{#flip urgency=\"med\" multiple=\"false\"}\n" +
		"Should the audit run first? See [the run](https://ci.test/runs/7)\n\n" +
		"- Ship: Release it\n- Hold: Wait for review\n\n" +
		":::reading{#r1}\nThe agent reads it as [Ship](https://ci.test/ship).\n:::\n::::\n"
	question, _, err := AskBlockQuestionMarkdown(markdown, "flip", nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "Should the audit run first? See [the run](https://ci.test/runs/7)"; question != want {
		t.Fatalf("the block's question is %q, want %q, without the reading it closes with", question, want)
	}
}

// Every other edit's question is plain text, as it always was: the same markdown sent without
// QuestionMarkdown is written as the words it spells, and the block holds no picture.
func TestSetAskBlockTextWritesAPlainQuestionAsText(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, flipDecision)
	settleCurrentGeneration(t, service, artifactID)

	question := "Run the audit first? ![Flip rate](https://ci.test/flip.png)"
	var stored AskBlockText
	if err := joinedWrite(service, func(ctx context.Context) error {
		var err error
		stored, err = service.SetAskBlockText(ctx, artifactID, "flip", AskBlockEdit{Question: &question}, model.Actor{Kind: "user", ID: "alice"})
		return err
	}); err != nil {
		t.Fatalf("the plain edit: %v", err)
	}
	if stored.Question != question {
		t.Fatalf("the row takes %q, want the text as sent", stored.Question)
	}
	if markdown := liveMarkdownOf(t, service, artifactID); strings.Contains(markdown, "![Flip rate](") {
		t.Fatalf("a plain edit wrote a picture:\n%s", markdown)
	}
}

// A question edit on a build that only reads math reads the edited block back in the grammar its
// render wrote. The formula in the option it leaves alone, and the one in the reading the block
// closes with, stay formulas in the live document, served text and saved version.
func TestSetAskBlockTextKeepsAnUnchangedFormulaOnABuildThatOnlyReadsMath(t *testing.T) {
	// Not parallel: seedHoldingMath calls pmdoc.CreateStagedForTest, which changes the process-wide
	// creation policy.
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	const priced = "::::ask{#price urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich price?\n\n" +
		"- Low: Pay $x$ now\n- High: Pay more\n\n:::reading{#r1}\nThe agent reads it as $x$.\n:::\n::::\n"
	service, artifactID := seedHoldingMath(t, priced)
	question := "Which price now?"
	var stored AskBlockText
	if err := joinedWrite(service, func(ctx context.Context) (err error) {
		stored, err = service.SetAskBlockText(ctx, artifactID, "price", AskBlockEdit{Question: &question}, alice)
		return err
	}); err != nil {
		t.Fatalf("edit the question of an ask holding a formula: %v", err)
	}
	if stored.Question != question || len(stored.Options) != 2 ||
		stored.Options[0] != (model.AskOption{Label: "Low", Description: "Pay x now"}) {
		t.Fatalf("the row takes %+v, want the new question and the option formula read as x", stored)
	}
	requireFormulas := func(where string, tree *pmdoc.Node) {
		t.Helper()
		if formulas := formulasIn(tree, "x"); formulas != 2 {
			rendered, _ := pmdoc.Render(tree)
			t.Fatalf("%s holds %d formulas x, want the option's and the reading's:\n%s", where, formulas, rendered)
		}
	}
	requireFormulas("the live document", liveTree(t, service, artifactID))
	served, math, err := service.Text(ctx, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := pmdoc.ParseRendered(served, math)
	if err != nil {
		t.Fatal(err)
	}
	requireFormulas("the served text", tree)
	snapshotAndCommitVersion(t, service, artifactID, alice)
	var saved string
	var stamp *int
	if err := service.store.Pool.QueryRow(ctx, `
		select markdown, renderer_version from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&saved, &stamp); err != nil {
		t.Fatal(err)
	}
	if tree, err = pmdoc.ParseStoredRendering(saved, stamp); err != nil {
		t.Fatal(err)
	}
	requireFormulas("the saved version", tree)
}

// A rewrite's markdown question is read in the grammar its render wrote
// (AskBlockEdit.QuestionRead), so a formula the rewrite keeps stays a formula on a build that
// only reads math. The same markdown sent as request input is read in this build's input
// grammar, which reads its dollars as text. Equal bytes holding a `$` ask the block's question
// only in the grammar its render wrote (asksQuestion); dollar-free bytes ask the same question
// in either grammar. A question already asked keeps the document, its inner block ids included.
func TestSetAskBlockTextReadsQuestionsInTheirGrammarAndKeepsThoseAlreadyAsked(t *testing.T) {
	// Not parallel: seedHoldingMath calls pmdoc.CreateStagedForTest, which changes the process-wide
	// creation policy.
	actor := model.Actor{Kind: "system", ID: "dispatch-reviewer"}
	// Each row seeds its own block, sends question read as read says, and checks the row's stored
	// question, whether the document is kept block ids and all, and how many formulas it holds.
	for _, row := range []struct {
		name, blockQuestion, question, stored string
		read                                  pmdoc.RenderingRead
		kept                                  bool
		formulas                              int
	}{
		{
			name: "a rewrite of the rendered question", blockQuestion: "Pay $x$ now?", question: "Pay $x$ today?", stored: "Pay x today?",
			read: pmdoc.RenderingRead{Rendered: true, Math: true}, kept: false, formulas: 1,
		},
		{
			name: "request input", blockQuestion: "Pay $x$ now?", question: "Pay $x$ tomorrow?", stored: "Pay $x$ tomorrow?",
			read: pmdoc.RenderingRead{}, kept: false, formulas: 0,
		},
		{
			name: "a rewrite of a base-grammar render", blockQuestion: "Pay $y$.", question: "Pay $y$.", stored: "Pay $y$.",
			read: pmdoc.RenderingRead{Rendered: true}, kept: false, formulas: 0,
		},
		{
			name: "request input, read in the base input grammar", blockQuestion: "Pay $y$.", question: "Pay $y$.", stored: "Pay $y$.",
			read: pmdoc.RenderingRead{}, kept: false, formulas: 0,
		},
		{
			name: "a retry of the math-grammar render", blockQuestion: "Pay $y$.", question: "Pay $y$.", stored: "Pay y.",
			read: pmdoc.RenderingRead{Rendered: true, Math: true}, kept: true, formulas: 1,
		},
		{
			name: "a dollar-free rewrite of a math-grammar render", blockQuestion: "Pay now.", question: "Pay now.", stored: "Pay now.",
			read: pmdoc.RenderingRead{Rendered: true, Math: true}, kept: true, formulas: 0,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			service, artifactID := seedHoldingMath(t, ":::ask{#price urgency=\"med\" multiple=\"false\" state=\"open\"}\n"+
				row.blockQuestion+"\n\n- Low: Pay less\n- High: Pay more\n:::\n")
			before := liveTree(t, service, artifactID)
			question := row.question
			edit := AskBlockEdit{Question: &question, QuestionMarkdown: true, QuestionRead: row.read}
			var stored AskBlockText
			if err := joinedWrite(service, func(ctx context.Context) (err error) {
				stored, err = service.SetAskBlockText(ctx, artifactID, "price", edit, actor)
				return err
			}); err != nil {
				t.Fatalf("the write of %q: %v", question, err)
			}
			after := liveTree(t, service, artifactID)
			formulas := formulasIn(after, "")
			if formulas != row.formulas || stored.Question != row.stored {
				t.Fatalf("after %q the block holds %d formulas and the row takes %q, want %d and %q:\n%s",
					question, formulas, stored.Question, row.formulas, row.stored, liveMarkdownOf(t, service, artifactID))
			}
			if kept := after.EqualWithBlockIDs(before); kept != row.kept {
				t.Fatalf("after %q the document is the one before it, block ids and all: %t, want %t", question, kept, row.kept)
			}
		})
	}
}

// formulasIn counts inline formulas in tree with source, or every formula when source is empty.
func formulasIn(tree *pmdoc.Node, source string) int {
	formulas := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "math_inline" && (source == "" || pmdoc.MathSource(node) == source) {
			formulas++
		}
		return true
	})
	return formulas
}

// An options edit reparses the merged list in its render's grammar without converting an
// existing math-language code block into a formula or changing another option's formula.
func TestAskOptionsEditKeepsExistingMathAndMathLanguageCode(t *testing.T) {
	// Not parallel: seedHoldingMath calls pmdoc.CreateStagedForTest.
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	service, artifactID := seedHoldingMath(t, ":::ask{#price urgency=\"med\" multiple=\"false\"}\nWhich price?\n\n"+
		"- Low: Pay $x$ now\n- High: Pay more\n:::\n")
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		item := askBlockLists(firstAsk(tree))[0].Children[0]
		code := codeBlockNode("legacy <- \"$x$\"")
		code.Attrs.Core = pmdoc.CodeBlockAttrs{Language: pmdoc.Some("math")}
		item.Children = append(item.Children, code)
		return tree
	})
	before := askOptionList(t, service, artifactID).Children[0]
	options := []model.AskOption{{Label: "Low", Description: "Pay x now"}, {Label: "High", Description: "Pay more later"}}
	if err := joinedWrite(service, func(ctx context.Context) error {
		_, err := service.SetAskBlockText(ctx, artifactID, "price", AskBlockEdit{Options: &options}, alice)
		return err
	}); err != nil {
		t.Fatalf("edit the other option: %v", err)
	}
	if after := askOptionList(t, service, artifactID).Children[0]; !after.EqualWithBlockIDs(before) {
		t.Fatal("the unchanged option lost its formula, legacy code or block ids")
	}
	served, math, err := service.Text(ctx, artifactID)
	if err != nil {
		t.Fatal(err)
	}
	tree, err := pmdoc.ParseRendered(served, math)
	if err != nil {
		t.Fatal(err)
	}
	servedItem := askBlockLists(firstAsk(tree))[0].Children[0]
	if !servedItem.Equal(before) {
		t.Fatalf("the served option lost its formula or legacy code:\n%s", served)
	}
	snapshotAndCommitVersion(t, service, artifactID, alice)
	var saved string
	var stamp *int
	if err := service.store.Pool.QueryRow(ctx, `
		select markdown, renderer_version from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&saved, &stamp); err != nil {
		t.Fatal(err)
	}
	tree, err = pmdoc.ParseStoredRendering(saved, stamp)
	if err != nil {
		t.Fatal(err)
	}
	if item := askBlockLists(firstAsk(tree))[0].Children[0]; !item.Equal(before) {
		t.Fatalf("the saved option lost its formula or legacy code:\n%s", saved)
	}
}

// Stored wording keeps literal dollars as text and formulas as formulas, independently of the
// reader build's creation policy. The question reader and the full wording reader share the stamp.
func TestStoredAskBlockWordingReadsItsRendererStamp(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	for _, row := range []struct {
		name, question, wantQuestion, wantOption string
		stamp                                    *int
		creating, wantMath                       bool
	}{
		{"base stamp on a creating build", "Pay $x$ now?", "Pay \\$x\\$ now?", "Pay $y$ now", new(pmdoc.RendererVersion), true, true},
		{"no stamp on a creating build", "Pay $x$ now?", "Pay \\$x\\$ now?", "Pay $y$ now", nil, true, true},
		{"base stamp on a reading build", "Pay $x$ now?", "Pay $x$ now?", "Pay $y$ now", new(pmdoc.RendererVersion), false, false},
		{"math stamp on a reading build", "Pay $x$ beside \\$z\\$ now?", "Pay $x$ beside \\$z\\$ now?", "Pay y now", new(100), false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.creating {
				defer pmdoc.CreateStagedForTest()()
			}
			markdown := ":::ask{#price urgency=\"med\" multiple=\"false\"}\n" + row.question + "\n\n- Low: Pay $y$ now\n:::\n"
			question, math, options, err := AskBlockWording(markdown, "price", row.stamp)
			if err != nil || question != row.wantQuestion || math != row.wantMath || len(options) != 1 ||
				options[0] != (model.AskOption{Label: "Low", Description: row.wantOption}) {
				t.Fatalf("wording = %q (math %t), %+v, %v, want %q (math %t) and option %q",
					question, math, options, err, row.wantQuestion, row.wantMath, row.wantOption)
			}
			if question, math, err := AskBlockQuestionMarkdown(markdown, "price", row.stamp); err != nil || question != row.wantQuestion || math != row.wantMath {
				t.Fatalf("question markdown = %q (math %t), %v, want %q (math %t)", question, math, err, row.wantQuestion, row.wantMath)
			}
		})
	}
}

func TestNativeOptionWordingKeepsMarksLinksAndOnlyWholeFormulas(t *testing.T) {
	// Not parallel: CreateStagedForTest changes the process-wide creation policy.
	for _, creating := range []bool{false, true} {
		t.Run(fmt.Sprint("creating=", creating), func(t *testing.T) {
			if creating {
				defer pmdoc.CreateStagedForTest()()
			}
			markdown := ":::ask{#price urgency=\"med\" multiple=\"true\"}\nWhich price?\n\n" +
				"- **Pick** [$x^2$ now](https://price.test/pick): A description\n" +
				"- **Marked:** description\n" +
				"- $a: b$: Tail\n" +
				"- $u\n- v$\n" +
				"- &#x2003;&#13;&#10;**Wide**&#x2003;: &#13;&#10;  trimmed&#x2003;\n" +
				"- **Bold** choice: costs $y$ now\n:::\n"
			renderings := AskBlockRenderings(markdown, []string{"price", "missing"}, new(pmdoc.MathRendererVersion))
			options := renderings["price"].Options
			if len(options) != 7 {
				t.Fatalf("native options = %+v, want seven", options)
			}
			if missing, held := renderings["missing"]; held {
				t.Fatalf("a missing ask block returned native labels %+v", missing)
			}
			for index, want := range []struct {
				option                             model.AskOption
				labelFormulas, descriptionFormulas int
			}{
				{model.AskOption{Label: "Pick x^2 now", Description: "A description"}, 1, 0},
				{model.AskOption{Label: "Marked", Description: "description"}, 0, 0},
				{model.AskOption{Label: "a", Description: "b: Tail"}, 0, 0},
				{model.AskOption{Label: "$u"}, 0, 0},
				{model.AskOption{Label: "v$"}, 0, 0},
				{model.AskOption{Label: "Wide", Description: "trimmed"}, 0, 0},
				{model.AskOption{Label: "Bold choice", Description: "costs y now"}, 0, 1},
			} {
				if options[index].Option != want.option {
					t.Fatalf("option %d = %+v, want %+v", index, options[index].Option, want.option)
				}
				label, err := options[index].Label.Read.Parse(options[index].Label.Markdown)
				if err != nil || pmdoc.TextContent(label) != want.option.Label {
					t.Fatalf("option %d label = %q, %v, want %q", index, pmdoc.TextContent(label), err, want.option.Label)
				}
				if index == 0 {
					var linked, bold bool
					pmdoc.Walk(label, func(node *pmdoc.Node) bool {
						linked = linked || pmdoc.HasMark(node, "link")
						bold = bold || pmdoc.HasMark(node, "strong")
						return true
					})
					if !linked || !bold || !strings.Contains(options[index].Label.Markdown, "https://price.test/pick") {
						t.Fatalf("the native label lost its marks or link: %s", options[index].Label.Markdown)
					}
				}
				if got := formulasIn(label, ""); got != want.labelFormulas {
					t.Fatalf("option %d has %d formulas, want %d", index, got, want.labelFormulas)
				}
				// Only a text holding a formula counts as one, whatever grammar the build writes in.
				if options[index].Label.Formula != (want.labelFormulas == 1) {
					t.Fatalf("option %d label holds a formula = %t, want %t", index, options[index].Label.Formula, want.labelFormulas == 1)
				}
				if want.option.Description != "" {
					description, err := options[index].Description.Read.Parse(options[index].Description.Markdown)
					if err != nil {
						t.Fatal(err)
					}
					if pmdoc.TextContent(description) != want.option.Description || formulasIn(description, "") != want.descriptionFormulas {
						t.Fatalf("option %d description changed its boundary or gained a partial formula: %s", index, options[index].Description.Markdown)
					}
					if options[index].Description.Formula != (want.descriptionFormulas == 1) {
						t.Fatalf("option %d description holds a formula = %t, want %t", index, options[index].Description.Formula, want.descriptionFormulas == 1)
					}
				}
			}
		})
	}
}

// Conversion rebuilds existing section nodes as a decision or a reading on a build that only
// reads math. The spec already holds math, so the move creates no new element type there.
// Each resulting block keeps its section's formula in the saved spec.
func TestDecisionConversionKeepsExistingDecisionAndReadingFormulas(t *testing.T) {
	// Not parallel: CreateStagedForTest seeds formulas before the non-creating conversion.
	ctx := context.Background()
	var issue *restoreIssue
	func() {
		defer pmdoc.CreateStagedForTest()()
		issue = newRestoreIssue(t, "# Spec\n\nThe spec already holds $z$.\n\n"+
			":::ask{#q1 urgency=\"med\" multiple=\"false\"}\nWhich price?\n:::\n")
	}()
	ask := issue.answer(issue.spec, "q1", "The lower price.")
	func() {
		defer pmdoc.CreateStagedForTest()()
		issue.document("decisions-md", "decisions.md", false, "decisions",
			"# Decisions\n\n## An independent price\n\nPay $x$ now.\n\n"+
				"## The answer's price\n\nThe answer dispatch://DOC-1/ask/"+ask+" means pay $y$ now.\n")
	}()
	if result := issue.run(true); result.Decisions != 1 || result.Readings != 1 || !result.Retired {
		t.Fatalf("conversion = %+v, want one decision, one reading and the document retired", result)
	}
	var saved string
	var stamp *int
	if err := issue.database.Pool.QueryRow(ctx, `
		select markdown, renderer_version from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, issue.spec).Scan(&saved, &stamp); err != nil {
		t.Fatal(err)
	}
	tree, err := pmdoc.ParseStoredRendering(saved, stamp)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]string{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.Type == "decision" || node.Type == "reading" {
			pmdoc.Walk(node, func(child *pmdoc.Node) bool {
				if child.Type == "math_inline" {
					found[node.Type] = pmdoc.MathSource(child)
				}
				return true
			})
		}
		return true
	})
	if found["decision"] != "x" || found["reading"] != "y" {
		t.Fatalf("converted formulas = %v, want decision x and reading y:\n%s", found, saved)
	}
}
