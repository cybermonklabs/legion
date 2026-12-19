// Package prose reads the prose of a Markdown body: the sentences a writing check reads, and
// nothing a reader takes for code, a quotation, an address or markup.
//
// The body is read with pmdoc.Parse, the parser itemblocks.Check reads a body with, so a block is
// prose here exactly where the Dispatch reader draws it as prose. Prose is the text of:
//
//   - a paragraph (Kind "paragraph"), a footnote's paragraphs included;
//   - a heading (Kind "heading");
//   - a list item (Kind "list_item"): the item's own paragraphs make one segment, so the item's
//     last sentence is the last sentence of its last paragraph. A list nested in the item is an
//     item of its own;
//   - a table cell, header cells included (Kind "table_cell");
//   - a paragraph that stands directly in a typed block, a directive container such as
//     `:::callout` (Kind "directive"). A heading, list or table inside the container keeps its own
//     kind.
//
// Not prose, and left out with all its text:
//
//   - fenced and indented code (code_block);
//   - a block quote and everything in it: quoted words are someone else's;
//   - an HTML block, which the parser refuses, so it is read by the fallback below;
//   - inline HTML, an image (its alt text is not read), a footnote reference;
//   - a link's target: a link's text is prose, its href is not;
//   - directive attributes, which the tree keeps as attributes and never as text;
//   - front matter.
//
// Inline code and bare addresses stand inside a sentence as operands, so they are not dropped
// but replaced: each code span by CodeToken, and each bare address, a link whose text is its own
// URL, by URLToken. Each token is one word with no punctuation, so it keeps a sentence's word
// count and its grammar ("Combine CODE and CODE" ends in no conjunction), and it cannot end a
// sentence. Sentence.Operands names where the reader inserted each token, so the same word
// written as prose stays prose (Sentence.OperandText). A sentence that holds nothing but inserted
// tokens and punctuation holds no prose and is left out.
//
// Each segment is split into sentences by the English Punkt model of
// github.com/jdkato/prose/v3/segment.
//
// A body the parser refuses (block HTML, an unknown directive, a shape the browser reader reads
// otherwise) is still read, by a line scan: blank lines split it into paragraphs, and the scan
// leaves out the front matter the body opens with (from a first line `---` to the next such line,
// as pmdoc reads it), the lines of a fenced code block (from a line opening with ``` or ~~~ to the
// next such line), a paragraph whose first line opens with `<` (an HTML block), each line opening
// with `>` (a block quote) and each line opening with `:::` (a directive's fence and attributes).
// Each remaining paragraph is one "paragraph" segment, its lines joined by spaces, with each code
// span replaced by CodeToken. The scan does not know lists, tables or links.
package prose

