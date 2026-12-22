package main

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

// The request line (internal/dispatch/accesslog) as mix-fetch and mix-redact read it from the
// request-log view: one Cloud Logging entry per served request, whose textPayload is slog's text
// form of the line, key=value pairs in the line's fixed order (accesslog's write), each value
// quoted as Go quotes a string where slog's text handler quotes it.

// loggingEntry is the part of a Cloud Logging entry the harness reads and keeps, in the API's own
// field names: the shape of an entries:list answer's entries and of `gcloud logging read
// --format=json`'s page alike. A field it does not name (the node's labels) is dropped on decode.
type loggingEntry struct {
	InsertID         string           `json:"insertId,omitempty"`
	LogName          string           `json:"logName,omitempty"`
	Resource         *loggingResource `json:"resource,omitempty"`
	Severity         string           `json:"severity,omitempty"`
	TextPayload      string           `json:"textPayload"`
	Timestamp        time.Time        `json:"timestamp"`
	ReceiveTimestamp string           `json:"receiveTimestamp,omitempty"`
}

// loggingResource is an entry's monitored resource.
type loggingResource struct {
	Type   string            `json:"type"`
	Labels map[string]string `json:"labels,omitempty"`
}

// lineField is one key=value of a request line, its value unquoted.
type lineField struct {
	Key   string
	Value string
}

// parseLineFields splits a request line into its fields in order, each value unquoted. A value
// slog quoted is read as the Go string it wrote; any other runs to the next space.
func parseLineFields(text string) ([]lineField, error) {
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

// renderLineFields writes fields back as slog's text handler writes them: a value that is empty or
// holds a space, an '=', a quote, a control character or a rune that does not print is quoted.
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

// lineValueNeedsQuoting is slog's text handler's rule for quoting a value.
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

// requestLine is one request line's facts that mix-fetch reads.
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
	Credential           string
	SearchKey            string
	SearchShape          string
	SearchFallback       string
	SearchDegraded       string
	SearchMeaningPartial string
	// SearchDegradedMarked is whether the line carries searchDegradedField at all, empty included.
	SearchDegradedMarked bool
}

// The request line's marks of a search answered with part of its work skipped: searchDegradedField
// names the reason, empty on an answer not degraded, and searchMeaningPartialField, beside the
// reason searchDegradedMeaningPartial, the cause; searchShapeField names the statement the search
// chose and searchFallbackField the statement it fell back to. A build whose search lines never
// carry searchDegradedField writes no mark, so its answers without a warm meaning graph cannot be
// told from the others. An answer marked meaning_partial for one of searchColdGraphCauses was
// answered without a warm meaning graph, which voids a run and holds a prewarm back.
const (
	searchDegradedField          = "search_degraded"
	searchShapeField             = "search_shape"
	searchFallbackField          = "search_fallback"
	searchMeaningPartialField    = "search_meaning_partial"
	searchDegradedMeaningPartial = "meaning_partial"
)

var searchColdGraphCauses = []string{"graph_missing", "graph_cold"}

// searchColdGraph is whether a search answer marked reason and cause was answered without a warm
// meaning graph.
func searchColdGraph(reason, cause string) bool {
	return reason == searchDegradedMeaningPartial && slices.Contains(searchColdGraphCauses, cause)
}

func (l requestLine) coldGraph() bool {
	return searchColdGraph(l.SearchDegraded, l.SearchMeaningPartial)
}

// The four classes a degraded search answer counts under: every meaning slot held through the
// search's wait for one, no embedder answered, the meaning statement timed out, and any other mark.
const (
	searchClassBusy                = "busy"
	searchClassEmbedderUnavailable = "embedder_unavailable"
	searchClassMeaningTimeout      = "meaning_timeout"
	searchClassOther               = "other"
)

// searchClasses are the four classes in the order their lines are reported.
var searchClasses = []string{searchClassBusy, searchClassEmbedderUnavailable, searchClassMeaningTimeout, searchClassOther}

// searchClassTable maps a 2xx search answer's line to its class, the first row that matches
// deciding: a row with degraded matches a line whose search_degraded is that value, and one without
// a line that carries no search_degraded, so that search_degraded decides wherever a line carries
// it; a row's empty shape or fallback matches any, and a shape ending in "*" its prefix. A line
// carrying search_degraded no row matches is other, unless empty, and one carrying none no row
// matches is not degraded. The server marks a busy search embedder_unavailable, as it marks an
// embedder's failure, and only its keyword-busy shape tells the two apart; a build whose lines
// carry no search_degraded shows a meaning timeout as a keyword fallback of a meaning shape, and
// cannot show other. The 503 SEARCH_BUSY answer carries the same shapes, so only a 2xx answer
// counts.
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

// degradedClass is the class the line's answer counts under, "" for an answer not degraded or not
// a 2xx answer.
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

// searchClassMarks names the lines searchClassTable counts under class.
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

// errNotARequestLine is an entry whose message is not the request line's (accesslog.Message).
var errNotARequestLine = errors.New("the entry is no request line")

// parseRequestLine is the request line text holds, at the entry's time at, and false where text
// does not parse or is not a request line.
func parseRequestLine(at time.Time, text string) (requestLine, bool) {
	fields, err := parseLineFields(text)
	if err != nil {
		return requestLine{}, false
	}
	line, err := requestLineOf(at, fields)
	return line, err == nil
}

// requestLineOf is the request line fields name, at the entry's time at. The line's own time
// field stands where the entry carries none.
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

// userAgent is the product and version a user agent names. A browser's user agent names its
// engine's product (Chrome, Firefox, Safari, Edge) and that product's major version; any other
// names the product and version of its first token, with a package comment that follows it
// (dispatch/21.41.1 (@sjawhar/pi-envoy): the CLI run by pi-envoy) kept on the product.
type userAgent struct {
	Product string
	Version string
	Browser bool
}

// userAgentNone is the product of a request that sent no user agent.
const userAgentNone = "(none)"

// browserProducts are the tokens of a browser's user agent that name its product, most specific
// first: Edge's carries Chrome's too, and Chrome's carries Safari's.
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

// pathHoles are the values route's wildcards take in path, in order: ("key", "ACME-1") for
// /api/v1/issues/{key} and /api/v1/issues/ACME-1. A trailing {name...} takes the rest of the path.
// Nil when route has no wildcard or path does not have its shape (an unmatched path, a prefix
// mount).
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

// keyOrUUID is whether a hole's value is one the mix keeps as it is: an issue or project key, a
// uuid or a number. Any other value (a slug, a login, a repository's name) is text a caller or a
// person chose, which the mix replaces with a placeholder.
func keyOrUUID(value string) bool {
	return issueKeyShape.MatchString(value) || projectKeyShape.MatchString(value) ||
		uuidShape.MatchString(value) || numberShape.MatchString(value)
}

// clipText is text cut for an error message.
func clipText(text string) string {
	if len(text) > 80 {
		return strings.ToValidUTF8(text[:80], "") + "…"
	}
	return text
}
