package pmdoc

import (
	"errors"
	"slices"
	"sort"
)

// QuotePlace describes the blocks and surrounding text that locate a quote.
// For each endpoint, set its block ID or its whole block text, not both.
// If both fields for an endpoint are empty, that endpoint can be in any block.
type QuotePlace struct {
	// FirstBlockID is the ID of the top-level block containing the quote's first character.
	FirstBlockID string
	// LastBlockID is the ID of the top-level block containing the quote's last character.
	LastBlockID string
	// FirstBlockText is the whole text of the first block when no ID survives from the version.
	FirstBlockText string
	// LastBlockText is the whole text of the last block when no ID survives from the version.
	LastBlockText string
	// Prefix matches the end of the first block's text before the quote.
	Prefix string
	// Suffix matches the start of the last block's text after the quote.
	Suffix string
	// WholeBlockContext requires Prefix and Suffix to equal all the text on their sides of the quote in those blocks.
	WholeBlockContext bool
}

// ErrPlaceNotFound means the quote does not stand at the given place.
var ErrPlaceNotFound = errors.New("quote place not found")

// ErrPlaceAmbiguous means more than one block holds an endpoint's whole text or more than one quote matches the place.
var ErrPlaceAmbiguous = errors.New("quote place is ambiguous")

// FindPlace returns the range of the only quote that matches place in doc's normalized text.
func FindPlace(doc *Node, quote string, place QuotePlace) (Range, error) {
	needle, _ := normalizedRanges(quote)
	if doc == nil || doc.Type != "doc" || len(needle) == 0 {
		return Range{}, ErrPlaceNotFound
	}
	text := readPlaceText(doc)
	cuts := text.blockCuts(doc)
	firstBlock, firstErr := text.resolveBlockText(cuts, place.FirstBlockText)
	if firstErr == ErrPlaceAmbiguous {
		return Range{}, firstErr
	}
	lastBlock, lastErr := firstBlock, firstErr
	if place.LastBlockText != place.FirstBlockText {
		lastBlock, lastErr = text.resolveBlockText(cuts, place.LastBlockText)
	}
	if lastErr == ErrPlaceAmbiguous {
		return Range{}, ErrPlaceAmbiguous
	}
	if firstErr != nil || lastErr != nil {
		return Range{}, ErrPlaceNotFound
	}

	prefix, _ := normalizedRanges(place.Prefix)
	suffix, _ := normalizedRanges(place.Suffix)
	var found Range
	for _, from := range findAllRunes(text.runes, needle) {
		to := from + len(needle)
		first := blockAtRune(cuts, from)
		last := first
		if to > cuts[first+1] {
			last = blockAtRune(cuts, to-1)
		}
		if !matchesPlaceBlock(doc.Children[first], first, firstBlock, place.FirstBlockID) ||
			!matchesPlaceBlock(doc.Children[last], last, lastBlock, place.LastBlockID) {
			continue
		}
		before := trimPlaceText(text.runes[cuts[first]:from])
		after := trimPlaceText(text.runes[to:cuts[last+1]])
		if place.WholeBlockContext && (len(before) != len(prefix) || len(after) != len(suffix)) {
			continue
		}
		if len(before) < len(prefix) || len(after) < len(suffix) ||
			!slices.Equal(before[len(before)-len(prefix):], prefix) || !slices.Equal(after[:len(suffix)], suffix) {
			continue
		}
		if found != (Range{}) {
			return Range{}, ErrPlaceAmbiguous
		}
		found = Range{
			From: text.positions[text.spans[from].from],
			To:   text.positions[text.spans[to-1].to-1] + 1,
		}
	}
	if found == (Range{}) {
		return Range{}, ErrPlaceNotFound
	}
	return found, nil
}

