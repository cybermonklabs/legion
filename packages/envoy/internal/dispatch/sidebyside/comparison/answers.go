package comparison

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/sidebyside"
)

const bodyPrefix = "body "

// writeBuffer is how much of a body net/http holds back to state its length.
const writeBuffer = 2048

// reply is an answer with what its question-map ETag seals.
type reply struct {
	Answer
	questionMap any
}

func (a Answer) size() int {
	if a.Size > 0 {
		return a.Size
	}
	return len(a.Body)
}

func readReplies(left, right Answer) (l, r reply, err error) {
	if l, err = readReply(left); err != nil {
		return l, r, fmt.Errorf("the base answer: %w", err)
	}
	if r, err = readReply(right); err != nil {
		return l, r, fmt.Errorf("the head answer: %w", err)
	}
	return l, r, nil
}

func readReply(got Answer) (reply, error) {
	read := reply{Answer: got}
	tags := got.Header.Values("ETag")
	if !slices.ContainsFunc(tags, sidebyside.IsQuestionMapTag) {
		return read, nil
	}
	if len(tags) != 1 {
		return reply{}, errors.New("the question-map answer has more than one ETag")
	}
	if len(got.QuestionMapState) == 0 {
		return reply{}, errors.New("the question-map ETag has no authenticated state")
	}
	state, err := DecodeJSON(got.QuestionMapState)
	if err != nil {
		return reply{}, errors.New("the authenticated question-map state is malformed")
	}
	if _, ok := state.(map[string]any); !ok {
		return reply{}, errors.New("the authenticated question-map state is not an object")
	}
	read.questionMap = state
	return read, nil
}

// found collects the differences of one part of a request, and the places they are at.
type found struct {
	differences []Difference
	named       map[string]bool
}

func (c *Context) collect() (*found, func(where, l, r string)) {
	into := &found{named: map[string]bool{}}
	return into, func(where, l, r string) {
		into.differences = append(into.differences, Difference{Request: c.request, Where: where, Base: l, Head: r})
		into.named[where] = true
	}
}

// Answers compares what the two sides answered the request.
func (c *Context) Answers(left, right Answer) ([]Difference, error) {
	l, r, err := readReplies(left, right)
	if err != nil {
		return nil, err
	}
	into, differ := c.collect()
	c.heads(l, r, differ)
	lv, lerr := DecodeJSON(left.Body)
	rv, rerr := DecodeJSON(right.Body)
	if lerr != nil || rerr != nil {
		if !c.judged("", "body", func() bool { return c.sameString(string(left.Body), string(right.Body)) }) {
			differ("body", string(left.Body), string(right.Body))
		}
		return into.differences, nil
	}
	c.readFrom(left.Asked, right.Asked, lv, rv)
	out := leftOutMembers
	if members, own := leftOutRouteMembers[c.route]; own {
		out = members
		if l, r := oneState(lv), oneState(rv); l != r {
			differ("body /live (whether it is /stored)", strconv.FormatBool(l), strconv.FormatBool(r))
		}
	}
	c.values(fields{prefix: bodyPrefix, leftOut: out, differ: differ}, "", lv, rv)
	writing(bodyPrefix, left.Body, right.Body, into.named, differ)
	return into.differences, nil
}

func oneState(body any) bool {
	members, _ := body.(map[string]any)
	return Render(members["live"]) == Render(members["stored"])
}

