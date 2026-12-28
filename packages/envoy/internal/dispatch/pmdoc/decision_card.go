package pmdoc

import (
	"bytes"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/yuin/goldmark/ast"

	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type DecisionCard struct {
	Position int
	Type     string
}

func FindDecisionCard(markdown string) (DecisionCard, bool) {
	card, err := active.Load().findDecisionCard(markdown)
	if err != nil {
		return DecisionCard{}, false
	}
	return card, card.Position > 0
}

func (m *compiledManifest) findDecisionCard(markdown string) (card DecisionCard, err error) {
	defer recoverPanic(&card, &err, "finding a decision card")
	unmarked, _ := text.WithoutLeadingMark(markdown)
	source := []byte(nulAsReplacement(unmarked))
	loneCRsAsLineFeeds(source)
	if card := m.cardInSource(source); card.Position > 0 {
		return card, nil
	}
	if opened, rewritten := m.askOpenersRespelled(source); rewritten {
		return m.cardInSource(opened), nil
	}
	return DecisionCard{}, nil
}

func (m *compiledManifest) cardInSource(source []byte) DecisionCard {
	front, rest, unclosedFrontmatter := parseFrontmatterBlock(source)
	source = source[rest:]
	position := 0
	if front != nil {
		position = 1
	}
	for {
		pc, count := blockReader.readContextWithManifest(m, unclosedFrontmatter, NewWriteBudget(), 0)
		root := readSource(blockReader.md.Parser(), source, pc)
		blocks := 0
		for block := root.FirstChild(); block != nil; block = block.NextSibling() {
			blocks++
			if m.holdsAnAsk(block) {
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

func (m *compiledManifest) holdsAnAsk(block ast.Node) bool {
	if directive, ok := block.(*typedDirective); ok && m.waitingTypes[directive.Name] {
		return true
	}
	for child := block.FirstChild(); child != nil; child = child.NextSibling() {
		if child.Type() == ast.TypeBlock && m.holdsAnAsk(child) {
			return true
		}
	}
	return false
}

func (m *compiledManifest) askOpenersRespelled(source []byte) ([]byte, bool) {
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
		if opener, ok := m.askOpener(line); ok && !bytes.Equal(opener, line) {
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

func (m *compiledManifest) askOpener(line []byte) ([]byte, bool) {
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
	if !m.waitingTypes[string(name)] {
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
