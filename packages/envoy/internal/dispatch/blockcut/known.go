package blockcut

import (
	"crypto/sha256"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/textparts"
)

// Large is the size in bytes from which the editor's code writes a paragraph with every backslash. A
// change in a smaller one is read and written with the whole paragraph.
const Large = 4 << 10

// Sum stands for a text that the editor's code of this build wrote. It holds the number of that code
// too, so nothing has to forget a sum: a text that something else wrote, or another version of the
// code, has another one.
func Sum(markdown string) []byte {
	text := pmdoc.TextSum(markdown)
	sum := sha256.Sum256(strconv.AppendInt(text[:], doctext.EditorWriter, 10))
	return sum[:]
}

// LongTexts are the parts of a top-level block's text that can hold a paragraph of at least Large
// bytes: each such line, and the whole text of a paragraph of more than one line.
func LongTexts(block string) []pmdoc.Bytes {
	if len(block) < Large {
		return nil
	}
	var long []pmdoc.Bytes
	from, lines := 0, 0
	for line := range strings.Lines(block) {
		if line := strings.TrimSuffix(line, "\n"); len(line) >= Large {
			long = append(long, pmdoc.Bytes{From: from, To: from + len(line)})
		}
		from, lines = from+len(line), lines+1
	}
	if lines > 1 && !framed(block) {
		long = append(long, pmdoc.Bytes{To: len(block)})
	}
	return long
}

func framed(block string) bool {
	return slices.ContainsFunc([]string{"|", "> ", ":::", "```", "~~~", "- ", "* "}, func(frame string) bool {
		return strings.HasPrefix(block, frame)
	})
}

func inOne(parts []pmdoc.Bytes, text pmdoc.Bytes) bool {
	return slices.ContainsFunc(parts, func(part pmdoc.Bytes) bool { return part.Hold(text) })
}

// Sums are those of the LongTexts of markdown, and of those among them that the editor's code wrote.
// There are none where it wrote none of them. layout is the layout of markdown.
func Sums(markdown string, layout *pmdoc.Layout) (long, byEditor [][]byte) {
	for _, block := range layout.Blocks() {
		text := markdown[block.From:block.To]
		for _, part := range LongTexts(text) {
			sum := Sum(text[part.From:part.To])
			long = append(long, sum)
			if inOne(block.ByEditor, part) {
				byEditor = append(byEditor, sum)
			}
		}
	}
	if len(byEditor) == 0 {
		return nil, nil
	}
	return long, byEditor
}

// WithKnown is document, where ByEditor of each block holds those of its LongTexts that have one of
// the sums. It calls for the sums only where the editor's code is not known to have written one of them.
func WithKnown(document *pmdoc.RenderedDocument, sums func() ([][]byte, error)) (*pmdoc.RenderedDocument, error) {
	if document.Layout == nil {
		return document, nil
	}
	blocks := document.Layout.Blocks()
	unsure := make([][]pmdoc.Bytes, len(blocks))
	found := false
	for index, block := range blocks {
		unsure[index] = slices.DeleteFunc(LongTexts(document.Markdown[block.From:block.To]), func(part pmdoc.Bytes) bool {
			return inOne(block.ByEditor, part)
		})
		found = found || len(unsure[index]) > 0
	}
	if !found {
		return document, nil
	}
	kept, err := sums()
	if err != nil || len(kept) == 0 {
		return document, err
	}
	stands := make(map[string]struct{}, len(kept))
	for _, sum := range kept {
		stands[string(sum)] = struct{}{}
	}
	known := *document
	known.Layout = document.Layout.WithEditorBytes(func(index int) []pmdoc.Bytes {
		block := blocks[index]
		byEditor := block.ByEditor
		for _, part := range unsure[index] {
			if _, ok := stands[string(Sum(document.Markdown[block.From+part.From:block.From+part.To]))]; ok {
				byEditor = append(byEditor, part)
			}
		}
		return byEditor
	})
	return &known, nil
}

// StayLong says whether each paragraph that is not cut whole still has at least Large bytes where
// written stands in the place of the cuts' texts. Otherwise the editor's code would write it with fewer
// backslashes.
func StayLong(text string, cuts []Cut, written []string) bool {
	size := map[textparts.Range]int{}
	for index, cut := range cuts {
		if cut.Starts && cut.Ends {
			continue
		}
		if _, counted := size[cut.Paragraph]; !counted {
			size[cut.Paragraph] = ownSize(text, cut.Paragraph)
		}
		size[cut.Paragraph] += len(written[index]) - (cut.Text.End - cut.Text.Start)
	}
	for _, size := range size {
		if size < Large {
			return false
		}
	}
	return true
}

func ownSize(text string, paragraph textparts.Range) int {
	return paragraph.End - paragraph.Start - strings.Count(text[paragraph.Start:paragraph.End], `\|`)
}

// EveryEscape answers, for a paragraph of a top-level block whose text has byEditor, whether that text
// has a backslash before each sign that could pair with another one: the editor's code wrote it, and it
// has at least Large bytes, before and after the changes, which replace bytes of text by so many.
func EveryEscape(text string, byEditor []pmdoc.Bytes, grew func(paragraph textparts.Range) int) func(paragraph textparts.Range) bool {
	return func(paragraph textparts.Range) bool {
		size := ownSize(text, paragraph)
		return min(size, size+grew(paragraph)) >= Large && inOne(byEditor, pmdoc.Bytes{From: paragraph.Start, To: paragraph.End})
	}
}

// Standing are the sums of the LongTexts that the editor's code writes as they stand in markdown.
// reading is its reading of markdown, with WriteBack.
func Standing(markdown string, reading doctext.Reading) [][]byte {
	written := reading.Written
	if reading.Refused != nil || written == nil || !written.Same || len(written.Starts) != len(reading.Starts) {
		return nil
	}
	var sums [][]byte
	for index := range reading.Starts {
		text, again := blockAt(markdown, reading.Starts, index), blockAt(written.Markdown, written.Starts, index)
		stands := map[string]bool{}
		for _, part := range LongTexts(again) {
			stands[again[part.From:part.To]] = true
		}
		for _, part := range LongTexts(text) {
			if stands[text[part.From:part.To]] {
				sums = append(sums, Sum(text[part.From:part.To]))
			}
		}
	}
	return sums
}

func blockAt(markdown string, starts []int, index int) string {
	end := len(markdown)
	if index+1 < len(starts) {
		end = starts[index+1]
	}
	return strings.TrimRight(markdown[starts[index]:end], "\n")
}
