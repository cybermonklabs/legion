package compare

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// LargeParagraph is the fewest bytes of a paragraph, a heading or a table cell that the editor's copy
// writes with every backslash, counted in the text that it writes.
const LargeParagraph = 4 << 10

var paragraphSizes = []int{LargeParagraph, 16 << 10, 32 << 10, 128 << 10}

// LargeParagraphs counts the paragraphs, headings and table cells of stored documents from
// LargeParagraph bytes, in a row for each size.
type LargeParagraphs []SizedParagraphs

// SizedParagraphs counts the paragraphs, headings and table cells with From bytes or more and fewer than
// the From of the next row. Known is how many of them the editor's copy writes with the bytes that are
// stored, and Unwritten how many stand in a document that it does not write. Their size is then that of
// the stored text, and where it cannot say where the blocks stand, each stretch between empty lines counts.
type SizedParagraphs struct {
	From       int `json:"fromBytes"`
	Paragraphs int `json:"paragraphs"`
	Known      int `json:"known"`
	Unwritten  int `json:"unwritten"`
}

func newLargeParagraphs() LargeParagraphs {
	counted := make(LargeParagraphs, len(paragraphSizes))
	for index, from := range paragraphSizes {
		counted[index].From = from
	}
	return counted
}

func (l LargeParagraphs) ofSize(size int) *SizedParagraphs {
	for index := range slices.Backward(l) {
		if size >= l[index].From {
			return &l[index]
		}
	}
	return &SizedParagraphs{}
}

func (l LargeParagraphs) add(ctx context.Context, editor doctext.Codec, markdown string) error {
	if len(markdown) < LargeParagraph/2 {
		return nil
	}
	piece := doctext.Piece{Markdown: markdown, Source: doctext.Stored, Place: doctext.Whole, WriteBack: true}
	stored, err := editor.Read(ctx, []doctext.Piece{piece})
	if err != nil {
		return err
	}
	if stored[0].Written == nil || stored[0].Written.Refused != nil {
		for _, paragraph := range unwrittenParagraphs(markdown, stored[0].Source) {
			sized := l.ofSize(len(paragraph.text))
			sized.Paragraphs++
			sized.Unwritten++
		}
		return nil
	}
	piece.Markdown, piece.WriteBack = stored[0].Written.Markdown, false
	written, err := editor.Read(ctx, []doctext.Piece{piece})
	if err != nil {
		return err
	}
	before := paragraphsIn(markdown, stored[0].Source)
	for index, paragraph := range paragraphsIn(piece.Markdown, written[0].Source) {
		sized := l.ofSize(len(paragraph.text))
		sized.Paragraphs++
		if index < len(before) && before[index].text == paragraph.text {
			sized.Known++
		}
	}
	return nil
}

type paragraph struct {
	text string
	from int
}

func paragraphsIn(markdown string, blocks []pmdoc.SourceBlock) []paragraph {
	var found []paragraph
	for _, block := range blocks {
		if (block.Type == "paragraph" || block.Type == "heading") && block.From >= 0 && block.To > block.From {
			found = append(found, paragraph{text: markdown[block.From:block.To], from: block.From})
		}
	}
	return found
}

func unwrittenParagraphs(markdown string, blocks []pmdoc.SourceBlock) []paragraph {
	if blocks != nil {
		return paragraphsIn(markdown, blocks)
	}
	var found []paragraph
	for _, stretch := range blankLines.Split(markdown, -1) {
		found = append(found, paragraph{text: strings.TrimSpace(stretch)})
	}
	return found
}

func (s Spelling) inLargeParagraphs(server, editor string, places [2][]pmdoc.SourceBlock) (spelled string, used bool) {
	before, after := paragraphsIn(server, places[0]), paragraphsIn(editor, places[1])
	if len(before) != len(after) {
		return editor, false
	}
	var out strings.Builder
	from := 0
	for index, paragraph := range after {
		counterpart := before[index].text
		if len(paragraph.text) < s.From || paragraph.from < from || !AddsAMark(counterpart, paragraph.text) || s.Form(counterpart) != s.Form(paragraph.text) {
			continue
		}
		out.WriteString(editor[from:paragraph.from] + counterpart)
		from, used = paragraph.from+len(paragraph.text), true
	}
	return out.String() + editor[from:], used
}

var escapedOrAddress = regexp.MustCompile(`(?s)\\.|<[^\s<>\\]+>`)

func withoutEveryBackslash(text string) string {
	return resolved(escapedOrAddress.ReplaceAllStringFunc(addressOnce(text), func(found string) string {
		if found[0] == '<' {
			return found[1 : len(found)-1]
		}
		return found
	}))
}
