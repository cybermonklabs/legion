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
	id     string
	before []followChange

	wasFollowed bool
}

func (c *followChange) provesFollow() bool {
	return !c.ends && c.wasFollowed || slices.ContainsFunc(c.before, func(old followChange) bool { return !old.ends && old.wasFollowed })
}

type followed struct {
	topics       []string
	leaves       map[string][]string
	takenOff     map[string]string
	leftOut      uint64
	leftOutSince uint64
	path         string
	at           *native.SessionListBase
	cameBy       uint64
	context      string
	wasAsked     bool
}

type followAnswer struct {
	topic   string
	ends    bool
	number  uint64
	refused *native.SessionTopicRefusal
}

type followNews struct {
	number        uint64
	answer        uint64
	removals      []*followRemoval
	gone          bool
	list          *followed
	takenOff      map[string]string
	takenOn       map[string]string
	answered      []followAnswer
	changes       []followChange
	gap           *native.SessionMailPageGap
	followsSlept  bool
	listWasAsked  bool
	listAskIsOver bool

	own      map[string]ownWish
	later    []string
	added    []string
	restored []string
	marker   *followed
	recovery uint64
	prepared bool
}

const endPauseMost = time.Second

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
	token    bool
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
	number  uint64
	saves   uint64
	stale   bool
	topics  []string
	isWhole bool
	base    *native.SessionListBase
	changes []uint64
	start   bool
	request native.SessionListRequest
	context string
	at      time.Time
	other   string
	passive bool
}

type follows struct {
	limits followLimits
	online bool

	fresh     bool
	first     listNumber
	base      *native.SessionListBase
	listID    string
	log       string
	left      map[string]bool
	signs     followNeed
	owes      followNeed
	reconcile followNeed
	differs   native.SessionListBase
	restate   followNeed

	asksHost     bool
	asked        bool
	hasWhole     bool
	whole        []string
	listWasAsked bool
	adoption     *followAdoption
	wholeChanges []uint64
	remembered   *followed
	followsNone  bool
	hasTaken     bool
	adding       []string
	stay         uint64
	noLists      int
	lastWrite    string

	changes  []*followChange
	numbers  uint64
	oneByOne bool
	saved    []string
	added    []string
	removals map[string]*followRemoval
	saves    uint64

	call       boxCall
	calls      uint64
	tries      []followSent
	sent       followSent
	answers    uint64
	started    uint64
	mailless   int
	refusal    string
	refusedNow bool

	known  followed
	latest followed
	news   []*followNews
	given  bool
	newsAt time.Time

	context      string
	tokenAsked   bool
	freshFor     string
	restated     map[followContexts]time.Time
	restateAt    time.Time
	restateTries int
	sign         uint64
	recoveries   uint64
	recovering   uint64
	confirmed    time.Time
	gapped       map[native.SessionListBase]bool
	endsBy       time.Time
	endPause     time.Duration

	ending, held, closing, ended bool
}

func newFollows(limits followLimits, fresh bool, saved followed, changes []followChange) *follows {
	f := &follows{
		limits: limits, fresh: fresh, left: map[string]bool{}, known: saved, latest: saved,
		signs: followNeed{is: true}, owes: followNeed{is: true}, base: saved.at,
		listWasAsked: saved.wasAsked,
		restated:     map[followContexts]time.Time{}, gapped: map[native.SessionListBase]bool{},
		removals: map[string]*followRemoval{},
	}
	if saved.at != nil {
		f.log = saved.at.LogID
		for t, reason := range saved.takenOff {
			f.removals[t] = &followRemoval{topic: t, reason: reason, list: listNumber{saved.at.LogID, saved.at.ListSeq}, isTold: true}
		}
	}
	if saved.wasAsked {
		f.recoveries, f.recovering = 1, 1
	}
	for _, c := range changes {
		f.addChange(c)
	}
	return f
}

func (f *follows) connect(changed bool, now time.Time) {
	f.online, f.tries, f.adding = true, nil, nil
	again := f.call.at
	f.call.connected(now)
	if f.closing {
		f.call.at = again
	}
	if changed {
		f.first = listNumber{}
		f.owes = followNeed{true, f.calls}
	}
}

func (f *follows) disconnect() {
	f.online, f.tries, f.adding = false, nil, nil
	f.call.number = 0
}