import (
	"regexp"
	"strings"
	"sync"
	"unicode"

	"github.com/jdkato/prose/v3/segment"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// The kinds of construct a sentence stands in (Sentence.Kind).
const (
	KindParagraph = "paragraph"
	KindHeading   = "heading"
	KindListItem  = "list_item"
	KindTableCell = "table_cell"
	KindDirective = "directive"
)

// CodeToken stands in a sentence where a code span stood, and URLToken where a bare address stood.
const (
	CodeToken = "CODE"
	URLToken  = "URL"
)

// Sentence is one sentence of a body's prose. Field is the field the body arrived in. Segment
// counts the body's prose segments from 0: one segment for each paragraph, heading, table cell
// and directive paragraph, and one for each list item's own paragraphs. The segments follow the
// document, except that a list item's own paragraphs are its segment, ahead of every block nested
// in the item. Kind names the segment's construct (KindParagraph and the rest). Text is the
// sentence, and Start and End are its byte offsets in the segment's plain text, where a list
// item's paragraphs are joined by a blank line. Last reports whether the sentence is the last of
// its segment. Operands are the byte spans in Text of the tokens the reader inserted, in order.
type Sentence struct {
	Field    string
	Segment  int
	Kind     string
	Text     string
	Start    int
	End      int
	Last     bool
	Operands []Operand
}

// Operand is the byte span in Sentence.Text of one CodeToken or URLToken the reader inserted.
type Operand struct {
	Start, End int
}

// OperandText is Text with only the inserted code and address operands replaced by code and url.
// Rules use stand-ins they can parse as values or addresses. Text, including literal CODE and URL
// words, stays unchanged for findings and context.
func (s Sentence) OperandText(code, url string) string {
	length, changed := len(s.Text), false
	for _, span := range s.Operands {
		original := s.Text[span.Start:span.End]
		replacement := url
		if original == CodeToken {
			replacement = code
		}
		length += len(replacement) - len(original)
		changed = changed || replacement != original
	}
	if !changed {
		return s.Text
	}
	var text strings.Builder
	text.Grow(length)
	written := 0
	for _, span := range s.Operands {
		text.WriteString(s.Text[written:span.Start])
		if s.Text[span.Start:span.End] == CodeToken {
			text.WriteString(code)
		} else {
			text.WriteString(url)
		}
		written = span.End
	}
	text.WriteString(s.Text[written:])
	return text.String()
}

// ProseSentences is the sentences of body's prose, in the order of their segments (Sentence),
// each carrying field.
func ProseSentences(field, body string) []Sentence {
	if strings.TrimSpace(body) == "" {
		return nil
	}
	reader := &reader{field: field}
	doc, err := pmdoc.Parse(body)
	if err != nil {
		reader.lines(body)
	} else {
		reader.blocks(doc.Children, KindParagraph)
	}
	return reader.sentences
}

// reader gathers the sentences of one body, numbering its segments as it reads them.
type reader struct {
	field     string
	segments  int
	sentences []Sentence
}

// blocks reads nodes, where a paragraph is of kind paragraphKind: KindParagraph at the top, in a
// footnote and in a list item's nested blocks, and KindDirective directly inside a typed block.
func (r *reader) blocks(nodes []*pmdoc.Node, paragraphKind string) {
	for _, node := range nodes {
		switch node.Type {
		case "paragraph":
			r.segment(paragraphKind, []segmentText{inlineText(node.Children)})
		case "heading":
			r.segment(KindHeading, []segmentText{inlineText(node.Children)})
		case "list_item":
			r.listItem(node)
		case "table_cell", "table_header":
			texts := make([]segmentText, 0, len(node.Children))
			for _, child := range node.Children {
				texts = append(texts, inlineText(child.Children))
			}
			r.segment(KindTableCell, texts)
		case "code_block", "blockquote", "frontmatter", "hr":
			// Not prose. Block HTML never reaches the tree: the parser refuses it.
		default:
			if pmdoc.IsTypedBlock(node.Type) {
				r.blocks(node.Children, KindDirective)
				continue
			}
			// doc, lists, tables, rows and footnotes hold blocks.
			r.blocks(node.Children, KindParagraph)
		}
	}
}

// listItem reads item's own paragraphs as one segment, then its other blocks (a nested list,
// code, a quote, a directive) as they are read anywhere. A paragraph after a nested block is still
// one of the item's own paragraphs, so its sentences come before that block's.
func (r *reader) listItem(item *pmdoc.Node) {
	var paragraphs []segmentText
	var rest []*pmdoc.Node
	for _, child := range item.Children {
		if child.Type == "paragraph" {
			paragraphs = append(paragraphs, inlineText(child.Children))
			continue
		}
		rest = append(rest, child)
	}
	r.segment(KindListItem, paragraphs)
	r.blocks(rest, KindParagraph)
}

// segmentText is one paragraph of a segment: its plain text, and the spans of the tokens the
// reader inserted into it.
type segmentText struct {
	text     string
	operands []Operand
}

// segment adds the sentences of one segment of kind, whose paragraphs are texts. A sentence with
// no prose (holdsProse), such as a lone code span, is left out, and a segment left with no
// sentence takes no number.
func (r *reader) segment(kind string, texts []segmentText) {
	first := len(r.sentences)
	offset := 0
	for _, paragraph := range texts {
		operand := 0
		for _, found := range segmenter().Segment(paragraph.text) {
			for operand < len(paragraph.operands) && paragraph.operands[operand].Start < found.Start {
				operand++
			}
			end := found.End()
			var operands []Operand
			for operand < len(paragraph.operands) && paragraph.operands[operand].End <= end {
				span := paragraph.operands[operand]
				operands = append(operands, Operand{Start: span.Start - found.Start, End: span.End - found.Start})
				operand++
			}
			if !holdsProse(found.Text, operands) {
				continue
			}
			r.sentences = append(r.sentences, Sentence{
				Field:    r.field,
				Segment:  r.segments,
				Kind:     kind,
				Text:     found.Text,
				Start:    offset + found.Start,
				End:      offset + end,
				Operands: operands,
			})
		}
		offset += len(paragraph.text) + len(paragraphBreak)
	}
	if len(r.sentences) == first {
		return
	}
	r.sentences[len(r.sentences)-1].Last = true
	r.segments++
}

// paragraphBreak joins a list item's paragraphs in the plain text its offsets count.
const paragraphBreak = "\n\n"

// holdsProse reports whether text holds a letter or digit outside the operands inserted into it.
func holdsProse(text string, operands []Operand) bool {
	operand := 0
	for at, r := range text {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			continue
		}
		for operand < len(operands) && operands[operand].End <= at {
			operand++
		}
		if operand == len(operands) || at < operands[operand].Start {
			return true
		}
	}
	return false
}

