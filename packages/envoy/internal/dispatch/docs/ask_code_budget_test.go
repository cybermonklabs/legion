package docs

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// An upload is checked against the asks the document holds by each ask's markdown
// (newAskMarkdown): the document's asks spend one code line budget in document order, as the
// document's render spends its own, and the upload's asks another. The ask `short`, first here,
// holds code whose second line is `-x` in a paragraph after its options, which its content rule
// refuses, so the check compares it by its markdown; the document's render reads that line and
// keeps its line ending. The ask `long` after it spends the whole budget. A budget the two sides
// shared would be spent by the document's `long` before the upload's `short` is written, which
// would then be written by the safe rule, joining the line ending the stored markdown keeps.
func TestAnUploadOfTheDocumentsOwnMarkdownKeepsAnUnreadableAskBeforeCodeBudgetWork(t *testing.T) {
	t.Parallel()
	uploadKeepsAnUnreadableAskBesideCodeBudgetWork(t, []string{"short", "long"}, "a `b\n-x`")
}

// As above, with `long` first: the document's render spends the whole budget on it and writes
// `short` after it by the safe rule, which joins `-x` to the line above, and the document's
// `short`, written after the document's `long` under one budget, is written so too. A budget for
// each ask would write it by reading, keeping the line ending the stored markdown joined.
func TestAnUploadOfTheDocumentsOwnMarkdownKeepsAnUnreadableAskAfterCodeBudgetWork(t *testing.T) {
	t.Parallel()
	uploadKeepsAnUnreadableAskBesideCodeBudgetWork(t, []string{"long", "short"}, "a `b -x`")
}

// As above, with ordinary paragraphs before `short` in place of `long`: their code spends the
// whole budget, so the document's render writes `short` by the safe rule, where `short` rendered
// alone, as the asks' fingerprints render it, keeps its line ending. The fingerprints differ, so
// the upload is taken by the ask's bytes in each side's whole render (askMarkdownInPlace), which
// the control shows by refusing the upload without that comparison.
func TestAnUploadOfTheDocumentsOwnMarkdownKeepsAnUnreadableAskAfterParagraphsSpendTheCodeBudget(t *testing.T) {
	t.Parallel()
	current, target := uploadKeepsAnUnreadableAskBesideCodeBudgetWork(t, []string{"paragraphs", "short"}, "a `b -x`")
	if err := refuseChangedAsks(current, target, pmdoc.AskContentError, newAskMarkdown, nil); err == nil || !strings.Contains(err.Error(), `"short"`) {
		t.Errorf("control: with the fingerprints alone, the upload of the document's own markdown = %v, want short refused", err)
	}
}

// uploadKeepsAnUnreadableAskBesideCodeBudgetWork checks an upload of a document's own markdown,
// and one that changes the code of its ask `short`, against that document, and returns the
// document and the unchanged upload's tree. blocks are the document's blocks in order: `short`
// holds the code `b` LF `-x` in a paragraph after its options; `long` holds 40,000 such lines in a
// paragraph before its options, which its content rule takes; `paragraphs` are four paragraphs
// outside any ask, each holding 10,000 such lines. Each of those lines is a read of some ten
// units, so a render of long, or of the paragraphs, reaches pmdoc's read budget
// (codeLineReadBudget) and joins every line after that by the safe rule. wantShort is short's
// paragraph as the document's render writes it. The check here is the content rule alone
// (pmdoc.AskContentError): long's wording is past the bound a write holds an ask's wording to, and
// that bound is not what this checks.
func uploadKeepsAnUnreadableAskBesideCodeBudgetWork(t *testing.T, blocks []string, wantShort string) (current, target *pmdoc.Node) {
	t.Helper()
	var source strings.Builder
	for _, block := range blocks {
		switch block {
		case "short", "long":
			fmt.Fprintf(&source, ":::ask{#%s urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich %s?\n\n- A\n- B\n:::\n\n", block, block)
		case "paragraphs":
			for index := range 4 {
				fmt.Fprintf(&source, "Paragraph %d.\n\n", index)
			}
		default:
			t.Fatalf("no block %q", block)
		}
	}
	current, err := pmdoc.Parse(source.String())
	if err != nil {
		t.Fatal(err)
	}
	code := func(lines int) []*pmdoc.Node {
		return []*pmdoc.Node{
			{Type: "text", Text: "a "},
			{Type: "text", Text: "b" + strings.Repeat("\n-x", lines), Marks: []pmdoc.Mark{{Type: "inlineCode"}}},
		}
	}
	for _, block := range current.Children {
		switch {
		case block.ID() == "short":
			block.Children = append(block.Children, &pmdoc.Node{Type: "paragraph", Children: code(1)})
		case block.ID() == "long":
			block.Children = slices.Insert(block.Children, 1, &pmdoc.Node{Type: "paragraph", Children: code(40_000)})
		case block.Type == "paragraph":
			block.Children = code(10_000)
		}
	}
	pmdoc.EnsureBlockIDs(current)
	markdown, err := pmdoc.Render(current)
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(markdown, wantShort); count != 1 {
		t.Fatalf("control: the document's render wrote short's paragraph as %q %d times, want once", wantShort, count)
	}
	if !strings.Contains(markdown, "a `b -x -x") {
		t.Fatal("control: the document's render did not reach its read budget and join a block's lines")
	}
	target, err = parseReplacing(current, markdown)
	if err != nil {
		t.Fatal(err)
	}
	if err := refuseChangedAsks(current, target, pmdoc.AskContentError, newAskMarkdown, askMarkdownInPlace); err != nil {
		t.Errorf("the upload of the document's own markdown was refused: %v", err)
	}
	changed, err := parseReplacing(current, strings.Replace(markdown, wantShort, strings.Replace(wantShort, "-x", "-y", 1), 1))
	if err != nil {
		t.Fatal(err)
	}
	if err := refuseChangedAsks(current, changed, pmdoc.AskContentError, newAskMarkdown, askMarkdownInPlace); err == nil || !strings.Contains(err.Error(), `"short"`) {
		t.Errorf("an upload changing short's code = %v, want short refused", err)
	}
	return current, target
}
