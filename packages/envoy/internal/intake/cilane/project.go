package cilane

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/contracts"
)

// project decodes the retained roster once, then writes its borrowed scalar
// spans in wire order. The sizing writer reserves just the final payload: neither
// a growing encoding buffer nor a copy of a required array can double its size.
func project(kind, guid string, body []byte) (payload []byte, summary, owner, repo string, err error) {
	if !IsKind(kind) {
		return nil, "", "", "", fmt.Errorf("%w: the event %q is no kind of the CI lane", ErrUnprojectable, kind)
	}
	if strings.TrimSpace(guid) == "" {
		return nil, "", "", "", fmt.Errorf("%w: the delivery has no GUID", ErrUnprojectable)
	}
	roster := jobMembers
	switch kind {
	case WorkflowRun:
		roster = runMembers
	case CheckRun:
		roster = checkMembers
	}
	source, err := scanMembers(kind, body, roster)
	if err != nil {
		return nil, "", "", "", fmt.Errorf("%w: the body does not decode: %w", ErrUnprojectable, err)
	}
	var p streamFields
	p.text("action", source.action)
	p.object("repository", source.repository.state)
	repositoryID := p.id("repository.id", source.repository.members[0])
	fullName, owner, repo := p.fullName(source.repository.members[1])
	p.object(kind, source.selected.state)
	var objectID int64
	for i, m := range roster {
		name, raw := kind+"."+m.source, source.selected.members[i]
		switch m.format {
		case 'i':
			objectID = p.id(name, raw)
		case 'n':
			source.selected.members[i] = p.integer(name, raw)
		case 's':
			p.text(name, raw)
		case 'l':
			if raw != nil && !isNull(raw) {
				if raw[0] != '[' {
					p.refuse(name, "is no array")
				} else if source.badLabel >= 0 {
					p.refuse(fmt.Sprintf("%s[%d]", name, source.badLabel), "is neither a string nor null")
				}
			}
		case 'o':
			if source.app.state != 0 && source.app.state != 'n' {
				p.object(name, source.app.state)
				if p.err == nil {
					source.app.members[0] = p.integer(name+".id", source.app.members[0])
				}
			}
		}
	}
	if p.err != nil {
		return nil, "", "", "", fmt.Errorf("%w: %w", ErrUnprojectable, p.err)
	}
	write := func(w *projectionWriter) {
		w.literal(`{"schema_version":1,"kind":`)
		w.text(kind)
		if source.action != nil {
			w.literal(`,"action":`)
			w.raw(source.action)
		}
		w.literal(`,"repo":`)
		w.text(fullName)
		w.literal(`,"repository_id":`)
		w.integer(repositoryID)
		w.literal(`,"delivery_guid":`)
		w.text(guid)
		w.literal(`,"`)
		w.literal(kind)
		w.literal(`":{`)
		for i, m := range roster {
			raw := source.selected.members[i]
			if i != 0 && raw == nil {
				continue
			}
			if i != 0 {
				w.literal(",")
			}
			w.literal(`"`)
			w.literal(m.wire)
			w.literal(`":`)
			switch {
			case i == 0:
				w.integer(objectID)
			case m.format == 'o' && source.app.state == '{':
				w.literal("{")
				if id := source.app.members[0]; id != nil {
					w.literal(`"id":`)
					w.raw(id)
				}
				w.literal("}")
			case m.format == 'o':
				w.literal("null")
			default:
				w.raw(raw)
			}
		}
		w.literal("}}")
	}
	var size projectionWriter
	write(&size)
	output := projectionWriter{buf: make([]byte, 0, size.size)}
	write(&output)
	return output.buf, actionSummary(kind, source.action), owner, repo, nil
}

type streamFields struct{ err error }

func (p *streamFields) refuse(name, why string) {
	if p.err == nil {
		p.err = fmt.Errorf("%s %s", name, why)
	}
}
func isNull(raw []byte) bool { return string(raw) == "null" }
func (p *streamFields) object(name string, state byte) {
	if state == 0 || state == 'n' {
		p.refuse(name, "is absent or null")
	} else if state != '{' {
		p.refuse(name, "is no object")
	}
}
func (p *streamFields) id(name string, raw []byte) int64 {
	if raw == nil || isNull(raw) {
		p.refuse(name, "is absent or null")
		return 0
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		p.refuse(name, "is no integer an int64 holds: "+err.Error())
		return 0
	}
	if n <= 0 {
		p.refuse(name, "is not above zero")
		return 0
	}
	return n
}
func (p *streamFields) integer(name string, raw []byte) []byte {
	if raw == nil || isNull(raw) {
		return raw
	}
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		p.refuse(name, "is no integer an int64 holds: "+err.Error())
		return nil
	}
	return strconv.AppendInt(nil, n, 10)
}
func (p *streamFields) text(name string, raw []byte) {
	if raw != nil && !isNull(raw) && raw[0] != '"' {
		p.refuse(name, "is no string")
	}
}
func (p *streamFields) fullName(raw []byte) (fullName, owner, repo string) {
	if raw == nil || isNull(raw) {
		p.refuse("repository.full_name", "is absent or null")
		return
	}
	if json.Unmarshal(raw, &fullName) != nil {
		p.refuse("repository.full_name", "is no string")
		return "", "", ""
	}
	owner, repo, found := strings.Cut(fullName, "/")
	if !found || owner == "" || repo == "" || strings.Contains(repo, "/") {
		p.refuse("repository.full_name", fmt.Sprintf("%q is no owner/name", fullName))
		return "", "", ""
	}
	return
}

