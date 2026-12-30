package sidebyside

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/continuation"
)

// ComparisonSide identifies one server in a logical base/head pair.
type ComparisonSide int

const (
	base ComparisonSide = iota
	head
)

func (s ComparisonSide) String() string {
	if s == base {
		return "base"
	}
	return "head"
}

type answer struct {
	Status int
	Header http.Header
	Body   []byte
	// asked is the span from the send of the request to the end of its answer.
	asked window

	questionMap any
}

// ComparisonDifference is one place where the two servers disagree, charged to the request at index Request
// of the run, or to the servers' boot (atBoot) or to the end of the run (past the last request), of
// World: Where names the answer's status, a header or a JSON pointer into its body, or a table and
// column, or an event.
type ComparisonDifference struct {
	Request int    `json:"request"`
	World   string `json:"world,omitempty"`
	Where   string `json:"where"`
	Row     string `json:"row,omitempty"`
	Base    string `json:"base"`
	Head    string `json:"head"`
	// Passing says that the run finds no difference in the table's rows as each transaction left them:
	// the sides part in a write that a later write of the same transaction replaced.
	Passing bool `json:"passing,omitempty"`
}

const absent = "(absent)"

const traceHeader = "a trace header: whether a side sends one is its tracing's choice and no part of its answer, so its presence is not compared either"

// TraceHeaders are the headers the run does not look at.
var TraceHeaders = map[string]string{
	"Traceparent":           traceHeader,
	"Tracestate":            traceHeader,
	"Server-Timing":         traceHeader,
	"X-Request-Id":          traceHeader,
	"X-Cloud-Trace-Context": traceHeader,
}

// LeftOutHeaders are the headers whose value no answer is compared by, each with its reason. As for
// every value the run leaves out, whether each side holds it, how many times and as which JSON kind
// is compared.
var LeftOutHeaders = map[string]string{
	"Date":                 "the server's clock at the answer",
	"Sec-Websocket-Accept": "a digest of the random key the run sends to open each socket, which the run's own client checks as it opens one",
}

// DerivedHeaders are digests or sizes of the body's bytes, which a matched id or time changes;
// they are compared as the body's own bytes are, so equal where the bodies' bytes are equal.
var DerivedHeaders = map[string]string{
	"Etag": "a digest of the body's bytes: where the bodies differ only by matched ids and times, it is matched as an id. A question " +
		"map's (qm3.) is sealed under a random nonce: it is authenticated with the side's key and captured associated data, and what it holds compared as a body's members are",
	"Content-Length": "the size of the body's bytes: where the bodies differ only by matched ids and times, the body's comparison covers it. The server " +
		"states it only for a body that its write buffer holds whole, so there two such bodies can lie on either side of that size",
}

// tagsPastTheBody are the routes whose ETag digests more than the answer's bytes show, each with why:
// two answers of the same bytes there can carry two tags, which are matched as ids.
var tagsPastTheBody = map[string]string{
	"GET /api/v1/issues/{key}/events": "the tag digests the issue's created_at, which a page of its events need not show",
	"GET /api/v2/issues/{key}/events": "the tag digests the issue's created_at, which a page of its events need not show",

	"GET /api/v1/issues/{key}/comments":   commentListTag,
	"GET /api/v2/issues/{key}/comments":   commentListTag,
	"GET /api/v1/artifacts/{id}/comments": commentListTag,
	"GET /api/v2/artifacts/{id}/comments": commentListTag,
}

const commentListTag = "the tag digests the owner's created_at and the list's watermarks, which its comments need not show"

type window struct{ start, end time.Time }

// ComparisonContext holds what the run learns as it compares: the map of the ids each side made, and the
// time each side spent on each request, against which a time each side made is placed. While it
// probes, it learns no pair of ids.
type ComparisonContext struct {
	ids     map[string]string
	back    map[string]string
	probing bool
	windows [2][]window
	boot    [2]window
	lag     struct {
		known    bool
		low, top time.Duration
	}
	// request is the request whose answer, rows or envelopes are being compared, and route its route.
	request int
	route   string
	// tokens holds, for the prefix and the hash of each personal token the base answered, those of the
	// token the head answered in its place (pairTokens).
	tokens map[string]string
	// textSizes holds the sizes, base's and head's, of each two texts of a document's version that say
	// the same: a time in a text is written without its fraction's last zeros, so two such texts can have
	// two sizes.
	textSizes map[[2]string]bool
	// movedTexts are those of these texts in which such a time moves what follows it.
	movedTexts []movedText

	acceptRow   func(string, ComparisonChange) bool
	nextRequest int
	// gitHubTokenKey is the key they seal a person's GitHub tokens with.
	gitHubTokenKey []byte
	// readAt is, for each side, the span that holds the moment the answer being compared counts its ages
	// from, and slack how far apart that moment's clock and the run's may be.
	readAt [2]window
	slack  time.Duration
}

