package nativeclient

import (
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	changedElsewhere = "changed_elsewhere"
	takenOnByMove    = "move"
)

type followChange struct {
	topic  string
	ends   bool
	number uint64
	since  time.Time
	at     time.Time
	told   bool
}

type followed struct {
	topics       []string
	leaves       map[string][]string
	takenOff     map[string]string
	leftOut      uint64
	leftOutSince uint64
	path         string
}

type followAnswer struct {
	topic   string
	ends    bool
	number  uint64
	refused *native.SessionTopicRefusal
}

type followNews struct {
	number   uint64
	gone     bool
	list     *followed
	takenOn  map[string]string
	answered []followAnswer
	waits    []followChange
}

type followLimits struct {
	putOff, repeat, repeatMost, stalled time.Duration
	spread                              func(time.Duration) time.Duration
}

type followWait struct {
	topic string
	since time.Time
}

type followDue struct {
	list     *native.SessionListRequest
	news     *followNews
	asksHost bool
	waits    []followWait
	refused  string
}

type followNeed struct {
	is    bool
	since uint64
}

func (n *followNeed) paidBy(call uint64) {
	if call > n.since {
		n.is = false
	}
}

type followSent struct {
	topics  []string
	isWhole bool
	base    *native.SessionListBase
	changes []uint64
	saved   []string
	ends    bool
}

type follows struct {
	limits followLimits
	online bool

	fresh  bool
	ready  bool
	listed bool
	first  listNumber
	base   *native.SessionListBase
	listID string
	log    string
	left   map[string]bool
	signs  followNeed
	owes   followNeed

	asksHost bool
	asked    bool
	hasWhole bool
	whole    []string

	changes  []*followChange
	numbers  uint64
	oneByOne bool
	saved    []string
	added    []string

	call       boxCall
	calls      uint64
	sent       followSent
	signing    bool
	answers    uint64
	mailless   int
	refusal    string
	refusedNow bool

	known  followed
	latest followed
	news   []*followNews
	given  bool
	newsAt time.Time

	ending, ended bool
}

func newFollows(limits followLimits, fresh bool, saved followed, changes []followChange) *follows {
	f := &follows{
		limits: limits, fresh: fresh, left: map[string]bool{}, known: saved, latest: saved, signs: followNeed{is: true}, owes: followNeed{is: true},
	}
	for _, c := range changes {
		f.numbers = max(f.numbers, c.number)
		f.changes = append(f.changes, &c)
	}
	return f
}

func (f *follows) connect(changed bool, now time.Time) {
	f.online = true
	f.call.connected(now)
	if changed {
		f.listed, f.first = false, listNumber{}
		f.owes = followNeed{is: true, since: f.calls}
	}
}

func (f *follows) disconnect() {
	f.online = false
	f.call.number = 0
}

func (f *follows) pending(topic string) *followChange {
	at := slices.IndexFunc(f.changes, func(c *followChange) bool { return c.topic == topic })
	if at < 0 {
		return nil
	}
	return f.changes[at]
}

func (f *follows) wishes(topic string, ends bool, now time.Time) (number uint64) {
	if f.ending {
		return 0
	}
	f.numbers++
	f.changes = slices.DeleteFunc(f.changes, func(c *followChange) bool { return c.topic == topic })
	f.changes = append(f.changes, &followChange{topic: topic, ends: ends, number: f.numbers, since: now})
	f.saved = slices.DeleteFunc(f.saved, func(t string) bool { return t == topic })
	return f.numbers
}

func (f *follows) hostList(topics []string, known bool, now time.Time) {
	if !f.asksHost {
		return
	}
	f.asksHost = false
	if known {
		f.known.topics = topics
		f.sendsWhole(topics, now)
		return
	}
	f.tell(followNews{gone: true})
}

func (f *follows) sendsWhole(topics []string, now time.Time) {
	f.hasWhole, f.whole = true, topics
	f.call.at = now
}

func (f *follows) signInAgain() {
	if f.log != "" {
		f.left[f.log] = true
	}
	f.base, f.listed, f.first, f.log = nil, false, listNumber{}, ""
	f.signs, f.owes = followNeed{true, f.calls}, followNeed{true, f.calls}
}

func (f *follows) otherLog(id string) {
	if f.log != "" && id != f.log && !f.left[id] {
		f.signInAgain()
	}
}

func (f *follows) mailHasNoList(now time.Time) {
	f.owes = followNeed{true, f.calls}
	f.call.at = now.Add(f.limits.spread(doubled(f.limits.repeat, f.mailless, f.limits.repeatMost)))
	f.mailless++
}

func (f *follows) mailCame() { f.mailless = 0 }

