package pmdoc

import (
	"errors"
	"reflect"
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
//nolint:paralleltest // SlowSpellingsForTest slows every spelling within a place in the process.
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

// holdsHTMLValue reports whether doc holds an HTML node of value.
func holdsHTMLValue(doc *Node, value string) bool {
	held := false
	Walk(doc, func(node *Node) bool {
		held = held || node.Type == "html" && attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value() == value
		return !held
	})
	return held
}

// The hold path's bytes depend on no verdict of its walk, which past the deadline probes nothing:
// it writes every node at its first choice, an HTML value as written. A block of HTML alone in a
// paragraph in a quote, which is no one inline construct and so reads back only where it stands,
// as a probe there finds, held past its place's deadline, stores the first choice, the value as
// written, as the spelling with no place does; it loses what that spelling loses, and the parse of
// its bytes holds the value as that spelling's does.
//
//nolint:paralleltest // SlowSpellingsForTest slows every spelling within a place in the process.
func TestAHeldSpellingWritesAnHTMLValueItsWalkDidNotProbeAsWritten(t *testing.T) {
	const value = "<div>\n</div>"
	if oneHTMLConstruct(value, nil) {
		t.Fatalf("%q reads back after text on its line, want a value only a probe where it stands keeps", value)
	}
	tree := roundTripDoc(seededQuote(seededParagraph(seededHTML(value))))
	EnsureBlockIDs(tree)
	unheld, _, _ := spelledWith(t, tree, 0)
	held, _, _, _, err := heldWithin(t, tree, 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	valid, _ := ValidateDocument(tree, "test")
	firstChoice, err := valid.FirstChoice()
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case held.Held == nil:
		t.Fatal("the spelling did not take the hold path")
	case held.Markdown != firstChoice || held.Markdown != unheld.Markdown:
		t.Fatalf("the hold path stored %q, want the first choice %q, which the spelling with no place stores (%q)", held.Markdown, firstChoice, unheld.Markdown)
	case !slices.Equal(held.Losses, unheld.Losses):
		t.Fatalf("the hold path lost %v, want what the spelling with no place loses, %v", held.Losses, unheld.Losses)
	}
	for _, spelling := range []DocumentSpelling{unheld, held} {
		parsed, err := ParseRendering(spelling.Markdown)
		if err != nil || !holdsHTMLValue(parsed, value) {
			t.Fatalf("ParseRendering(%q) holds no HTML value %q (%v)", spelling.Markdown, value, err)
		}
	}
}

// A slowed spelling whose first choice the reader refuses takes the crafted paragraph's candidate
// nodes to the last rungs of their ladders, reads the document once more, stores bytes both parses
// read, and names that paragraph; the paragraph after it reads back.
//
//nolint:paralleltest // SlowSpellingsForTest slows every spelling within a place in the process.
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

// heldPastDeadline is tree spelled in form within a place whose deadline has passed, every
// spelling slowed past it (SlowSpellingsForTest), as a write's place gives it (In), with how many
// readings it made past the deadline (ReadingsPastDeadlineForTest).
func heldPastDeadline(t *testing.T, within func(Place) Form, tree *Node) (DocumentSpelling, uint64, error) {
	t.Helper()
	restore := SlowSpellingsForTest(time.Hour)
	defer restore()
	before := ReadingsPastDeadlineForTest()
	spelling, err := within(&testPlace{deadline: time.Now()}).Spell(tree)
	return spelling, ReadingsPastDeadlineForTest() - before, err
}

// A block that no rendering of the hold path lets the reader take ends the hold path after its
// passes (errHoldUnreadable), and the write takes the release before's outcome for the tree as
// written (Form.Spell): its bytes as that release read them back (BaseOutcome), or its refusal of
// them (HeldRefusal), in its words and kinds, and for a room's version (Form.Settling) its bytes
// unread (BaseBytesWithOffsets), a mode the form keeps through each In and a lookup-only view's
// need keeps to its Fill. Every top-level block is named held, by its id or else its index, the
// refusal's too, and no pass, work, bound, stop or fit is counted. Past the deadline the write
// reads the hold path's two readings and, where it is no room version, the release before's bytes
// once more. The block is a typed block naming the id another typed block names: each writes its
// id on its opening line, and the write's parse refuses an id two blocks name (RepeatedBlockID)
// whatever the candidates write. The refusal names no line, so the first pass takes every
// candidate, and nothing is left for a second. A title whose second line opens a heading is one
// that release's bytes read back otherwise, and a write in the base's form keeps the tree as
// written, the link around its image with it.
//
//nolint:paralleltest // SlowSpellingsForTest slows every spelling within a place in the process, whose readings past the deadline the test counts.
func TestAHeldSpellingNoRenderingOfWhichReadsTakesTheReleaseBeforesOutcome(t *testing.T) {
	callout := func() *Node {
		return &Node{Type: "callout", Attrs: Attrs{BlockID: Some("twice"), Block: BlockValues{"kind": "note", "title": "T"}}, Children: []*Node{seededParagraph(seededText("x"))}}
	}
	unreadable := func(inline ...*Node) *Node {
		return roundTripDoc(callout(), callout(), seededParagraph(inline...))
	}
	tree := unreadable(seededLink("y", "a\nb"))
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
	if !errors.Is(err, errHoldUnreadable) {
		t.Fatalf("the hold path answered %v, want errHoldUnreadable", err)
	}
	if budget.readings != 2 {
		t.Fatalf("the hold path read %d times, want its reading and one more after a pass taking every candidate", budget.readings)
	}

	misread := unreadable(seededLink("y", "a\n# b"))
	linked := unreadable(seededLink("y", "a\nb"), seededText(" "), seededLinkedImage("t", "https://l.test", "u"))
	if BaseForm.Tree(linked) == linked {
		t.Fatal("control: the base's form keeps the image's link, so the tree it spells is the tree as written")
	}
	for _, row := range []struct {
		name    string
		within  func(Place) Form
		tree    *Node
		settles bool
	}{
		{"a write", Form{}.In, tree, false},
		{"a room's version", Form{}.Settling().In, tree, true},
		{"a write whose base bytes misread", Form{}.In, misread, false},
		{"a room's version whose base bytes misread", Form{}.Settling().In, misread, true},
		{"a room's version whose base bytes misread, its place given again", func(place Place) Form { return Form{}.Settling().In(nil).In(place) }, misread, true},
		{"a write in the base's form of a linked image", BaseForm.In, linked, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			spelling, readings, err := heldPastDeadline(t, row.within, row.tree)
			if want := map[bool]uint64{false: 3, true: 2}[row.settles]; readings != want {
				t.Fatalf("the write read %d times past the deadline, want %d", readings, want)
			}
			held := &HeldSpelling{Blocks: []string{"twice", "twice", "2"}, Base: true}
			markdown, offsets, baseErr := BaseBytesWithOffsets(row.tree)
			if baseErr != nil {
				t.Fatal(baseErr)
			}
			if !row.settles {
				if markdown, baseErr = BaseOutcome(row.tree); baseErr != nil {
					var refusal *HeldRefusal
					if !errors.As(err, &refusal) || err.Error() != baseErr.Error() || !reflect.DeepEqual(refusal.Held, held) {
						t.Fatalf("Spell() = %v (%T), want the release before's refusal %v naming every block", err, err, baseErr)
					}
					for _, kind := range []error{ErrSchema, ErrMisreadRendering, ErrRenderingRefused} {
						if errors.Is(err, kind) != errors.Is(baseErr, kind) {
							t.Fatalf("Spell() = %v, whose kind %v is not the release before's refusal's", err, kind)
						}
					}
					return
				}
				offsets = nil
				if rendered, unsearched, err := RenderUnsearched(row.tree); err == nil && rendered == markdown {
					offsets = unsearched
				}
			}
			if err != nil {
				t.Fatalf("Spell() = %v, want the release before's bytes", err)
			}
			want := DocumentSpelling{Tree: row.tree, Markdown: markdown, Offsets: offsets, Rendered: true, Fits: true, Held: held}
			if spelling.Tree != row.tree || !reflect.DeepEqual(spelling, want) {
				t.Fatalf("Spell() = %+v (held %+v), want the release before's outcome %+v (held %+v), its tree the tree as written", spelling, spelling.Held, want, want.Held)
			}
		})
	}
	t.Run("a room's version a lookup-only view needs, filled", func(t *testing.T) {
		var s Spellings
		var need *NeedsSpelling
		if _, err := s.LookupOnly().Spell(Form{}.Settling(), misread); !errors.As(err, &need) {
			t.Fatalf("a lookup-only view answered %v, want the spelling it needs", err)
		}
		restore := SlowSpellingsForTest(time.Hour)
		defer restore()
		if err := s.Fill(need, Form{}.In(&testPlace{deadline: time.Now()})); err != nil {
			t.Fatalf("Fill() = %v, want the release before's bytes", err)
		}
		base, err := BaseBytes(misread)
		if err != nil {
			t.Fatal(err)
		}
		if spelling, ok := s.Lookup(Form{}.Settling(), misread); !ok || spelling.Markdown != base || spelling.Held == nil || !spelling.Held.Base {
			t.Fatalf("Lookup() after Fill = %v, held %+v, want the release before's bytes held", ok, spelling.Held)
		}
	})
}