// NewComparisonContext creates one pair's learned identities, clock windows and text mappings.
func NewComparisonContext() *ComparisonContext {
	return &ComparisonContext{ids: map[string]string{}, back: map[string]string{}, tokens: map[string]string{}, textSizes: map[[2]string]bool{}, request: -1}
}

// windowSlack covers the step between the clock that times a request and the database's clock,
// which stamps a row with its transaction's start.
const windowSlack = 50 * time.Millisecond

// window records the span from the send of request at to the end of the settle that follows it, on
// one side.
func (c *ComparisonContext) window(s ComparisonSide, at int, start, end time.Time) {
	for len(c.windows[s]) <= at {
		c.windows[s] = append(c.windows[s], window{})
	}
	c.windows[s][at] = window{start: start, end: end}
	if at < len(c.windows[base]) && at < len(c.windows[head]) && !c.windows[base][at].start.IsZero() && !c.windows[head][at].start.IsZero() {
		c.lagOf(c.windows[base][at], c.windows[head][at])
	}
}

// bootWindow records the span from a side's start to the end of its first settle.
func (c *ComparisonContext) bootWindow(s ComparisonSide, start, end time.Time) {
	c.boot[s] = window{start: start, end: end}
	if !c.boot[base].start.IsZero() && !c.boot[head].start.IsZero() {
		c.lagOf(c.boot[base], c.boot[head])
	}
}

// spans answers when each side booted and served each request, for a reader who checks where a time was
// placed.
func (c *ComparisonContext) spans() map[string]any {
	spans := map[string]any{}
	for which := range c.windows {
		requests := make([][2]time.Time, len(c.windows[which]))
		for k, span := range c.windows[which] {
			requests[k] = [2]time.Time{span.start, span.end}
		}
		spans[ComparisonSide(which).String()] = map[string]any{"boot": [2]time.Time{c.boot[which].start, c.boot[which].end}, "requests": requests}
	}
	return spans
}

func (c *ComparisonContext) lagOf(left, right window) {
	lag := right.start.Sub(left.start)
	spread := left.end.Sub(left.start) + right.end.Sub(right.start) + time.Second
	low, top := lag-spread, lag+spread
	if !c.lag.known {
		c.lag.known, c.lag.low, c.lag.top = true, low, top
		return
	}
	c.lag.low, c.lag.top = min(c.lag.low, low), max(c.lag.top, top)
}

type placeKind int

const (
	beforeRun placeKind = iota
	during
	between
	beyond
)

type comparisonPlace struct {
	kind placeKind
	at   int
}

const atBoot = -1

func (c *ComparisonContext) place(s ComparisonSide, t time.Time) comparisonPlace {
	if boot := c.boot[s]; !boot.start.IsZero() && !t.Before(boot.start.Add(-windowSlack)) && !t.After(boot.end.Add(windowSlack)) {
		return comparisonPlace{kind: during, at: atBoot}
	}
	spans := c.windows[s]
	if len(spans) == 0 || t.Before(spans[0].start.Add(-windowSlack)) {
		return comparisonPlace{kind: beforeRun}
	}
	last := max(sort.Search(len(spans), func(k int) bool {
		return spans[k].start.IsZero() || t.Before(spans[k].start)
	})-1, 0)
	switch {
	case !t.After(spans[last].end.Add(windowSlack)):
		return comparisonPlace{kind: during, at: last}
	case last+1 < len(spans) && !spans[last+1].start.IsZero():
		return comparisonPlace{kind: between, at: last}
	}
	return comparisonPlace{kind: beyond}
}

// sameTime holds a time each side made to have been made at the same step of the run: within the
// same request, or after the same request and before the next. A time past the run, such as an
// expiry, must lie as far ahead of the request that made it on the head as on the base, give or take
// how far apart the two sides ran one request. A time within the run that the compared request
// wrote into its own past, such as now() less a second, lies as far before that request on each
// side, give or take the longer of the request's two spans. A time before the run is the seed's, the
// same on both sides.
func (c *ComparisonContext) sameTime(left, right time.Time) bool {
	if left.Equal(right) {
		return true
	}
	l, r := c.place(base, left), c.place(head, right)
	switch {
	case l.kind == beyond && r.kind == beyond:
		step := right.Sub(left)
		return c.lag.known && step >= c.lag.low && step <= c.lag.top
	case l.kind == beforeRun || r.kind == beforeRun || l.kind == beyond || r.kind == beyond:
		return false
	case l == r:
		return true
	}
	return l.at != atBoot && r.at != atBoot && c.behindRequest(left, right)
}

