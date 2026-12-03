package main

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// accessRequestMessage is the msg of the one line Dispatch writes per served request
// (internal/dispatch/accesslog.Message). Production's request log and the stack's dispatch.log
// carry the same line.
const accessRequestMessage = "dispatch: request"

// accessField is one key=value pair of an access line, its value unquoted.
type accessField struct {
	key, value string
}

// accessLine is one line of Dispatch's access log as slog's text handler writes it: logfmt pairs
// in the order they were written (time, level, msg, then accesslog's fixed run method, route,
// path, caller_kind, caller, host, address, peer, user_agent, status, elapsed_ms, bytes, db_ms,
// db_calls, db_wait_ms, roster_wait_ms, and the fields a line may leave out: read_shape at the head,
// credential, search_key, search_shape, search_fallback, web_build, aborted). It is the one parser
// of that line in this package, for production's lines and the stack's alike, and it writes the
// line back as slog wrote it (String), so a line redacted field by field keeps its form.
type accessLine struct {
	fields []accessField
}

// parseAccessLine reads one line. A value is either bare, running to the next space, or quoted as
// slog quotes one (strconv.Quote: a value that is empty or holds a space, a quote, an = or a
// character that is not printable). It refuses a pair with no =, an unterminated quote, a quoted
// value that does not unquote and a key written twice, each naming where in the line.
func parseAccessLine(text string) (accessLine, error) {
	text = strings.TrimRight(text, " \t\r\n")
	var line accessLine
	seen := map[string]bool{}
	for i := 0; i < len(text); {
		if text[i] == ' ' {
			i++
			continue
		}
		eq := strings.IndexByte(text[i:], '=')
		space := strings.IndexByte(text[i:], ' ')
		if eq <= 0 || (space >= 0 && space < eq) {
			return accessLine{}, fmt.Errorf("byte %d: a pair with no key=value", i)
		}
		key := text[i : i+eq]
		i += eq + 1
		var value string
		if i < len(text) && text[i] == '"' {
			end := quotedEnd(text, i)
			if end < 0 {
				return accessLine{}, fmt.Errorf("field %s: an unterminated quoted value", key)
			}
			unquoted, err := strconv.Unquote(text[i:end])
			if err != nil {
				return accessLine{}, fmt.Errorf("field %s: %w", key, err)
			}
			value, i = unquoted, end
		} else {
			end := strings.IndexByte(text[i:], ' ')
			if end < 0 {
				end = len(text) - i
			}
			value, i = text[i:i+end], i+end
		}
		if seen[key] {
			return accessLine{}, fmt.Errorf("field %s is written twice", key)
		}
		seen[key] = true
		line.fields = append(line.fields, accessField{key: key, value: value})
	}
	if len(line.fields) == 0 {
		return accessLine{}, errors.New("an empty line")
	}
	return line, nil
}

// quotedEnd is the index just past the closing quote of the quoted value that starts at start, or
// -1 when it is not closed.
func quotedEnd(text string, start int) int {
	for i := start + 1; i < len(text); i++ {
		switch text[i] {
		case '\\':
			i++
		case '"':
			return i + 1
		}
	}
	return -1
}

// get is the value of key, "" when the line has none.
func (l accessLine) get(key string) string {
	for _, f := range l.fields {
		if f.key == key {
			return f.value
		}
	}
	return ""
}

// has reports whether the line carries key.
func (l accessLine) has(key string) bool {
	for _, f := range l.fields {
		if f.key == key {
			return true
		}
	}
	return false
}

// set replaces the value of key, which the line must carry.
func (l *accessLine) set(key, value string) {
	for i := range l.fields {
		if l.fields[i].key == key {
			l.fields[i].value = value
			return
		}
	}
	panic("accessLine.set: the line carries no " + key)
}

// clone is a copy that shares nothing with l.
func (l accessLine) clone() accessLine {
	return accessLine{fields: append([]accessField(nil), l.fields...)}
}

// isRequest reports whether the line is a request's line, not another line of the same log.
func (l accessLine) isRequest() bool { return l.get("msg") == accessRequestMessage }

// intField is the value of an integer field.
func (l accessLine) intField(key string) (int, error) {
	v, err := strconv.Atoi(l.get(key))
	if err != nil {
		return 0, fmt.Errorf("field %s: %w", key, err)
	}
	return v, nil
}

// String writes the line as slog's text handler writes it.
func (l accessLine) String() string {
	var b strings.Builder
	for i, f := range l.fields {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(f.key)
		b.WriteByte('=')
		if needsQuoting(f.value) {
			b.WriteString(strconv.Quote(f.value))
		} else {
			b.WriteString(f.value)
		}
	}
	return b.String()
}

// needsQuoting is slog's rule for a text value (log/slog's needsQuoting): a value that is empty, or
// holds a space, an =, a quote, a control character, or a rune that is invalid, a space or not
// printable, is written quoted.
func needsQuoting(s string) bool {
	if s == "" {
		return true
	}
	for i := 0; i < len(s); {
		b := s[i]
		if b < utf8.RuneSelf {
			if b == ' ' || b == '=' || b == '"' || b < 0x20 {
				return true
			}
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError || unicode.IsSpace(r) || !unicode.IsPrint(r) {
			return true
		}
		i += size
	}
	return false
}

// routeValues aligns a route pattern's segments with a path's: for each wildcard segment of the
// pattern ({key}, {slug}, ...) the path's segment at that place, still escaped as the line holds
// it. ok is false when the two have different numbers of segments, which a logged path of its own
// route never has: the line holds the path escaped (accesslog's r.URL.EscapedPath), so a segment
// that held a / holds %2F.
func routeValues(route, path string) (values map[string]string, ok bool) {
	rs := strings.Split(strings.Trim(route, "/"), "/")
	ps := strings.Split(strings.Trim(path, "/"), "/")
	if len(rs) != len(ps) {
		return nil, false
	}
	values = map[string]string{}
	for i, r := range rs {
		if strings.HasPrefix(r, "{") && strings.HasSuffix(r, "}") {
			values[r[1:len(r)-1]] = ps[i]
		} else if r != ps[i] {
			return nil, false
		}
	}
	return values, true
}
