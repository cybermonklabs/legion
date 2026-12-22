package docs

import (
	"context"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The callers of pmdoc's renderer (rendererCallerTable) that read a stored text holding a crafted
// paragraph, or compare two trees, each meet it here: a link whose title holds a blank line, which
// markdown spells only with character references, and an HTML value `~~~`, which no markdown
// spells. A stored version's parse carries the rung each node was written at, so a render with no
// search writes the stored bytes again; one at the title's first choice, or as the release before
// wrote it (pmdoc.BaseBytes), writes the title's line feeds raw, and the blank line then ends the
// paragraph, so the text reads back as another tree. A comparison at first choices finds two
// spellings of one tree the same.

// craftedStored and craftedRespelled spell one crafted paragraph at two rungs its writer lists.
const (
	craftedStored    = "see [x](https://u.test \"a&#10;&#10;b\")"
	craftedRespelled = "see [x](https://u.test \"a\n&#10;b\")"
)

// craftedTitle is the link title craftedStored and craftedRespelled write.
const craftedTitle = "a\n\nb"

// craftedParagraphOf is the paragraph a link titled title is written from.
func craftedParagraphOf(title string) *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{
		{Type: "text", Text: "see "},
		{Type: "text", Text: "x", Marks: []pmdoc.Mark{{Type: "link", Attrs: pmdoc.MarkAttrs{Core: pmdoc.LinkAttrs{Href: pmdoc.Some("https://u.test"), Title: pmdoc.Some(title)}}}}},
	}}
}

// storedParse is markdown read as a stored version is read (pmdoc.ParseRendering).
func storedParse(t *testing.T, markdown string) *pmdoc.Node {
	t.Helper()
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	return tree
}

// requireAnswersStored fails unless answer, what read answered for the stored text stored, is
// stored, which reads back as the document of blocks written.
func requireAnswersStored(t *testing.T, read, answer, stored string, blocks ...*pmdoc.Node) {
	t.Helper()
	if answer != stored {
		t.Fatalf("the %s answers %q, want the stored text %q", read, answer, stored)
	}
	if back := storedParse(t, answer); !back.Equal(&pmdoc.Node{Type: "doc", Children: blocks}) {
		got, _ := back.JSON()
		t.Fatalf("the %s's answer reads back as %s, want the tree written", read, got)
	}
}

// craftedVersion is a stored version holding the crafted paragraph after a plain one.
const craftedVersion = "Plan.\n\n" + craftedStored + "\n"

func planParagraph() *pmdoc.Node {
	return &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "text", Text: "Plan."}}}
}

// A version's blocks (VersionRenderingBlocks, renderDocumentTree) come from its parse rendered
// with no search (versionTreeRendering), which writes the crafted paragraph as stored.
func TestAVersionsRenderingWritesItsCraftedParagraphAsStored(t *testing.T) {
	t.Parallel()
	valid, err := pmdoc.ValidateDocument(storedParse(t, craftedVersion), "test")
	if err != nil {
		t.Fatal(err)
	}
	rendering, err := versionTreeRendering(valid)
	if err != nil {
		t.Fatal(err)
	}
	requireAnswersStored(t, "version's rendering", rendering.markdown, craftedVersion, planParagraph(), craftedParagraphOf(craftedTitle))
}

// The text routes' version reads and the comparison of a version another renderer stored
// (renderAgain) render the version's parse again (versionTreeMarkdown), as stored.
func TestAVersionsTextRenderedAgainIsItsStoredCraftedParagraph(t *testing.T) {
	t.Parallel()
	again, err := versionTreeMarkdown(storedParse(t, craftedVersion))
	if err != nil {
		t.Fatal(err)
	}
	requireAnswersStored(t, "version's text rendered again", again, craftedVersion, planParagraph(), craftedParagraphOf(craftedTitle))
}

