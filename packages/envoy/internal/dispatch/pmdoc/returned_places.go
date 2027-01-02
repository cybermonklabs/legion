package pmdoc

import (
	"math"
	"slices"
	"strings"
	"unicode/utf8"
)

// PlaceReturn says by which rule a comment or an ask gets its place back.
type PlaceReturn int16

const (
	// NoReturn is a row that stays as it is.
	NoReturn PlaceReturn = iota
	// BackInItsBlock is a lost row whose quote stands exactly once in the block that it names.
	BackInItsBlock
	// BackInTheDocument is a lost row that names no standing block, and whose quote has returnedRunes characters or more
	// and stands exactly once in the document.
	BackInTheDocument
	// WholeAgain is a row whose mark covers a part of the words that it was made on, which stand whole exactly once in its
	// block, around the mark.
	WholeAgain
	// BackOnItsFirstWords is a row whose mark stands on text with half or fewer of the words that it was made on, where those
	// stand whole exactly once in its block, or are returnedRunes long or more and stand exactly once in the document.
	BackOnItsFirstWords
)

const returnedRunes = 30

// MadeRow is a PlaceRow with the text that it was made on, or "" where nobody knows it.
// Lost says that the row records no place.
type MadeRow struct {
	PlaceRow
	First string
	Lost  bool
}

// ReturnedPlace is the place that a row gets back, and the quote that its row then holds.
type ReturnedPlace struct {
	Kind  PlaceReturn
	Range Range
	Quote string
}

// ReturnOf answers which place row, one of the finder's rows, gets back. It is always text that the row quotes or was made on,
// letter by letter, that is no part of a longer word. Text that stands several times gives no place, also where one of them is
// a part of a longer word.
func (f *PlaceFinder) ReturnOf(row MadeRow) (ReturnedPlace, error) {
	named := f.spans[row.BlockID]
	if _, marked := f.Marked(row.Mark); marked == row.Lost || len(named) > 1 {
		return ReturnedPlace{}, nil
	}
	back, anywhere := ReturnedPlace{Kind: BackInItsBlock, Quote: row.Quote}, len(named) == 0
	if !row.Lost {
		back.Quote = row.First
		if back.Kind = returnOfPlaced(row.First, row.Quote); back.Kind == NoReturn || len(named) == 0 || f.MarkedOutside(row.Mark, []Range{named[0].Content}) {
			return ReturnedPlace{}, nil
		}
		anywhere = back.Kind == BackOnItsFirstWords
	}
	var stands bool
	var err error
	if len(named) == 1 {
		if back.Range, stands, err = f.onlyPlaceOf(back.Quote, row.Mark.Type, named[0].Content); err != nil {
			return ReturnedPlace{}, err
		}
	}
	if !stands && anywhere && utf8.RuneCountInString(strings.TrimSpace(back.Quote)) >= returnedRunes {
		if back.Range, stands, err = f.onlyPlaceOf(back.Quote, row.Mark.Type, Range{To: math.MaxInt}); err != nil {
			return ReturnedPlace{}, err
		}
		if row.Lost {
			back.Kind = BackInTheDocument
		}
	}
	if !stands || back.Kind == WholeAgain && f.MarkedOutside(row.Mark, []Range{back.Range}) {
		return ReturnedPlace{}, nil
	}
	return back, nil
}

func returnOfPlaced(first, now string) PlaceReturn {
	switch {
	case strings.TrimSpace(first) == "" || strings.Contains(now, first):
		return NoReturn
	case strings.Contains(first, now):
		return WholeAgain
	case sharesMostWords(first, now):
		return NoReturn
	default:
		return BackOnItsFirstWords
	}
}

func sharesMostWords(first, now string) bool {
	known := map[string]int32{}
	words, held := WordsOf(first, known), WordsOf(now, known)
	shared, _ := SharedWords(words, held, len(words)/2+1)
	return 2*shared > len(words)
}

func (f *PlaceFinder) onlyPlaceOf(quote, markType string, span Range) (Range, bool, error) {
	if strings.TrimSpace(quote) == "" {
		return Range{}, false, nil
	}
	place, stands, err := f.text.FindPlainIn(quote, span)
	if err != nil || !stands || f.text.partsWord(place.From) || f.text.partsWord(place.To) {
		return Range{}, false, err
	}
	blocks := TextblocksForRanges(f.text.doc, []Range{place})[0]
	for _, block := range blocks {
		if !MarkAllowedInTextblock(markType, block.Node.Type) {
			return Range{}, false, nil
		}
	}
	return place, len(blocks) > 0, nil
}

func (f *QuoteFinder) partsWord(position int) bool {
	units := f.text.units16()
	at, _ := slices.BinarySearch(f.text.positions, position)
	return 0 < at && at < len(units) && isWordRune(rune(units[at-1])) && isWordRune(rune(units[at]))
}

// MarkedStretch is a stretch of text in a block that carries a mark. From and To count from the start of the block's content.
type MarkedStretch struct {
	From int    `json:"from"`
	To   int    `json:"to"`
	Text string `json:"text"`
}

// MarkedIn returns the stretches of text that carry mark in the one block that carries the id block, or false where some of the
// marked text is outside it.
func (f *PlaceFinder) MarkedIn(mark MarkRef, block string) ([]MarkedStretch, bool, error) {
	named := f.spans[block]
	if len(named) != 1 || f.MarkedOutside(mark, []Range{named[0].Content}) {
		return nil, false, nil
	}
	start := named[0].Content.From
	var stretches []MarkedStretch
	for _, part := range markedParts(f.marks[mark]) {
		held, err := f.text.textIn(part.Range)
		if err != nil {
			return nil, false, err
		}
		stretches = append(stretches, MarkedStretch{From: part.From - start, To: part.To - start, Text: held.String()})
	}
	return stretches, len(stretches) > 0, nil
}

// StretchesIn returns where stretches stand in the one block that carries the id block, or false where the block does not read
// so any more.
func (f *PlaceFinder) StretchesIn(stretches []MarkedStretch, block string) ([]Range, bool, error) {
	named := f.spans[block]
	if len(named) != 1 {
		return nil, false, nil
	}
	ranges := make([]Range, len(stretches))
	for index, stretch := range stretches {
		at := Range{From: named[0].Content.From + stretch.From, To: named[0].Content.From + stretch.To}
		held, err := f.text.textIn(at)
		if err != nil || !withinOne(at, []Range{named[0].Content}) || held.String() != stretch.Text {
			return nil, false, err
		}
		ranges[index] = at
	}
	return ranges, len(ranges) > 0, nil
}
