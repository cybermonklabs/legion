package pmdoc

import (
	"bytes"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// DecisionCard is where the browser reader draws a decision card in a body: Position is the place,
// counted from 1, of the top-level block that holds the first `ask` the reader draws a card for,
// and Type is that block's type, named as the conversion names the Proof node it makes of such a
// block (blockType). The ask block's own type is that block's type only where the ask
// block stands at the top of the body. A card nowhere is the zero DecisionCard.
type DecisionCard struct {
	Position int
	Type     string
}

// FindDecisionCard answers where the browser reader draws the first decision card in markdown, and
// whether it draws one at all.
//
// It exists for a body the parse refuses. The reader draws a card for each `ask` typed directive
// its parser makes, whatever else in the body the server's parse refuses: a body refused for a link
// reference definition, an HTML comment, an unknown directive, a malformed table or a deep nesting
// draws its card in full - header, urgency pill and both option rows - and nobody can answer it
// where it stands. The parse answers its refusal and throws that tree away; this reads
// the same tree and keeps what it says, so the rule over a refused body reads what the reader
// reads (itemblocks.Check).
//
// Where that tree holds no `ask`, the body is read once more with every line the reader opens an
// `ask` container on written in the spelling this parser's narrower grammar reads (askOpener):
// the card a reader must answer stands wherever the reader's own container rule opens the block,
// so what this parser makes of that line decides nothing here.
//
// It is read-only. It reads markdown and names a place in it: it parses nothing differently,
// refuses nothing, mints no block id, stores nothing and touches no tree, budget or document of its
// caller's. Every existing parse, refusal and schema rule stands as it did; a body this names is
// refused by its caller, never here. It reads the body as Parse does: a byte order mark the body
// starts with is dropped before its first line (text.WithoutLeadingMark), as the reader drops it,
// so an `ask` opened behind one mark is found, and one behind two is not.
func FindDecisionCard(markdown string) (DecisionCard, bool) {
	card, err := findDecisionCard(markdown)
	if err != nil {
		return DecisionCard{}, false
	}
	return card, card.Position > 0
}

func findDecisionCard(markdown string) (card DecisionCard, err error) {
	defer recoverPanic(&card, &err, "finding a decision card")
	unmarked, _ := text.WithoutLeadingMark(markdown)
	source := []byte(nulAsReplacement(unmarked))
	loneCRsAsLineFeeds(source)
	if card := cardInSource(source); card.Position > 0 {
		return card, nil
	}
	if opened, rewritten := askOpenersRespelled(source); rewritten {
		return cardInSource(opened), nil
	}
	return DecisionCard{}, nil
}

func cardInSource(source []byte) DecisionCard {
	front, rest, unclosedFrontmatter := parseFrontmatterBlock(source)
	source = source[rest:]
	position := 0
	if front != nil {
		position = 1
	}
	for {
		pc, count := blockReader.readContext(unclosedFrontmatter, NewWriteBudget(), 0)
		root := readSource(blockReader.md.Parser(), source, pc)
		blocks := 0
		for block := root.FirstChild(); block != nil; block = block.NextSibling() {
			blocks++
			if holdsAnAsk(block) {
				return DecisionCard{Position: position + blocks, Type: blockType(block)}
			}
		}
		if count == nil || !count.stopped {
			return DecisionCard{}
		}
		next := bytes.LastIndexByte(source[:count.at], '\n') + 1
		if next == 0 {
			return DecisionCard{}
		}
		position += blocks - 1
		source = source[next:]
		unclosedFrontmatter = false
	}
}

func holdsAnAsk(block ast.Node) bool {
	if directive, ok := block.(*typedDirective); ok && TypeWaitsOnPerson(directive.Name) {
		return true
	}
	for child := block.FirstChild(); child != nil; child = child.NextSibling() {
		if child.Type() == ast.TypeBlock && holdsAnAsk(child) {
			return true
		}
	}
	return false
}

func askOpenersRespelled(source []byte) ([]byte, bool) {
	var respelled []byte
	kept := 0
	for offset := 0; offset < len(source); {
		end := bytes.IndexByte(source[offset:], '\n')
		if end < 0 {
			end = len(source)
		} else {
			end += offset
		}
		line := source[offset:end]
		if opener, ok := askOpener(line); ok && !bytes.Equal(opener, line) {
			respelled = append(respelled, source[kept:offset]...)
			respelled = append(respelled, opener...)
			kept = end
		}
		offset = end + 1
	}
	if respelled == nil {
		return nil, false
	}
	return append(respelled, source[kept:]...), true
}

func askOpener(line []byte) ([]byte, bool) {
	line = bytes.TrimRight(line, "\r")
	prefix := containerPrefixWidth(line)
	colons := colonRun(line[prefix:])
	if colons < 3 {
		return nil, false
	}
	tail := line[prefix+colons:]
	nameEnd := 0
	for nameEnd < len(tail) && directiveNameByte(tail[nameEnd]) {
		nameEnd++
	}
	name := tail[:nameEnd]
	if !TypeWaitsOnPerson(string(name)) {
		return nil, false
	}
	tail = tail[nameEnd:]
	if len(tail) > 0 && tail[0] != '[' && tail[0] != '{' && tail[0] != ' ' && tail[0] != '\t' {
		return nil, false
	}
	if len(tail) > 0 && tail[0] == '[' {
		width, ok := directiveLabelWidth(tail)
		if !ok {
			return nil, false
		}
		tail = tail[width:]
	}
	var attributes []byte
	if len(tail) > 0 && tail[0] == '{' {
		width, ok := directiveAttributesWidth(tail)
		if !ok {
			return nil, false
		}
		attributes, tail = tail[:width], tail[width:]
	}
	if len(bytes.TrimRight(tail, " \t")) > 0 {
		return nil, false
	}
	opener := make([]byte, 0, prefix+colons+len(name)+max(len(attributes), len("{}")))
	opener = append(opener, line[:prefix+colons]...)
	opener = append(opener, name...)
	named := len(opener)
	opener = append(opener, attributes...)
	if _, _, ok := ParseTypedDirectiveOpen(string(opener[prefix:])); !ok {
		opener = append(opener[:named], "{}"...)
	}
	return opener, true
}

func containerPrefixWidth(line []byte) int {
	width := 0
	for width < len(line) {
		if char := line[width]; char == ' ' || char == '\t' || char == '>' {
			width++
			continue
		}
		marker := listMarkerWidth(line[width:])
		if marker == 0 {
			break
		}
		width += marker
	}
	return width
}

func listMarkerWidth(line []byte) int {
	digits := 0
	for digits < len(line) && digits < 9 && line[digits] >= '0' && line[digits] <= '9' {
		digits++
	}
	width := 0
	switch {
	case digits == 0 && (line[0] == '-' || line[0] == '+' || line[0] == '*'):
		width = 1
	case digits > 0 && digits < len(line) && (line[digits] == '.' || line[digits] == ')'):
		width = digits + 1
	default:
		return 0
	}
	if width == len(line) || line[width] != ' ' && line[width] != '\t' {
		return 0
	}
	return width + 1
}

func directiveLabelWidth(text []byte) (int, bool) {
	balance := 0
	for offset := len("["); offset < len(text); offset++ {
		switch text[offset] {
		case '\\':
			offset++
		case '[':
			balance++
			if balance > 32 {
				return 0, false
			}
		case ']':
			if balance == 0 {
				return offset + 1, true
			}
			balance--
		case '\r':
			return 0, false
		}
	}
	return 0, false
}

func directiveAttributesWidth(text []byte) (int, bool) {
	offset := len("{")
	for {
		for offset < len(text) && (text[offset] == ' ' || text[offset] == '\t') {
			offset++
		}
		if offset == len(text) {
			return 0, false
		}
		char := text[offset]
		if char == '}' {
			return offset + 1, true
		}
		var width int
		var ok bool
		if char == '#' || char == '.' {
			width, ok = directiveShortcutWidth(text[offset+1:])
			width += len("#")
		} else {
			width, ok = directiveAttributeWidth(text[offset:])
		}
		if !ok {
			return 0, false
		}
		offset += width
	}
}

func directiveShortcutWidth(text []byte) (int, bool) {
	if len(text) == 0 || strings.IndexByte("\"#'.<=>`} \t", text[0]) >= 0 {
		return 0, false
	}
	for width := 1; width < len(text); width++ {
		if strings.IndexByte("\"'<=>`", text[width]) >= 0 {
			return 0, false
		}
		if strings.IndexByte("#.} \t", text[width]) >= 0 {
			return width, true
		}
	}
	return 0, false
}

func directiveAttributeWidth(text []byte) (int, bool) {
	width := 0
	for width < len(text) {
		char, size := utf8.DecodeRune(text[width:])
		if !attributeNameRune(char) {
			break
		}
		width += size
	}
	if width == 0 {
		return 0, false
	}
	after := width
	for after < len(text) && (text[after] == ' ' || text[after] == '\t') {
		after++
	}
	if after == len(text) || text[after] != '=' {
		return width, true
	}
	value, ok := directiveValueWidth(text[after+1:])
	if !ok {
		return 0, false
	}
	return after + len("=") + value, true
}

func directiveValueWidth(text []byte) (int, bool) {
	width := 0
	for width < len(text) && (text[width] == ' ' || text[width] == '\t') {
		width++
	}
	if width == len(text) || strings.IndexByte("<=>`}", text[width]) >= 0 {
		return 0, false
	}
	if quote := text[width]; quote == '"' || quote == '\'' {
		closing := bytes.IndexByte(text[width+1:], quote)
		if closing < 0 {
			return 0, false
		}
		width += len(`"`) + closing + len(`"`)
		if width == len(text) || strings.IndexByte("} \t", text[width]) < 0 {
			return 0, false
		}
		return width, true
	}
	for ; width < len(text); width++ {
		if strings.IndexByte("\"'<=>`", text[width]) >= 0 {
			return 0, false
		}
		if strings.IndexByte("} \t", text[width]) >= 0 {
			return width, true
		}
	}
	return 0, false
}

func attributeNameRune(char rune) bool {
	if unicode.IsSpace(char) {
		return false
	}
	if !unicode.IsPunct(char) && !unicode.IsSymbol(char) {
		return true
	}
	return char == '-' || char == '.' || char == ':' || char == '_'
}
