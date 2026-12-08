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
	uploadKeepsAnUnreadableAskBesideCodeBudgetWork(t, true, "a `b\n-x`")
}

// As above, with `long` first: the document's render spends the whole budget on it and writes
// `short` after it by the safe rule, which joins `-x` to the line above, and the document's
// `short`, written after the document's `long` under one budget, is written so too. A budget for
// each ask would write it by reading, keeping the line ending the stored markdown joined.
func TestAnUploadOfTheDocumentsOwnMarkdownKeepsAnUnreadableAskAfterCodeBudgetWork(t *testing.T) {
	t.Parallel()
	uploadKeepsAnUnreadableAskBesideCodeBudgetWork(t, false, "a `b -x`")
}

// uploadKeepsAnUnreadableAskBesideCodeBudgetWork checks an upload of a document's own markdown,
// and one that changes the code of its ask `short`, against that document: `short` holds the code
// `b` LF `-x` in a paragraph after its options, and `long`, first where shortFirst is false, holds
// 40,000 such lines in a paragraph before its options, which its content rule takes. Each of
// long's lines is a read of some ten units, so a render of long reaches pmdoc's read budget
// (codeLineReadBudget) and joins every line by the safe rule. wantShort is short's paragraph as the
// document's render writes it. The check here is the content rule alone (pmdoc.AskContentError):
// long's wording is past the bound a write holds an ask's wording to, and that bound is not what
// this checks.
func uploadKeepsAnUnreadableAskBesideCodeBudgetWork(t *testing.T, shortFirst bool, wantShort string) {
	t.Helper()
	ids := []string{"short", "long"}
	if !shortFirst {
		slices.Reverse(ids)
	}
	var source strings.Builder
	for _, id := range ids {
		fmt.Fprintf(&source, ":::ask{#%s urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich %s?\n\n- A\n- B\n:::\n\n", id, id)
	}
	current, err := pmdoc.Parse(source.String())
	if err != nil {
		t.Fatal(err)
	}
	code := func(value string) *pmdoc.Node {
		return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
			{Type: "text", Text: "a "},
			{Type: "text", Text: value, Marks: []pmdoc.Mark{{Type: "inlineCode"}}},
		}}
	}
	for _, ask := range current.Children {
		switch ask.ID() {
		case "short":
			ask.Children = append(ask.Children, code("b\n-x"))
		case "long":
			ask.Children = slices.Insert(ask.Children, 1, code("b"+strings.Repeat("\n-x", 40_000)))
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
		t.Fatal("control: the document's render did not reach its read budget in long and join long's lines")
	}
	target, err := parseReplacing(current, markdown)
	if err != nil {
		t.Fatal(err)
	}
	if err := refuseChangedAsks(current, target, pmdoc.AskContentError, newAskMarkdown); err != nil {
		t.Errorf("the upload of the document's own markdown was refused: %v", err)
	}
	changed, err := parseReplacing(current, strings.Replace(markdown, wantShort, strings.Replace(wantShort, "-x", "-y", 1), 1))
	if err != nil {
		t.Fatal(err)
	}
	if err := refuseChangedAsks(current, changed, pmdoc.AskContentError, newAskMarkdown); err == nil || !strings.Contains(err.Error(), `"short"`) {
		t.Errorf("an upload changing short's code = %v, want short refused", err)
	}
}