// A closed issue's windows come from its latest version's rendering (closedVersionBlocks), with
// each live block matched to the version's block that holds its text: the crafted paragraph is
// written as stored and keeps its live block's id.
func TestAClosedVersionsBlocksHoldItsCraftedParagraphAsStored(t *testing.T) {
	t.Parallel()
	from := len("Plan.\n\n")
	live := []model.ArtifactBlock{
		{ID: "plan", Type: "paragraph", From: 0, To: len("Plan.")},
		{ID: "crafted", Type: "paragraph", From: from, To: from + len(craftedStored)},
	}
	markdown, blocks, err := closedVersionBlocks(craftedVersion, craftedVersion, live, nil)
	if err != nil {
		t.Fatal(err)
	}
	requireAnswersStored(t, "closed version's rendering", markdown, craftedVersion, planParagraph(), craftedParagraphOf(craftedTitle))
	if len(blocks) != 2 || blocks[1].ID != "crafted" || markdown[blocks[1].From:blocks[1].To] != craftedStored {
		t.Fatalf("the closed version's blocks are %+v, want the crafted paragraph's bytes under its live id", blocks)
	}
}

// A live write's shadow compares one rendering of the room with the next (renderFragmentMarkdown),
// each with no search, so two rooms beside the crafted paragraph render apart where their trees
// differ: a code block whose language holds a line feed, and one whose code holds that line, which
// the release before wrote alike, the language's second line moved into the code.
func TestALiveWritesShadowTellsALanguagesLineFromALineOfItsCode(t *testing.T) {
	t.Parallel()
	render := func(language, code string) string {
		t.Helper()
		tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
			craftedParagraphOf(craftedTitle),
			{Type: "code_block", Attrs: pmdoc.Attrs{Core: pmdoc.CodeBlockAttrs{Language: pmdoc.Some(language)}}, Children: []*pmdoc.Node{{Type: "text", Text: code}}},
		}}
		update, err := encodeDocumentTree(tree)
		if err != nil {
			t.Fatal(err)
		}
		live := newDocumentCopy()
		if err := crdt.ApplyUpdateV1(live, update, nil); err != nil {
			t.Fatal(err)
		}
		markdown, err := renderFragmentMarkdown(live.GetXmlFragment(fragmentName))
		if err != nil {
			t.Fatal(err)
		}
		return markdown
	}
	language, code := render("a\nb", "x"), render("a", "b\nx")
	if language == code {
		t.Fatalf("the shadow renders a language's second line and the same line in the code alike, %q: the change between them is lost", language)
	}
	if again := render("a\nb", "x"); again != language {
		t.Fatalf("the shadow renders one room as %q and as %q", language, again)
	}
}

// Approval carry renders the approved version's parse again to compare with its stored text
// (carryVerdictOver), and the two trees each case leaves at their first choices (renderSame). An
// approved document holding the crafted paragraph and an ask block carries its approval over a
// version that drops the ask's server-owned attributes, whichever rung that version spells the
// paragraph at, and does not carry it over a version that changes the paragraph's title.
func TestAnApprovedCraftedDocumentsApprovalIsCarriedAndRefused(t *testing.T) {
	t.Parallel()
	prose := func(paragraph string) string { return "# Rollout\n\n" + paragraph + "\n\n" }
	approvedText := prose(craftedStored) + ownDecided + ownBody + "\n" + openDirective + openBody
	for _, test := range []struct {
		name    string
		version string
		carry   bool
	}{
		{"the attributes dropped, the paragraph as approved", prose(craftedStored) + ownBare + ownBody + "\n" + openBare + openBody, true},
		{"the attributes dropped, the paragraph at another rung", prose(craftedRespelled) + ownBare + ownBody + "\n" + openBare + openBody, true},
		{"the attributes dropped, the paragraph's title changed", prose("see [x](https://u.test \"a&#10;&#10;c\")") + ownBare + ownBody + "\n" + openBare + openBody, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			change, carried, err := carryVerdictOver(carryInput{approved: storedParse(t, approvedText), approvedText: approvedText, version: storedParse(t, test.version)}, carryCases[:])
			if err != nil {
				t.Fatal(err)
			}
			if carried != test.carry {
				t.Fatalf("carry = %v, want %v", carried, test.carry)
			}
			if want := attributeRemovalCase.change + carriedReasonEnd; carried && change != want {
				t.Fatalf("the carried change reads %q, want %q", change, want)
			}
		})
	}
}

