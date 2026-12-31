package rolemailruns

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type hostCall struct {
	what    string
	place   uint64
	at      *at
	number  int
	mood    mood
	decide  func() Answer
	answer  func(Answer) int
	off     bool
	arrived bool
	message int
	begun   int
	gap     uint64
	turn    int
	endsAt  time.Time
	swept   bool
}

func (c *hostCall) laterThan(x *hostCall) bool {
	return c.behind(x) && (c.gap == 0 && x.gap == 0 || c.turn > x.turn)
}

// isLowerAfterLoss says that c was stored after a loss of the mail that x is from before, under a lower number: a library that reads anew can't tell which came first.
func (c *hostCall) isLowerAfterLoss(x *hostCall) bool {
	const seq = 1<<(lossBits+1) - 1
	return c.place>>(lossBits+1) > x.place>>(lossBits+1) && c.place&seq <= x.place&seq
}

func placeOf(seq uint64) uint64 { return 2 * seq }

func behind(seq uint64) uint64 { return placeOf(seq) + 1 }

func (c *hostCall) behind(x *hostCall) bool { return byPlace(c, x) > 0 }

func byPlace(x, y *hostCall) int {
	return cmp.Or(cmp.Compare(x.place, y.place), cmp.Compare(x.turn, y.turn))
}

type answered struct {
	message int
	answer  Answer
}

// Handle gives the host one message. The call carries number, how many "not now"s of the role the library
// had taken in when it started, and answer gives that count back. It returns false where the giving itself
// fails: the host has nothing, answer is not called, and the library counts a "not now".
func (o *Outside) Handle(r Role, c native.RoleMailCopy, number int, answer func(Answer) int) bool {
	w := o.world
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return true
	}
	l := w.letter(r)
	i := -1
	if l != "" {
		i = slices.IndexFunc(w.of[l].mail, func(m *stored) bool { return m.copy.Copy == c.Copy })
	}
	if i < 0 {
		w.fail("the limits", "the host gets a message that role %s never had", r)
		return true
	}
	m := w.of[l].mail[i]
	w.say("host gets %s with %d", m.name, number)
	w.judgeHandle(l, m, c)
	return w.host(o, l, &hostCall{what: m.name, message: m.number, place: placeOf(m.at()), number: number, answer: answer, mood: moods[m.kind], decide: func() Answer {
		switch {
		case w.record[m.name] == Handled:
			return HandledBefore
		case m.kind == "refused":
			w.record[m.name] = Never
			return Never
		}
		w.judgeShown(l, m)
		w.record[m.name] = Handled
		return Handled
	}})
}

// Gap tells the host that mail of the role expired or can have been lost, last at the time at.
func (o *Outside) Gap(r Role, at uint64, number int, answer func(Answer) int) bool {
	w := o.world
	w.mu.Lock()
	defer w.mu.Unlock()
	if o != w.out {
		return true
	}
	l := w.letter(r)
	if l == "" {
		w.fail("the limits", "the host gets a gap of %s, which is no role of the file", r)
		return true
	}
	w.say("host gets a gap of %s with %d", l, number)
	key := gapName(l, at)
	w.judgeGap(l, key, at)
	gap, known := w.of[l].gapsKnown[at]
	place := behind(gap.bound)
	for _, x := range slices.Concat(w.of[l].open, w.of[l].underWay) {
		place = max(place, x.place|1)
		if !gap.came && x.gap == 0 && w.firstPages[x.what] < w.firstPages[key] {
			gap.bound = max(gap.bound, x.place/2)
		}
	}
	gap.came = true
	if known {
		w.of[l].gapsKnown[at] = gap
	}
	return w.host(o, l, &hostCall{what: key, gap: at, place: place, number: number, answer: answer, mood: mood{takes: 1, off: 1}, decide: func() Answer {
		w.of[l].savedHere = append(w.of[l].savedHere, at)
		w.of[l].gapsSaved = append(w.of[l].gapsSaved, at)
		return Handled
	}})
}

type mood struct {
	takes seconds
	off   int
	fails bool
}

var moods = map[string]mood{
	"plain": {takes: 1}, "hidden": {takes: 1}, "refused": {takes: 1}, "broken": {takes: 1}, "newer": {takes: 1},
	"long":     {takes: 40},
	"put_off":  {takes: 1, off: 2},
	"off_late": {takes: 6.2, off: 1},
	"fails":    {takes: 1, off: 2, fails: true},
}