func (f *follows) pending(topic string) *followChange {
	at := slices.IndexFunc(f.changes, func(c *followChange) bool { return c.topic == topic })
	if at < 0 {
		return nil
	}
	return f.changes[at]
}

func (f *follows) addChange(c followChange) {
	if c.id == "" {
		f.numbers = max(f.numbers, c.number)
	}
	if old := f.pending(c.topic); old != nil {
		if c.number == old.number && c.id == old.id {
			return
		}
		c.since, c.told = old.since, old.told
		prior := *old
		prior.before = nil
		c.before = append(append(slices.Clone(old.before), prior), c.before...)
		for _, b := range c.before {
			if !c.ends && b.at.After(c.at) {
				c.at = b.at
			}
		}
	}
	f.changes = slices.DeleteFunc(f.changes, func(old *followChange) bool { return old.topic == c.topic })
	f.changes = append(f.changes, &c)
	f.saved = slices.DeleteFunc(f.saved, func(t string) bool { return t == c.topic })
}

func (f *follows) wishes(topic string, ends, wasFollowed bool, now time.Time) uint64 {
	if f.ending {
		return 0
	}
	f.numbers++
	f.addChange(followChange{topic: topic, ends: ends, number: f.numbers, since: now, wasFollowed: wasFollowed})
	return f.numbers
}

func (f *follows) hostList(changes []followChange, known bool, now time.Time) {
	if !f.asksHost {
		return
	}
	f.asksHost = false
	var topics []string
	if known {
		for _, c := range changes {
			if !c.ends {
				topics = append(topics, c.topic)
			}
			f.addChange(c)
		}
	}
	if a := f.adoption; a != nil {
		f.adoption = nil
		if known {
			a.news.restored = f.restored(a.result.List)
		}
		a.news.own = f.ownChanges()
		f.adopt(a.result, a.news, now)
		if a.isLeft {
			f.signInAgain()
		}
		return
	}
	if !known {
		f.tell(followNews{gone: true})
		return
	}
	f.sendsWhole(topics, now)
	f.wholeChanges = nil
	for _, c := range changes {
		if !c.ends {
			f.wholeChanges = append(f.wholeChanges, c.number)
		}
	}
}

func (f *follows) sendsWhole(topics []string, now time.Time) {
	f.hasWhole, f.whole, f.remembered, f.noLists = true, slices.Clone(topics), nil, 0
	f.call.at = f.call.earliest(now)
}

func (f *follows) signInAgain() {
	if f.log != "" {
		f.left[f.log] = true
	}
	f.base, f.log = nil, ""
	f.signs, f.owes = followNeed{true, f.calls}, followNeed{true, f.calls}
	for i := range f.tries {
		f.tries[i].stale = true
	}
}

func (f *follows) otherLog(id string) {
	a := f.adoption
	if !f.ending && f.hasTaken && f.log != "" && id != f.log && !f.left[id] && (!f.recoveryOpen() || a != nil && id != a.result.List.LogID) {
		if a != nil {
			a.isLeft = true
		}
		f.signInAgain()
	}
}

func (f *follows) mailHasNoList(now time.Time) {
	if f.ending {
		return
	}
	f.owes = followNeed{true, f.calls}
	f.call.at = f.call.earliest(now.Add(f.limits.spread(doubled(f.limits.repeat, f.mailless, f.limits.repeatMost))))
	f.mailless++
}

func (f *follows) mailCame() { f.mailless = 0 }

func (f *follows) end(until time.Time) {
	f.ending, f.endsBy, f.endPause, f.tokenAsked = true, until, endPauseMost, false
	f.changes, f.saved, f.news, f.given = nil, nil, nil, false
	f.asksHost, f.hasWhole, f.whole, f.adoption = false, false, nil, nil
	f.tries = slices.DeleteFunc(f.tries, func(s followSent) bool { return !s.start })
}

func (f *follows) letsEnd(now time.Time, pause time.Duration) {
	f.held, f.endsBy, f.endPause = false, now, pause
}

func (f *follows) closes(now time.Time) {
	if f.closing || !f.ending || f.held || len(f.tries) > 0 && now.Before(f.endsBy) {
		return
	}
	f.callEnds(now)
	f.call = boxCall{at: now}
	f.closing, f.ended = true, f.listID == ""
}

