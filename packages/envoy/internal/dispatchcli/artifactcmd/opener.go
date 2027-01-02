package artifactcmd

import (
	"html"
	"strings"
)

const typedBlockIDShortcutExcluded = "\t\n\r \"#&'.<=>`}"

type directiveAttribute struct {
	name   string
	text   string
	quoted *string
}

type typedOpener struct {
	colons     int
	typ        string
	attributes []directiveAttribute
	gaps       []string
	id         *string
}

func runOf(text string, index int, char byte) int {
	end := index
	for end < len(text) && text[end] == char {
		end++
	}
	return end - index
}

func directiveNameChar(text string, at int) bool {
	if at >= len(text) {
		return false
	}
	c := text[at]
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

func typedFenceBrace(text string, at int) int {
	nameStart := at + runOf(text, at, ':')
	if nameStart-at < 3 {
		return -1
	}
	brace := nameStart
	for directiveNameChar(text, brace) {
		brace++
	}
	if brace > nameStart && brace < len(text) && text[brace] == '{' {
		return brace
	}
	return -1
}

func attributeSpace(c byte) bool {
	return c == ' ' || c >= '\t' && c <= '\r'
}

func directiveAttributes(value string) ([]directiveAttribute, []string, bool) {
	var attributes []directiveAttribute
	var gaps []string
	named := map[string]bool{}
	hasID := false
	offset := 0
	for {
		gap := offset
		for offset < len(value) && attributeSpace(value[offset]) {
			offset++
		}
		gaps = append(gaps, value[gap:offset])
		if offset == len(value) {
			break
		}
		start := offset
		var name string
		var quoted *string
		switch value[start] {
		case '#':
			offset = start + 1
			for offset < len(value) && strings.IndexByte(typedBlockIDShortcutExcluded, value[offset]) < 0 {
				offset++
			}
			if offset == start+1 || hasID {
				return nil, nil, false
			}
			hasID = true
			name = "id"
		case '.':
			offset = start + 1
			for directiveNameChar(value, offset) {
				offset++
			}
			if offset == start+1 {
				return nil, nil, false
			}
			named["class"] = true
			name = "class"
		default:
			for directiveNameChar(value, offset) {
				offset++
			}
			name = value[start:offset]
			if name == "" {
				return nil, nil, false
			}
			if name == "id" {
				closing := quoteClose(value, offset)
				if closing == -1 || closing == offset+2 || hasID {
					return nil, nil, false
				}
				hasID = true
				q := value[offset+2 : closing]
				quoted = &q
				offset = closing + 1
			} else {
				if name == "blockId" || named[name] {
					return nil, nil, false
				}
				named[name] = true
				if offset < len(value) && value[offset] != ' ' {
					closing := quoteClose(value, offset)
					if closing == -1 {
						return nil, nil, false
					}
					q := value[offset+2 : closing]
					quoted = &q
					offset = closing + 1
				}
			}
		}
		if offset < len(value) && !attributeSpace(value[offset]) {
			return nil, nil, false
		}
		attributes = append(attributes, directiveAttribute{name: name, text: value[start:offset], quoted: quoted})
	}
	return attributes, gaps, true
}

func quoteClose(value string, offset int) int {
	if !strings.HasPrefix(value[offset:], `="`) {
		return -1
	}
	at := strings.IndexByte(value[offset+2:], '"')
	if at < 0 {
		return -1
	}
	return offset + 2 + at
}

func typedBlockOpening(line string) *typedOpener {
	brace := typedFenceBrace(line, 0)
	if brace == -1 || !strings.HasSuffix(line, "}") || brace+1 > len(line)-1 {
		return nil
	}
	attributes, gaps, ok := directiveAttributes(line[brace+1 : len(line)-1])
	if !ok {
		return nil
	}
	colons := runOf(line, 0, ':')
	return &typedOpener{colons: colons, typ: line[colons:brace], attributes: attributes, gaps: gaps}
}

func typedOpenerAt(text string, at int) *typedOpener {
	end := len(text)
	for end > at && (text[end-1] == ' ' || text[end-1] == '\t') {
		end--
	}
	opening := typedBlockOpening(text[at:end])
	if opening == nil {
		return nil
	}
	for _, attribute := range opening.attributes {
		if attribute.name != "id" {
			continue
		}
		var id string
		if attribute.quoted == nil {
			id = attribute.text[1:]
		} else {
			id = decodeDirectiveAttribute(*attribute.quoted)
		}
		opening.id = &id
		break
	}
	return opening
}

func sameAttributeValue(given, stored directiveAttribute) bool {
	return given.text == stored.text || given.quoted != nil && stored.quoted != nil &&
		decodeDirectiveAttribute(*given.quoted) == decodeDirectiveAttribute(*stored.quoted)
}

var c1Replacements = [32]rune{
	8364, 0, 8218, 402, 8222, 8230, 8224, 8225, 710, 8240, 352, 8249, 338, 0,
	381, 0, 0, 8216, 8217, 8220, 8221, 8226, 8211, 8212, 732, 8482, 353, 8250,
	339, 0, 382, 376,
}

func replaceCodePoint(code int32) rune {
	if code == 0 || code >= 0xd800 && code <= 0xdfff || code > 0x10ffff {
		return 0xfffd
	}
	if code >= 128 && code <= 159 && c1Replacements[code-128] != 0 {
		return c1Replacements[code-128]
	}
	return rune(code)
}

func asciiAlnum(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
}

func charAt(s string, at int) byte {
	if at < 0 || at >= len(s) {
		return 0
	}
	return s[at]
}

func decodeDirectiveAttribute(raw string) string {
	amp := strings.IndexByte(raw, '&')
	if amp == -1 {
		return raw
	}
	var decoded strings.Builder
	at := 0
	for amp != -1 {
		decoded.WriteString(raw[at:amp])
		i := 1
		if charAt(raw, amp+1) == '#' {
			hex := charAt(raw, amp+2) == 'x' || charAt(raw, amp+2) == 'X'
			var x int32
			i = 2
			if hex {
				i = 3
			}
			for len(raw)-amp > 3 && amp+i < len(raw) {
				c := raw[amp+i]
				i++
				digit := int32(-1)
				switch {
				case c >= '0' && c <= '9':
					digit = int32(c - '0')
				case hex && c >= 'a' && c <= 'f':
					digit = int32(c-'a') + 10
				case hex && c >= 'A' && c <= 'F':
					digit = int32(c-'A') + 10
				}
				if digit >= 0 {
					base := int32(10)
					if hex {
						base = 16
					}
					x = x*base + digit
					continue
				}
				if c != ';' {
					i--
				}
				break
			}
			if len(raw)-amp <= 3 || i <= 3 {
				decoded.WriteByte('&')
				i = 1
			} else if x < 0 {
				decoded.WriteRune(0xfffd)
			} else {
				decoded.WriteRune(replaceCodePoint(x))
			}
		} else {
			for asciiAlnum(charAt(raw, amp+i)) {
				i++
			}
			if charAt(raw, amp+i) == ';' {
				i++
			}
			reference := raw[amp : amp+i]
			if reference == "&nLt;" || reference == "&nGt;" {
				decoded.WriteString(reference)
			} else {
				decoded.WriteString(html.UnescapeString(reference))
			}
		}
		at = amp + i
		next := strings.IndexByte(raw[at:], '&')
		if next == -1 {
			amp = -1
		} else {
			amp = at + next
		}
	}
	decoded.WriteString(raw[at:])
	return decoded.String()
}
