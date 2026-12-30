package comparison

import (
	"math"
	"regexp"
	"sort"
	"strings"
	"time"
)

const windowSlack = 50 * time.Millisecond

// SetWindow records the time side s spent on the request at index at, through its settle.
func (c *Context) SetWindow(s Side, at int, span Window) {
	for len(c.windows[s]) <= at {
		c.windows[s] = append(c.windows[s], Window{})
	}
	c.windows[s][at] = span
}

// SetBootWindow records the time side s took to start, through its first settle.
func (c *Context) SetBootWindow(s Side, span Window) {
	c.boot[s] = span
}

func (c *Context) windowOf(s Side) (Window, bool) {
	if c.request < 0 || c.request >= len(c.windows[s]) {
		return Window{}, false
	}
	span := c.windows[s][c.request]
	return span, !span.Started.IsZero()
}

// Spans answers the boot and request windows, for the run's record.
func (c *Context) Spans() map[string]any {
	spans := map[string]any{}
	for which := range c.windows {
		requests := make([][2]time.Time, len(c.windows[which]))
		for k, span := range c.windows[which] {
			requests[k] = [2]time.Time{span.Started, span.Finished}
		}
		spans[Side(which).String()] = map[string]any{"boot": [2]time.Time{c.boot[which].Started, c.boot[which].Finished}, "requests": requests}
	}
	return spans
}

type placeKind int

const (
	beforeRun placeKind = iota
	during
	between
	beyond
)

type place struct {
	kind placeKind
	at   int
}

func (c *Context) place(s Side, t time.Time) place {
	if boot := c.boot[s]; !boot.Started.IsZero() && !t.Before(boot.Started.Add(-windowSlack)) && !t.After(boot.Finished.Add(windowSlack)) {
		return place{kind: during, at: AtBoot}
	}
	spans := c.windows[s]
	if len(spans) == 0 || t.Before(spans[0].Started.Add(-windowSlack)) {
		return place{kind: beforeRun}
	}
	last := max(sort.Search(len(spans), func(k int) bool {
		return spans[k].Started.IsZero() || t.Before(spans[k].Started)
	})-1, 0)
	switch {
	case !t.After(spans[last].Finished.Add(windowSlack)):
		return place{kind: during, at: last}
	case last+1 < len(spans) && !spans[last+1].Started.IsZero():
		return place{kind: between, at: last}
	}
	return place{kind: beyond}
}

func (p place) rank() int {
	switch p.kind {
	case beforeRun:
		return 2*AtBoot - 1
	case during:
		return 2 * p.at
	case between:
		return 2*p.at + 1
	}
	return math.MaxInt
}

func (c *Context) sameTime(left, right time.Time) bool {
	if left.Equal(right) {
		return true
	}
	moments := [2]int64{left.UnixMilli(), right.UnixMilli()}
	if c.agreed[moments] {
		return c.take(aLaterTime)
	}
	l, r := c.place(Base, left), c.place(Head, right)
	switch {
	case l.kind == beyond && r.kind == beyond:
		if !c.samePast(Window{left, left}, Window{right, right}) {
			return false
		}
		if !c.probing {
			c.agreed[moments] = true
		}
		return c.take(aLaterTime)
	case l.kind == beforeRun || r.kind == beforeRun || l.kind == beyond || r.kind == beyond:
		return false
	case l == r:
		if l.kind == during && l.at != AtBoot && !c.probing {
			c.steps[right.Sub(left).Milliseconds()] = true
		}
		return c.take(aTime)
	}
	return l.at != AtBoot && r.at != AtBoot && c.behindRequest(left, right)
}