func (f *follows) isWanted(now time.Time) bool {
	if f.ending {
		return f.closing && !f.ended
	}
	if f.asksHost || slices.ContainsFunc(f.news, func(n *followNews) bool { return n.listWasAsked || n.gone || len(n.restored) > 0 }) {
		return false
	}
	return f.signs.is || f.owes.is || f.restate.is || f.reconcile.is || f.foreignRights() || len(f.saved) > 0 || slices.ContainsFunc(f.changes, func(c *followChange) bool { return !now.Before(c.at) && !f.isHeld(c) })
}

func (f *follows) next(now time.Time) (due followDue) {
	f.closes(now)
	at := slices.IndexFunc(f.news, func(n *followNews) bool { return n.listWasAsked || n.listAskIsOver })
	if at >= 0 && f.news[at].listWasAsked && f.listWasAsked && (at > 0 || !f.given) {
		n := f.news[at]
		f.news = slices.Delete(f.news, at, at+1)
		f.recovers(n, now)
	}
	if f.asksHost && !f.asked {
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
		if !f.news[0].prepared {
			f.news[0] = f.compared(*f.news[0])
			f.news[0].prepared = true
		}
		f.given, due.news = true, f.news[0]
	}
	if !f.online || !f.call.isDue(now) || f.call.number == 0 && !f.isWanted(now) {
		return due
	}
	if f.ending && !f.closing || f.tokenAsked || f.passiveUntil().After(now) {
		return due
	}
	if !f.ending && f.foreignRights() && f.freshFor != f.latest.context {
		f.tokenAsked, due.token = true, true
		return due
	}
	due.list = f.request(now)
	f.sent.number, f.sent.request = f.calls, *due.list
	f.tries = append(f.tries, f.sent)
	if due.list.Start {
		f.adding = nil
	}
	for _, t := range due.list.Add {
		if !slices.Contains(f.adding, t) {
			f.adding = append(f.adding, t)
		}
	}
	return due
}

