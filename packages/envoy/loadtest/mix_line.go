package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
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
}

func parseLineFields(text string) ([]lineField, error) {
	if isJSONLine(text) {
		return jsonLineFields(text)
	}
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

func jsonLineMembers(line string) (map[string]string, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &members); err != nil {
		return nil, fmt.Errorf("the line is no JSON object: %w", err)
	}
	fields := make(map[string]string, len(members)+1)
	for key, raw := range members {
		if strings.IndexByte("{[n", raw[0]) >= 0 {
			continue
		}
		var text string
		if json.Unmarshal(raw, &text) != nil {
			text = string(raw)
		}
		fields[key] = text
	}
	if message, ok := fields["message"]; ok {
		fields["msg"] = message
	}
	return fields, nil
}

func jsonLineFields(text string) ([]lineField, error) {
	members, err := jsonLineMembers(text)
	if err != nil {
		return nil, err
	}
	delete(members, "message")
	if severity, ok := members["severity"]; ok {
		members["level"] = severity
		delete(members, "severity")
	}
	fields := make([]lineField, 0, len(members))
	for _, key := range slices.Sorted(maps.Keys(members)) {
		fields = append(fields, lineField{Key: key, Value: members[key]})
	}
	return fields, nil
}

func renderLineFields(fields []lineField) string {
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
	At                   time.Time
	Method               string
	Route                string
	Path                 string
	CallerKind           string
	Caller               string
	Host                 string
	Address              string
	Peer                 string
	UserAgent            string
	Status               int
	ElapsedMS            int64
	Bytes                int64
	HasBytes             bool
	DBMs                 int64
	HasDBMs              bool
	DBCalls              int64
	HasDBCalls           bool
	Aborted              bool
	Credential           string
	SearchKey            string
	SearchShape          string
	SearchFallback       string
	SearchDegraded       string
	SearchMeaningPartial string
	SearchDegradedMarked bool
	ReadShape            string
}

const (
	searchDegradedField          = "search_degraded"
	searchShapeField             = "search_shape"
	searchFallbackField          = "search_fallback"
	searchMeaningPartialField    = "search_meaning_partial"
	searchDegradedMeaningPartial = "meaning_partial"
)

var searchColdGraphCauses = []string{"graph_missing", "graph_cold"}

func searchColdGraph(reason, cause string) bool {
	return reason == searchDegradedMeaningPartial && slices.Contains(searchColdGraphCauses, cause)
}

func (l requestLine) coldGraph() bool {
	return searchColdGraph(l.SearchDegraded, l.SearchMeaningPartial)
}

const (
	searchClassBusy                = "busy"
	searchClassEmbedderUnavailable = "embedder_unavailable"
	searchClassMeaningTimeout      = "meaning_timeout"
	searchClassOther               = "other"
)

var searchClasses = []string{searchClassBusy, searchClassEmbedderUnavailable, searchClassMeaningTimeout, searchClassOther}

var searchClassTable = []searchClassRow{
	{degraded: "embedder_unavailable", shape: "keyword-busy", class: searchClassBusy},
	{degraded: "embedder_unavailable", class: searchClassEmbedderUnavailable},
	{degraded: "meaning_timeout", class: searchClassMeaningTimeout},
	{shape: "keyword-busy", class: searchClassBusy},
	{shape: "keyword-degraded", class: searchClassEmbedderUnavailable},
	{shape: "meaning-*", fallback: "keyword", class: searchClassMeaningTimeout},
}

type searchClassRow struct{ degraded, shape, fallback, class string }

func (r searchClassRow) matches(l requestLine) bool {
	if r.degraded != l.SearchDegraded || (r.fallback != "" && r.fallback != l.SearchFallback) {
		return false
	}
	if prefix, ok := strings.CutSuffix(r.shape, "*"); ok {
		return strings.HasPrefix(l.SearchShape, prefix)
	}
	return r.shape == "" || r.shape == l.SearchShape
}

func (l requestLine) degradedClass() string {
	if l.Status/100 != 2 || (l.SearchDegradedMarked && l.SearchDegraded == "") {
		return ""
	}
	for _, row := range searchClassTable {
		if row.matches(l) {
			return row.class
		}
	}
	if l.SearchDegradedMarked {
		return searchClassOther
	}
	return ""
}

func searchClassMarks(class string) string {
	var marks []string
	for _, row := range searchClassTable {
		if row.class != class {
			continue
		}
		parts := []string{"no " + searchDegradedField}
		if row.degraded != "" {
			parts = []string{searchDegradedField + "=" + row.degraded}
		}
		if row.shape != "" {
			parts = append(parts, searchShapeField+"="+row.shape)
		}
		if row.fallback != "" {
			parts = append(parts, searchFallbackField+"="+row.fallback)
		}
		marks = append(marks, strings.Join(parts, " with "))
	}
	if len(marks) == 0 {
		return "any other " + searchDegradedField
	}
	return strings.Join(marks, " or ")
}

var errNotARequestLine = errors.New("the entry is no request line")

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
		case "msg":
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
			line.HasBytes = err == nil
		case "db_ms":
			line.DBMs, err = strconv.ParseInt(field.Value, 10, 64)
			line.HasDBMs = err == nil
		case "db_calls":
			line.DBCalls, err = strconv.ParseInt(field.Value, 10, 64)
			line.HasDBCalls = err == nil
		case "aborted":
			line.Aborted = field.Value == "true"
		case "credential":
			line.Credential = field.Value
		case "search_key":
			line.SearchKey = field.Value
		case searchShapeField:
			line.SearchShape = field.Value
		case searchFallbackField:
			line.SearchFallback = field.Value
		case searchDegradedField:
			line.SearchDegraded, line.SearchDegradedMarked = field.Value, true
		case searchMeaningPartialField:
			line.SearchMeaningPartial = field.Value
		case "read_shape":
			line.ReadShape = field.Value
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

const (
	userAgentNone    = "(none)"
	userAgentBrowser = "browser"
)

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
		return userAgent{Product: userAgentBrowser, Browser: true}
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

func browserProduct(product string) bool {
	if product == userAgentBrowser {
		return true
	}
	for _, browser := range browserProducts {
		if browser.product == product {
			return true
		}
	}
	return false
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