func (c *ComparisonContext) behindRequest(left, right time.Time) bool {
	if c.request < 0 || c.request >= len(c.windows[base]) || c.request >= len(c.windows[head]) {
		return false
	}
	lw, rw := c.windows[base][c.request], c.windows[head][c.request]
	if lw.start.IsZero() || rw.start.IsZero() || !left.Before(lw.start) || !right.Before(rw.start) {
		return false
	}
	apart := lw.start.Sub(left) - rw.start.Sub(right)
	spread := max(lw.end.Sub(lw.start), rw.end.Sub(rw.start)) + windowSlack
	return apart >= -spread && apart <= spread
}

// sameSecond holds two times each named to the whole second to have been made at the same step of the
// run. A second wholly before the run is the seed's, the same on both sides, and one wholly past it is
// sameTime's to judge.
func (c *ComparisonContext) sameSecond(left, right time.Time) bool {
	const second = time.Second - time.Nanosecond
	return c.sameStep(window{start: left, end: left.Add(second)}, window{start: right, end: right.Add(second)})
}

// sameStep answers whether some moment of the base's span lies at the same step of the run, its boot
// among them, as some moment of the head's.
func (c *ComparisonContext) sameStep(left, right window) bool {
	from := max(c.place(base, left.start).rank(), c.place(head, right.start).rank())
	to := min(c.place(base, left.end).rank(), c.place(head, right.end).rank())
	return from <= to && to > comparisonPlace{kind: beforeRun}.rank() && from < comparisonPlace{kind: beyond}.rank()
}

// rank orders the places a time can lie in, the earliest first.
func (p comparisonPlace) rank() int {
	switch p.kind {
	case beforeRun:
		return 2*atBoot - 1
	case during:
		return 2 * p.at
	case between:
		return 2*p.at + 1
	}
	return math.MaxInt
}

const (
	personalToken       = "dsp_"
	personalTokenPrefix = 8
)

var personalTokens = regexp.MustCompile(`\bdsp_[A-Za-z0-9_-]{43}`)

// tokenParts are the members and columns that hold a part of a personal token, each with what it is.
var tokenParts = map[string]string{
	"prefix":     "the first characters of a random personal token",
	"token_hash": "the SHA-256 of a random personal token",
}

// pairTokens pairs the parts of each personal token the base's answer shows with those of the token
// the head's answer shows in its place.
func (c *ComparisonContext) pairTokens(left, right answer) {
	l, r := personalTokens.FindAll(left.Body, -1), personalTokens.FindAll(right.Body, -1)
	if len(l) != len(r) {
		return
	}
	for k := range l {
		from, to := partsOf(l[k]), partsOf(r[k])
		for part, value := range from {
			c.tokens[part+" "+value] = to[part]
		}
	}
}

func partsOf(token []byte) map[string]string {
	sum := sha256.Sum256(token)
	return map[string]string{
		"prefix":     string(token[len(personalToken) : len(personalToken)+personalTokenPrefix]),
		"token_hash": `\x` + hex.EncodeToString(sum[:]),
	}
}

// sameTokenPart answers whether member name holds a part of a personal token on the two sides that
// the tokens themselves pair (pairTokens).
func (c *ComparisonContext) sameTokenPart(name string, left, right any) bool {
	if _, part := tokenParts[name]; !part {
		return false
	}
	l, lok := left.(string)
	r, rok := right.(string)
	if !lok || !rok {
		return false
	}
	paired, known := c.tokens[name+" "+l]
	return known && paired == r
}

// match holds a value each side made to name the same thing: the first meeting of two values pairs
// them, and each later meeting of either must meet the other. Two equal values pair with each other.
func (c *ComparisonContext) match(left, right string) bool {
	paired, known := c.ids[left]
	if known {
		return paired == right
	}
	if _, taken := c.back[right]; taken {
		return false
	}
	if !c.probing {
		c.ids[left], c.back[right] = right, left
	}
	return true
}

var timeLayouts = []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999Z07:00", "2006-01-02T15:04:05.999999999Z07", "2006-01-02 15:04:05.999999999Z07"}

