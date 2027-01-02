// Package comparison decides whether two builds of Dispatch's server did the same at a request: what each
// answered, stored and published. The side-by-side run (cmd/dispatch-side-by-side) calls it.
//
// A Context belongs to one pair of servers and one sequence of requests. It learns which generated id of
// one side stands for which of the other, and it holds the time each side spent on each request, by which
// it places the times the servers made. Two values that are not equal pass only by a Rule, and the
// Context notes each place where one did (Passed), so a report can name every field that was not held equal.
package comparison

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

// Side is one of the two servers.
type Side int

const (
	Base Side = iota
	Head
)

func (s Side) String() string {
	if s == Base {
		return "base"
	}
	return "head"
}

// AtBoot is the index of the servers' boot in the sequence of requests.
const AtBoot = -1

// Absent stands in a Difference for what a side does not hold.
const Absent = "(absent)"

// Difference is one place where the two servers disagree, charged to the request at index Request of the
// sequence, or to the servers' boot (AtBoot) or to the end of the run (past the last request), of World.
// Where names the answer's status, a header or a JSON pointer into its body, or a table and column, or an
// event. Passing marks a write that its own transaction replaced later.
type Difference struct {
	Request int    `json:"request"`
	World   string `json:"world,omitempty"`
	Where   string `json:"where"`
	Row     string `json:"row,omitempty"`
	Base    string `json:"base"`
	Head    string `json:"head"`
	Passing bool   `json:"passing,omitempty"`
}

// Window is the time one side spent on a request, or on its boot.
type Window struct {
	Started, Finished time.Time
}

// Answer is what one side answered. Body is the body once decompressed, and Size how many bytes it took on
// the wire, 0 for as many as Body has. A question-map ETag needs its authenticated QuestionMapState
// (sidebyside.OpenQuestionMapTag); QuestionMapAAD is the associated data it was sealed under, where the
// caller read it. Refused is why the client did not take an answer that says it opened a socket.
type Answer struct {
	Status           int
	Header           http.Header
	Body             []byte
	Size             int
	Asked            Window
	QuestionMapState json.RawMessage
	QuestionMapAAD   []byte
	Refused          string
}

// Context holds what the comparison learns from one request to the next. While it probes, it learns nothing.
type Context struct {
	route   string
	request int

	ids     map[string]string
	back    map[string]string
	probing bool

	windows [2][]Window
	boot    [2]Window
	steps   map[int64]bool
	agreed  map[[2]int64]bool
	readAt  [2]Window
	slack   time.Duration

	tokens     map[string]string
	textSizes  map[[2]string]bool
	movedTexts []movedText
	pathValues []string

	gitHubTokenKey []byte
	acceptRow      func(table string, written Change) bool

	leftOut map[string]string
	within  string
	used    []use
	written []twoTimes
	quiet   bool
	passed  map[passedAt]*Passed
	finest  map[passedAt]*TimeForm
	formed  map[int]bool
}

// New starts the comparison of one pair of servers.
func New() *Context {
	return &Context{request: AtBoot, ids: map[string]string{}, back: map[string]string{}, steps: map[int64]bool{}, agreed: map[[2]int64]bool{},
		tokens: map[string]string{}, textSizes: map[[2]string]bool{}, passed: map[passedAt]*Passed{}, finest: map[passedAt]*TimeForm{}, formed: map[int]bool{}}
}

// SetRequest names the route and the index of the request whose answers, rows and envelopes come next.
func (c *Context) SetRequest(route string, at int) {
	c.route, c.request, c.pathValues = route, at, nil
}

// SetGitHubTokenKey gives the key both servers seal the stored GitHub tokens with.
func (c *Context) SetGitHubTokenKey(key []byte) {
	c.gitHubTokenKey = key
}

// SetRowAcceptance gives the caller's rule for a row that the head writes and the base does not.
func (c *Context) SetRowAcceptance(accept func(table string, written Change) bool) {
	c.acceptRow = accept
}

func (c *Context) match(left, right string) bool {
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

// HoldsValues is whether row holds each value given names, and nothing besides but times the head made at
// the request under comparison.
func (c *Context) HoldsValues(row, given map[string]any) bool {
	for column := range given {
		if _, held := row[column]; !held {
			return false
		}
	}
	for column, value := range row {
		want, named := given[column]
		if !named {
			span, known := c.windowOf(Head)
			text, _ := value.(string)
			made, ok := parseTime(text)
			if !known || !ok || made.Before(span.Started.Add(-windowSlack)) || made.After(span.Finished.Add(windowSlack)) {
				return false
			}
			continue
		}
		if text, ok := value.(string); ok && Render(want) != Render(value) {
			if held, bytes := decodedBytes(text); bytes {
				value, _ = DecodeJSON(held)
			}
		}
		if Render(want) != Render(value) {
			return false
		}
	}
	return true
}

// Segment is a part of a text: an id, a page token or a time, by its Kind, or what stands between them.
type Segment struct {
	Text, Kind string
}

// SameForm is false for two ids written in different forms, such as in upper and in lower case, which are two
// texts to a store. Any other two segments have one form: two times may hold a different number of digits.
func (s Segment) SameForm(other Segment) bool {
	return s.Kind != idKind || formOf(s.Text) == formOf(other.Text)
}

const (
	idKind   = "id"
	pageKind = "page"
	timeKind = "time"
)

// Segments cuts a text at the ids, page tokens and times sidebyside.Generated finds in it.
func Segments(text string) []Segment {
	var parts []Segment
	at := 0
	timeGroup, pageGroup := sidebyside.Generated.SubexpIndex(timeKind), sidebyside.Generated.SubexpIndex(pageKind)
	for _, found := range sidebyside.Generated.FindAllStringSubmatchIndex(text, -1) {
		if found[0] > at {
			parts = append(parts, Segment{Text: text[at:found[0]]})
		}
		kind := idKind
		switch {
		case found[2*timeGroup] >= 0:
			kind = timeKind
		case found[2*pageGroup] >= 0:
			kind = pageKind
		}
		parts = append(parts, Segment{Text: text[found[0]:found[1]], Kind: kind})
		at = found[1]
	}
	if at < len(text) {
		parts = append(parts, Segment{Text: text[at:]})
	}
	return parts
}
