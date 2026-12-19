package logtest

import (
	"encoding/json"
	"encoding/json/jsontext"
	"strconv"
	"strings"
)

// Line is one log line of a server process's output.
type Line struct {
	// Level is the line's level as its form writes it: a JSON line's severity (DEBUG, INFO,
	// WARNING, ERROR), a text line's level (DEBUG, INFO, WARN, ERROR).
	Level string
	// Message is the line's message: a JSON line's message, a text line's msg.
	Message string
	// Attrs is every other member of the line. A JSON line's values are as encoding/json decodes
	// them with numbers kept as json.Number, so a whole number keeps its digits; a text line's
	// values are strings, unquoted.
	Attrs map[string]any
	// Raw is the line as written, without its newline.
	Raw string
}

// Field is the attribute name as text: a string as it is, a number as its digits, any other JSON
// value as its JSON text. It is false when the line has no such attribute.
func (l Line) Field(name string) (string, bool) {
	value, ok := l.Attrs[name]
	if !ok {
		return "", false
	}
	switch value := value.(type) {
	case string:
		return value, true
	case json.Number:
		return value.String(), true
	default:
		encoded, err := json.Marshal(value)
		if err != nil {
			return "", false
		}
		return string(encoded), true
	}
}

// ServerLines is each line of output that logging.NewCloudHandler wrote, in order: a JSON object
// that names each member once, with a string severity and a string message. It passes over every
// other line, and over a last line with no newline, which the process may still be writing. A line
// that names a member twice is passed over rather than read with one of the two values: under
// logging.NewCloudHandler an attribute named message, severity or time is such a second member.
func ServerLines(output string) []Line {
	return serverLines(output, false)
}

// ServerLinesEitherForm is ServerLines that also reads the lines slog's text handler writes
// (`time=… level=… msg="…" key=value`), the form a build of the server before the JSON form
// writes, for a reader that can read the lines of such a build.
func ServerLinesEitherForm(output string) []Line {
	return serverLines(output, true)
}

func serverLines(output string, text bool) []Line {
	end := strings.LastIndexByte(output, '\n')
	if end < 0 {
		return nil
	}
	var lines []Line
	for _, raw := range strings.Split(output[:end], "\n") {
		if line, ok := jsonLine(raw); ok {
			lines = append(lines, line)
		} else if line, ok := textLine(raw); text && ok {
			lines = append(lines, line)
		}
	}
	return lines
}

func jsonLine(raw string) (Line, bool) {
	if !strings.HasPrefix(raw, "{") || !jsontext.Value(raw).IsValid() {
		return Line{}, false
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var members map[string]any
	if err := decoder.Decode(&members); err != nil || decoder.More() {
		return Line{}, false
	}
	severity, isSeverity := members["severity"].(string)
	message, isMessage := members["message"].(string)
	if !isSeverity || !isMessage {
		return Line{}, false
	}
	delete(members, "severity")
	delete(members, "message")
	return Line{Level: severity, Message: message, Attrs: members, Raw: raw}, true
}

// textLine reads one line of slog.TextHandler: space-separated key=value pairs from time=, level=
// and msg= on, each value bare up to the next space or a double-quoted Go string literal, read
// whole and unquoted.
//
// It walks the line as the sequence of fields it is, rather than searching it for "key=", because
// a value is chosen by whoever logged it and can hold that text: a client whose application_name
// is "database=dispatch_test_ab backfill" would otherwise be read as the line's database field.
// A quoted value is keyed on a double quote, the one quote slog writes: a backquote is in slog's
// safe set, so a value that opens with one is written bare, and read as the raw string literal it
// opens it would run across whole fields to the next backquote. A value that opens with a double
// quote and is no literal, or a literal that runs into the next field, is no line slog writes, and
// the line is refused.
func textLine(raw string) (Line, bool) {
	attrs := map[string]any{}
	var keys []string
	for rest := raw; rest != ""; {
		key, after, found := strings.Cut(rest, "=")
		if !found || key == "" || strings.ContainsAny(key, " \"") {
			return Line{}, false
		}
		value := ""
		if strings.HasPrefix(after, `"`) {
			quoted, err := strconv.QuotedPrefix(after)
			if err != nil {
				return Line{}, false
			}
			value, _ = strconv.Unquote(quoted)
			after = after[len(quoted):]
			if after != "" && !strings.HasPrefix(after, " ") {
				return Line{}, false
			}
			rest = strings.TrimPrefix(after, " ")
		} else {
			value, rest, _ = strings.Cut(after, " ")
		}
		attrs[key] = value
		keys = append(keys, key)
	}
	if len(keys) < 3 || keys[0] != "time" || keys[1] != "level" || keys[2] != "msg" {
		return Line{}, false
	}
	level, message := attrs["level"].(string), attrs["msg"].(string)
	delete(attrs, "level")
	delete(attrs, "msg")
	return Line{Level: level, Message: message, Attrs: attrs, Raw: raw}, true
}