// inlineText is the plain text of a block's inline nodes, with the spans of the tokens it
// inserts: text as written, a code span as CodeToken, a bare address as URLToken, a hard break as
// a space, and nothing for an image, inline HTML or a footnote reference. A link's text is kept and
// its href is not read.
func inlineText(nodes []*pmdoc.Node) segmentText {
	var text strings.Builder
	var operands []Operand
	for index := 0; index < len(nodes); {
		node := nodes[index]
		switch node.Type {
		case "text":
			if href, linked := linkHref(node); linked {
				end := index + 1
				for end < len(nodes) && nodes[end].Type == "text" {
					if next, ok := linkHref(nodes[end]); !ok || next != href {
						break
					}
					end++
				}
				if isBareAddress(nodes[index:end], href) {
					operands = appendOperand(&text, operands, URLToken)
				} else {
					operands = writeTexts(&text, operands, nodes[index:end])
				}
				index = end
				continue
			}
			end := index + 1
			for end < len(nodes) && nodes[end].Type == "text" {
				if _, ok := linkHref(nodes[end]); ok {
					break
				}
				end++
			}
			operands = writeTexts(&text, operands, nodes[index:end])
			index = end
			continue
		case "hardbreak":
			text.WriteByte(' ')
		}
		index++
	}
	return segmentText{text: text.String(), operands: operands}
}

// appendOperand writes token and returns operands with its span.
func appendOperand(text *strings.Builder, operands []Operand, token string) []Operand {
	start := text.Len()
	text.WriteString(token)
	return append(operands, Operand{Start: start, End: text.Len()})
}

// writeTexts writes the text nodes of one run, each run of code spans in it as one CodeToken.
func writeTexts(text *strings.Builder, operands []Operand, nodes []*pmdoc.Node) []Operand {
	inCode := false
	for _, node := range nodes {
		code := pmdoc.HasMark(node, "inlineCode")
		switch {
		case code && !inCode:
			operands = appendOperand(text, operands, CodeToken)
		case !code:
			text.WriteString(node.Text)
		}
		inCode = code
	}
	return operands
}

// isBareAddress reports whether the text of run, which links to href, is its own address: what
// an autolink and a bare URL or email address show (pmdoc's autolinkText), where the text is the
// href, the href with a scheme before it (`http://` before a www address), or `mailto:` before it.
func isBareAddress(run []*pmdoc.Node, href string) bool {
	var label strings.Builder
	for _, node := range run {
		label.WriteString(node.Text)
	}
	text := label.String()
	return text == href || "mailto:"+text == href || strings.HasSuffix(href, "://"+text)
}

func linkHref(node *pmdoc.Node) (string, bool) {
	for _, mark := range node.Marks {
		if mark.Type == "link" {
			link, _ := mark.Attrs.Core.(pmdoc.LinkAttrs)
			href := link.Href.Value()
			return href, true
		}
	}
	return "", false
}

// lines reads a body the parser refused as the package comment describes.
func (r *reader) lines(body string) {
	var paragraph []string
	skipping := false
	flush := func() {
		if len(paragraph) > 0 && !skipping {
			r.segment(KindParagraph, []segmentText{lineText(strings.Join(paragraph, " "))})
		}
		paragraph, skipping = nil, false
	}
	inFence := false
	lines := strings.Split(pmdoc.LineFeeds(body), "\n")
	for _, line := range lines[frontMatterEnd(lines):] {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			flush()
			inFence = !inFence
			continue
		}
		switch {
		case inFence:
		case trimmed == "":
			flush()
		case strings.HasPrefix(trimmed, ">"), strings.HasPrefix(trimmed, ":::"):
		default:
			if len(paragraph) == 0 && !skipping && strings.HasPrefix(trimmed, "<") {
				skipping = true
			}
			paragraph = append(paragraph, trimmed)
		}
	}
	flush()
}

// frontMatterEnd is the index of the first line past the closed front matter that lines open
// with, or 0: pmdoc.Parse reads a first line `---` and any spaces or tabs as its opener, and the
// next such line as its closer. An opener no line closes is no front matter.
func frontMatterEnd(lines []string) int {
	fence := func(line string) bool { return strings.TrimRight(line, " \t") == "---" }
	if !fence(lines[0]) {
		return 0
	}
	for index := 1; index < len(lines); index++ {
		if fence(lines[index]) {
			return index + 1
		}
	}
	return 0
}

// lineText is a scanned paragraph with each code span replaced by CodeToken.
func lineText(paragraph string) segmentText {
	var text strings.Builder
	var operands []Operand
	written := 0
	for _, span := range inlineCode.FindAllStringIndex(paragraph, -1) {
		text.WriteString(paragraph[written:span[0]])
		operands = appendOperand(&text, operands, CodeToken)
		written = span[1]
	}
	text.WriteString(paragraph[written:])
	return segmentText{text: text.String(), operands: operands}
}

// inlineCode is a code span as the line scan finds one.
var inlineCode = regexp.MustCompile("`[^`]*`")

// segmenter is the English sentence segmenter, loaded once. Its model is built into the binary,
// so a failure to load it is a broken build, not a body this package can read otherwise.
var segmenter = sync.OnceValue(func() *segment.Segmenter {
	segmenter, err := segment.New()
	if err != nil {
		panic("prose: the built-in English sentence model does not load: " + err.Error())
	}
	return segmenter
})