// A suggestion's rejection asks whether the renderer refuses what the reject leaves
// (rejectedInsert): a document holding the crafted paragraph and an HTML value `~~~` is left
// holding them as written, and is refused nothing.
func TestARejectedInsertKeepsACraftedDocumentAsWritten(t *testing.T) {
	t.Parallel()
	html := &pmdoc.Node{Type: "paragraph", Children: []*pmdoc.Node{{Type: "html", Attrs: pmdoc.Attrs{Core: pmdoc.HTMLAttrs{Value: pmdoc.Some("~~~")}}}}}
	tree := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{
		{Type: "paragraph", Children: []*pmdoc.Node{
			{Type: "text", Text: "Plan."},
			{Type: "text", Text: " More.", Marks: []pmdoc.Mark{{Type: string(MarkSuggestion), Attrs: testInsertMarkAttrs("s1", "user:bob")}}},
		}},
		html,
		craftedParagraphOf(craftedTitle),
	}}
	next, err := rejectedInsert(tree, "s1")
	if err != nil {
		t.Fatalf("the reject is refused: %v", err)
	}
	if want := (&pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{planParagraph(), html, craftedParagraphOf(craftedTitle)}}); !next.Equal(want) {
		got, _ := next.JSON()
		t.Fatalf("the reject leaves %s, want the insert gone and the crafted nodes as written", got)
	}
}

// An upload's ask check fingerprints each ask at its first choices (newAskMarkdown), and the
// decisions step names an ask's bytes so (blockMarkdown): an ask whose question holds the crafted
// paragraph has one fingerprint at either rung, and another once its title changes.
func TestAnAsksFingerprintIsOneAtEitherRungOfItsCraftedQuestion(t *testing.T) {
	t.Parallel()
	ask := func(question string) *pmdoc.Node {
		t.Helper()
		return storedParse(t, ":::ask{#ask-1 urgency=\"med\" multiple=\"false\"}\n"+question+"\n\n- Yes: Now.\n- No: Later.\n:::\n").Children[0]
	}
	stored, respelled, changed := ask(craftedStored), ask(craftedRespelled), ask("see [x](https://u.test \"a&#10;&#10;c\")")
	for _, fingerprint := range []struct {
		name   string
		render func(*pmdoc.Node) (string, error)
	}{
		{"the upload's ask check", newAskMarkdown()},
		{"the decisions step", blockMarkdown},
	} {
		t.Run(fingerprint.name, func(t *testing.T) {
			t.Parallel()
			var prints [3]string
			for index, block := range []*pmdoc.Node{stored, respelled, changed} {
				markdown, err := fingerprint.render(block)
				if err != nil {
					t.Fatal(err)
				}
				prints[index] = markdown
			}
			if prints[0] != prints[1] {
				t.Fatalf("the ask's fingerprint at one rung is %q and at the other %q, want one", prints[0], prints[1])
			}
			if prints[0] == prints[2] {
				t.Fatalf("the ask's fingerprint %q does not change with its question's title", prints[0])
			}
		})
	}
}

// The weighings of a document (renderUnsearched) and the markdown a refusal quotes of one of its
// blocks (renderBlock) render a stored version's parse with no search: the crafted paragraph is
// weighed and quoted as stored.
func TestAWeighingAndAQuoteOfACraftedParagraphAreItsStoredBytes(t *testing.T) {
	t.Parallel()
	tree := storedParse(t, craftedVersion)
	weighed, err := renderUnsearched(tree)
	if err != nil {
		t.Fatal(err)
	}
	requireAnswersStored(t, "weighing", weighed, craftedVersion, planParagraph(), craftedParagraphOf(craftedTitle))
	quoted, err := renderBlock(tree.Children[1])
	if err != nil {
		t.Fatal(err)
	}
	requireAnswersStored(t, "quote", quoted, craftedStored+"\n", craftedParagraphOf(craftedTitle))
}

// The markdown round trip asked for no new document answers what the most permissive replacement
// stores (ReplacementRendering), which parses the text with its rendering read back within a write
// place (writeSearches.parseWrittenAsReplacement): a text holding the shapes markdown spells, each
// at a rung its writer lists, is answered as written.
func TestAReplacementsRenderingOfCraftedTextIsTheTextAsWritten(t *testing.T) {
	t.Parallel()
	service, _, _ := roundTripService(t)
	rendering, err := service.ReplacementRendering(context.Background(), roundTripSpells)
	if err != nil {
		t.Fatalf("the replacement's rendering of the crafted text is refused: %v", err)
	}
	requireAnswersStored(t, "replacement's rendering", rendering, roundTripSpells, parsed(t, roundTripSpells).Children...)
}
