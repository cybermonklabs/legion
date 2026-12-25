package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

type loggingEntry struct {
	InsertID         string           `json:"insertId,omitempty"`
	LogName          string           `json:"logName,omitempty"`
	Resource         *loggingResource `json:"resource,omitempty"`
	Severity         string           `json:"severity,omitempty"`
	TextPayload      string           `json:"textPayload,omitempty"`
	JSONPayload      json.RawMessage  `json:"jsonPayload,omitempty"`
	Timestamp        time.Time        `json:"timestamp"`
	ReceiveTimestamp string           `json:"receiveTimestamp,omitempty"`
}

func (e loggingEntry) line() string {
	if len(e.JSONPayload) > 0 {
		return string(e.JSONPayload)
	}
	return e.TextPayload
}

type loggingResource struct {
	Type   string            `json:"type"`
	Labels map[string]string `json:"labels,omitempty"`
}

type lineField struct {
	Key   string
	Value string
	Kind  lineKind
}

type lineKind int

const (
	lineText lineKind = iota
	lineJSONString
	lineJSONValue
)

func parseLineFields(text string) ([]lineField, error) {
	if trimmed := strings.TrimSpace(text); strings.HasPrefix(trimmed, "{") {
		return parseJSONLineFields(trimmed)
	}
	return parseTextLineFields(text)
}

func parseTextLineFields(text string) ([]lineField, error) {
	fields := make([]lineField, 0, 24)
	for i := 0; i < len(text); {
		if text[i] == ' ' {
			i++
			continue
		}
		eq := strings.IndexByte(text[i:], '=')
		if eq <= 0 {
			return nil, fmt.Errorf("the text at byte %d is no key=value: %q", i, clipText(text[i:]))
		}
		key := text[i : i+eq]
		if strings.ContainsAny(key, " \"") {
			return nil, fmt.Errorf("the text at byte %d is no key=value: %q", i, clipText(text[i:]))
		}
		i += eq + 1
		var value string
		if i < len(text) && text[i] == '"' {
			quoted, err := strconv.QuotedPrefix(text[i:])
			if err != nil {
				return nil, fmt.Errorf("the value of %s is no closed quoted string: %w", key, err)
			}
			value, err = strconv.Unquote(quoted)
			if err != nil {
				return nil, fmt.Errorf("the value of %s does not unquote: %w", key, err)
			}
			i += len(quoted)
		} else {
			end := strings.IndexByte(text[i:], ' ')
			if end < 0 {
				end = len(text) - i
			}
			value = text[i : i+end]
			i += end
		}
		fields = append(fields, lineField{Key: key, Value: value})
	}
	return fields, nil
}

func parseJSONLineFields(text string) ([]lineField, error) {
	dec := json.NewDecoder(strings.NewReader(text))
	if open, err := dec.Token(); err != nil || open != json.Delim('{') {
		return nil, fmt.Errorf("the line is no JSON object: %q", clipText(text))
	}
	fields := make([]lineField, 0, 24)
	for dec.More() {
		name, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("the line is no whole JSON object: %w", err)
		}
		key, _ := name.(string)
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, fmt.Errorf("the member %s is no whole JSON value: %w", key, err)
		}
		field := lineField{Key: key, Kind: lineJSONValue}
		if raw[0] == '"' {
			field.Kind = lineJSONString
			if err := json.Unmarshal(raw, &field.Value); err != nil {
				return nil, fmt.Errorf("the member %s: %w", key, err)
			}
		} else {
			var compact bytes.Buffer
			if err := json.Compact(&compact, raw); err != nil {
				return nil, fmt.Errorf("the member %s: %w", key, err)
			}
			field.Value = compact.String()
		}
		fields = append(fields, field)
	}
	if _, err := dec.Token(); err != nil {
		return nil, fmt.Errorf("the line is no whole JSON object: %w", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("the line holds more than one JSON object: %q", clipText(text))
	}
	return fields, nil
}

func renderLineFields(fields []lineField) string {
	if len(fields) > 0 && fields[0].Kind != lineText {
		return renderJSONLineFields(fields)
	}
	var b strings.Builder
	for i, field := range fields {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(field.Key)
		b.WriteByte('=')
		if lineValueNeedsQuoting(field.Value) {
			b.WriteString(strconv.Quote(field.Value))
		} else {
			b.WriteString(field.Value)
		}
	}
	return b.String()
}

func renderJSONLineFields(fields []lineField) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	str := func(s string) {
		_ = enc.Encode(s)
		b.Truncate(b.Len() - 1)
	}
	b.WriteByte('{')
	for i, field := range fields {
		if i > 0 {
			b.WriteByte(',')
		}
		str(field.Key)
		b.WriteByte(':')
		if field.Kind == lineJSONString {
			str(field.Value)
		} else {
			b.WriteString(field.Value)
		}
	}
	b.WriteByte('}')
	return b.String()
}

func lineValueNeedsQuoting(s string) bool {
	if s == "" {
		return true
	}
	for _, r := range s {
		switch {
		case r == utf8.RuneError, r == ' ', r == '=', r == '"', r < 0x20, r == 0x7f:
			return true
		case r >= utf8.RuneSelf && (unicode.IsSpace(r) || !unicode.IsPrint(r)):
			return true
		}
	}
	return false
}

