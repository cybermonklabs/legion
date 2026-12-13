package docs

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// An upload is checked against the asks the document holds by each ask's tree as uploaded
// (uploadedAskToken), then by its markdown (newAskMarkdown): the document's asks spend one code
// line budget in document order, as the document's render spends its own, and the upload's asks
// another. The ask `short`, first here, holds code whose second line is `-x` in a paragraph after
// its options, which its content rule refuses, so the check compares it; the document's render
// reads that line and keeps its line ending, so the upload carries short's tree unchanged. The ask
// `long` after it spends the whole budget. A budget the two sides shared would be spent by the
// document's `long` before the upload's `short` is written, which would then be written by the
// safe rule, joining the line ending the stored markdown keeps.
func TestAnUploadOfTheDocumentsOwnMarkdownKeepsAnUnreadableAskBeforeCodeBudgetWork(t *testing.T) {
	t.Parallel()
	uploadKeepsAnUnreadableAskBesideCodeBudgetWork(t, []string{"short", "long"}, "a `b\n-x`")
}

// As above, with `long` first: the document's render spends the whole budget on it and writes
// `short` after it by the safe rule, which joins `-x` to the line above, so the upload's short
// holds a space where the stored short holds a line feed, and the trees differ. The document's
// `short`, written after the document's `long` under one budget, is written by the safe rule too.
// A budget for each ask would write it by reading, keeping the line ending the stored markdown
// joined.
func TestAnUploadOfTheDocumentsOwnMarkdownKeepsAnUnreadableAskAfterCodeBudgetWork(t *testing.T) {
	t.Parallel()
	uploadKeepsAnUnreadableAskBesideCodeBudgetWork(t, []string{"long", "short"}, "a `b -x`")
}

// As above, with ordinary paragraphs before `short` in place of `long`: their code spends the
// whole budget, so the document's render writes `short` by the safe rule, where `short` rendered
// alone, as the asks' fingerprints render it, keeps its line ending. The trees and the
// fingerprints differ, and the upload is taken by the ask's bytes in each side's whole render
// (askMarkdownInPlace).
func TestAnUploadOfTheDocumentsOwnMarkdownKeepsAnUnreadableAskAfterParagraphsSpendTheCodeBudget(t *testing.T) {
	t.Parallel()
	uploadKeepsAnUnreadableAskBesideCodeBudgetWork(t, []string{"paragraphs", "short"}, "a `b -x`")
}

// The document holds `short` alone, and the upload adds a readable ask before it whose question's
// code spends the whole budget, carrying short unchanged: in the upload, short's fingerprint and
// its bytes in the whole render are written by the safe rule, where the stored document writes
// its line ending, so both markdown comparisons find it changed, and its tree, which no budget
// moves, takes it.
func TestAnUploadThatAddsAnAskWhoseCodeSpendsTheCodeBudgetKeepsAnUnchangedUnreadableAsk(t *testing.T) {
	t.Parallel()
	uploadKeepsAnUnreadableAskBesideCodeBudgetWork(t, []string{"added", "short"}, "a `b\n-x`")
}