func (w *world) host(o *Outside, l string, c *hostCall) bool {
	c.at = w.fault("host", l)
	w.of[l].turns++
	c.begun, c.turn = w.of[l].begun, w.of[l].turns
	w.judgeStart(l, c)
	switch {
	case w.meets(c.at, "host_not_given"):
		w.say("the host does not get %s", c.what)
		if _, waits := w.of[l].unhanded[c.what]; waits {
			w.of[l].unhanded[c.what] = time.Now()
		}
		c.begun, w.untaken[c.what] = w.of[l].begun, true
		w.judgeTaken(l, c, NotNow)
		return false
	case w.asked[c.what] >= c.mood.off && !w.recorded(l, c):
		w.mayFail(o, l, c)
	}
	w.of[l].open = append(w.of[l].open, c)
	delete(w.of[l].unhanded, c.what)
	w.later(w.data.World.ArrivesAfter[l].d(), func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if o == w.out && slices.Contains(w.of[l].open, c) {
			w.arrives(o, l, c)
		}
	})
	return true
}

func (w *world) mayFail(o *Outside, l string, c *hostCall) {
	own, fails := c.mood, mood{takes: 1, off: w.asked[c.what] + 1, fails: true}
	due := c.at.due.Fault.Name == "host_fails" && w.isDue(c.at.due)
	if due {
		w.acted[c.at.due.Call]++
		c.mood = fails
	}
	w.later(w.data.World.ArrivesAfter[l].d()+fails.takes.d()-time.Microsecond, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if due {
			w.acted[c.at.due.Call]--
		}
		if o == w.out && !w.isPutOffNow(l, c) && !c.swept && (!due || slices.Contains(w.of[l].open, c)) {
			w.meets(c.at, "host_fails")
		} else if due {
			c.mood = own
		}
	})
}

func (w *world) isPutOffNow(l string, c *hostCall) bool {
	return slices.ContainsFunc(w.of[l].open, func(x *hostCall) bool {
		at := w.of[l].worksUntil
		if x.mood.fails {
			at = x.endsAt
		}
		return x.arrived && c.behind(x) && w.asked[x.what] < x.mood.off && w.record[x.what] == "" && at.Sub(time.Now()).Abs() < time.Millisecond
	})
}

func (w *world) arrives(o *Outside, l string, c *hostCall) {
	c.arrived = true
	if w.run.Stuck == "host "+l {
		return
	}
	switch {
	case c.number < w.of[l].back:
		w.later(0, func() {
			w.mu.Lock()
			w.putOff(o, l, []*hostCall{c})
		})
	case w.fails(c):
		c.endsAt = time.Now().Add(c.mood.takes.d())
		w.later(c.mood.takes.d(), func() {
			w.mu.Lock()
			if !c.mood.fails {
				w.mu.Unlock()
				return
			}
			if w.isOpen(l, c.what) {
				w.asked[c.what]++
			}
			w.putOff(o, l, append([]*hostCall{c}, w.behind(l, c)...))
		})
	default:
		w.work(o, l)
	}
}

func (w *world) behind(l string, c *hostCall) []*hostCall {
	var out []*hostCall
	for _, x := range w.of[l].open {
		if x.arrived && x.behind(c) {
			out = append(out, x)
		}
	}
	return out
}

func (w *world) row(l string) []*hostCall {
	row := slices.SortedFunc(slices.Values(w.of[l].open), byPlace)
	row = slices.DeleteFunc(row, func(c *hostCall) bool { return !c.arrived })
	row = slices.DeleteFunc(row, func(c *hostCall) bool {
		return slices.ContainsFunc(w.of[l].underWay, func(x *hostCall) bool { return c.behind(x) })
	})
	if i := slices.IndexFunc(row, w.fails); i >= 0 {
		row = row[:i]
	}
	return row
}

func (w *world) fails(c *hostCall) bool {
	return c.mood.fails && w.asked[c.what] < c.mood.off && w.record[c.what] == ""
}

func (w *world) work(o *Outside, l string) {
	open := w.row(l)
	if w.of[l].working || len(open) == 0 {
		return
	}
	w.of[l].working = true
	first := open[0]
	w.of[l].worksUntil = time.Now().Add(first.mood.takes.d())
	w.later(first.mood.takes.d(), func() {
		w.mu.Lock()
		if o != w.out {
			w.mu.Unlock()
			return
		}
		w.of[l].working = false
		row := w.row(l)
		off := false
		for _, c := range row {
			if !off && !c.mood.fails && w.asked[c.what] < c.mood.off && w.record[c.what] == "" {
				w.asked[c.what]++
				off = true
			}
			c.off = off
		}
		w.answers(o, l, row)
	})
}