type requestLine struct {
	At          time.Time
	Method      string
	Route       string
	Path        string
	CallerKind  string
	Caller      string
	Host        string
	Address     string
	Peer        string
	UserAgent   string
	Status      int
	ElapsedMS   int64
	Bytes       int64
	Credential  string
	SearchKey   string
	SearchShape string
}

var errNotARequestLine = errors.New("the entry is no request line")

func namesRequestMessage(fields []lineField) bool {
	for _, field := range fields {
		if (field.Key == "msg" || field.Key == "message") && field.Value == accesslog.Message {
			return true
		}
	}
	return false
}

func parseRequestLine(at time.Time, text string) (requestLine, bool) {
	fields, err := parseLineFields(text)
	if err != nil {
		return requestLine{}, false
	}
	line, err := requestLineOf(at, fields)
	return line, err == nil
}

func requestLineOf(at time.Time, fields []lineField) (requestLine, error) {
	line := requestLine{At: at}
	var msg string
	for _, field := range fields {
		var err error
		switch field.Key {
		case "time":
			if line.At.IsZero() {
				line.At, err = time.Parse(time.RFC3339Nano, field.Value)
			}
		case "msg", "message":
			msg = field.Value
		case "method":
			line.Method = field.Value
		case "route":
			line.Route = field.Value
		case "path":
			line.Path = field.Value
		case "caller_kind":
			line.CallerKind = field.Value
		case "caller":
			line.Caller = field.Value
		case "host":
			line.Host = field.Value
		case "address":
			line.Address = field.Value
		case "peer":
			line.Peer = field.Value
		case "user_agent":
			line.UserAgent = field.Value
		case "status":
			line.Status, err = strconv.Atoi(field.Value)
		case "elapsed_ms":
			line.ElapsedMS, err = strconv.ParseInt(field.Value, 10, 64)
		case "bytes":
			line.Bytes, err = strconv.ParseInt(field.Value, 10, 64)
		case "credential":
			line.Credential = field.Value
		case "search_key":
			line.SearchKey = field.Value
		case "search_shape":
			line.SearchShape = field.Value
		}
		if err != nil {
			return requestLine{}, fmt.Errorf("the line's %s %q: %w", field.Key, field.Value, err)
		}
	}
	switch {
	case msg != accesslog.Message:
		return requestLine{}, errNotARequestLine
	case line.Method == "" || line.Route == "":
		return requestLine{}, errors.New("the request line names no method or no route")
	case line.Status == 0:
		return requestLine{}, errors.New("the request line names no status")
	case line.At.IsZero():
		return requestLine{}, errors.New("the request line has no time")
	}
	return line, nil
}

type userAgent struct {
	Product string
	Version string
	Browser bool
}

const userAgentNone = "(none)"

var browserProducts = []struct{ token, product string }{
	{"Edg/", "Edge"},
	{"Firefox/", "Firefox"},
	{"Chrome/", "Chrome"},
	{"Version/", "Safari"},
}

func parseUserAgent(ua string) userAgent {
	if ua == "" {
		return userAgent{Product: userAgentNone}
	}
	if strings.HasPrefix(ua, "Mozilla/") {
		for _, browser := range browserProducts {
			if _, rest, ok := strings.Cut(ua, " "+browser.token); ok {
				version, _, _ := strings.Cut(rest, " ")
				major, _, _ := strings.Cut(version, ".")
				return userAgent{Product: browser.product, Version: major, Browser: true}
			}
		}
		return userAgent{Product: "browser", Browser: true}
	}
	first, rest, _ := strings.Cut(ua, " ")
	product, version, _ := strings.Cut(first, "/")
	if strings.HasPrefix(rest, "(@") {
		if comment, _, ok := strings.Cut(rest, ")"); ok {
			product += " " + comment + ")"
		}
	}
	return userAgent{Product: product, Version: version}
}

func pathHoles(route, path string) []lineField {
	if !strings.Contains(route, "{") {
		return nil
	}
	pattern := strings.Split(strings.TrimPrefix(route, "/"), "/")
	segments := strings.Split(strings.TrimPrefix(path, "/"), "/")
	var holes []lineField
	for i, part := range pattern {
		if i >= len(segments) {
			return nil
		}
		if !strings.HasPrefix(part, "{") || !strings.HasSuffix(part, "}") {
			if part != segments[i] {
				return nil
			}
			continue
		}
		name := part[1 : len(part)-1]
		if rest, ok := strings.CutSuffix(name, "..."); ok {
			return append(holes, lineField{Key: rest, Value: strings.Join(segments[i:], "/")})
		}
		holes = append(holes, lineField{Key: name, Value: segments[i]})
	}
	if len(segments) != len(pattern) {
		return nil
	}
	return holes
}

var (
	issueKeyShape   = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)
	projectKeyShape = regexp.MustCompile(`^[A-Z][A-Z0-9]*$`)
	uuidShape       = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	numberShape     = regexp.MustCompile(`^[0-9]+$`)
)

func keyOrUUID(value string) bool {
	return issueKeyShape.MatchString(value) || projectKeyShape.MatchString(value) ||
		uuidShape.MatchString(value) || numberShape.MatchString(value)
}

func clipText(text string) string {
	if len(text) > 80 {
		return strings.ToValidUTF8(text[:80], "") + "…"
	}
	return text
}