func parseTime(text string) (time.Time, bool) {
	for _, layout := range timeLayouts {
		if at, err := time.Parse(layout, text); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

type segment struct {
	text string
	kind string
}

var writtenSize = regexp.MustCompile(`"size": ?(\d+)`)

// withoutSizes answers two texts that hold JSON, such as an envelope's payload, without the sizes in them
// where each two are of texts that say the same (textSizes), and otherwise as they are.
func (c *ComparisonContext) withoutSizes(left, right string) (string, string) {
	l, r := writtenSize.FindAllStringSubmatch(left, -1), writtenSize.FindAllStringSubmatch(right, -1)
	if len(l) == 0 || len(l) != len(r) {
		return left, right
	}
	for k := range l {
		if l[k][1] != r[k][1] && !c.textSizes[[2]string{l[k][1], r[k][1]}] {
			return left, right
		}
	}
	return writtenSize.ReplaceAllString(left, `"size":`), writtenSize.ReplaceAllString(right, `"size":`)
}

func segments(text string) []segment {
	var parts []segment
	at := 0
	timeGroup, pageGroup := Generated.SubexpIndex("time"), Generated.SubexpIndex("page")
	for _, found := range Generated.FindAllStringSubmatchIndex(text, -1) {
		if found[0] > at {
			parts = append(parts, segment{text: text[at:found[0]]})
		}
		kind := "id"
		switch {
		case found[2*timeGroup] >= 0:
			kind = "time"
		case found[2*pageGroup] >= 0:
			kind = "page"
		}
		parts = append(parts, segment{text: text[found[0]:found[1]], kind: kind})
		at = found[1]
	}
	if at < len(text) {
		parts = append(parts, segment{text: text[at:]})
	}
	return parts
}

// formOf names the form of a generated id: a token's prefix, a UUID, or how many hex digits it has.
func formOf(id string) string {
	if prefix, _, token := strings.Cut(id, "_"); token {
		return prefix
	}
	if strings.Contains(id, "-") {
		return "UUID"
	}
	return strconv.Itoa(len(id)) + " hex digits"
}

// sameString holds two strings to be the same once the ids and times they name are matched. An id
// both strings name alike pairs with itself, so that neither side can later name it for another.
func (c *ComparisonContext) sameString(left, right string) bool {
	if left != right {
		left, right = c.withoutSizes(left, right)
	}
	if lb, ok := decodedBytes(left); ok && left != right {
		if rb, ok := decodedBytes(right); ok {
			lv, lerr := decodeJSON(lb)
			rv, rerr := decodeJSON(rb)
			if lerr == nil && rerr == nil {
				return c.sameAny(lv, rv)
			}
			return c.sameString(string(lb), string(rb))
		}
	}
	l, r := segments(left), segments(right)
	if len(l) != len(r) {
		return false
	}
	for k := range l {
		if l[k].kind != r[k].kind {
			return false
		}
		switch l[k].kind {
		case "":
			if l[k].text != r[k].text {
				return false
			}
		case "time":
			lt, lok := parseTime(l[k].text)
			rt, rok := parseTime(r[k].text)
			if !lok || !rok {
				if l[k].text != r[k].text {
					return false
				}
				continue
			}
			whole := !strings.Contains(l[k].text, ".") && !strings.Contains(r[k].text, ".")
			if !c.sameTime(lt, rt) && (!whole || !c.sameSecond(lt, rt)) {
				return false
			}
		case "page":
			if !c.samePage(l[k].text, r[k].text) {
				return false
			}
		case "id":
			if formOf(l[k].text) != formOf(r[k].text) || !c.match(l[k].text, r[k].text) {
				return false
			}
		}
	}
	return true
}

// PageTokenMatch says how the page token of a continued issue list is compared.
const PageTokenMatch = "is decoded: the place in the list must be equal, the continuation's id is matched as a generated id and its expiry as a time"

// samePage holds two page tokens to name the same place of the same kept list.
func (c *ComparisonContext) samePage(left, right string) bool {
	if left == right {
		return true
	}
	l, lerr := PageToken(left)
	r, rerr := PageToken(right)
	return lerr == nil && rerr == nil && l.Place == r.Place && c.match(l.ID.String(), r.ID.String()) && c.sameTime(l.Expires, r.Expires)
}

// PageToken reads the page token that Generated matched with the key before it.
func PageToken(text string) (continuation.Token, error) {
	_, token, _ := strings.Cut(text, "=")
	return continuation.DecodeToken(token)
}

// heads compares two answers' statuses and headers.
func (c *ComparisonContext) heads(at int, left, right answer) []ComparisonDifference {
	c.request = at
	var found []ComparisonDifference
	differ := func(where, l, r string) {
		found = append(found, ComparisonDifference{Request: at, Where: where, Base: l, Head: r})
	}
	if left.Status != right.Status {
		differ("status", strconv.Itoa(left.Status), strconv.Itoa(right.Status))
	}
	sameBytes := bytes.Equal(left.Body, right.Body)
	names := map[string]bool{}
	for name := range left.Header {
		names[http.CanonicalHeaderKey(name)] = true
	}
	for name := range right.Header {
		names[http.CanonicalHeaderKey(name)] = true
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		if _, out := TraceHeaders[name]; out {
			continue
		}
		l, lok := left.Header[name]
		r, rok := right.Header[name]
		lt, rt := headerText(l, lok), headerText(r, rok)
		_, out := LeftOutHeaders[name]
		switch {
		case name == "Content-Length":
			if sameBytes && lt != rt {
				differ("header "+name, lt, rt)
			}
		case !lok || !rok:
			differ("header "+name, lt, rt)
		case out:
			if !slices.EqualFunc(l, r, func(l, r string) bool { return isNumber(l) == isNumber(r) }) {
				differ("header "+name, lt, rt)
			}
		case TimesLeft[name] != "":
			if !slices.EqualFunc(l, r, func(l, r string) bool { return c.sameTimeLeft(l, r, left.asked, right.asked) }) {
				differ("header "+name, lt, rt)
			}
		case name == "Etag":
			// A 304 has no body, so its tag digests bytes that the answer does not show.
			if !c.sameTag(lt, rt, left.questionMap, right.questionMap, sameBytes && len(left.Body) > 0) {
				differ("header "+name, lt, rt)
			}
		default:
			if !c.sameString(lt, rt) {
				differ("header "+name, lt, rt)
			}
		}
	}
	return found
}

func (c *ComparisonContext) answers(at int, left, right answer) []ComparisonDifference {
	found := c.heads(at, left, right)
	differ := func(where, l, r string) {
		found = append(found, ComparisonDifference{Request: at, Where: where, Base: l, Head: r})
	}
	lv, lerr := decodeJSON(left.Body)
	rv, rerr := decodeJSON(right.Body)
	if lerr != nil || rerr != nil {
		if !c.sameString(string(left.Body), string(right.Body)) {
			differ("body", string(left.Body), string(right.Body))
		}
		return found
	}
	c.readFrom(left.asked, right.asked, lv, rv)
	leftOut := LeftOutAnswerMembers
	if members, own := LeftOutRouteMembers[c.route]; own {
		leftOut = members
		if l, r := oneState(lv), oneState(rv); l != r {
			differ("body /live (whether it is /stored)", strconv.FormatBool(l), strconv.FormatBool(r))
		}
	}
	c.values("body ", "", lv, rv, leftOut, differ)
	return found
}

// oneState answers whether an answer of encodedState holds one state in both its members.
func oneState(body any) bool {
	members, _ := body.(map[string]any)
	return render(members["live"]) == render(members["stored"])
}

// sameTag holds two ETags to be the same: equal where the bodies' bytes are, unless the route's tag
// digests more than they show, and otherwise matched as ids; a question map's is compared by the
// state authenticated when the answer arrived.
func (c *ComparisonContext) sameTag(left, right string, leftState, rightState any, sameBytes bool) bool {
	if IsQuestionMapTag(left) || IsQuestionMapTag(right) {
		return leftState != nil && rightState != nil && c.sameAny(leftState, rightState)
	}
	switch {
	case left == right:
		return true
	case sameBytes && tagsPastTheBody[c.route] == "":
		return false
	}
	return c.match(left, right)
}

// published compares what each side published on the bus while it served request at: the outbox
// relay's envelopes and the agent publisher's, each lane in its order.
func (c *ComparisonContext) published(at int, left, right Published) []ComparisonDifference {
	c.request = at
	var found []ComparisonDifference
	differ := func(where, l, r string) {
		found = append(found, ComparisonDifference{Request: at, Where: where, Base: l, Head: r})
	}
	for _, lane := range []struct {
		name        string
		left, right []json.RawMessage
	}{{"outbox", left.Outbox, right.Outbox}, {"agents", left.Agents, right.Agents}} {
		l, lerr := decodeEnvelopes(lane.left)
		r, rerr := decodeEnvelopes(lane.right)
		if lerr != nil || rerr != nil {
			differ("published "+lane.name, fmt.Sprint(lerr), fmt.Sprint(rerr))
			continue
		}
		c.values("published "+lane.name+" ", "", l, r, LeftOutEnvelopeMembers, differ)
	}
	c.resumed(left.Resumed, right.Resumed, differ)
	return found
}

// resumed holds the two sides to have left the same documents' settlements to the resumption pass. A side
// that alone needed it would else look like the other, which settled the document as it served the request.
func (c *ComparisonContext) resumed(left, right []string, differ func(where, l, r string)) {
	const where, begun = "the settlement of a document", "begun by the server"
	right = slices.Clone(right)
	var alone []string
	for _, id := range left {
		if k := slices.Index(right, c.ids[id]); k >= 0 {
			right = slices.Delete(right, k, k+1)
			continue
		}
		alone = append(alone, id)
	}
	for _, id := range alone {
		if k := slices.IndexFunc(right, func(other string) bool { return c.sameString(id, other) }); k >= 0 {
			right = slices.Delete(right, k, k+1)
			continue
		}
		differ(where, "resumed for "+id, begun)
	}
	for _, id := range right {
		differ(where, begun, "resumed for "+id)
	}
}

func decodeEnvelopes(envelopes []json.RawMessage) ([]any, error) {
	decoded := make([]any, 0, len(envelopes))
	for _, envelope := range envelopes {
		value, err := decodeJSON(envelope)
		if err != nil {
			return nil, fmt.Errorf("decode a published envelope: %w", err)
		}
		decoded = append(decoded, value)
	}
	return decoded, nil
}

func headerText(values []string, present bool) string {
	if !present {
		return absent
	}
	return strings.Join(values, ", ")
}

func decodeJSON(body []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	if decoder.More() {
		return nil, fmt.Errorf("more than one JSON value")
	}
	return value, nil
}

func render(value any) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return fmt.Sprint(value)
	}
	return string(encoded)
}