func (f *follows) request(now time.Time) *native.SessionListRequest {
	f.calls++
	if f.isPassive() {
		f.call.tries = f.restateTries
		f.restateTries++
	}
	f.call.goes(f.calls, now, f.limits.repeat, f.limits.repeatMost, f.limits.spread)
	if f.ending {
		f.call.at = now.Add(f.endPause)
	}
	r := &native.SessionListRequest{RequestID: callID(f.calls)}
	f.sent = followSent{saves: f.saves, base: f.base, context: f.context, at: now, passive: f.isPassive()}
	if f.foreignRights() {
		f.sent.other = f.latest.context
	}
	if f.ending {
		r.End = f.listID
		return r
	}
	r.Start, r.Base, r.NewSession = f.signs.is, f.base, f.fresh
	f.sent.start = r.Start
	if r.Start {
		r.PathChangeSaved = f.known.path
	}
	if f.hasWhole {
		r.Whole, r.LastWrite, r.CameBy, r.Add = true, f.lastWrite, f.stay, slices.Clone(f.whole)
		f.sent.isWhole, f.sent.topics, f.sent.base = true, r.Add, r.Base
		f.sent.changes = slices.Clone(f.wholeChanges)
	} else if !f.signs.is && !f.owes.is && !f.restate.is {
		ends := f.oneByOne && slices.ContainsFunc(f.changes, func(c *followChange) bool { return c.ends })
		for _, c := range f.changes {
			switch {
			case now.Before(c.at) || f.isHeld(c):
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
		r.Saved = slices.Clone(f.saved)
		f.sent.topics = r.Add
	}
	return r
}

func (f *follows) answered(number uint64, a *native.SessionCallAnswer[native.SessionListResult], now time.Time) {
	at := slices.IndexFunc(f.tries, func(s followSent) bool { return s.number == number })
	if at < 0 || a != nil && a.RequestID != "" && a.RequestID != callID(number) {
		return
	}
	f.sent = f.tries[at]
	f.tries = slices.Delete(f.tries, at, at+1)
	isNewest := f.call.ends(number)
	if a != nil && a.Result != nil && a.Result.List != nil {
		f.listID = a.Result.List.ListID
	}
	switch {
	case a == nil || a.Result == nil && a.Refusal == nil, f.closing && a.Refusal != nil && a.Refusal.Code == native.SessionCallRefusalUnavailable:
		return
	case f.ending && !f.closing && (a.Refusal == nil || a.Refusal.Code == native.SessionCallRefusalListTooLarge):
		f.tries = nil
		return
	case f.ending && !f.closing:
		f.isRefused(*a.Refusal, isNewest, now)
		return
	case f.sent.stale && (a.Refusal == nil || a.Refusal.Code != native.SessionCallRefusalUnavailable):
		if isNewest {
			f.callEnds(now)
		}
		return
	case a.Refusal == nil:
		f.answers++
		if f.sent.start {
			f.started = f.answers
		}
	}
	if a.Refusal != nil {
		f.isRefused(*a.Refusal, isNewest, now)
		return
	}
	f.refusal = ""
	signIns, out := f.signInsAfter(f.sent), f.call
	paused := f.callEnds(now)
	if l := a.Result.List; len(signIns) > 0 && l != nil && l.LogID == f.log {
		f.tries, f.call, paused = signIns, out, out
	}
	if f.ending {
		f.ended = true
		return
	}
	r := a.Result
	switch r.Status {
	case native.SessionListStatusStored:
		if r.List != nil {
			f.isStored(number, r, now)
		}
	case native.SessionListStatusChanged:
		if r.List == nil {
			f.call = paused
			return
		}
		if b := f.sent.base; b != nil && *b == r.List.SessionListBase {
			f.call = paused
		}
		f.isChanged(number, r, now)
	case native.SessionListStatusNoList:
		f.noList(r, now)
	}
}

func (f *follows) signInsAfter(answered followSent) []followSent {
	if answered.start {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(f.tries), func(s followSent) bool { return !s.start })
}

func (f *follows) callEnds(now time.Time) (paused boxCall) {
	paused = f.call
	paused.number = 0
	f.tries, f.adding, f.call = nil, nil, boxCall{at: paused.earliest(now), until: paused.until}
	return paused
}

func (f *follows) isRefused(r native.SessionCallRefusal, isNewest bool, now time.Time) {
	if r.Code == native.SessionCallRefusalListTooLarge && len(f.sent.topics) > 0 && !f.sent.isWhole {
		f.callEnds(now)
		f.oneByOne = true
		if len(f.sent.topics) > 1 {
			return
		}
		at := slices.IndexFunc(f.changes, func(c *followChange) bool { return !c.ends && slices.Contains(f.sent.changes, c.number) })
		if at < 0 {
			return
		}
		c := f.changes[at]
		f.changes = slices.Delete(f.changes, at, at+1)
		n := followNews{}
		f.answersChange(&n, c, &native.SessionTopicRefusal{Topic: c.topic, Reason: r.Code})
		f.tell(n)
		return
	}
	before := f.call.at
	f.call.refused(r, now, f.limits.spread)
	if !isNewest && f.call.at.Before(before) {
		f.call.at = before
	}
	if f.call.beat && f.refusal != r.Code {
		f.refusal, f.refusedNow = r.Code, true
	}
}

func (f *follows) answersChange(n *followNews, c *followChange, no *native.SessionTopicRefusal) {
	for _, old := range c.before {
		n.answered = append(n.answered, followAnswer{old.topic, old.ends, old.number, no})
	}
	n.answered = append(n.answered, followAnswer{c.topic, c.ends, c.number, no})
}

func (f *follows) isStored(number uint64, r *native.SessionListResult, now time.Time) {
	wasSignedIn := f.mail().signedIn
	n := f.answerNews()
	refusals := map[string]*native.SessionTopicRefusal{}
	for _, no := range r.Refused {
		refusals[no.Topic] = &no
	}
	var later []string
	var again time.Time
	if r.Later != nil {
		later, again = r.Later.Topics, now.Add(namedWait(waitOf(r.Later.RetryAfterMs).wait, f.limits.spread))
	}
	n.later = slices.Clone(later)
	f.changes = slices.DeleteFunc(f.changes, func(c *followChange) bool {
		if !slices.Contains(f.sent.changes, c.number) {
			return false
		}
		if !c.ends && slices.Contains(later, c.topic) {
			c.at = again
			return false
		}
		f.answersChange(&n, c, refusals[c.topic])
		return true
	})
	if f.sent.isWhole {
		for _, topic := range f.sent.topics {
			wishes := f.standing(topic)
			switch {
			case len(wishes) != 0 && wishes[len(wishes)-1].ends:
			case refusals[topic] != nil:
				if !slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.topic == topic }) {
					n.answered = append(n.answered, followAnswer{topic: topic, refused: refusals[topic]})
				}
			case !slices.Contains(later, topic):
			case len(wishes) != 0:
				f.pending(topic).at = again
			case !f.hadOnceSaved(topic, r.List.CameBy):
			default:
				f.deferred(&n, r.List.ListID, topic, again, now)
			}
		}
		f.hasWhole, f.whole, f.wholeChanges = false, nil, nil
	}
	if !slices.ContainsFunc(f.changes, func(c *followChange) bool { return !c.ends }) {
		f.oneByOne = false
	}
	f.signs.paidBy(number)
	f.owes.paidBy(number)
	f.restate.paidBy(number)
	f.reconciled(number, r.List.SessionListBase)
	f.fresh = false
	if f.sent.other != "" && !f.sent.isWhole {
		f.restated[followContexts{f.sent.context, f.sent.other}] = f.sent.at
	}
	f.restateAt, f.restateTries = time.Time{}, 0
	f.added = slices.Clone(r.Added)
	n.added, n.own = slices.Clone(r.Added), f.ownChanges()
	f.adopt(r, n, now)
	if f.first.logID != r.List.LogID {
		f.first = listNumber{r.List.LogID, r.List.ListSeq}
	}
	f.freshFor = ""
	if !wasSignedIn && f.mail().signedIn {
		f.sign++
	}
}

