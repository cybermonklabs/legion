package sidebyside

import (
	"encoding/json"
	"strconv"
	"time"
)

const lackingAge = "how many seconds the oldest item that lacks a vector has waited"

// Ages are the members of an answer's JSON that hold an age in whole seconds, rounded down, which the
// server counts from its clock when it answers, by their JSON pointer with each array index written *,
// each with what it is the age of.
var Ages = map[string]string{
	"/asks/*/age_seconds":                          "the ask's age in seconds",
	"/total/oldest_lacking_seconds":                lackingAge,
	"/kinds/issue/oldest_lacking_seconds":          lackingAge,
	"/kinds/document_block/oldest_lacking_seconds": lackingAge,
	"/kinds/comment_block/oldest_lacking_seconds":  lackingAge,
	"/kinds/message_block/oldest_lacking_seconds":  lackingAge,
	"/kinds/ask_part/oldest_lacking_seconds":       lackingAge,
}

const AgesMatch = ": the moment it is counted to, by the answer's as_of where it states one and else by the time each side answered, " +
	"must be one moment for a row made before the run, and lie at the same step of the run for a row made in it"

// TimesLeft are the headers that hold the whole milliseconds left until a moment, which the server
// counts from its clock when it answers, each with what ends then.
var TimesLeft = map[string]string{
	"X-Dispatch-Snippet-Validity-Ms": "the milliseconds left until the snippet expires",
}

const TimesLeftMatch = ": the moment it ends, by the time each side answered, must be one moment, or lie as far past the run on both sides, " +
	"give or take how far apart the sides ran a request"

// readFrom sets the moment each side counts the ages of an answer from: the one its as_of states, by the
// clock that stamped the rows, or else some moment between the request and the end of its answer.
func (c *ComparisonContext) readFrom(left, right window, lbody, rbody any) {
	c.readAt, c.slack = [2]window{left, right}, windowSlack
	l, lok := asOf(lbody)
	r, rok := asOf(rbody)
	if lok && rok {
		c.readAt, c.slack = [2]window{{start: l, end: l}, {start: r, end: r}}, 0
	}
}

func asOf(body any) (time.Time, bool) {
	members, _ := body.(map[string]any)
	stated, _ := members["as_of"].(string)
	return parseTime(stated)
}

// sameAge holds two ages to be counted to the same moment of the run (ages).
func (c *ComparisonContext) sameAge(left, right any) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	l, lok := countedTo(c.readAt[base], left)
	r, rok := countedTo(c.readAt[head], right)
	return lok && rok && c.sameMoment(l, r, c.slack)
}

// countedTo is the span that holds the moment an age read within the span at is counted to: the server
// rounds the age down.
func countedTo(at window, age any) (window, bool) {
	number, _ := age.(json.Number)
	seconds, err := number.Int64()
	if err != nil {
		return window{}, false
	}
	back := -time.Duration(seconds) * time.Second
	return window{start: at.start.Add(back - time.Second + time.Nanosecond), end: at.end.Add(back)}, true
}

// sameTimeLeft holds two headers of timesLeft to end at the same moment.
func (c *ComparisonContext) sameTimeLeft(left, right string, lasked, rasked window) bool {
	l, lerr := strconv.ParseInt(left, 10, 64)
	r, rerr := strconv.ParseInt(right, 10, 64)
	if lerr != nil || rerr != nil {
		return false
	}
	ends := func(asked window, left int64) window {
		ahead := time.Duration(left) * time.Millisecond
		return window{start: asked.start.Add(ahead), end: asked.end.Add(ahead + time.Millisecond)}
	}
	return c.sameMoment(ends(lasked, l), ends(rasked, r), windowSlack)
}

// sameMoment holds a span of each side to hold one moment, as sameTime holds two times: the same
// moment before the run, the same step in it, or as far past it. slack is how far apart the clocks the
// two spans are read from may be.
func (c *ComparisonContext) sameMoment(left, right window, slack time.Duration) bool {
	if c.sameStep(left, right) {
		return true
	}
	seeded := c.place(base, left.start).kind == beforeRun && c.place(head, right.start).kind == beforeRun
	past := c.place(base, left.end).kind == beyond && c.place(head, right.end).kind == beyond
	switch meet := !left.start.After(right.end.Add(slack)) && !right.start.After(left.end.Add(slack)); {
	case seeded:
		return meet
	case past:
		return meet || c.lag.known && right.end.Sub(left.start) >= c.lag.low && right.start.Sub(left.end) <= c.lag.top
	}
	return false
}