// WholeBlockPlace describes a range in a stored version by all the text around it in its endpoint blocks.
func WholeBlockPlace(doc *Node, r Range) QuotePlace {
	if doc == nil || doc.Type != "doc" || r.From < 0 || r.From >= r.To {
		return QuotePlace{}
	}
	first, last := -1, -1
	var firstStart, lastStart int
	start := 0
	for i, block := range doc.Children {
		end := start + nodeSize(block)
		if first < 0 && r.From < end {
			first, firstStart = i, start
		}
		if r.To <= end {
			last, lastStart = i, start
			break
		}
		start = end
	}
	if first < 0 || last < 0 {
		return QuotePlace{}
	}

	// A range from FindQuote can include a space at a block boundary. Use the
	// blocks holding the first and last characters that survive normalization.
	var firstText placeText
	var quoteStart, quoteEnd int
	for first <= last {
		firstText = readPlaceText(doc.Children[first])
		quoteStart = firstText.runeAtOrAfter(r.From - firstStart)
		quoteEnd = firstText.runeAtOrAfter(r.To - firstStart)
		if len(trimPlaceText(firstText.runes[quoteStart:quoteEnd])) != 0 {
			break
		}
		firstStart += nodeSize(doc.Children[first])
		first++
	}
	if first > last {
		return QuotePlace{}
	}
	lastText, suffixStart := firstText, quoteEnd
	for last > first {
		text := readPlaceText(doc.Children[last])
		end := text.runeAtOrAfter(r.To - lastStart)
		if end > 0 {
			lastText, suffixStart = text, end
			break
		}
		last--
		lastStart -= nodeSize(doc.Children[last])
	}

	id, whole := firstText.blockName(doc.Children[first])
	place := QuotePlace{FirstBlockID: id, FirstBlockText: whole, WholeBlockContext: true}
	place.LastBlockID, place.LastBlockText = id, whole
	if first != last {
		place.LastBlockID, place.LastBlockText = lastText.blockName(doc.Children[last])
	}
	place.Prefix = string(trimPlaceText(firstText.runes[:quoteStart]))
	place.Suffix = string(trimPlaceText(lastText.runes[suffixStart:]))
	return place
}

type placeText struct {
	runes     []rune
	spans     []range16 // UTF-16 spans in flattened text, one per normalized rune.
	positions []int     // ProseMirror positions, one per flattened UTF-16 unit.
}

func readPlaceText(node *Node) placeText {
	flat := buildFlattenedText(node)
	runes, spans := flat.normalizedForm()
	return placeText{runes: runes, spans: spans, positions: flat.positions}
}

func (t placeText) runeAtOrAfter(pos int) int {
	return sort.Search(len(t.spans), func(i int) bool {
		return t.positions[t.spans[i].from] >= pos
	})
}

func (t placeText) blockName(block *Node) (id, whole string) {
	if IsTypedBlock(block.Type) {
		if id, ok := storedBlockID(block); ok {
			return id, ""
		}
	}
	return "", string(t.runes)
}

// blockCuts gives the start and end of each top-level block in the normalized
// runes. A slice can include a separator at its edge. The first and last runes
// of a normalized quote are not spaces, so neither can land on a separator.
func (t placeText) blockCuts(doc *Node) []int {
	cuts := make([]int, len(doc.Children)+1)
	end := 0
	for i, block := range doc.Children {
		end += nodeSize(block)
		cuts[i+1] = t.runeAtOrAfter(end)
	}
	return cuts
}

func blockAtRune(cuts []int, offset int) int {
	return sort.Search(len(cuts)-1, func(i int) bool { return cuts[i+1] > offset })
}

// Resolve text endpoints independently of the quote. Two blocks with the same
// whole text are ambiguous even if only one can be part of a complete match.
func (t placeText) resolveBlockText(cuts []int, whole string) (int, error) {
	if whole == "" {
		return -1, nil
	}
	want, _ := normalizedRanges(whole)
	found := -1
	for i, end := range cuts[1:] {
		if slices.Equal(trimPlaceText(t.runes[cuts[i]:end]), want) {
			if found >= 0 {
				return -1, ErrPlaceAmbiguous
			}
			found = i
		}
	}
	if found < 0 {
		return -1, ErrPlaceNotFound
	}
	return found, nil
}

func matchesPlaceBlock(block *Node, index, textMatch int, id string) bool {
	if textMatch >= 0 && index != textMatch {
		return false
	}
	if id == "" {
		return true
	}
	currentID, ok := storedBlockID(block)
	return ok && currentID == id
}

// Normalization leaves at most one space at an edge of a slice.
func trimPlaceText(text []rune) []rune {
	if len(text) > 0 && text[0] == ' ' {
		text = text[1:]
	}
	if len(text) > 0 && text[len(text)-1] == ' ' {
		text = text[:len(text)-1]
	}
	return text
}
