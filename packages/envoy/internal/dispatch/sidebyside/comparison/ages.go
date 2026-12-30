package comparison

import (
	"encoding/json"
	"strconv"
	"time"
)

const lackingAge = "how many seconds the oldest item that lacks a vector has waited"

// ages are the members of an answer that hold an age in whole seconds, rounded down, which the server counts
// from its clock when it answers, by their JSON pointer with each array index written *.
var ages = map[string]string{
	"/asks/*/age_seconds":                          "the ask's age in seconds",
	"/total/oldest_lacking_seconds":                lackingAge,
	"/kinds/issue/oldest_lacking_seconds":          lackingAge,
	"/kinds/document_block/oldest_lacking_seconds": lackingAge,
	"/kinds/comment_block/oldest_lacking_seconds":  lackingAge,
	"/kinds/message_block/oldest_lacking_seconds":  lackingAge,
	"/kinds/ask_part/oldest_lacking_seconds":       lackingAge,
}

// timesLeft are the headers that hold the whole milliseconds left until a moment, which the server counts
// from its clock when it answers.
var timesLeft = map[string]string{
	"X-Dispatch-Snippet-Validity-Ms": "the milliseconds left until the snippet expires",
}

var (
	anAge = Rule{Name: "an age in whole seconds", Why: "the moment it is counted to, by the answer's as_of where it states one and else by the time each side answered, " +
		"is one moment for a row made before the run, and lies at the same step of the run for a row made in it"}
	aTimeLeft = Rule{Name: "the milliseconds left until a moment", Why: "the moment it ends, by the time each side answered, is one moment, or passes as a time past the run"}
)

func (c *Context) readFrom(left, right Window, lbody, rbody any) {
	c.readAt, c.slack = [2]Window{left, right}, windowSlack
	l, lok := asOf(lbody)
	r, rok := asOf(rbody)
	if lok && rok {
		c.readAt, c.slack = [2]Window{{Started: l, Finished: l}, {Started: r, Finished: r}}, 0
	}
}

func asOf(body any) (time.Time, bool) {
	members, _ := body.(map[string]any)
	stated, _ := members["as_of"].(string)
	return parseTime(stated)
}

func (c *Context) sameAge(left, right any) bool {
	if left == nil || right == nil {
		return left == nil && right == nil
	}
	l, lok := countedTo(c.readAt[Base], left)
	r, rok := countedTo(c.readAt[Head], right)
	return lok && rok && c.sameMoment(l, r, c.slack) && (Render(left) == Render(right) || c.take(anAge))
}

func countedTo(at Window, age any) (Window, bool) {
	number, _ := age.(json.Number)
	seconds, err := number.Int64()
	if err != nil {
		return Window{}, false
	}
	back := -time.Duration(seconds) * time.Second
	return Window{Started: at.Started.Add(back - time.Second + time.Nanosecond), Finished: at.Finished.Add(back)}, true
}

func (c *Context) sameTimeLeft(left, right string, lasked, rasked Window) bool {
	l, lerr := strconv.ParseInt(left, 10, 64)
	r, rerr := strconv.ParseInt(right, 10, 64)
	if lerr != nil || rerr != nil {
		return false
	}
	ends := func(asked Window, left int64) Window {
		ahead := time.Duration(left) * time.Millisecond
		return Window{Started: asked.Started.Add(ahead), Finished: asked.Finished.Add(ahead + time.Millisecond)}
	}
	return c.sameMoment(ends(lasked, l), ends(rasked, r), windowSlack) && (l == r || c.take(aTimeLeft))
}
