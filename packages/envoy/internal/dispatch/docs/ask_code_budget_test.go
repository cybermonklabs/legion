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
// alone, as the asks' fingerprints render it, keeps its line ending. Where the fingerprints differ,
// the upload is taken by the ask's bytes in each side's whole render (askMarkdownInPlace).
func TestAnUploadOfTheDocumentsOwnMarkdownKeepsAnUnreadableAskAfterParagraphsSpendTheCodeBudget(t *testing.T) {
	t.Parallel()
	uploadKeepsAnUnreadableAskBesideCodeBudgetWork(t, []string{"paragraphs", "short"}, "a `b -x`")
}

// uploadKeepsAnUnreadableAskBesideCodeBudgetWork checks an upload of a document's own markdown
// against that document. blocks are the document's blocks in order: `short` holds the code `b` LF
// `-x` in a paragraph after its options; `long` holds 40,000 such lines in a paragraph before its
// options, which its content rule takes; `paragraphs` are four paragraphs outside any ask, each
// holding 10,000 such lines. Each of those lines is a read of some ten units, so a render of long,
// or of the paragraphs, reaches pmdoc's read budget (codeLineReadBudget) and joins every line
// after that by the safe rule. wantShort is short's paragraph as the document's render writes it.
// Whichever comparison decides short, it must find the two sides equal and take the upload:
// short's two fingerprints (newAskMarkdown), the stored document's and the upload's, where they
// are equal, else short's bytes in each side's whole render (askMarkdownInPlace). Without that
// second comparison the upload is refused exactly where the fingerprints differ, and an upload
// that changes short's code is refused either way. The check here is the content rule alone
// (pmdoc.AskContentError): long's wording is past the bound a write holds an ask's wording to,
// and that bound is not what this checks.
func uploadKeepsAnUnreadableAskBesideCodeBudgetWork(t *testing.T, blocks []string, wantShort string) {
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
	target, err := parseReplacing(current, markdown)
	if err != nil {
		t.Fatal(err)
	}

	type fingerprintRender struct {
		side, id string
		// budget is which call of the fingerprints function gave the function that wrote it.
		budget int
		value  string
	}
	var renders []fingerprintRender
	budgets := 0
	fingerprints := func() func(*pmdoc.Node) (string, error) {
		budget, fingerprint := budgets, newAskMarkdown()
		budgets++
		return func(ask *pmdoc.Node) (string, error) {
			value, err := fingerprint(ask)
			side := "upload"
			if slices.Contains(current.Children, ask) {
				side = "stored"
			}
			renders = append(renders, fingerprintRender{side: side, id: ask.ID(), budget: budget, value: value})
			return value, err
		}
	}
	inPlace := map[*pmdoc.Node]map[string]string{}
	askBytesInPlace := func(tree *pmdoc.Node) (map[string]string, error) {
		places, err := askMarkdownInPlace(tree)
		inPlace[tree] = places
		return places, err
	}
	if err := refuseChangedAsks(current, target, pmdoc.AskContentError, fingerprints, askBytesInPlace); err != nil {
		t.Errorf("the upload of the document's own markdown was refused: %v", err)
	}

	t.Logf("order: %s", strings.Join(blocks, ", "))
	shorts := map[string][]string{}
	for index, render := range renders {
		var spentBy []string
		for _, earlier := range renders[:index] {
			if earlier.budget == render.budget {
				spentBy = append(spentBy, earlier.side+" "+earlier.id)
			}
		}
		start := "a fresh budget"
		if len(spentBy) > 0 {
			start = fmt.Sprintf("the budget the fingerprints of %s left", strings.Join(spentBy, ", "))
		}
		t.Logf("the %s fingerprint of %s starts with %s (budget %d)", render.side, render.id, start, render.budget)
		if render.id == "short" {
			shorts[render.side] = append(shorts[render.side], render.value)
		}
	}
	if len(shorts["stored"]) != 1 || len(shorts["upload"]) != 1 {
		t.Fatalf("short's fingerprints written: %d stored, %d upload, want one each", len(shorts["stored"]), len(shorts["upload"]))
	}
	stored, uploaded := shorts["stored"][0], shorts["upload"][0]
	agree := stored == uploaded
	if agree {
		t.Logf("decided by short's fingerprints, equal: %q", stored)
		if len(inPlace) != 0 {
			t.Error("the check compared the asks' bytes in each side's whole render after short's fingerprints were equal")
		}
	} else {
		storedInPlace, inStored := inPlace[current]["short"]
		uploadedInPlace, inUpload := inPlace[target]["short"]
		t.Logf("decided by short's bytes in each side's whole render: stored %q, upload %q (fingerprints stored %q, upload %q)", storedInPlace, uploadedInPlace, stored, uploaded)
		if !inStored || !inUpload || storedInPlace != uploadedInPlace {
			t.Errorf("short's bytes in each side's whole render: stored %q (%v), upload %q (%v), want both, equal", storedInPlace, inStored, uploadedInPlace, inUpload)
		}
	}

	err = refuseChangedAsks(current, target, pmdoc.AskContentError, newAskMarkdown, nil)
	switch {
	case agree && err != nil:
		t.Errorf("control: with the fingerprints alone, the upload of the document's own markdown = %v, want it taken", err)
	case !agree && (err == nil || !strings.Contains(err.Error(), `"short"`)):
		t.Errorf("control: with the fingerprints alone, the upload of the document's own markdown = %v, want short refused", err)
	}

	changed, err := parseReplacing(current, strings.Replace(markdown, wantShort, strings.Replace(wantShort, "-x", "-y", 1), 1))
	if err != nil {
		t.Fatal(err)
	}
	if err := refuseChangedAsks(current, changed, pmdoc.AskContentError, newAskMarkdown, askMarkdownInPlace); err == nil || !strings.Contains(err.Error(), `"short"`) {
		t.Errorf("control: an upload changing short's code = %v, want short refused", err)
	}
}