func (w *world) putOff(o *Outside, l string, calls []*hostCall) {
	if o != w.out {
		w.mu.Unlock()
		return
	}
	calls = slices.DeleteFunc(calls, func(c *hostCall) bool { return !slices.Contains(w.of[l].open, c) })
	for _, c := range calls {
		c.off, c.swept = true, true
	}
	w.answers(o, l, calls)
}

func (w *world) recorded(l string, c *hostCall) bool {
	return w.record[c.what] != "" || c.gap != 0 && slices.Contains(w.of[l].gapsSaved, c.gap)
}

func (w *world) answers(o *Outside, l string, calls []*hostCall) {
	for _, c := range calls {
		if !w.recorded(l, c) && w.meets(c.at, "crash_before_record") {
			w.mu.Unlock()
			w.crash()
			return
		}
		a := NotNow
		if !c.off {
			a = c.decide()
		} else if w.record[c.what] == "" {
			w.waits[c.what] = c.gap == 0
			w.untaken[c.what] = true
		}
		w.say("host answers %s: %s", c.what, a)
		w.decidedAt[c.what] = time.Now()
		w.of[l].answers = append(w.of[l].answers, answered{c.message, a})
		if w.recorded(l, c) && w.meets(c.at, "crash_after_record") {
			w.mu.Unlock()
			w.crash()
			return
		}
		w.of[l].open = slices.DeleteFunc(slices.Clone(w.of[l].open), func(x *hostCall) bool { return x == c })
		if a == NotNow {
			w.of[l].underWay = append(w.of[l].underWay, c)
		}
		w.of[l].onWay++
		w.later(w.data.World.TakenInAfter[l].d(), func() {
			w.mu.Lock()
			if o != w.out {
				w.mu.Unlock()
				return
			}
			w.of[l].onWay--
			w.judgeTaken(l, c, a)
			w.mu.Unlock()
			number := c.answer(a)
			w.mu.Lock()
			w.of[l].underWay = slices.DeleteFunc(slices.Clone(w.of[l].underWay), func(x *hostCall) bool { return x == c })
			if o != w.out || a != NotNow {
				w.mu.Unlock()
				return
			}
			w.judgeBack(l, c, number)
			w.of[l].back = number
			w.putOff(o, l, slices.DeleteFunc(w.behind(l, c), func(x *hostCall) bool { return x.number >= number }))
		})
	}
	w.work(o, l)
	w.mu.Unlock()
}

// Tell is a word of the library to its host about a role.
func (o *Outside) Tell(r Role, t Told) {
	w := o.world
	w.mu.Lock()
	defer w.mu.Unlock()
	l := w.letter(r)
	if o != w.out || l == "" {
		return
	}
	w.say("host is told: %s %s", l, t)
	w.judgeTold(l, t)
	if t == ToldNewer || t == ToldSilent {
		return
	}
	if t != ToldHeld && w.run.Stuck != "host "+l {
		row := slices.DeleteFunc(slices.Clone(w.of[l].open), func(c *hostCall) bool { return !c.arrived })
		w.later(0, func() {
			w.mu.Lock()
			w.putOff(o, l, row)
		})
	}
	w.of[l].told, w.of[l].toldAt = t, time.Now()
}

func (w *world) hostAnswers() map[string]string {
	out := map[string]string{}
	for l, r := range w.of {
		if len(r.answers) > 0 {
			out[l] = inWords(l, r.answers)
		}
	}
	return out
}

func gapName(l string, at uint64) string { return fmt.Sprintf("gap %s %d", l, at) }

func inWords(l string, all []answered) string {
	var parts []string
	for len(all) > 0 {
		first, n := all[0], 1
		for first.message > 0 && n < len(all) && all[n].message == first.message+n && all[n].answer == first.answer {
			n++
		}
		switch {
		case first.message == 0:
			parts = append(parts, fmt.Sprintf("gap %s", first.answer))
		case n == 1:
			parts = append(parts, fmt.Sprintf("%s%d %s", l, first.message, first.answer))
		default:
			parts = append(parts, fmt.Sprintf("%s%d-%s%d %s", l, first.message, l, first.message+n-1, first.answer))
		}
		all = all[n:]
	}
	return strings.Join(parts, ", ")
}