func pointerStep(name string) string {
	return "/" + strings.NewReplacer("~", "~0", "/", "~1").Replace(name)
}

// values walks two decoded JSON values side by side and reports each place they differ, by its JSON
// pointer after prefix. Of a member leftOut names by its pointer, each index written *, it compares
// whether each side holds it and as which JSON kind.
func (c *ComparisonContext) values(prefix, pointer string, left, right any, leftOut map[string]string, differ func(where, l, r string)) {
	where := strings.TrimSpace(prefix + pointer)
	switch l := left.(type) {
	case map[string]any:
		r, ok := right.(map[string]any)
		if !ok {
			differ(where, render(left), render(right))
			return
		}
		keys := map[string]bool{}
		for key := range l {
			keys[key] = true
		}
		for key := range r {
			keys[key] = true
		}
		for _, key := range slices.Sorted(maps.Keys(keys)) {
			lv, lok := l[key]
			rv, rok := r[key]
			step := pointer + pointerStep(key)
			_, out := leftOut[anyIndex.ReplaceAllString(step, "/*$1")]
			switch {
			case !rok:
				differ(prefix+step, render(lv), absent)
			case !lok:
				differ(prefix+step, absent, render(rv))
			case out:
				if kindOf(lv) != kindOf(rv) {
					differ(prefix+step, render(lv), render(rv))
				}
			case c.sameTokenPart(key, lv, rv) || c.sameSize(key, lv, rv):
			case prefix == "body " && ComputedTimes[step] != "" && c.sameComputed(lv, rv):
			case prefix == "body " && Ages[anyIndex.ReplaceAllString(step, "/*$1")] != "":
				if !c.sameAge(lv, rv) {
					differ(prefix+step, render(lv), render(rv))
				}
			default:
				c.values(prefix, step, lv, rv, leftOut, differ)
			}
		}
	case []any:
		r, ok := right.([]any)
		if !ok {
			differ(where, render(left), render(right))
			return
		}
		r = c.placedBlocks(l, r)
		for k := range max(len(l), len(r)) {
			step := pointer + "/" + strconv.Itoa(k)
			switch {
			case k >= len(r):
				differ(prefix+step, render(l[k]), absent)
			case k >= len(l):
				differ(prefix+step, absent, render(r[k]))
			default:
				c.values(prefix, step, l[k], r[k], leftOut, differ)
			}
		}
	case string:
		r, ok := right.(string)
		if !ok || !c.sameString(l, r) {
			differ(where, render(left), render(right))
		}
	default:
		if !c.sameScalar(left, right) {
			differ(where, render(left), render(right))
		}
	}
}