func (f *follows) end(now time.Time) {
	f.ending, f.changes, f.saved, f.news, f.given = true, nil, nil, nil, false
	f.asksHost, f.hasWhole, f.whole = false, false, nil
	f.ended = f.listID == "" && !f.signing
	if f.call.number == 0 && !f.call.named {
		f.call.at = now
	}
}

func (f *follows) isWanted(now time.Time) bool {
	switch {
	case f.ending:
		return !f.ended
	case f.asksHost || slices.ContainsFunc(f.news, func(n *followNews) bool { return n.gone }):
		return false
	}
	return f.signs.is || f.owes.is || len(f.saved) > 0 || slices.ContainsFunc(f.changes, func(c *followChange) bool { return !now.Before(c.at) })
}

func (f *follows) next(now time.Time) (due followDue) {
	if f.asksHost && !f.asked && len(f.news) == 0 {
		due.asksHost, f.asked = true, true
	}
	for _, c := range f.changes {
		if !c.told && !now.Before(c.since.Add(f.limits.stalled)) {
			c.told = true
			due.waits = append(due.waits, followWait{c.topic, c.since})
		}
	}
	if f.refusedNow {
		due.refused, f.refusedNow = f.refusal, false
	}
	if len(f.news) > 0 && !f.given && !now.Before(f.newsAt) {
		f.given = true
		due.news = f.compared(*f.news[0])
	}
	if f.online && f.call.isDue(now) && (f.call.number != 0 || f.isWanted(now)) {
		due.list = f.request(now)
	}
	return due
}

func (f *follows) request(now time.Time) *native.SessionListRequest {
	f.calls++
	f.call.goes(f.calls, now, f.limits.repeat, f.limits.repeatMost, f.limits.spread)
	r := &native.SessionListRequest{RequestID: callID(f.calls)}
	f.sent = followSent{base: f.base}
	if f.ending && !f.signing {
		r.End, f.sent.ends = f.listID, true
		return r
	}
	r.Start, r.Base, r.NewSession = f.signs.is || f.ending, f.base, f.fresh
	if r.Start {
		r.PathChangeSaved, f.signing = f.known.path, true
	}
	if f.hasWhole {
		r.Whole, r.Add = true, slices.Clone(f.whole)
		f.sent.isWhole = true
	} else if f.signs.is || f.owes.is {
		return r
	}
	ends := f.oneByOne && slices.ContainsFunc(f.changes, func(c *followChange) bool { return c.ends })
	for _, c := range f.changes {
		switch {
		case f.hasWhole && c.ends:
			r.Add = slices.DeleteFunc(r.Add, func(t string) bool { return t == c.topic })
		case f.hasWhole:
			if !slices.Contains(r.Add, c.topic) {
				r.Add = append(r.Add, c.topic)
			}
		case now.Before(c.at):
			continue
		case c.ends:
			r.Remove = append(r.Remove, c.topic)
		case f.oneByOne && (ends || len(r.Add) > 0):
			continue
		default:
			r.Add = append(r.Add, c.topic)
		}
		f.sent.changes = append(f.sent.changes, c.number)
	}
	if !f.hasWhole {
		r.Saved = slices.Clone(f.saved)
	}
	f.sent.topics, f.sent.saved = r.Add, r.Saved
	return r
}

func (f *follows) answered(number uint64, a *native.SessionCallAnswer[native.SessionListResult], now time.Time) {
	if a == nil || !f.call.ends(number) {
		return
	}
	f.answers++
	if a.Refusal != nil {
		f.isRefused(*a.Refusal, now)
		return
	}
	f.refusal, f.signing = "", false
	paused := f.call
	f.call = boxCall{at: now}
	switch r := a.Result; r.Status {
	case native.SessionListStatusStored:
		f.isStored(number, r, now)
	case native.SessionListStatusChanged:
		if b := f.sent.base; b != nil && *b == r.List.SessionListBase {
			f.call = paused
		}
		if f.log != "" && f.log != r.List.LogID {
			f.signInAgain()
		}
		f.takes(r.List)
		f.hears(r.List, nil)
		if f.sent.isWhole {
			var alone []followChange
			for _, topic := range f.sent.topics {
				if !slices.Contains(r.List.Topics, topic) && f.pending(topic) == nil {
					f.wishes(topic, false, now)
					alone = append(alone, *f.pending(topic))
				}
			}
			f.hasWhole, f.whole = false, nil
			f.tell(followNews{waits: alone})
		}
	case native.SessionListStatusNoList:
		f.signInAgain()
		if f.sent.isWhole {
			f.call = paused
			return
		}
		f.asksHost, f.asked = !f.ending, false
		f.ended = f.ending
	case native.SessionListStatusEnded:
		f.ended = f.sent.ends
	}
}

