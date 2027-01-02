package doctext

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// OtherWriter says whether another copy than codec wrote a stored text. stamp is the number that the
// version keeps of its writer, or nil.
func OtherWriter(codec Codec, stamp *int) bool { return stamp == nil || *stamp != codec.Writer() }

// Text is the whole Markdown of a document, as a version stores it or as a Codec has just written it.
// Writer is the number of the copy that wrote its newest blocks, or nil.
type Text struct {
	Markdown string
	Writer   *int
}

// SameDocument says whether two texts hold the same document, in whatever spelling. One text can hold
// the spelling of both copies, whatever its number is, so the blocks decide and not the numbers.
//
// Codec reads only blocks whose bytes differ, and first the first two of them: after a change of the
// content these almost always decide it. A text is cut only before a line that starts a block of the
// document itself, whatever text stands before it. A line that starts with a space or with the marker
// of a list is none, since a list before it takes it in. A text where a line alone does not show that is
// read whole: one with a link definition, with HTML that goes on after an empty line, with carriage
// returns, or with a closing line that closes no typed block.
//
// Two texts of today's Go code and the editor's, which write the same empty lines, also have to agree
// on the number of empty lines in each place: an empty paragraph leaves nothing else. A block that the
// codec refuses proves nothing, so two texts that spell it in two ways are two documents.
func SameDocument(ctx context.Context, codec Codec, one, other Text) (bool, error) {
	if one.Markdown == other.Markdown {
		return true, nil
	}
	compared := comparison{codec: codec, emptyLines: writesEmptyParagraphs(one.Writer) && writesEmptyParagraphs(other.Writer)}
	left, leftLabels, leftKnown := partsOf(one.Markdown)
	right, rightLabels, rightKnown := partsOf(other.Markdown)
	if !leftKnown || !rightKnown {
		found, err := compared.read(ctx, []stretch{{one.Markdown, other.Markdown, Whole}})
		return found == same, err
	}
	compared.footnotes = append(leftLabels, rightLabels...)
	return compared.parts(ctx, left, right)
}

// DocumentSum is a sum of the document that text holds, whatever the spelling, for a comparison of many
// texts that are not kept. Two texts have one sum where SameDocument says true of them, if each call
// gets the other text's writer as beside. It answers false for a text that codec refuses.
func DocumentSum(ctx context.Context, codec Codec, text Text, beside *int) (sum [sha256.Size]byte, read bool, err error) {
	readings, err := codec.Read(ctx, []Piece{{Markdown: text.Markdown, Source: Stored, Place: Whole}})
	if err != nil || readings[0].Refused != nil {
		return sum, false, err
	}
	whole := sha256.New()
	for _, block := range readings[0].Blocks {
		fmt.Fprintln(whole, pmdoc.BlockSum(block))
	}
	if writesEmptyParagraphs(text.Writer) && writesEmptyParagraphs(beside) {
		fmt.Fprint(whole, emptyLines(text.Markdown))
	}
	return [sha256.Size]byte(whole.Sum(nil)), true, nil
}

func writesEmptyParagraphs(writer *int) bool {
	return writer != nil && (*writer == EditorWriter || *writer == Go().Writer())
}

type comparison struct {
	codec      Codec
	emptyLines bool
	footnotes  []string
}

type stretch struct {
	one, other string
	place      Place
}

type finding int

const (
	unproven finding = iota
	differs
	same
)

func (c comparison) parts(ctx context.Context, one, other []string) (bool, error) {
	first := 0
	for first < min(len(one), len(other)) && one[first] == other[first] {
		first++
	}
	one, other = one[first:], other[first:]
	for len(one) > 0 && len(other) > 0 && one[len(one)-1] == other[len(other)-1] {
		one, other = one[:len(one)-1], other[:len(other)-1]
	}
	place := Inside
	if first == 0 {
		place = Opening
	}
	if len(one) > 0 && len(other) > 0 {
		found, err := c.read(ctx, []stretch{{one[0], other[0], place}})
		if found == same && len(one) == len(other) {
			if found, err = c.read(ctx, pairsThatDiffer(one[1:], other[1:])); found == same {
				return true, nil
			}
		}
		if found == differs || err != nil {
			return false, err
		}
	}
	found, err := c.read(ctx, []stretch{{strings.Join(one, ""), strings.Join(other, ""), place}})
	return found == same, err
}

func pairsThatDiffer(one, other []string) []stretch {
	var pairs []stretch
	for index := range one {
		if one[index] != other[index] {
			pairs = append(pairs, stretch{one[index], other[index], Inside})
		}
	}
	return pairs
}

func (c comparison) read(ctx context.Context, stretches []stretch) (finding, error) {
	if len(stretches) == 0 {
		return same, nil
	}
	pieces := make([]Piece, 0, 2*len(stretches))
	for _, part := range stretches {
		for _, markdown := range []string{part.one, part.other} {
			piece := Piece{Markdown: markdown, Source: Stored, Place: part.place}
			if part.place != Whole {
				piece.Footnotes = c.footnotes
			}
			pieces = append(pieces, piece)
		}
	}
	readings, err := c.codec.Read(ctx, pieces)
	if err != nil {
		return unproven, err
	}
	for index, part := range stretches {
		one, other := readings[2*index], readings[2*index+1]
		if one.Refused != nil || other.Refused != nil {
			return differs, nil
		}
		for block := range min(len(one.Blocks), len(other.Blocks)) {
			if pmdoc.BlockSum(one.Blocks[block]) != pmdoc.BlockSum(other.Blocks[block]) {
				return differs, nil
			}
		}
		if len(one.Blocks) != len(other.Blocks) {
			return unproven, nil
		}
		if c.emptyLines && !slices.Equal(emptyLines(part.one), emptyLines(part.other)) {
			return differs, nil
		}
	}
	return same, nil
}

func emptyLines(markdown string) []int {
	var runs []int
	run := 0
	for line := range strings.Lines(markdown) {
		if strings.Trim(line, " \t\r\n>") == "" {
			run++
			continue
		}
		if run > 0 || runs == nil {
			runs, run = append(runs, run), 0
		}
	}
	return append(runs, run)
}