// uploadKeepsAnUnreadableAskBesideCodeBudgetWork checks an upload of a document's own markdown
// against that document. blocks are the document's blocks in order: `short` holds the code `b` LF
// `-x` in a paragraph after its options; `long` holds 40,000 such lines in a paragraph before its
// options, which its content rule takes; `paragraphs` are four paragraphs outside any ask, each
// holding 10,000 such lines. `added`, first, is no block of the document: the upload adds it
// before the document's markdown, a readable ask whose question holds 10,000 such lines. Each of
// those lines is a read of some ten units, so a render of long, of the paragraphs or of added
// reaches pmdoc's read budget (codeLineReadBudget) and joins every line after that by the safe
// rule. wantShort is short's paragraph as the document's render writes it.
//
// Whichever comparison decides short, it must find the two sides equal and take the upload:
// short's tree as uploaded against the stored short's (uploadedAskToken), else its two
// fingerprints (newAskMarkdown), else its bytes in each side's whole render (askMarkdownInPlace).
// Three controls: an upload that changes short's code is refused; without the whole-render
// comparison, the upload is refused exactly where neither the trees nor the fingerprints are
// equal; without the tree comparison, it is refused exactly where the document holds no code
// before short that the upload's added ask spends the budget on. The check here is the content
// rule alone (pmdoc.AskContentError): long's wording is past the bound a write holds an ask's
// wording to, and that bound is not what this checks.
func uploadKeepsAnUnreadableAskBesideCodeBudgetWork(t *testing.T, blocks []string, wantShort string) {
	t.Helper()
	documentBlocks, added := blocks, blocks[0] == "added"
	if added {
		documentBlocks = blocks[1:]
	}
	var source strings.Builder
	for _, block := range documentBlocks {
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
	prefix := ""
	if added {
		prefix = ":::ask{#added urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich `b" + strings.Repeat("\n-x", 10_000) + "`?\n\n- A\n- B\n:::\n\n"
	} else if !strings.Contains(markdown, "a `b -x -x") {
		t.Fatal("control: the document's render did not reach its read budget and join a block's lines")
	}
	upload := func(markdown string) *pmdoc.Node {
		t.Helper()
		target, err := parseReplacing(current, prefix+markdown)
		if err != nil {
			t.Fatal(err)
		}
		return target
	}
	target := upload(markdown)

	trees := map[string]string{}
	tree := func(ask *pmdoc.Node) (string, error) {
		identity, err := uploadedAskToken(ask)
		if ask.ID() == "short" {
			side := "upload"
			if slices.Contains(current.Children, ask) {
				side = "stored"
			}
			trees[side] = identity
		}
		return identity, err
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
	if err := refuseChangedAsks(current, target, pmdoc.AskContentError, askComparisons{tree: tree, fingerprints: fingerprints, inPlace: askBytesInPlace}); err != nil {
		t.Errorf("the upload of the document's own markdown was refused: %v", err)
	}

	t.Logf("order: %s", strings.Join(blocks, ", "))
	storedTree, inStored := trees["stored"]
	uploadedTree, inUpload := trees["upload"]
	if !inStored || !inUpload {
		t.Fatalf("short's trees compared: stored %v, upload %v, want both", inStored, inUpload)
	}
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
	treesAgree, fingerprintsAgree := storedTree == uploadedTree, false
	switch {
	case treesAgree:
		t.Log("decided by short's trees as uploaded, equal")
		if len(renders) != 0 || len(inPlace) != 0 {
			t.Error("the check rendered asks after short's trees were equal")
		}
	case len(shorts["stored"]) != 1 || len(shorts["upload"]) != 1:
		t.Fatalf("short's fingerprints written: %d stored, %d upload, want one each", len(shorts["stored"]), len(shorts["upload"]))
	case shorts["stored"][0] == shorts["upload"][0]:
		fingerprintsAgree = true
		t.Logf("decided by short's fingerprints, equal: %q", shorts["stored"][0])
		if len(inPlace) != 0 {
			t.Error("the check compared the asks' bytes in each side's whole render after short's fingerprints were equal")
		}
	default:
		storedInPlace, inStored := inPlace[current]["short"]
		uploadedInPlace, inUpload := inPlace[target]["short"]
		t.Logf("decided by short's bytes in each side's whole render: stored %q, upload %q (fingerprints stored %q, upload %q)", storedInPlace, uploadedInPlace, shorts["stored"][0], shorts["upload"][0])
		if !inStored || !inUpload || storedInPlace != uploadedInPlace {
			t.Errorf("short's bytes in each side's whole render: stored %q (%v), upload %q (%v), want both, equal", storedInPlace, inStored, uploadedInPlace, inUpload)
		}
	}

	withoutInPlace := uploadAskComparisons
	withoutInPlace.inPlace = nil
	err = refuseChangedAsks(current, target, pmdoc.AskContentError, withoutInPlace)
	switch refused := err != nil && strings.Contains(err.Error(), `"short"`); {
	case (treesAgree || fingerprintsAgree) && err != nil:
		t.Errorf("control: without the whole-render comparison, the upload = %v, want it taken", err)
	case !treesAgree && !fingerprintsAgree && !refused:
		t.Errorf("control: without the whole-render comparison, the upload = %v, want short refused", err)
	}

	withoutTree := uploadAskComparisons
	withoutTree.tree = nil
	err = refuseChangedAsks(current, target, pmdoc.AskContentError, withoutTree)
	switch refused := err != nil && strings.Contains(err.Error(), `"short"`); {
	case added && !refused:
		t.Errorf("control: without the tree comparison, the upload that adds an ask spending the budget = %v, want short refused", err)
	case !added && err != nil:
		t.Errorf("control: without the tree comparison, the upload = %v, want it taken", err)
	}

	changed := upload(strings.Replace(markdown, wantShort, strings.Replace(wantShort, "-x", "-y", 1), 1))
	if err := refuseChangedAsks(current, changed, pmdoc.AskContentError, uploadAskComparisons); err == nil || !strings.Contains(err.Error(), `"short"`) {
		t.Errorf("control: an upload changing short's code = %v, want short refused", err)
	}
}