func (f *follows) savedTopics() {
	f.saved = slices.DeleteFunc(f.saved, func(topic string) bool { return !f.isRemoved(topic) && !slices.Contains(f.added, topic) })
	for _, t := range f.added {
		if slices.Contains(f.known.topics, t) && f.pending(t) == nil && !slices.Contains(f.saved, t) {
			f.saved = append(f.saved, t)
		}
	}
	for _, t := range slices.Sorted(maps.Keys(f.removals)) {
		if f.isRemoved(t) && f.pending(t) == nil && !slices.Contains(f.saved, t) {
			f.saved = append(f.saved, t)
		}
	}
}

func (f *follows) takes(l *native.SessionList) {
	if f.log != "" && f.log != l.LogID {
		f.left[f.log], f.reconcile.is = true, false
	}
	f.log, f.base, f.hasTaken = l.LogID, &l.SessionListBase, true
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

func (f *follows) listOf(l *native.SessionList) followed {
	has := followed{topics: slices.Clone(l.Topics), leaves: map[string][]string{}, takenOff: reasons(l.TakenOff), leftOut: l.LeftOut, leftOutSince: l.LeftOutSince, path: f.latest.path, at: &l.SessionListBase, cameBy: l.CameBy}
	for _, gap := range l.LeavesOut {
		has.leaves[gap.Topic] = slices.Clone(gap.What)
	}
	return has
}

func (f *follows) tell(n followNews) {
	if f.ending || n.list == nil && len(n.answered) == 0 && len(n.changes) == 0 && !n.gone && !n.listWasAsked && !n.listAskIsOver {
		return
	}
	last := len(f.news) - 1
	if last >= 0 && !f.news[last].prepared && !n.standsAlone() && !f.news[last].standsAlone() && !f.isBack(f.news[last]) {
		old := f.news[last]
		if n.list != nil {
			old.list = n.list
			old.removals = append(old.removals, n.removals...)
			old.answer = max(old.answer, n.answer)
			for _, a := range n.answered {
				delete(old.own, a.topic)
				old.later = slices.DeleteFunc(old.later, func(t string) bool { return t == a.topic })
			}
			for topic, wish := range n.own {
				if old.own == nil {
					old.own = map[string]ownWish{}
				}
				old.own[topic] = old.own[topic].with(wish)
			}
			old.later = append(old.later, n.later...)
			old.added = append(old.added, n.added...)
		}
		old.answered = append(old.answered, n.answered...)
		old.changes = append(old.changes, n.changes...)
		return
	}
	f.numbers++
	n.number = f.numbers
	f.news = append(f.news, &n)
}

func (n *followNews) standsAlone() bool {
	return n.gap != nil || n.listWasAsked || n.listAskIsOver || n.gone || len(n.restored) > 0
}

func (f *follows) compared(n followNews) *followNews {
	if n.list == nil {
		return &n
	}
	n.takenOff, n.takenOn = map[string]string{}, map[string]string{}
	for _, r := range n.removals {
		n.takenOff[r.topic] = r.reason
	}
	for _, t := range n.restored {
		n.takenOn[t] = changedElsewhere
	}
	valid := f.compares(n.list.cameBy)
	told := slices.Clone(f.known.topics)
	for _, a := range n.answered {
		told = slices.DeleteFunc(told, func(t string) bool { return t == a.topic })
		if !a.ends && a.refused == nil {
			told = append(told, a.topic)
		}
	}
	explains := func(t string, present bool) bool {
		return n.own[t].with(f.wished(t)).explains(present)
	}
	if valid {
		for _, t := range told {
			switch {
			case slices.Contains(n.restored, t):
			case slices.Contains(n.list.topics, t) || n.takenOff[t] != "" || slices.Contains(n.later, t):
			case explains(t, false):
			default:
				n.takenOff[t] = changedElsewhere
			}
		}
	}
	for _, t := range n.list.topics {
		switch {
		case slices.Contains(n.added, t):
			n.takenOn[t] = takenOnByMove
		case !valid || slices.Contains(told, t):
		default:
			if !explains(t, true) {
				n.takenOn[t] = changedElsewhere
			}
		}
	}
	n.answered = append(slices.Clone(n.answered), f.endedBy(n.removals)...)
	return &n
}

func (f *follows) isSaved(number uint64, now time.Time) {
	if !f.given || f.news[0].number != number {
		return
	}
	n := f.news[0]
	f.news, f.given = f.news[1:], false
	f.newsAt = now
	f.saves++
	for _, r := range n.removals {
		r.isTold, r.saves = true, f.saves
		f.dropsMarked(r.topic)
		f.whole = slices.DeleteFunc(f.whole, func(t string) bool {
			return t == r.topic && f.removals[t] == r && (f.remembered != nil || f.pending(t) == nil)
		})
	}
	if n.listAskIsOver {
		f.listWasAsked = false
		if n.recovery == f.recovering {
			f.recovering = 0
		}
	}
	if n.listWasAsked {
		f.listWasAsked = true
		f.recovers(n, now)
	}
	if n.gone {
		f.known.topics, f.followsNone = nil, true
		f.sendsWhole(nil, now)
	}
	if n.list != nil {
		f.known, f.followsNone = *n.list, false
		for _, c := range f.changes {
			if n.takenOn[c.topic] == "" {
				continue
			}
			c.wasFollowed = false
			for i := range c.before {
				c.before[i].wasFollowed = false
			}
		}
		f.savedTopics()
	}
}

func (f *follows) isPutOff(number uint64, now time.Time) {
	if f.given && f.news[0].number == number {
		f.given, f.newsAt = false, now.Add(f.limits.putOff)
		f.dropsOldEnds(now)
	}
}

type followBeat struct {
	list     listNumber
	takenOff map[string][]string
	names    bool
	answers  uint64
	write    string
	listRead bool
	gaps     bool
	saves    uint64
	sent     time.Time
}

func (f *follows) freed(now time.Time) {
	if !f.call.beat {
		return
	}
	f.call.beat = false
	if f.call.number == 0 {
		f.call.at = f.call.earliest(now)
	}
}

func (f *follows) beats(h followBeat, now time.Time) bool {
	confirmed := f.confirms(h)
	if confirmed && h.sent.After(f.confirmed) {
		f.confirmed = h.sent
	}
	if !f.online {
		return false
	}
	if h.names && !f.signs.is && h.answers >= f.started {
		f.signs = followNeed{true, f.calls}
	}
	if f.base == nil && !f.hasTaken || h.answers != f.answers {
		return confirmed
	}
	if !f.recoveryOpen() {
		switch {
		case f.base == nil || h.list.logID != f.log:
			f.otherLog(h.list.logID)
			return confirmed
		case h.list.seq != f.base.ListSeq || h.write != f.base.Write:
			f.reconcile = followNeed{true, f.calls}
			f.differs = native.SessionListBase{LogID: h.list.logID, ListSeq: h.list.seq, Write: h.write}
		}
	}
	has := f.latest
	has.takenOff = f.undecided(reasons(h.takenOff))
	n := followNews{list: &has, own: f.ownChanges()}
	f.hearsRemovals(&n, h.list, h.saves, nil)
	f.latest = has
	if len(n.removals) > 0 {
		f.tell(n)
	}
	f.savedTopics()
	return confirmed
}

func (f *follows) wake(now time.Time) (at time.Time) {
	soon := func(t time.Time) {
		if t.After(now) && (at.IsZero() || t.Before(at)) {
			at = t
		}
	}
	if f.ending && !f.closing {
		soon(f.endsBy)
		return at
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
		soon(f.passiveUntil())
	}
	return at
}
