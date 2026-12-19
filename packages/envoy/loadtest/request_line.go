package main

import (
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"fmt"
	"strconv"
	"strings"
)

// requestLineMessage is the message of Dispatch's request line (internal/dispatch/accesslog), the
// one line each served request writes, whole, so that a message that starts with the same words
// (the previous-shared-token warning, "dispatch: request closed by its client") is no request line.
const requestLineMessage = "dispatch: request"

// serverLine is one line of Dispatch's log as readServerLine reads it: its message, and each other
// field by its key, as text.
type serverLine struct {
	message string
	fields  map[string]string
}

// readServerLine reads line, one line of Dispatch's log, in either form the server writes: one JSON
// object, as cmd/dispatch installs logging.NewCloudHandler (a Cloud Logging entry's jsonPayload
// among them), whose message is its member message and whose other members are its fields, a
// string as its text and any other value as its JSON text; or slog's text form, which a build
// before it writes (a Cloud Logging entry's textPayload among them), key=value fields, a value bare
// up to the next space or a quoted Go string literal read unquoted, whose message is its field msg.
//
// It answers an error for a JSON line that is no one object naming each member once, and for a
// text field that is no key=value, or whose quoted value has no end or runs into the next field,
// with the message and fields the line held before that field.
func readServerLine(line string) (serverLine, error) {
	read := serverLine{fields: map[string]string{}}
	if strings.HasPrefix(line, "{") {
		var members map[string]jsontext.Value
		if err := jsonv2.Unmarshal([]byte(line), &members); err != nil {
			return read, fmt.Errorf("not one JSON object that names each member once: %w", err)
		}
		for key, value := range members {
			text := string(value)
			if value.Kind() == '"' {
				if err := jsonv2.Unmarshal(value, &text); err != nil {
					return read, fmt.Errorf("field %s: %w", key, err)
				}
			}
			if key == "message" {
				read.message = text
			} else {
				read.fields[key] = text
			}
		}
		return read, nil
	}
	for rest := strings.TrimSpace(line); rest != ""; {
		eq := strings.IndexByte(rest, '=')
		if sp := strings.IndexByte(rest, ' '); eq <= 0 || (sp >= 0 && sp < eq) {
			return read, fmt.Errorf("%q is no key=value field", clipField(rest))
		}
		key, value := rest[:eq], rest[eq+1:]
		var raw, text string
		if strings.HasPrefix(value, `"`) {
			quoted, err := strconv.QuotedPrefix(value)
			if err != nil {
				return read, fmt.Errorf("field %s has an unterminated quoted value", key)
			}
			if text, err = strconv.Unquote(quoted); err != nil {
				return read, fmt.Errorf("field %s: %w", key, err)
			}
			raw = quoted
		} else {
			raw, _, _ = strings.Cut(value, " ")
			text = raw
		}
		rest = value[len(raw):]
		if rest != "" && rest[0] != ' ' {
			return read, fmt.Errorf("field %s runs into the next one", key)
		}
		if key == "msg" {
			read.message = text
		} else {
			read.fields[key] = text
		}
		rest = strings.TrimLeft(rest, " ")
	}
	return read, nil
}

func clipField(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}