// ComputedTimes are the members of an answer's JSON, and computedColumns the columns, that hold a time the
// server computes from its clock at the request and that can lie before the run, each with why: it matches
// where it lies as far before the request on both sides.
var ComputedTimes = map[string]string{
	"/telemetry/window/from": "the start of the Legion board's telemetry window, a fixed span before the request",
	"/since":                 answersFrom,
	"/from":                  answersFrom,
	"/validated_at_ms":       agedByHook,
}

var ComputedColumns = map[string]string{
	"github_repository_visibility.validated_at": agedByHook,
	"github_reader_proofs.validated_at":         agedByHook,
	"github_pending_links.created_at":           agedByHook,
}

const (
	answersFrom   = "the start of the span whose answers to a session are listed, by default a fixed span before the request"
	agedByHook    = "the test hook POST /github/_test/age counts it back from its request"
	ComputedMatch = ": it matches where it lies as far before the request on both sides"
)

// MicrosecondColumns are the columns that hold a time as a whole number of Unix microseconds, each with what
// it is the time of.
var MicrosecondColumns = map[string]string{
	"project_privacy_preparations.revision": privacyRevision,
	"project_privacy_acks.revision":         privacyRevision,
}

const privacyRevision = "when the project's privacy was prepared, a part of the row's key"

