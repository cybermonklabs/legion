package pmdoc

import (
	"strings"
	"testing"
)

const (
	ownWords  = "The baker lights the oven at dawn."
	longWords = "The baker lights the oven"
)

type placeReturnTrial struct {
	name     string
	markdown string
	block    string
	quote    string
	first    string
	marked   string
	markType MarkRef
	kind     PlaceReturn
	on       string
}

func placeReturnTrials() []placeReturnTrial {
	ask := MarkRef{Type: "dispatchAsk", ID: "m"}
	return []placeReturnTrial{
		{name: "the quote stands once in the named block", markdown: ownWords + "\n\nAfter.", block: "baker", quote: "lights the oven", kind: BackInItsBlock, on: "baker"},
		{name: "the quote of a question stands once in the named block", markdown: ownWords + "\n\nAfter.", block: "baker", quote: "lights the oven", markType: ask, kind: BackInItsBlock, on: "baker"},
		{name: "the quote stands once in the named block and once in another", markdown: ownWords + "\n\nShe lights the oven.", block: "baker", quote: "lights the oven", kind: BackInItsBlock, on: "baker"},
		{name: "the quote stands twice in the named block", markdown: "The baker lights the oven and lights the oven.", block: "baker", quote: "lights the oven"},
		{name: "the quote stands in the named block only inside a longer word", markdown: "The bakery is open.", block: "bakery", quote: "baker"},
		{name: "the quote stands in the named block as a word and inside a longer one", markdown: "The baker owns the bakery.", block: "baker", quote: "baker"},
		{name: "the quote ends before a comma", markdown: "The baker, who lights the oven.", block: "baker", quote: "baker", kind: BackInItsBlock, on: "baker"},
		{name: "the quote begins with a comma", markdown: "The baker, who lights the oven.", block: "baker", quote: ", who lights", kind: BackInItsBlock, on: "baker"},
		{name: "the named block stands without the quote, which stands once elsewhere", markdown: "The miller sleeps.\n\n" + ownWords, block: "miller", quote: longWords + " at dawn."},
		{name: "the named block is gone and a long quote stands once", markdown: "The miller sleeps.\n\n" + ownWords, block: "gone", quote: ownWords, kind: BackInTheDocument, on: "baker"},
		{name: "no block was named and a long quote stands once", markdown: "The miller sleeps.\n\n" + ownWords, quote: ownWords, kind: BackInTheDocument, on: "baker"},
		{name: "the named block is gone and a short quote stands once", markdown: "The miller sleeps.\n\n" + ownWords, block: "gone", quote: longWords},
		{name: "the named block is gone and a long quote stands twice", markdown: ownWords + "\n\n" + ownWords, block: "gone", quote: ownWords},
		{name: "the quote is nowhere", markdown: "The miller sleeps.", block: "miller", quote: ownWords},
		{name: "the row has no quote", markdown: ownWords, block: "baker"},
		{name: "a question's words stand in a code block now", markdown: "```\nlight the oven at dawn\n```", block: "light", quote: "the oven", markType: ask},
		{name: "a comment's words stand in a code block now", markdown: "```\nlight the oven at dawn\n```", block: "light", quote: "the oven", kind: BackInItsBlock, on: "light"},

		{name: "the mark covers a part of the first words", markdown: ownWords, block: "baker", quote: "lights", first: longWords, marked: "lights", kind: WholeAgain, on: "baker"},
		{name: "the mark covers a part of the first words, which stand twice in the block", markdown: longWords + ". " + longWords + ".", block: "baker", quote: "baker", first: longWords, marked: "baker"},
		{name: "the mark covers a part of the first words, which stand in another block", markdown: "The baker sleeps.\n\n" + ownWords, block: "baker", quote: "baker", first: longWords, marked: "baker"},
		{name: "the mark covers a part of the first words, and the block holds them beside it", markdown: "A baker sleeps. " + ownWords, block: "baker", quote: "baker", first: longWords, marked: "baker"},
		{name: "the mark covers its first words", markdown: ownWords, block: "baker", quote: longWords, first: longWords, marked: longWords},
		{name: "the mark covers more than its first words", markdown: ownWords, block: "baker", quote: ownWords, first: "the oven", marked: ownWords},

		{name: "the mark stands on other text and the long first words stand once in another block", markdown: "The miller grinds rye.\n\n" + ownWords, block: "miller", quote: "The miller grinds rye.", first: ownWords, marked: "The miller grinds rye.", kind: BackOnItsFirstWords, on: "baker"},
		{name: "the mark stands on other text and the short first words stand once in its block", markdown: "The miller grinds rye. She lights the oven.", block: "miller", quote: "The miller grinds rye.", first: "lights the oven", marked: "The miller grinds rye.", kind: BackOnItsFirstWords, on: "miller"},
		{name: "the mark stands on other text and the short first words stand once in another block", markdown: "The miller grinds rye.\n\n" + ownWords, block: "miller", quote: "The miller grinds rye.", first: "lights the oven", marked: "The miller grinds rye."},
		{name: "the mark stands on other text and the first words are gone", markdown: "The miller grinds rye.", block: "miller", quote: "The miller grinds rye.", first: ownWords, marked: "The miller grinds rye."},
		{name: "the mark stands on a new wording of its first words, which stand elsewhere too", markdown: "The baker lights the stove at dawn.\n\n" + ownWords, block: "baker", quote: "The baker lights the stove at dawn.", first: ownWords, marked: "The baker lights the stove at dawn."},
		{name: "nobody knows the first words of a mark", markdown: ownWords, block: "baker", quote: "lights", marked: "lights"},
	}
}