// The refusal a test plants (PlantHoldRefusalForTest) refuses the hold path's readings of a
// document holding its paragraph. Of the first two readings, naming the paragraph's line, it forces
// both passes, the first taking the nearest block before it that holds a candidate and the second
// every candidate, and the third reading stores. Of every reading, it ends the hold path in the
// release before's outcome: after both passes where it names the line, and after one pass taking
// every candidate where it names none. A document without the paragraph is read as it would be.
//
//nolint:paralleltest // it plants a refusal, and SlowSpellingsForTest slows every spelling, in the process.
func TestAPlantedHoldRefusalForcesThePassesOrTheReleaseBeforesOutcome(t *testing.T) {
	const planted = "Planted."
	tree := roundTripDoc(craftedParagraph(), seededParagraph(seededLink("y", "a\nb")), seededParagraph(seededText(planted)))
	EnsureBlockIDs(tree)
	for _, row := range []struct {
		name                    string
		tree                    *Node
		readings                int
		namesLine, unreadable   bool
		wantPasses, wantReading int
	}{
		{"the first two readings refused at the planted line", tree, 2, true, false, 2, 3},
		{"every reading refused at the planted line", tree, -1, true, true, 0, 3},
		{"every reading refused at no line", tree, -1, false, true, 0, 2},
		{"a document without the planted paragraph", craftedDocument(), -1, true, false, 1, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			restore := PlantHoldRefusalForTest(planted, row.readings, row.namesLine)
			defer restore()
			spelling, budget, _, _, err := heldWithin(t, row.tree, 0)
			switch {
			case row.unreadable && !errors.Is(err, errHoldUnreadable):
				t.Fatalf("the hold path answered %v, want errHoldUnreadable", err)
			case !row.unreadable && err != nil:
				t.Fatalf("the hold path answered %v, want a stored rendering", err)
			case budget.readings != row.wantReading:
				t.Fatalf("the hold path read %d times, want %d", budget.readings, row.wantReading)
			case !row.unreadable && (spelling.Held == nil || spelling.Held.Passes != row.wantPasses):
				t.Fatalf("Held = %+v, want %d passes", spelling.Held, row.wantPasses)
			}
		})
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