const MicrosecondsMatch = ", in whole microseconds: it is placed as a time"

func (c *ComparisonContext) sameMicroseconds(left, right any) bool {
	micros := func(value any) (time.Time, bool) {
		number, _ := value.(json.Number)
		n, err := number.Int64()
		return time.UnixMicro(n), err == nil
	}
	l, lok := micros(left)
	r, rok := micros(right)
	return lok && rok && c.sameTime(l, r)
}

func (c *ComparisonContext) sameComputed(left, right any) bool {
	lt, lok := timeOf(left)
	rt, rok := timeOf(right)
	return lok && rok && c.behindRequest(lt, rt)
}

// timeOf reads a time written as text or as Unix milliseconds.
func timeOf(value any) (time.Time, bool) {
	if text, ok := value.(string); ok {
		return parseTime(text)
	}
	return epochOf(value)
}

const checkTimes = "read from the related checks' times, which the server measured on its own clock"

// LeftOutAnswerMembers are the members of an answer's JSON whose value the run leaves out, by their JSON
// pointer with each array index written *, each with its reason.
var LeftOutAnswerMembers = map[string]string{
	"/calls/*/elapsed_ms":         "a duration the server measured on its own clock",
	"/calls/*/queued_ms":          "a duration the server measured on its own clock",
	"/items/*/calls/*/elapsed_ms": "a duration the server measured on its own clock",
	"/items/*/calls/*/queued_ms":  "a duration the server measured on its own clock",
	"/took_ms":                    "how long the server took to answer the search, by its own clock",
	"/read_ms":                    "how long the near-copy check's read took, by the server's own clock",
	"/items/*/read_ms":            "how long the near-copy check's read took, by the server's own clock",
	"/items/*/total_us":           "how long the listed search took, by the server's own clock",
	"/items/*/less_embed_us":      "how long the listed search took but for its embedding, by the server's own clock",
	"/items/*/steps/*/us":         "how long the listed search's step took, by the server's own clock",
	"/keyword_ms/p50":             checkTimes,
	"/keyword_ms/p95":             checkTimes,
	"/keyword_ms/max":             checkTimes,
	"/keyword_ms/over_300ms":      checkTimes,
	"/total_ms/p50":               checkTimes,
	"/total_ms/p95":               checkTimes,
	"/total_ms/max":               checkTimes,
	"/total_ms/over_300ms":        checkTimes,
}

// LeftOutRouteMembers are the members whose value one route's answers alone leave out, by route and pointer,
// each with its reason.
var LeftOutRouteMembers = map[string]map[string]string{
	"GET /api/v1/artifacts/{id}/_test/yjs-state": encodedState,
	"GET /api/v2/_test/artifacts/{id}/yjs-state": encodedState,
}

const encodedWhy = "the Yjs state's bytes, which hold each server's own random client id: whether the live and the stored state are one is compared, and " +
	"what the document holds as its rows"

var encodedState = map[string]string{"/live": encodedWhy, "/stored": encodedWhy}

// LeftOutEnvelopeMembers are the members of a published envelope whose value the run leaves out, by their
// JSON pointer in the lane (the envelope's place in it written *), each with its reason; the
// envelope's other members are compared in the read that returned it.
var LeftOutEnvelopeMembers = map[string]string{
	"/*/issued_at": "the moment the outbox relay published the envelope, which it does on its own schedule after the write commits, so it " +
		"can fall at the end of one request on one side and at the start of the next on the other",
}

var anyIndex = regexp.MustCompile(`/[0-9]+(/|$)`)

// LeftOutColumns are the columns whose value the run leaves out, by table.column, each with its reason.
var LeftOutColumns = map[string]string{
	"doc_updates.update": "a Yjs update, whose bytes hold each server's own random client id; the blocks and texts the update makes are compared " +
		"as the rows of document_blocks and document_block_texts",
	"artifact_versions.doc_update_row": "the id of the transaction that wrote the version's doc_updates row, drawn from the one database " +
		"server both sides share",
	"search_term_totals.snapshot": "a snapshot of transaction ids (the oldest running, the next to come, those running), drawn from the one " +
		"database server both sides share",
	"related_checks.keyword_ms": "a duration the server measured on its own clock",
	"related_checks.total_ms":   "a duration the server measured on its own clock",
	"near_copy_checks.read_ms":  "a duration the server measured on its own clock",
	"search_records.total_us":   "a duration the server measured on its own clock",
}

