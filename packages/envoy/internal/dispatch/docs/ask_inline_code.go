package docs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// lineWriter is how an ask write makes inline nodes of a question's paragraph or an option's
// line: inlineWithCode for the text a caller sends (AskBlockEdit), where a code span is inline
// code (INFRA-4345 R4), and inlineWithHardBreaks for an ask row's plain reading written back
// into a block (writeDecidedWording, issueRestore.restoredAskBlock), where every backtick is the
// row's own text: the row reads a code span as its code alone, so a backtick it holds was text in
// the block it was read from.
type lineWriter func(string) []*pmdoc.Node

// inlineWithCode is text as an ask edit writes a question's paragraph or an option's line: a hard
// break for each single newline (inlineWithHardBreaks), and each code span in a line as inline
// code (codeSpansOf), so `coqc` reads as code and not as literal backticks (INFRA-4345 R4, from
// dispatch://INFRA-2374, where each backtick was stored escaped). Every other character is text.
func inlineWithCode(text string) []*pmdoc.Node {
	inline := inlineWithHardBreaks(text)
	withCode := make([]*pmdoc.Node, 0, len(inline))
	for _, node := range inline {
		if node.Type != "text" {
			withCode = append(withCode, node)
			continue
		}
		withCode = append(withCode, codeSpansOf(node.Text)...)
	}
	return withCode
}

// codeText is what parseAskBlock reads back of text an ask edit writes (inlineWithCode), as it
// reads it (pmdoc.TextContent): each code span's code without its backticks.
func codeText(text string) string {
	return pmdoc.TextContent(&pmdoc.Node{Type: "paragraph", Children: inlineWithCode(text)})
}

// optionsRead is options as parseAskBlock reads them back once an options edit writes them over
// list (mergeAskOptions): an option the merge keeps whole reads as the item it keeps, which can
// hold what the sent text does not - a backtick an older edit stored as text, bold, a link, an
// escape - since an option sent back as its stored line or its reading is that item
// (pairedAskOptions); an option the merge writes reads as the codeText of what was sent.
func optionsRead(list *pmdoc.Node, options []model.AskOption) []model.AskOption {
	read := make([]model.AskOption, len(options))
	for index, merged := range mergeAskOptions(list, options, inlineWithCode) {
		if merged.whole {
			read[index] = optionOfItem(merged.held)
			continue
		}
		read[index] = model.AskOption{Label: codeText(options[index].Label), Description: codeText(options[index].Description)}
	}
	return normalizeAskOptions(read)
}

// codeSpansOf is line as text nodes, each code span in it a text node under the inlineCode mark,
// read as CommonMark reads a code span: its backtick runs paired as the parser pairs them
// (pmdoc.CodeSpans), and its code what lies between them, less one character at each end where
// the parser takes one off (pmdoc.CodeSpanPadded). A run no run of its length follows is text,
// and so is a backtick a backslash escapes, without that backslash (withoutBacktickEscapes).
func codeSpansOf(line string) []*pmdoc.Node {
	var nodes []*pmdoc.Node
	text := func(value string) {
		if value = withoutBacktickEscapes(value); value != "" {
			nodes = append(nodes, &pmdoc.Node{Type: "text", Text: value})
		}
	}
	start := 0
	for _, span := range pmdoc.CodeSpans(line) {
		opened := span[0]
		for line[opened] == '`' {
			opened++
		}
		code := line[opened : span[1]-(opened-span[0])]
		if pmdoc.CodeSpanPadded(code) {
			code = code[1 : len(code)-1]
		}
		text(line[start:span[0]])
		if code != "" {
			nodes = append(nodes, &pmdoc.Node{Type: "text", Text: code, Marks: []pmdoc.Mark{{Type: "inlineCode"}}})
		}
		start = span[1]
	}
	text(line[start:])
	return nodes
}

// withoutBacktickEscapes is text that lies outside every code span of a line, with the backslash
// that escapes a backtick (pmdoc.EscapedBacktick) taken off: it says that backtick is text and
// opens no span, and is no text itself. Every other backslash is text, as an ask edit has always
// written it. text starts at its line's start or just past a span's closing backtick, so the
// backslashes before each of its backticks are all in it.
func withoutBacktickEscapes(text string) string {
	if !strings.Contains(text, "\\`") {
		return text
	}
	var unescaped strings.Builder
	unescaped.Grow(len(text))
	for index := range len(text) {
		if text[index] == '\\' && index+1 < len(text) && text[index+1] == '`' && pmdoc.EscapedBacktick(text, index+1) {
			continue
		}
		unescaped.WriteByte(text[index])
	}
	return unescaped.String()
}