func (c *Context) heads(left, right reply, differ func(where, l, r string)) {
	if left.Status != right.Status {
		differ("status", strconv.Itoa(left.Status), strconv.Itoa(right.Status))
	}
	if left.Refused != "" || right.Refused != "" {
		opened := func(refused string) string {
			if refused == "" {
				return "opened"
			}
			return "refused by the client: " + refused
		}
		differ("the opening of the socket", opened(left.Refused), opened(right.Refused))
	}
	names := map[string]bool{}
	for _, header := range []http.Header{left.Header, right.Header} {
		for name := range header {
			names[http.CanonicalHeaderKey(name)] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		where := "header " + name
		if why, out := traceHeaders[name]; out {
			c.leave("", where, why)
			continue
		}
		l, r := left.Header.Values(name), right.Header.Values(name)
		same := func() bool { return slices.EqualFunc(l, r, c.sameString) }
		switch {
		case name == "Content-Length":
			same = func() bool { return c.sameLength(left.Answer, right.Answer, l, r) }
		case len(l) == 0 || len(r) == 0:
			same = func() bool { return false }
		case leftOutHeaders[name] != "":
			same = func() bool {
				return slices.EqualFunc(l, r, func(l, r string) bool { return isNumber(l) == isNumber(r) }) && c.take(leftOut(leftOutHeaders[name]))
			}
		case timesLeft[name] != "":
			same = func() bool {
				return slices.EqualFunc(l, r, func(l, r string) bool { return c.sameTimeLeft(l, r, left.Asked, right.Asked) })
			}
		case name == "Etag":
			same = func() bool { return len(l) == 1 && len(r) == 1 && c.sameTag(left, right, l[0], r[0]) }
		}
		if !c.judged("", where, same) {
			differ(where, headerText(l), headerText(r))
		}
	}
}

func headerText(values []string) string {
	switch len(values) {
	case 0:
		return Absent
	case 1:
		return values[0]
	}
	return fmt.Sprintf("%d values: %s", len(values), strings.Join(values, ", "))
}

func isNumber(text string) bool {
	_, err := strconv.ParseFloat(text, 64)
	return err == nil
}

// sameLength holds each stated length to the bytes of the side's own body: two bodies that differ by a
// matched id or time can have two lengths, and can lie on either side of the server's write buffer.
func (c *Context) sameLength(left, right Answer, l, r []string) bool {
	switch {
	case bytes.Equal(left.Body, right.Body) || len(l) > 1 || len(r) > 1:
		return slices.Equal(l, r)
	case len(r) == 0:
		return left.size() <= writeBuffer && right.size() > writeBuffer && c.take(aLength)
	case len(l) == 0:
		return right.size() <= writeBuffer && left.size() > writeBuffer && c.take(aLength)
	}
	mine, lerr := strconv.Atoi(l[0])
	theirs, rerr := strconv.Atoi(r[0])
	return lerr == nil && rerr == nil && mine-theirs == left.size()-right.size() && (mine == theirs || c.take(aLength))
}

// sameTag compares two ETags. A tag that digests its own body says nothing the body does not, so where one
// side's does, the other's must; where the two bodies are the same bytes, so are the tags, but on the
// routes whose tag digests more than the body shows.
func (c *Context) sameTag(left, right reply, l, r string) bool {
	if sidebyside.IsQuestionMapTag(l) || sidebyside.IsQuestionMapTag(r) {
		return left.questionMap != nil && right.questionMap != nil && c.sameAny(left.questionMap, right.questionMap) &&
			c.sameString(string(left.QuestionMapAAD), string(right.QuestionMapAAD)) && c.take(aSealedTag)
	}
	shown := len(left.Body) > 0 && len(right.Body) > 0
	digests := strings.TrimPrefix(l, "W/") == digestTag(left.Body)
	if shown && digests != (strings.TrimPrefix(r, "W/") == digestTag(right.Body)) {
		return false
	}
	if l == r {
		return true
	}
	why, more := tagsPastTheBody[c.route]
	switch {
	case shown && digests:
		return c.pairTags(l, r, aBodyTag)
	case !shown || !bytes.Equal(left.Body, right.Body):
		return c.pairTags(l, r, aTag)
	case more:
		return c.pairTags(l, r, Rule{Name: "an ETag that digests more than its body shows", Why: why})
	}
	return false
}

func (c *Context) pairTags(left, right string, rule Rule) bool {
	form := func(tag string) string { return sidebyside.Generated.ReplaceAllString(tag, "*") }
	return len(left) == len(right) && form(left) == form(right) && c.match(left, right) && c.take(rule)
}

func digestTag(body []byte) string {
	sum := sha256.Sum256(body)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}
