package pmdoc

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// testPlace is a place a test spells within: its deadline, the refusal its hook answers, and how
// many searches it was told of.
type testPlace struct {
	deadline time.Time
	refusal  error
	searches int
}

func (p *testPlace) Deadline() time.Time { return p.deadline }

func (p *testPlace) Searching() error {
	p.searches++
	return p.refusal
}

// blankEmptyCode is a blank empty code block: an empty code block in a typed block in a spread
// list item, which the renderer writes with a line between its fences and whose form a document
// decides once (writeDocument's empty-code decision).
func blankEmptyCode() *Node {
	code := &Node{Type: "code_block", Attrs: Attrs{Core: CodeBlockAttrs{Language: Null[string]()}}}
	callout := &Node{Type: "callout", Attrs: Attrs{Block: BlockValues{"kind": "note", "title": ""}}, Children: []*Node{code}}
	item := &Node{Type: "list_item", Attrs: seededItemAttrs(true), Children: []*Node{seededParagraph(seededText("item")), callout}}
	return seededBulletList(item)
}

// heldWithin is tree spelled within a place whose deadline is wait away, every spelling slowed
// past it (SlowSpellingsForTest), with the budget that counted its readings and how long it took.
func heldWithin(t *testing.T, tree *Node, wait time.Duration) (DocumentSpelling, *spellBudget, *testPlace, time.Duration, error) {
	t.Helper()
	restore := SlowSpellingsForTest(time.Hour)
	defer restore()
	valid, err := ValidateDocument(tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	place := &testPlace{deadline: time.Now().Add(wait)}
	budget := newSpellBudget(place)
	started := time.Now()
	spelling, _, _, err := spellWithBudget(valid.Node(), 0, budget)
	return spelling, budget, place, time.Since(started), err
}

// A spelling slowed past its place's deadline stores its first choice where the reader takes it,
// a blank empty code block written in the form decided on it, with one whole reading and no other:
// no block read alone, no step and no restore. Its tree is the write's parse of those bytes, and
// it names each top-level block whose parse differs from the block as written: the last, whose
// code span's raw second line opens a tilde fence at its first choice, and no block that reads
// back.
//
// Not parallel: SlowSpellingsForTest slows every spelling within a place in the process.
func TestASlowedSpellingStoresTheFirstChoiceTheReaderTakes(t *testing.T) {
	titled := seededParagraph(seededText("see "), seededLink("x", "a\n# b"))
	fenced := seededParagraph(seededText("x "), seededCodeSpan("a\n~~~"), seededText(" y"))
	fenced.Attrs.BlockID = Some("fenced")
	tree := roundTripDoc(titled, blankEmptyCode(), seededParagraph(seededLink("y", "a\nb")), fenced)
	EnsureBlockIDs(tree)
	first := firstChoiceSize(t, tree)
	spelling, budget, place, took, err := heldWithin(t, tree, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	valid, _ := ValidateDocument(tree, "test")
	firstChoice, err := valid.FirstChoice()
	if err != nil || len(firstChoice) != first {
		t.Fatalf("FirstChoice() = %d bytes, %v, want %d", len(firstChoice), err, first)
	}
	switch {
	case took < 50*time.Millisecond:
		t.Fatalf("the spelling ended after %v, before its place's deadline", took)
	case spelling.Held == nil || spelling.Held.Passes != 0:
		t.Fatalf("Held = %+v, want the first choice held with no pass", spelling.Held)
	case spelling.Markdown != firstChoice:
		t.Fatalf("the hold path stored %q, want the first choice %q", spelling.Markdown, firstChoice)
	case budget.readings != 1 || budget.searches != 1 || place.searches != 1:
		t.Fatalf("the hold path read %d times, %d of them searches, and told its place of %d, want one whole reading", budget.readings, budget.searches, place.searches)
	case !slices.Equal(spelling.Held.Blocks, []string{"fenced"}):
		t.Fatalf("Held.Blocks = %v, want the fenced code span's block alone", spelling.Held.Blocks)
	}
	parsed, err := ParseForWrite(spelling.Markdown, nil)
	if err != nil || !parsed.Equal(spelling.Tree) {
		t.Fatalf("the held tree is not the write's parse of the stored bytes (%v)", err)
	}
}

// A slowed spelling whose first choice the reader refuses takes the crafted paragraph's candidate
// nodes to the last rungs of their ladders, reads the document once more, stores bytes both parses
// read, and names that paragraph; the paragraph after it reads back.
//
// Not parallel: SlowSpellingsForTest slows every spelling within a place in the process.
func TestAHeldSpellingTakesARefusedBlockToItsLastRungs(t *testing.T) {
	tree := craftedDocument()
	valid, _ := ValidateDocument(tree, "test")
	firstChoice, err := valid.FirstChoice()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseForWrite(firstChoice, nil); err == nil {
		t.Fatal("control: the crafted paragraph's first choice is read, so it plants no refusal")
	}
	spelling, budget, _, _, err := heldWithin(t, tree, 0)
	if err != nil {
		t.Fatal(err)
	}
	if spelling.Held == nil || spelling.Held.Passes != 1 || budget.readings != 2 {
		t.Fatalf("Held = %+v after %d readings, want one pass and two whole readings", spelling.Held, budget.readings)
	}
	if !slices.Equal(spelling.Held.Blocks, []string{tree.Children[0].ID()}) {
		t.Fatalf("Held.Blocks = %v, want the crafted paragraph %q alone", spelling.Held.Blocks, tree.Children[0].ID())
	}
	if _, err := ParseRendering(spelling.Markdown); err != nil {
		t.Fatalf("ParseRendering refuses the held bytes: %v", err)
	}
	parsed, err := ParseForWrite(spelling.Markdown, nil)
	if err != nil || !parsed.Equal(spelling.Tree) {
		t.Fatalf("the held tree is not the write's parse of the stored bytes (%v)", err)
	}
}

// A block that no rendering of the hold path lets the reader take is ErrHoldUnreadable after its
// passes, and the write takes the release before's outcome, which stores it. The block is a typed
// block naming the id another typed block names: each writes its id on its opening line, and the
// write's parse refuses an id two blocks name (RepeatedBlockID) whatever the candidates write.
// The refusal names no line, so the first pass takes every candidate, and nothing is left for a
// second.
//
// Not parallel: SlowSpellingsForTest slows every spelling within a place in the process.
func TestAHeldSpellingNoRenderingOfWhichReadsIsUnreadable(t *testing.T) {
	callout := func() *Node {
		return &Node{Type: "callout", Attrs: Attrs{BlockID: Some("twice"), Block: BlockValues{"kind": "note", "title": "T"}}, Children: []*Node{seededParagraph(seededText("x"))}}
	}
	tree := roundTripDoc(callout(), callout(), seededParagraph(seededLink("y", "a\nb")))
	valid, err := ValidateDocument(tree, "test")
	if err != nil {
		t.Fatal(err)
	}
	firstChoice, err := valid.FirstChoice()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseRendering(firstChoice); err != nil {
		t.Fatalf("ParseRendering refuses the first choice: %v", err)
	}
	if _, err := ParseForWrite(firstChoice, nil); !errors.Is(err, ErrSchema) || !strings.Contains(err.Error(), `block id "twice" would name two blocks`) {
		t.Fatalf("the write's parse of the first choice answers %v, want the refusal of the id two blocks name", err)
	}
	_, budget, _, _, err := heldWithin(t, tree, 0)
	if !errors.Is(err, ErrHoldUnreadable) {
		t.Fatalf("the hold path answered %v, want ErrHoldUnreadable", err)
	}
	if budget.readings != 2 {
		t.Fatalf("the hold path read %d times, want its reading and one more after a pass taking every candidate", budget.readings)
	}
	stored, err := BaseOutcome(tree)
	if err != nil || stored == "" {
		t.Fatalf("BaseOutcome() = %q, %v, want the release before's bytes", stored, err)
	}
}

// A spelling within a place whose deadline is far runs as one with no place, telling its place of
// each search.
func TestASpellingWithinAPlaceTellsItOfEachSearch(t *testing.T) {
	t.Parallel()
	tree := roundTripDoc(seededParagraph(seededText("see "), seededLink("x", "a\n# b")))
	EnsureBlockIDs(tree)
	place := &testPlace{deadline: time.Now().Add(time.Hour)}
	within, err := Form{}.In(place).Spell(tree)
	if err != nil {
		t.Fatal(err)
	}
	alone, err := Form{}.Spell(tree)
	if err != nil {
		t.Fatal(err)
	}
	if within.Held != nil || within.Markdown != alone.Markdown || place.searches < 1 {
		t.Fatalf("within a place: Held=%+v, same markdown %v, %d searches told, want a spelling told of its whole reading", within.Held, within.Markdown == alone.Markdown, place.searches)
	}
}

// BaseOutcome is what the release before stores for a write: its bytes where they read back as the
// tree, and its refusal where they read as another tree.
func TestBaseOutcomeStoresOrRefusesAsTheReleaseBeforeDid(t *testing.T) {
	t.Parallel()
	plain := roundTripDoc(seededParagraph(seededText("see "), seededLink("x", "a b")))
	base, err := BaseBytes(plain)
	if err != nil {
		t.Fatal(err)
	}
	if stored, err := BaseOutcome(plain); err != nil || stored != base {
		t.Fatalf("BaseOutcome() = %q, %v, want %q", stored, err, base)
	}
	misread := roundTripDoc(seededParagraph(seededText("see "), seededLink("x", "a\n# b")))
	if stored, err := BaseOutcome(misread); !errors.Is(err, ErrMisreadRendering) && !errors.Is(err, ErrRenderingRefused) {
		t.Fatalf("BaseOutcome() of a title the release before misreads = %q, %v, want its refusal", stored, err)
	}
}