func TestWhatACommentGetsBackOfItsPlace(t *testing.T) {
	t.Parallel()
	for _, trial := range placeReturnTrials() {
		t.Run(trial.name, func(t *testing.T) {
			t.Parallel()
			doc, err := Parse(trial.markdown)
			if err != nil {
				t.Fatal(err)
			}
			blocks := map[string]string{}
			StampMissingBlockIDs(doc)
			Walk(doc, func(node *Node) bool {
				if isTextblock(node.Type) {
					for _, word := range []string{"baker", "bakery", "miller", "light"} {
						if _, named := blocks[word]; !named && strings.Contains(" "+TextContent(node), " "+word) {
							blocks[word] = node.ID()
						}
					}
				}
				return true
			})
			mark := trial.markType
			if mark.Type == "" {
				mark = MarkRef{Type: "proofComment", ID: "m"}
			}
			if trial.marked != "" {
				at, err := NewQuoteFinder(doc).Find(trial.marked, new(0))
				if err != nil {
					t.Fatal(err)
				}
				doc = withMarksAt(doc, []placedMark{{Mark: Mark{Type: mark.Type, Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some(mark.ID)}}}, ref: mark, ranges: []Range{at}}})
			}
			row := MadeRow{PlaceRow: PlaceRow{Mark: mark, Quote: trial.quote, BlockID: blocks[trial.block]}, First: trial.first, Lost: trial.marked == ""}
			if trial.block == "gone" {
				row.BlockID = "no-such-block"
			}
			finder := NewPlaceFinder(NewQuoteFinder(doc), []PlaceRow{row.PlaceRow})
			back, err := finder.ReturnOf(row)
			if err != nil {
				t.Fatal(err)
			}
			if back.Kind != trial.kind {
				t.Fatalf("the return is of kind %d, want %d", back.Kind, trial.kind)
			}
			if trial.kind == NoReturn {
				return
			}
			want := trial.first
			if row.Lost {
				want = trial.quote
			}
			text, err := NewQuoteFinder(doc).textIn(back.Range)
			if err != nil || text.String() != want || back.Quote != want {
				t.Errorf("it goes on %q and its row reads %q (%v), want %q", text.String(), back.Quote, err, want)
			}
			if block, err := BlockIDForRange(doc, back.Range); err != nil || block != blocks[trial.on] {
				t.Errorf("it goes in the block %q (%v), want %q", block, err, blocks[trial.on])
			}
		})
	}
}

