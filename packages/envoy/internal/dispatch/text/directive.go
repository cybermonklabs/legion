package text

import (
	"fmt"
	"html"
	"strings"
	"unicode"
)

// BlockIDAttr is the attribute a typed block's opening line writes its id in, as `#id` or `id="id"`.
const BlockIDAttr = "blockId"

// DirectiveIDShortcutExcluded is what an id written as `#id` cannot hold.
const DirectiveIDShortcutExcluded = "\t\n\r \"#&'.<=>`}"

// ColonRun is how many colons line starts with.
func ColonRun[Line string | []byte](line Line) int {
	count := 0
	for count < len(line) && line[count] == ':' {
		count++
	}
	return count
}

// ClosingColons is the length of a line of colons alone, the spaces around it aside, and 0 for any
// other line: it closes a typed block opened with that many or fewer.
func ClosingColons(line string) int {
	line = strings.Trim(line, " \t\n")
	if strings.Trim(line, ":") != "" {
		return 0
	}
	return len(line)
}

// ParseDirectiveOpen reads a typed block's opening line, `:::name{...}`, past its containers'
// markers: the block's name and its attributes, and false for a line that opens none. It fills
// spans, where the caller hands a map over, with the byte range of each named attribute's value in
// line: the raw text between the quotes of a `name="value"`, and the empty range after a name
// written alone, whose value is the empty string. The id's range is under BlockIDAttr, in either
// of its forms. A line it refuses may leave the ranges it read before the refusal.
func ParseDirectiveOpen(line string, spans map[string][2]int) (string, map[string]any, bool) {
	colons := ColonRun(line)
	if colons < 3 {
		return "", nil, false
	}
	rest := strings.TrimRight(line[colons:], " \t")
	nameEnd := 0
	for nameEnd < len(rest) && DirectiveNameByte(rest[nameEnd]) {
		nameEnd++
	}
	if nameEnd == 0 || nameEnd == len(rest) || rest[nameEnd] != '{' || !strings.HasSuffix(rest, "}") {
		return "", nil, false
	}
	name := rest[:nameEnd]
	attrs, err := ParseDirectiveAttributes(rest[nameEnd+1:len(rest)-1], spans, colons+nameEnd+1)
	if err != nil {
		return "", nil, false
	}
	return name, attrs, true
}

// ParseDirectiveAttributes reads the attributes between a typed block opener's braces, and records
// the byte range of each named attribute's value in spans, where the caller holds one: into value,
// moved by at, which is where value stands in the line the caller reads ranges of.
func ParseDirectiveAttributes(value string, spans map[string][2]int, at int) (map[string]any, error) {
	attrs := map[string]any{}
	var classes []string
	for offset := 0; offset < len(value); {
		for offset < len(value) && unicode.IsSpace(rune(value[offset])) {
			offset++
		}
		if offset == len(value) {
			break
		}
		switch value[offset] {
		case '#':
			start := offset + 1
			offset = start
			for offset < len(value) && strings.IndexByte(DirectiveIDShortcutExcluded, value[offset]) < 0 {
				offset++
			}
			if start == offset || attrs[BlockIDAttr] != nil {
				return nil, fmt.Errorf("invalid id attribute")
			}
			attrs[BlockIDAttr] = value[start:offset]
			recordAttributeSpan(spans, at, BlockIDAttr, start, offset)
		case '.':
			start := offset + 1
			offset = start
			for offset < len(value) && DirectiveNameByte(value[offset]) {
				offset++
			}
			if start == offset {
				return nil, fmt.Errorf("invalid class attribute")
			}
			if named, ok := attrs["class"].(string); ok && classes == nil {
				classes = append(classes, named)
			}
			classes = append(classes, value[start:offset])
			attrs["class"] = ""
		default:
			start := offset
			for offset < len(value) && DirectiveNameByte(value[offset]) {
				offset++
			}
			if start == offset {
				return nil, fmt.Errorf("expected key=\"value\"")
			}
			name := value[start:offset]
			if name == "id" {
				id, end, err := quotedDirectiveID(value, offset)
				if err != nil {
					return nil, err
				}
				if attrs[BlockIDAttr] != nil {
					return nil, fmt.Errorf("invalid id attribute")
				}
				recordAttributeSpan(spans, at, BlockIDAttr, offset+len(`="`), end-len(`"`))
				attrs[BlockIDAttr], offset = id, end
				break
			}
			if name == BlockIDAttr {
				return nil, fmt.Errorf("attribute %q is not an id; write #id or id=\"id\"", name)
			}
			if attrs[name] != nil {
				return nil, fmt.Errorf("repeated attribute %q", name)
			}
			if offset == len(value) || value[offset] == ' ' {
				attrs[name] = ""
				recordAttributeSpan(spans, at, name, offset, offset)
				continue
			}
			if value[offset] != '=' {
				return nil, fmt.Errorf("expected key=\"value\"")
			}
			offset++
			if offset == len(value) || value[offset] != '"' {
				return nil, fmt.Errorf("expected quoted value for %q", name)
			}
			offset++
			start = offset
			for offset < len(value) && value[offset] != '"' {
				offset++
			}
			if offset == len(value) {
				return nil, fmt.Errorf("unterminated value for %q", name)
			}
			attrs[name] = html.UnescapeString(value[start:offset])
			recordAttributeSpan(spans, at, name, start, offset)
			offset++
		}
		if offset < len(value) && !unicode.IsSpace(rune(value[offset])) {
			return nil, fmt.Errorf("attributes must be separated by whitespace")
		}
	}
	if classes != nil {
		attrs["class"] = strings.Join(classes, " ")
	}
	return attrs, nil
}

func recordAttributeSpan(spans map[string][2]int, at int, name string, start, end int) {
	if spans != nil {
		spans[name] = [2]int{at + start, at + end}
	}
}

func quotedDirectiveID(value string, offset int) (string, int, error) {
	if !strings.HasPrefix(value[offset:], `="`) {
		return "", 0, fmt.Errorf("expected id=\"value\"")
	}
	start := offset + len(`="`)
	length := strings.IndexByte(value[start:], '"')
	if length < 0 {
		return "", 0, fmt.Errorf("unterminated value for \"id\"")
	}
	id := html.UnescapeString(value[start : start+length])
	if id == "" {
		return "", 0, fmt.Errorf("invalid id attribute")
	}
	return id, start + length + 1, nil
}

// DirectiveNameByte reports whether char stands in a directive's or an attribute's name.
func DirectiveNameByte(char byte) bool {
	return char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || char >= '0' && char <= '9' || char == '_' || char == '-'
}
