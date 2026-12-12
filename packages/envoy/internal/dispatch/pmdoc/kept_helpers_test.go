package pmdoc

import (
	"html"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// characterReferenceAt reports whether the `&` at offset at opens a character reference the
// browser editor's parser decodes, how many bytes it takes, and the characters it names.
func characterReferenceAt[T string | []byte](value T, at int) (length int, characters string, ok bool) {
	length = characterReferenceLength(value, at)
	if length == 0 {
		return 0, "", false
	}
	if value[at+1] == '#' {
		start, base := at+2, 10
		if value[start] == 'x' || value[start] == 'X' {
			start, base = start+1, 16
		}
		code := 0
		for index := start; index < at+length-1; index++ {
			digit, _ := digitValue(value[index], base)
			code = code*base + digit
		}
		return length, string(numericReferenceCharacter(code)), true
	}
	reference := string(value[at : at+length])
	switch reference {
	case "&nLt;":
		return length, "\u226A\u20D2", true
	case "&nGt;":
		return length, "\u226B\u20D2", true
	}
	decoded := html.UnescapeString(reference)
	if decoded == reference || strings.HasSuffix(decoded, ";") && reference != "&semi;" {
		return 0, "", false
	}
	return length, decoded, true
}

// characterReferenceLength is the byte length of the reference shape the `&` at offset at opens.
func characterReferenceLength[T string | []byte](value T, at int) int {
	end := at + 1
	if end >= len(value) {
		return 0
	}
	if value[end] == '#' {
		end++
		base, limit := 10, 7
		if end < len(value) && (value[end] == 'x' || value[end] == 'X') {
			end++
			base, limit = 16, 6
		}
		start := end
		for end < len(value) && end-start < limit {
			if _, isDigit := digitValue(value[end], base); !isDigit {
				break
			}
			end++
		}
		if end == start {
			return 0
		}
	} else {
		letter := value[end] | 0x20
		if letter < 'a' || letter > 'z' {
			return 0
		}
		for end < len(value) && isASCIIAlphaNumeric(value[end]) {
			end++
		}
	}
	if end >= len(value) || value[end] != ';' {
		return 0
	}
	return end + 1 - at
}

// numericReferenceCharacter is the character a numeric reference names for the reader.
func numericReferenceCharacter(code int) rune {
	if code < 9 || code == 11 || code > 13 && code < 32 || code > 126 && code < 160 ||
		code > 55295 && code < 57344 || code > 64975 && code < 65008 ||
		code&0xFFFF == 0xFFFF || code&0xFFFF == 0xFFFE || code > 0x10FFFF {
		return utf8.RuneError
	}
	return rune(code)
}

func digitValue(char byte, base int) (int, bool) {
	switch {
	case char >= '0' && char <= '9':
		return int(char - '0'), true
	case base == 16 && char >= 'a' && char <= 'f':
		return int(char-'a') + 10, true
	case base == 16 && char >= 'A' && char <= 'F':
		return int(char-'A') + 10, true
	}
	return 0, false
}

const malformedDirectiveReason = "typed block directives use :::name{...}; Pandoc fenced divs and malformed directives are not supported"

// pastAnyBlock is the indentation whose line cannot open a block inside a paragraph.
const pastAnyBlock = "    "

func typedBlockNames() []string {
	types := active.Load().schema.Types
	names := make([]string, 0, len(types))
	for _, typ := range types {
		names = append(names, typ.Name)
	}
	sort.Strings(names)
	return names
}

// inlineSignature compares text and the rendered marks, joining touching text under the same
// marks. Strong and emphasis markers are spellings, not part of the compared range.
func inlineSignature(nodes []*Node) []string {
	var signature []string
	lastMarks := ""
	for _, node := range nodes {
		if node.Type != "text" {
			value := attrsOf[HTMLAttrs](node.Attrs.Core).Value.Value()
			src := attrsOf[ImageAttrs](node.Attrs.Core).Src.Value()
			label := attrsOf[FootnoteAttrs](node.Attrs.Core).Label.Value()
			signature = append(signature, node.Type+"|"+value+"|"+src+"|"+label)
			lastMarks = "\x00"
			continue
		}
		var marks []string
		for _, mark := range visibleMarks(node.Marks) {
			link := attrsOf[LinkAttrs](mark.Attrs.Core)
			href, title := link.Href.Value(), link.Title.Value()
			marks = append(marks, mark.Type+"|"+href+"|"+title)
		}
		key := strings.Join(marks, ",")
		if len(signature) > 0 && key == lastMarks {
			signature[len(signature)-1] += node.Text
			continue
		}
		signature = append(signature, key+"\x00"+node.Text)
		lastMarks = key
	}
	return signature
}

var refusalLine = regexp.MustCompile(`\bline (\d+)\b`)

func refusedLine(refusal error) int {
	match := refusalLine.FindStringSubmatch(refusal.Error())
	if match == nil {
		return 0
	}
	line, _ := strconv.Atoi(match[1])
	return line
}

// These names are the fixture inventory of block-opening HTML, not a parser.
var (
	htmlRawNames   = []string{"pre", "script", "style", "textarea"}
	htmlBlockNames = []string{
		"address", "article", "aside", "base", "basefont", "blockquote", "body", "caption", "center",
		"col", "colgroup", "dd", "details", "dialog", "dir", "div", "dl", "dt", "fieldset",
		"figcaption", "figure", "footer", "form", "frame", "frameset", "h1", "h2", "h3", "h4", "h5",
		"h6", "head", "header", "hr", "html", "iframe", "legend", "li", "link", "main", "menu",
		"menuitem", "nav", "noframes", "ol", "optgroup", "option", "p", "param", "search", "section",
		"summary", "table", "tbody", "td", "tfoot", "th", "thead", "title", "tr", "track", "ul",
	}
)

// typedDefinitionInItem and typedDefinitionHoldingBlock are the reasons the engine's strict read
// gives for a footnote definition inside a typed block whose spacing the browser editor reads
// otherwise (packages/proof-editor/src/strict-typed-refusals.ts): one a list item stands around,
// and one holding a block other than a paragraph.
const (
	typedDefinitionInItem       = "a footnote definition inside a typed block with a list item around it, whose spacing the browser editor reads otherwise"
	typedDefinitionHoldingBlock = "a footnote definition inside a typed block holding a block other than a paragraph: the browser editor reads a list there with other spacing, and the definition's other blocks are refused with it until they are shown to read alike"
)

// escapeDirectiveAttribute writes a value's characters inside a quoted directive attribute as the
// reader reads them back, for a test's input: the characters that would end the value or decode
// as references, and line endings, as references, every other character as it is.
func escapeDirectiveAttribute(value string) string {
	value = strings.ReplaceAll(value, "&", "&amp;")
	value = strings.ReplaceAll(value, "\"", "&#x22;")
	value = strings.ReplaceAll(value, "<", "&lt;")
	value = strings.ReplaceAll(value, ">", "&gt;")
	value = strings.ReplaceAll(value, "\n", "&#xA;")
	return strings.ReplaceAll(value, "\r", "&#xD;")
}
