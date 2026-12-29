package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logging"
)

// jsonForm is a text request line as a server that logs it in JSON writes it: the same fields in the
// same order, through the handler such a server logs with.
func jsonForm(t *testing.T, line string) string {
	t.Helper()
	fields, err := parseLineFields(line)
	if err != nil {
		t.Fatal(err)
	}
	var at time.Time
	var msg string
	var attrs []slog.Attr
	for _, f := range fields {
		switch f.Key {
		case "time":
			if at, err = time.Parse(time.RFC3339Nano, f.Value); err != nil {
				t.Fatal(err)
			}
		case "level":
		case "msg":
			msg = f.Value
		default:
			if n, err := strconv.ParseInt(f.Value, 10, 64); err == nil {
				attrs = append(attrs, slog.Int64(f.Key, n))
			} else {
				attrs = append(attrs, slog.String(f.Key, f.Value))
			}
		}
	}
	record := slog.NewRecord(at, slog.LevelInfo, msg, 0)
	record.AddAttrs(attrs...)
	var b bytes.Buffer
	if err := logging.NewCloudHandler(&b).Handle(context.Background(), record); err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(b.String())
}

func jsonForms(t *testing.T, lines []string) []string {
	t.Helper()
	out := make([]string, len(lines))
	for i, line := range lines {
		out[i] = jsonForm(t, line)
	}
	return out
}

// cloudEntryOf is the entry Cloud Logging holds of a container's line logged at a time: a JSON
// object's members are its jsonPayload, but for the severity, which becomes the entry's own, and any
// other line is its textPayload.
func cloudEntryOf(t *testing.T, line string, at time.Time) loggingEntry {
	t.Helper()
	if !strings.HasPrefix(line, "{") {
		return loggingEntry{TextPayload: line, Timestamp: at}
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &members); err != nil {
		t.Fatal(err)
	}
	delete(members, "severity")
	payload, err := json.Marshal(members)
	if err != nil {
		t.Fatal(err)
	}
	return loggingEntry{JSONPayload: payload, Timestamp: at}
}

// loggingFilterHolds reads a Cloud Logging filter as the service does: terms side by side or joined
// by AND must all hold, OR binds tighter than either, `:` is a substring, `=` a whole value, and a
// term on a payload an entry does not have does not hold. A resource term holds, since a test's
// entries are all of the container the filter names.
func loggingFilterHolds(filter string, e loggingEntry) (bool, error) {
	var payload map[string]any
	if len(e.JSONPayload) > 0 {
		if err := json.Unmarshal(e.JSONPayload, &payload); err != nil {
			return false, err
		}
	}
	rest := filter
	var all func(depth int) (bool, error)
	term := func(depth int) (bool, error) {
		rest = strings.TrimLeft(rest, " ")
		if after, ok := strings.CutPrefix(rest, "("); ok {
			rest = after
			holds, err := all(depth + 1)
			if err == nil && !strings.HasPrefix(rest, ")") {
				err = fmt.Errorf("an open group at %q", rest)
			}
			rest = strings.TrimPrefix(rest, ")")
			return holds, err
		}
		i := strings.IndexAny(rest, ":=<>")
		if i <= 0 {
			return false, fmt.Errorf("no term at %q", rest)
		}
		field, op := rest[:i], rest[i:i+1]
		rest = rest[i+1:]
		if after, ok := strings.CutPrefix(rest, "="); ok && op != "=" && op != ":" {
			op, rest = op+"=", after
		}
		quoted, err := strconv.QuotedPrefix(rest)
		if err != nil {
			return false, fmt.Errorf("the value of %s at %q: %w", field, rest, err)
		}
		rest = rest[len(quoted):]
		value, err := strconv.Unquote(quoted)
		if err != nil {
			return false, err
		}
		switch {
		case strings.HasPrefix(field, "resource."), strings.HasPrefix(field, "labels."):
			return true, nil
		case field == "timestamp":
			at, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				return false, err
			}
			return map[string]bool{">=": !e.Timestamp.Before(at), "<": e.Timestamp.Before(at)}[op], nil
		}
		held, has := e.TextPayload, e.TextPayload != ""
		if member, ok := strings.CutPrefix(field, "jsonPayload."); ok {
			held, has = payload[member].(string)
		} else if field != "textPayload" {
			return false, fmt.Errorf("the filter reads %s, which a test entry does not hold", field)
		}
		return has && (op == "=" && held == value || op == ":" && strings.Contains(held, value)), nil
	}
	all = func(depth int) (bool, error) {
		holds := true
		for {
			one, err := term(depth)
			if err != nil {
				return false, err
			}
			for {
				after, ok := strings.CutPrefix(rest, " OR ")
				if !ok {
					break
				}
				rest = after
				next, err := term(depth)
				if err != nil {
					return false, err
				}
				one = one || next
			}
			holds = holds && one
			rest = strings.TrimPrefix(strings.TrimLeft(rest, " "), "AND ")
			if rest == "" || depth > 0 && strings.HasPrefix(rest, ")") {
				return holds, nil
			}
		}
	}
	return all(0)
}