// samePast is for a moment past the run that lies somewhere in left on the base and in right on the head:
// whether the two can lie as far apart as the sides ran the request under comparison, or as two times both
// made at one request before. A time that an earlier request made has passed there (agreed).
func (c *Context) samePast(left, right Window) bool {
	low, top := right.Started.Sub(left.Finished), right.Finished.Sub(left.Started)
	l, lok := c.windowOf(Base)
	r, rok := c.windowOf(Head)
	if lok && rok && top >= r.Started.Sub(l.Finished)-windowSlack && low <= r.Finished.Sub(l.Started)+windowSlack {
		return true
	}
	for step := range c.steps {
		if apart := time.Duration(step) * time.Millisecond; low-time.Millisecond <= apart && apart <= top+time.Millisecond {
			return true
		}
	}
	for moments := range c.agreed {
		if left.holds(time.UnixMilli(moments[Base])) && right.holds(time.UnixMilli(moments[Head])) {
			return true
		}
	}
	return false
}

func (w Window) holds(t time.Time) bool {
	return !t.Before(w.Started.Truncate(time.Millisecond)) && !t.After(w.Finished)
}

func (c *Context) behindRequest(left, right time.Time) bool {
	lw, lok := c.windowOf(Base)
	rw, rok := c.windowOf(Head)
	if !lok || !rok || !left.Before(lw.Started) || !right.Before(rw.Started) {
		return false
	}
	apart := lw.Started.Sub(left) - rw.Started.Sub(right)
	spread := max(lw.Finished.Sub(lw.Started), rw.Finished.Sub(rw.Started)) + windowSlack
	return apart >= -spread && apart <= spread && c.take(aPastTime)
}

func (c *Context) sameSecond(left, right time.Time) bool {
	const second = time.Second - time.Nanosecond
	l, r := Window{left, left.Add(second)}, Window{right, right.Add(second)}
	if c.sameStep(l, r) || c.pastRun(l, r) && c.samePast(l, r) {
		return c.take(aWholeSecond)
	}
	return false
}

func (c *Context) sameStep(left, right Window) bool {
	from := max(c.place(Base, left.Started).rank(), c.place(Head, right.Started).rank())
	to := min(c.place(Base, left.Finished).rank(), c.place(Head, right.Finished).rank())
	return from <= to && to > place{kind: beforeRun}.rank() && from < place{kind: beyond}.rank()
}

func (c *Context) pastRun(left, right Window) bool {
	return c.place(Base, left.Finished).kind == beyond && c.place(Head, right.Finished).kind == beyond
}

func (c *Context) sameMoment(left, right Window, slack time.Duration) bool {
	if c.sameStep(left, right) {
		return true
	}
	meet := !left.Started.After(right.Finished.Add(slack)) && !right.Started.After(left.Finished.Add(slack))
	if c.place(Base, left.Started).kind == beforeRun && c.place(Head, right.Started).kind == beforeRun {
		return meet
	}
	return c.pastRun(left, right) && (meet || c.samePast(left, right))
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

var timeForm = regexp.MustCompile(`^[0-9-]+(.)[0-9:]+(\.[0-9]+)?(.*)$`)

// sameTimeText compares two texts that each name a time, by the time and by the form it is written in.
func (c *Context) sameTimeText(left, right string) bool {
	if left == right {
		return true
	}
	l, lok := parseTime(left)
	r, rok := parseTime(right)
	if !lok || !rok || l.Equal(r) || !sameTimeForm(left, right) {
		return false
	}
	return c.sameTime(l, r) || !strings.Contains(left, ".") && c.sameSecond(l, r)
}

// sameTimeForm is whether two times are written in one form. A form that drops a fraction's last zeros
// writes fractions of several lengths, and none that ends in a zero.
func sameTimeForm(left, right string) bool {
	l, r := timeForm.FindStringSubmatch(left), timeForm.FindStringSubmatch(right)
	if l == nil || r == nil || l[1] != r[1] || l[3] != r[3] || (l[2] == "") != (r[2] == "") {
		return false
	}
	return len(l[2]) == len(r[2]) || !strings.HasSuffix(l[2], "0") && !strings.HasSuffix(r[2], "0")
}