// projectionWriter has a counting mode (nil buf) and a writing mode. raw matches
// encoding/json's RawMessage compaction and HTML escaping, preserving source
// escapes and even invalid UTF-8. text instead quotes decoded Go strings, whose
// invalid UTF-8 encoding/json replaces. Neither path makes a string-sized copy.
type projectionWriter struct {
	buf  []byte
	size int
}

func (w *projectionWriter) literal(s string) {
	w.size += len(s)
	if w.buf != nil {
		w.buf = append(w.buf, s...)
	}
}
func (w *projectionWriter) bytes(b []byte) {
	w.size += len(b)
	if w.buf != nil {
		w.buf = append(w.buf, b...)
	}
}
func (w *projectionWriter) integer(n int64) {
	var buf [20]byte
	w.bytes(strconv.AppendInt(buf[:0], n, 10))
}
func (w *projectionWriter) raw(raw []byte) {
	inString, start := false, 0
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if inString {
			if c == '\\' {
				i++
				continue
			}
			if c == '"' {
				inString = false
				continue
			}
			if c == '<' || c == '>' || c == '&' {
				w.bytes(raw[start:i])
				w.escape(c)
				start = i + 1
			} else if c == 0xe2 && i+2 < len(raw) && raw[i+1] == 0x80 && (raw[i+2] == 0xa8 || raw[i+2] == 0xa9) {
				w.bytes(raw[start:i])
				if raw[i+2] == 0xa8 {
					w.literal(`\u2028`)
				} else {
					w.literal(`\u2029`)
				}
				i += 2
				start = i + 1
			}
		} else {
			switch c {
			case '"':
				inString = true
			case ' ', '\n', '\r', '\t':
				w.bytes(raw[start:i])
				start = i + 1
			}
		}
	}
	w.bytes(raw[start:])
}
func (w *projectionWriter) escape(c byte) {
	const hex = "0123456789abcdef"
	var b = [6]byte{'\\', 'u', '0', '0', hex[c>>4], hex[c&15]}
	w.bytes(b[:])
}
func (w *projectionWriter) text(s string) {
	w.literal(`"`)
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= 0x20 && c != '"' && c != '\\' && c != '<' && c != '>' && c != '&' {
				i++
				continue
			}
			w.literal(s[start:i])
			switch c {
			case '"':
				w.literal(`\"`)
			case '\\':
				w.literal(`\\`)
			case '\n':
				w.literal(`\n`)
			case '\r':
				w.literal(`\r`)
			case '\t':
				w.literal(`\t`)
			case '\b':
				w.literal(`\b`)
			case '\f':
				w.literal(`\f`)
			default:
				w.escape(c)
			}
			i++
			start = i
			continue
		}
		r, width := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && width == 1 || r == '\u2028' || r == '\u2029' {
			w.literal(s[start:i])
			switch r {
			case '\u2028':
				w.literal(`\u2028`)
			case '\u2029':
				w.literal(`\u2029`)
			default:
				w.literal("\ufffd")
			}
			i += width
			start = i
		} else {
			i += width
		}
	}
	w.literal(s[start:])
	w.literal(`"`)
}

// The summary starts with the nonempty kind. Only its first line and 161 runes
// can affect OneLineSummary, so a multi-MiB action need not be unescaped in full.
func actionSummary(kind string, raw []byte) string {
	if len(raw) < 3 || raw[0] != '"' {
		return kind
	}
	runes := []rune(kind + " ")
	for i := 1; i < len(raw)-1 && len(runes) < 161; {
		r, size := jsonRune(raw[i : len(raw)-1])
		i += size
		if r == '\n' {
			break
		}
		runes = append(runes, r)
	}
	return contracts.OneLineSummary(string(runes))
}
func jsonRune(raw []byte) (rune, int) {
	if raw[0] != '\\' {
		return utf8.DecodeRune(raw)
	}
	switch raw[1] {
	case 'b':
		return '\b', 2
	case 'f':
		return '\f', 2
	case 'n':
		return '\n', 2
	case 'r':
		return '\r', 2
	case 't':
		return '\t', 2
	case 'u':
		n, _ := strconv.ParseUint(string(raw[2:6]), 16, 16)
		r := rune(n)
		if utf16.IsSurrogate(r) {
			if len(raw) >= 12 && raw[6] == '\\' && raw[7] == 'u' {
				low, _ := strconv.ParseUint(string(raw[8:12]), 16, 16)
				if decoded := utf16.DecodeRune(r, rune(low)); decoded != utf8.RuneError {
					return decoded, 12
				}
			}
			return utf8.RuneError, 6
		}
		return r, 6
	default:
		return rune(raw[1]), 2
	}
}