// LeftOutColumnMembers are members of the JSON a column holds whose value the run leaves out, by
// table.column and member, each with its reason.
var LeftOutColumnMembers = map[string]map[string]string{
	"ask_rewrites.calls": {
		"elapsed_ms": "a duration the server measured on its own clock",
		"queued_ms":  "a duration the server measured on its own clock",
	},
	"definitions.calls": {
		"elapsed_ms": "a duration the server measured on its own clock",
		"queued_ms":  "a duration the server measured on its own clock",
	},
	"search_records.steps": {
		"us": "how long the search's step took, by the server's own clock",
	},
}

// segmented is a text column that joins values with ':': the run compares each value, placing a
// time made as seconds since the epoch, and leaving out which transaction each transaction id names.
type segmented struct {
	parts        int
	times        []int
	transactions []int
	Why          string
}

// SegmentedColumns are the segmented columns, by table.column.
var SegmentedColumns = map[string]segmented{
	"search_coverage_issues.inputs": {parts: 7, times: []int{0}, transactions: []int{2, 4},
		Why: "the issue's created_at, as seconds since the epoch, is placed as a time; the transaction ids of the issue's row and of its " +
			"embedding (the third and fifth values) are drawn from the one database server both sides share and left out; the key, the " +
			"embedding's id, the digest and the title are compared"},
}

func (c *ComparisonContext) sameSegments(spec segmented, left, right any) bool {
	l, lok := left.(string)
	r, rok := right.(string)
	if !lok || !rok {
		return c.sameAny(left, right)
	}
	ls, rs := strings.SplitN(l, ":", spec.parts), strings.SplitN(r, ":", spec.parts)
	if len(ls) != len(rs) {
		return false
	}
	for k := range ls {
		switch {
		case slices.Contains(spec.transactions, k):
			if isNumber(ls[k]) != isNumber(rs[k]) {
				return false
			}
		case slices.Contains(spec.times, k):
			lt, lerr := epochSeconds(ls[k])
			rt, rerr := epochSeconds(rs[k])
			if lerr != nil || rerr != nil {
				if ls[k] != rs[k] {
					return false
				}
			} else if !c.sameTime(lt, rt) {
				return false
			}
		default:
			if !c.sameString(ls[k], rs[k]) {
				return false
			}
		}
	}
	return true
}

func epochSeconds(text string) (time.Time, error) {
	whole, fraction, _ := strings.Cut(text, ".")
	seconds, err := strconv.ParseInt(whole, 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	nanos, err := strconv.ParseInt((fraction + "000000000")[:9], 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(seconds, nanos).UTC(), nil
}

// withKinds answers value with each member named in members replaced, in each object, by its JSON kind.
func withKinds(value any, members map[string]string) any {
	switch v := value.(type) {
	case map[string]any:
		kept := make(map[string]any, len(v))
		for key, member := range v {
			if _, out := members[key]; out {
				kept[key] = kindOf(member)
			} else {
				kept[key] = withKinds(member, members)
			}
		}
		return kept
	case []any:
		kept := make([]any, len(v))
		for k, item := range v {
			kept[k] = withKinds(item, members)
		}
		return kept
	}
	return value
}

// kindOf names the JSON kind of a decoded value.
func kindOf(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case string:
		return "string"
	case bool:
		return "boolean"
	case map[string]any:
		return "object"
	case []any:
		return "array"
	}
	return "number"
}

func isNumber(text string) bool {
	_, err := strconv.ParseFloat(text, 64)
	return err == nil
}

// A whole number in this span is read as Unix milliseconds: from 2017-07-14 to 2103-02-03.
const epochMillisLow, epochMillisHigh = 1_500_000_000_000, 4_200_000_000_000

func epochOf(value any) (time.Time, bool) {
	var n int64
	switch v := value.(type) {
	case json.Number:
		parsed, err := v.Int64()
		if err != nil {
			return time.Time{}, false
		}
		n = parsed
	case int64:
		n = v
	case int:
		n = int64(v)
	default:
		return time.Time{}, false
	}
	if n < epochMillisLow || n > epochMillisHigh {
		return time.Time{}, false
	}
	return time.UnixMilli(n), true
}

// sameScalar holds two numbers, booleans or nulls to be the same: equal, or Unix milliseconds each
// side stamped at the same step of the run.
func (c *ComparisonContext) sameScalar(left, right any) bool {
	if render(left) == render(right) {
		return true
	}
	l, lok := epochOf(left)
	r, rok := epochOf(right)
	return lok && rok && c.sameTime(l, r)
}

// decodedBytes reads a bytea column's text, \x and its bytes in hex.
func decodedBytes(text string) ([]byte, bool) {
	digits, ok := strings.CutPrefix(text, `\x`)
	if !ok || len(digits)%2 != 0 {
		return nil, false
	}
	decoded, err := hex.DecodeString(digits)
	return decoded, err == nil
}
