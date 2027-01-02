package text

import (
	"regexp"
	"strings"
)

// HTMLBlockKind is one of the seven kinds of a block of raw HTML, which say what ends it.
type HTMLBlockKind uint8

const (
	// NoHTMLBlock is the kind of a line that opens none.
	NoHTMLBlock HTMLBlockKind = iota
	htmlRawElement
	htmlComment
	htmlInstruction
	htmlDeclaration
	htmlCDATA
	htmlElement
	htmlLoneTag
)

const htmlAttributes = `(?:[\r \t]+[a-zA-Z_:][a-zA-Z0-9:._-]*(?:[\r \t]*=[\r \t]*(?:[^"'=<>` + "`" + `\x00-\x20]+|'[^']*'|"[^"]*"))?)*`

var (
	htmlRawElementOpens  = regexp.MustCompile(`(?i)^<(?:script|pre|style|textarea)(?:\s.*|>.*|/>.*|)$`)
	htmlRawElementCloses = regexp.MustCompile(`(?i)</(?:script|pre|style|textarea)>`)
	htmlLoneTagOpens     = regexp.MustCompile(`^<(/ *)?([a-zA-Z]+[a-zA-Z0-9\-]*)(` + htmlAttributes + `) */?> *$`)
	htmlElementOpens     = regexp.MustCompile(`^<(?:/ *)?([a-zA-Z]+[a-zA-Z0-9\-]*)(?: .*|>.*|/>.*|)$`)
)

var htmlBlockElements = func() map[string]bool {
	elements := map[string]bool{}
	for name := range strings.FieldsSeq(`address article aside base basefont blockquote body caption center col colgroup
		dd details dialog dir div dl dt fieldset figcaption figure footer form frame frameset h1 h2 h3 h4 h5 h6 head header
		hr html iframe legend li link main menu menuitem meta nav noframes ol optgroup option p param search section
		summary table tbody td tfoot th thead title tr track ul`) {
		elements[name] = true
	}
	return elements
}()

// OpensHTMLBlock is the kind of block that line opens as the document parser reads it. The line is what is
// written past its containers' markers and an indentation of three spaces at most: a tab in that
// indentation opens none, which is the caller's to judge. A tag that is alone on its line and names
// no block element opens one only outside a paragraph.
func OpensHTMLBlock(line string, inParagraph bool) HTMLBlockKind {
	line = strings.TrimSuffix(line, "\r")
	switch {
	case len(line) < 2 || line[0] != '<':
		return NoHTMLBlock
	case htmlRawElementOpens.MatchString(line):
		return htmlRawElement
	case strings.HasPrefix(line, "<!--"):
		return htmlComment
	case line[1] == '?':
		return htmlInstruction
	case strings.HasPrefix(line, "<![CDATA["):
		return htmlCDATA
	case line[1] == '!':
		if len(line) > 2 && IsASCIILetter(line[2]) {
			return htmlDeclaration
		}
		return NoHTMLBlock
	}
	if element := htmlElementOpens.FindStringSubmatch(line); element != nil && htmlBlockElements[strings.ToLower(element[1])] {
		return htmlElement
	}
	tag := htmlLoneTagOpens.FindStringSubmatch(line)
	if tag == nil {
		return NoHTMLBlock
	}
	switch name := strings.ToLower(tag[2]); {
	case htmlBlockElements[name]:
		return htmlElement
	case inParagraph || name == "script" || name == "style" || name == "pre" || tag[1] == "/" && tag[3] != "":
		return NoHTMLBlock
	}
	return htmlLoneTag
}

// ClosesHTMLBlock reports whether line is the last one of a block of kind that holds it: the line
// with the closing mark, which can be the one that opens the block, or the blank line after an
// element or a lone tag.
func ClosesHTMLBlock(kind HTMLBlockKind, line string) bool {
	switch kind {
	case htmlRawElement:
		return htmlRawElementCloses.MatchString(line)
	case htmlComment:
		return strings.Contains(line, "-->")
	case htmlInstruction:
		return strings.Contains(line, "?>")
	case htmlDeclaration:
		return strings.Contains(line, ">")
	case htmlCDATA:
		return strings.Contains(line, "]]>")
	}
	at, end := trimMarkdownSpace(line, 0, len(line))
	return at == end
}