func TestALostRowWhoseMarkStandsGetsNothingBack(t *testing.T) {
	t.Parallel()
	doc, err := Parse(ownWords)
	if err != nil {
		t.Fatal(err)
	}
	StampMissingBlockIDs(doc)
	mark := MarkRef{Type: "proofComment", ID: "m"}
	row := MadeRow{PlaceRow: PlaceRow{Mark: mark, Quote: "baker", BlockID: doc.Children[0].ID()}, First: "baker"}
	at, err := NewQuoteFinder(doc).Find("baker", nil)
	if err != nil {
		t.Fatal(err)
	}
	marked := withMarksAt(doc, []placedMark{{Mark: Mark{Type: mark.Type, Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("m")}}}, ref: mark, ranges: []Range{at}}})
	for _, held := range []struct {
		name string
		doc  *Node
		lost bool
	}{{"lost, and the document still holds the mark", marked, true}, {"not lost, and the document holds no mark", doc, false}} {
		row.Lost = held.lost
		back, err := NewPlaceFinder(NewQuoteFinder(held.doc), []PlaceRow{row.PlaceRow}).ReturnOf(row)
		if err != nil || back.Kind != NoReturn {
			t.Errorf("%s: the return is of kind %d (%v), want none", held.name, back.Kind, err)
		}
	}
}

func TestMarkedStretchesAreFoundAgainWhereTheirBlockReadsTheSame(t *testing.T) {
	t.Parallel()
	doc, err := Parse("Before.\n\n" + ownWords + " She sleeps.\n\nAfter.")
	if err != nil {
		t.Fatal(err)
	}
	StampMissingBlockIDs(doc)
	block, mark := doc.Children[1].ID(), MarkRef{Type: "proofComment", ID: "m"}
	rows := []PlaceRow{{Mark: mark, BlockID: block}, {Mark: MarkRef{Type: "proofComment", ID: "other"}, BlockID: doc.Children[0].ID()}}
	text := NewQuoteFinder(doc)
	var ranges []Range
	for _, quote := range []string{"baker", "oven at"} {
		at, err := text.Find(quote, nil)
		if err != nil {
			t.Fatal(err)
		}
		ranges = append(ranges, at)
	}
	marked := withMarksAt(doc, []placedMark{{Mark: Mark{Type: mark.Type, Attrs: MarkAttrs{Core: RecordMarkAttrs{ID: Some("m")}}}, ref: mark, ranges: ranges}})
	stretches, held, err := NewPlaceFinder(NewQuoteFinder(marked), rows).MarkedIn(mark, block)
	if err != nil || !held || len(stretches) != 2 || stretches[0].Text != "baker" || stretches[1].Text != "oven at" {
		t.Fatalf("the marked stretches are %+v (held %t, %v), want baker and oven at", stretches, held, err)
	}
	if other, held, err := NewPlaceFinder(NewQuoteFinder(marked), rows).MarkedIn(mark, doc.Children[0].ID()); err != nil || held {
		t.Errorf("a block without the mark holds the stretches %+v (%v)", other, err)
	}

	longer := doc.Clone()
	longer.Children[0].Children[0].Text = "Long before."
	places, stand, err := NewPlaceFinder(NewQuoteFinder(longer), rows).StretchesIn(stretches, block)
	if err != nil || !stand || places[0].From != ranges[0].From+5 || places[1].To != ranges[1].To+5 {
		t.Errorf("after an edit before the block the stretches stand at %v (%t, %v), want %v moved by five", places, stand, err, ranges)
	}
	changed := doc.Clone()
	changed.Children[1].Children[0].Text = "The cook lights the oven at dawn."
	if places, stand, err := NewPlaceFinder(NewQuoteFinder(changed), rows).StretchesIn(stretches, block); err != nil || stand {
		t.Errorf("in a block with other words the stretches stand at %v (%v)", places, err)
	}
}