func (f *follows) isRefused(r native.SessionCallRefusal, now time.Time) {
	if r.Code == native.SessionCallRefusalListTooLarge && len(f.sent.topics) > 0 && !f.sent.isWhole {
		f.call = boxCall{at: now}
		if len(f.sent.topics) > 1 {
			f.oneByOne = true
			return
		}
		at := slices.IndexFunc(f.changes, func(c *followChange) bool { return !c.ends && slices.Contains(f.sent.changes, c.number) })
		if at < 0 {
			return
		}
		c := f.changes[at]
		f.changes = slices.Delete(f.changes, at, at+1)
		f.tell(followNews{answered: []followAnswer{{c.topic, false, c.number, &native.SessionTopicRefusal{Topic: c.topic, Reason: r.Code}}}})
		return
	}
	f.call.refused(r, now, f.limits.spread)
	if f.call.beat && f.refusal != r.Code {
		f.refusal, f.refusedNow = r.Code, true
	}
}

func (f *follows) isStored(number uint64, r *native.SessionListResult, now time.Time) {
	f.takes(r.List)
	if !f.listed {
		f.first = listNumber{f.log, r.List.ListSeq}
	}
	f.signs.paidBy(number)
	f.owes.paidBy(number)
	f.fresh, f.ready, f.listed = false, true, !f.signs.is
	f.saved = slices.DeleteFunc(f.saved, func(t string) bool { return slices.Contains(f.sent.saved, t) })
	news := followNews{}
	refusals := map[string]*native.SessionTopicRefusal{}
	for _, no := range r.Refused {
		refusals[no.Topic] = &no
	}
	var later []string
	var again time.Time
	if r.Later != nil {
		later, again = r.Later.Topics, now.Add(f.limits.spread(waitOf(r.Later.RetryAfterMs).wait))
	}
	f.changes = slices.DeleteFunc(f.changes, func(c *followChange) bool {
		if !slices.Contains(f.sent.changes, c.number) {
			return false
		}
		if !c.ends && slices.Contains(later, c.topic) {
			c.at = again
			return false
		}
		news.answered = append(news.answered, followAnswer{c.topic, c.ends, c.number, refusals[c.topic]})
		return true
	})
	if f.sent.isWhole {
		for _, topic := range f.sent.topics {
			switch {
			case f.pending(topic) != nil || slices.ContainsFunc(news.answered, func(a followAnswer) bool { return a.topic == topic }):
			case slices.Contains(later, topic):
				f.wishes(topic, false, now)
				c := f.pending(topic)
				c.at = again
				news.waits = append(news.waits, *c)
			case refusals[topic] != nil:
				news.answered = append(news.answered, followAnswer{topic: topic, refused: refusals[topic]})
			}
		}
		f.hasWhole, f.whole = false, nil
	}
	if !slices.ContainsFunc(f.changes, func(c *followChange) bool { return !c.ends }) {
		f.oneByOne = false
	}
	f.added = r.Added
	f.confirms()
	f.hears(r.List, r)
	f.tell(news)
}

func (f *follows) confirms() {
	for _, t := range f.added {
		if slices.Contains(f.known.topics, t) && f.pending(t) == nil && !slices.Contains(f.saved, t) {
			f.saved = append(f.saved, t)
		}
	}
}

func (f *follows) takes(l *native.SessionList) {
	f.log, f.listID, f.base = l.LogID, l.ListID, &l.SessionListBase
	f.falls(l.ListSeq)
}

func (f *follows) falls(seq uint64) {
	if f.listed {
		f.first.seq = min(f.first.seq, seq)
	}
}

func reasons(takenOff map[string][]string) map[string]string {
	by := map[string]string{}
	for reason, topics := range takenOff {
		for _, t := range topics {
			by[t] = reason
		}
	}
	return by
}

func (f *follows) hears(l *native.SessionList, r *native.SessionListResult) {
	has := followed{
		topics: l.Topics, leaves: map[string][]string{}, takenOff: reasons(l.TakenOff),
		leftOut: l.LeftOut, leftOutSince: l.LeftOutSince, path: f.latest.path,
	}
	for _, gap := range l.LeavesOut {
		has.leaves[gap.Topic] = gap.What
	}
	if r != nil && r.PathChangeSaved != "" {
		has.path = r.PathChangeSaved
	}
	f.isTold(has)
}

func (f *follows) isTold(has followed) {
	maps.DeleteFunc(f.known.takenOff, func(t, _ string) bool { return has.takenOff[t] == "" })
	for t, reason := range has.takenOff {
		if f.known.takenOff[t] == reason && f.pending(t) == nil && !slices.Contains(f.saved, t) {
			f.saved = append(f.saved, t)
		}
	}
	isNews := !f.latest.isLike(has)
	f.latest = has
	if isNews {
		f.tell(followNews{list: &has})
	}
}

func (h followed) isLike(o followed) bool {
	return slices.Equal(slices.Sorted(slices.Values(h.topics)), slices.Sorted(slices.Values(o.topics))) &&
		maps.EqualFunc(h.leaves, o.leaves, slices.Equal) && !hasMore(o.takenOff, h.takenOff) &&
		h.leftOut == o.leftOut && h.leftOutSince == o.leftOutSince && h.path == o.path
}

func hasMore(a, than map[string]string) bool {
	for t, reason := range a {
		if than[t] != reason {
			return true
		}
	}
	return false
}

func (f *follows) tell(n followNews) {
	if f.ending || n.list == nil && len(n.answered) == 0 && len(n.waits) == 0 && !n.gone {
		return
	}
	last := len(f.news) - 1
	if last < 0 || last == 0 && f.given || n.gone || f.news[last].gone {
		f.numbers++
		n.number = f.numbers
		f.news = append(f.news, &n)
		return
	}
	if n.list != nil {
		f.news[last].list = n.list
	}
	f.news[last].answered = append(f.news[last].answered, n.answered...)
	f.news[last].waits = append(f.news[last].waits, n.waits...)
}

func (f *follows) compared(n followNews) *followNews {
	if n.list == nil {
		return &n
	}
	list := *n.list
	list.takenOff, n.takenOn = maps.Clone(list.takenOff), map[string]string{}
	told := slices.Clone(f.known.topics)
	for _, a := range n.answered {
		told = slices.DeleteFunc(told, func(t string) bool { return t == a.topic })
		if !a.ends && a.refused == nil {
			told = append(told, a.topic)
		}
	}
	for _, t := range told {
		if !slices.Contains(list.topics, t) && list.takenOff[t] == "" && f.pending(t) == nil {
			list.takenOff[t] = changedElsewhere
		}
	}
	for _, t := range list.topics {
		switch {
		case slices.Contains(told, t) || f.pending(t) != nil:
		case slices.Contains(f.added, t):
			n.takenOn[t] = takenOnByMove
		default:
			n.takenOn[t] = changedElsewhere
		}
	}
	n.list = &list
	return &n
}

func (f *follows) isSaved(number uint64, now time.Time) {
	if !f.given || f.news[0].number != number {
		return
	}
	n := f.news[0]
	f.news, f.given = f.news[1:], false
	if n.gone {
		f.known, f.latest = followed{path: f.known.path}, followed{path: f.latest.path}
		f.sendsWhole(nil, now)
		return
	}
	if n.list != nil {
		f.known = *n.list
		f.known.takenOff = maps.Clone(n.list.takenOff)
		f.confirms()
		f.isTold(f.latest)
	}
}

func (f *follows) isPutOff(number uint64, now time.Time) {
	if f.given && f.news[0].number == number {
		f.given, f.newsAt = false, now.Add(f.limits.putOff)
	}
}

type followBeat struct {
	list     listNumber
	takenOff map[string][]string
	names    bool
	answers  uint64
}

func (f *follows) beats(h followBeat, now time.Time) {
	if !f.online || f.ended {
		return
	}
	if f.call.beat {
		f.call.beat, f.call.at = false, now
	}
	if f.ending || f.base == nil || h.answers != f.answers {
		return
	}
	switch {
	case h.list.logID != f.log:
		f.otherLog(h.list.logID)
		return
	case h.list.seq == 0:
		f.signInAgain()
		return
	case h.list.seq < f.base.ListSeq:
		f.base = &native.SessionListBase{LogID: f.log, ListSeq: h.list.seq}
		f.falls(h.list.seq)
	}
	if h.names {
		f.signs, f.owes = followNeed{true, f.calls}, followNeed{true, f.calls}
	}
	has := f.latest
	has.takenOff = reasons(h.takenOff)
	has.topics = slices.DeleteFunc(slices.Clone(has.topics), func(t string) bool { return has.takenOff[t] != "" })
	if hasMore(has.takenOff, f.latest.takenOff) {
		f.isTold(has)
	}
}

func (f *follows) wake(now time.Time) (at time.Time) {
	soon := func(t time.Time) {
		if t.After(now) && (at.IsZero() || t.Before(at)) {
			at = t
		}
	}
	if len(f.news) > 0 && !f.given {
		soon(f.newsAt)
	}
	for _, c := range f.changes {
		if !c.told {
			soon(c.since.Add(f.limits.stalled))
		}
		if f.online {
			soon(c.at)
		}
	}
	if f.online && !f.call.beat && (f.call.number != 0 || f.isWanted(now)) {
		soon(f.call.at)
	}
	return at
}
