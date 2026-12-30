package nativeclient

import (
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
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
	tries  int
	id     string
	before []followChange

	wasFollowed bool
}

func (c *followChange) setTries(tries int) {
	c.tries = tries
	for i := range c.before {
		c.before[i].tries = tries
	}
}

func (c *followChange) countsTry(carried []uint64, by int) {
	for i := range c.before {
		c.before[i].countsTry(carried, by)
	}
	if slices.Contains(carried, c.number) {
		c.tries = max(0, c.tries+by)
	}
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
	untold       []string
}

type followRecord struct {
	followed
	wasAsked bool
}

type followAnswer struct {
	topic     string
	ends      bool
	number    uint64
	refused   *native.SessionTopicRefusal
	isRemoved bool
}

type followNews struct {
	number        uint64
	answer        uint64
	removals      []*followRemoval
	gone          bool
	stay          uint64
	list          *followed
	isAdopted     bool
	takenOff      map[string]string
	takenOn       map[string]string
	answered      []followAnswer
	changes       []followChange
	gap           *native.SessionMailPageGap
	followsSlept  bool
	listWasAsked  bool
	listAskIsOver bool

	lost     []string
	brought  map[string]string
	ours     []string
	restored []string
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
	isOwed  bool
}

type follows struct {
	session string
	limits  followLimits
	online  bool

	fresh     bool
	first     listNumber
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
	adoption     *followAdoption
	recovery     followRecovery
	listWasAsked bool
	hasTaken     bool
	adding       []string

	changes  []*followChange
	numbers  uint64
	oneByOne bool
	most     int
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

	known  followBaseline
	news   []*followNews
	given  bool
	newsAt time.Time

	context      string
	tokenAsked   bool
	rights       followRights
	restated     map[followContexts]time.Time
	restateAt    time.Time
	restateTries int
	overtaken    int
	sign         uint64
	recoveries   uint64
	recovering   uint64
	confirmed    time.Time
	gapped       map[native.SessionListBase]bool
	endsBy       time.Time
	endPause     time.Duration

	ending, held, closing, ended bool
}

func newFollows(session string, limits followLimits, fresh bool, saved followRecord, changes []followChange) *follows {
	f := &follows{
		session: session, limits: limits, fresh: fresh, left: map[string]bool{}, known: followBaseline{followed: saved.followed},
		signs: followNeed{is: true}, owes: followNeed{is: true},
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
		c.setTries(1)
		f.addChange(c)
	}
	return f
}

func (f *follows) connect(changed bool, now time.Time) {
	f.online, f.tries, f.adding = true, nil, nil
	again := f.call.at
	f.call.connected(now)
	if f.state() == listEnds {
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
	if c.number < madeHere {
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
	if f.state().isTheEnd() {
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
	var numbers []uint64
	if known {
		for _, c := range changes {
			f.addChange(c)
			if !c.ends && !f.pending(c.topic).at.After(now) {
				topics, numbers = append(topics, c.topic), append(numbers, c.number)
			}
		}
	}
	if a := f.adoption; a != nil {
		f.adoption = nil
		if known {
			a.news.restored = f.restored(a.result.List)
		}
		f.hasOurRights(a.result)
		f.adopt(a.result, a.news, a.sent)
		if a.isLeft {
			f.signInAgain()
		}
		return
	}
	if !known {
		f.tell(followNews{gone: true, stay: f.recovery.stay})
		return
	}
	f.sendsWhole(topics, numbers, now)
}

func (f *follows) changesWhatTheHostGives() bool {
	return slices.ContainsFunc(f.news, func(n *followNews) bool {
		return slices.ContainsFunc(n.removals, func(r *followRemoval) bool {
			return slices.Contains(f.known.topics, r.topic) || f.pending(r.topic) != nil
		}) ||
			slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.number != 0 }) ||
			n.list != nil && slices.ContainsFunc(n.list.topics, func(t string) bool { return !slices.Contains(f.known.topics, t) })
	})
}

func (f *follows) givesUp() {
	for i := range f.tries {
		f.tries[i].stale = true
	}
}

func (f *follows) signInAgain() {
	if f.log != "" {
		f.left[f.log] = true
	}
	f.log = ""
	f.signs, f.owes = followNeed{true, f.calls}, followNeed{true, f.calls}
	f.givesUp()
}

func (f *follows) otherLog(id string) {
	if !f.hasTaken || f.log == "" || id == f.log || f.left[id] {
		return
	}
	switch f.state() {
	case listRests, listOwesSignIn, listWaitsForNotice:
	case listWaitsForHost:
		if f.adoption == nil || id == f.adoption.result.List.LogID {
			return
		}
		f.adoption.isLeft = true
	default:
		return
	}
	f.signInAgain()
}

func (f *follows) mailHasNoList(now time.Time) {
	f.owes = followNeed{true, f.calls}
	if f.state().isTheEnd() {
		return
	}
	f.call.at = f.call.earliest(now.Add(f.limits.spread(doubled(f.limits.repeat, f.mailless, f.limits.repeatMost))))
	f.mailless++
}

func (f *follows) mailCame() { f.mailless = 0 }

func (f *follows) end(until time.Time) {
	f.ending, f.endsBy, f.endPause, f.tokenAsked = true, until, endPauseMost, false
	f.changes, f.saved, f.news, f.given = nil, nil, nil, false
	f.asksHost, f.adoption, f.recovery = false, nil, followRecovery{}
	f.tries = slices.DeleteFunc(f.tries, func(s followSent) bool { return !s.start && !f.owes.is })
}

func (f *follows) letsEnd(now time.Time, pause time.Duration) {
	f.held, f.endsBy, f.endPause = false, now, pause
}

func (f *follows) isASignInOut() bool {
	return slices.ContainsFunc(f.tries, func(s followSent) bool { return s.start })
}

func (f *follows) closes(now time.Time) {
	if f.state() != listWaitsToEnd || f.held || f.isASignInOut() && now.Before(f.endsBy) {
		return
	}
	f.callEnds(now)
	f.call = boxCall{at: now}
	f.closing, f.ended = true, f.listID == ""
}

func (f *follows) next(now time.Time) (due followDue) {
	f.closes(now)
	if f.isThrough(now) {
		f.overtaken = 0
	}
	at := slices.IndexFunc(f.news, func(n *followNews) bool { return n.listWasAsked || n.listAskIsOver })
	if at >= 0 && f.news[at].listWasAsked && f.listWasAsked {
		f.news = slices.Delete(f.news, at, at+1)
		f.recovers(now)
	}
	if f.asksHost && !f.asked && !f.changesWhatTheHostGives() {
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
			f.news[0] = f.says(*f.news[0])
			f.news[0].prepared = true
		}
		f.given, due.news = true, f.news[0]
	}
	if !f.online || !f.call.isDue(now) || !f.goes(now) || f.tokenAsked || f.passiveUntil().After(now) {
		return due
	}
	if f.foreignRights() && !f.rights.isFresh {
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
	r := &native.SessionListRequest{RequestID: callID(f.calls)}
	f.sent = followSent{saves: f.saves, base: f.base(), context: f.context, at: now, passive: f.isPassive()}
	if f.foreignRights() {
		f.sent.other = f.rights.context
	}
	state := f.state()
	if state == listEnds {
		f.call.at = now.Add(f.endPause)
		r.End = f.listID
		return r
	}
	r.Start, r.Base, r.NewSession = f.signs.is, f.sent.base, f.fresh
	f.sent.start = r.Start
	if r.Start {
		r.PathChangeSaved = f.known.path
	}
	switch {
	case state == listGoesWhole:
		r.Whole, r.LastWrite, r.CameBy, r.Add = true, f.recovery.lastWrite, f.recovery.stay, slices.Clone(f.recovery.topics)
		f.sent.isWhole, f.sent.changes = true, slices.Clone(f.recovery.changes)
		for _, c := range f.changes {
			c.countsTry(f.sent.changes, 1)
		}
	case state == listRests && !f.restate.is:
		f.carries(r, now)
	}
	f.sent.topics = r.Add
	f.sent.isOwed = !f.sent.passive && (state != listRests || f.restate.is || len(r.Add)+len(r.Remove)+len(r.Saved) > 0)
	return r
}

func (f *follows) carries(r *native.SessionListRequest, now time.Time) {
	isFull := func(topics []string) bool { return f.most > 0 && len(topics) == f.most }
	apart := f.oneByOne && (len(f.saved) > 0 || slices.ContainsFunc(f.changes, func(c *followChange) bool { return c.ends }))
	for _, c := range f.changes {
		switch {
		case now.Before(c.at) || f.isHeld(c) || c.ends && isFull(r.Remove):
			continue
		case c.ends:
			r.Remove = append(r.Remove, c.topic)
		case f.oneByOne && (apart || len(r.Add) > 0):
			continue
		default:
			r.Add = append(r.Add, c.topic)
		}
		c.tries++
		f.sent.changes = append(f.sent.changes, c.number)
	}
	for _, t := range f.saved {
		if !isFull(r.Saved) {
			r.Saved = append(r.Saved, t)
		}
	}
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
	state := f.state()
	switch {
	case a == nil || a.Result == nil && a.Refusal == nil, state == listEnds && a.Refusal != nil && a.Refusal.Code == native.SessionCallRefusalUnavailable:
		return
	case state == listWaitsToEnd && (a.Refusal == nil || a.Refusal.Code == native.SessionCallRefusalListTooLarge):
		if r := a.Result; r != nil && r.Status == native.SessionListStatusStored && r.List != nil && !f.sent.stale {
			f.isSignedIn(number, r.List)
		}
		f.tries = slices.DeleteFunc(f.tries, func(s followSent) bool { return s.stale || !f.sent.stale })
		return
	case state == listWaitsToEnd:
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
	if state == listEnds {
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

func (f *follows) splits(sent followSent) bool {
	r := sent.request
	ends := max(len(r.Remove), len(r.Saved))
	switch {
	case r.Whole || len(r.Add) == 0 && ends < 2:
		return false
	case len(r.Add) == 0:
		f.most = ends / 2
	case len(r.Add)+ends == 1:
		f.oneByOne = true
		at := slices.IndexFunc(f.changes, func(c *followChange) bool { return !c.ends && slices.Contains(sent.changes, c.number) })
		if at < 0 {
			return true
		}
		c := f.changes[at]
		f.changes = slices.Delete(f.changes, at, at+1)
		n := followNews{}
		f.answersChange(&n, c, &native.SessionTopicRefusal{Topic: c.topic, Reason: native.SessionCallRefusalListTooLarge})
		f.tell(n)
	default:
		f.oneByOne = true
	}
	return true
}

func (f *follows) isRefused(r native.SessionCallRefusal, isNewest bool, now time.Time) {
	if r.Code == native.SessionCallRefusalListTooLarge && f.splits(f.sent) {
		signIns, out := f.signInsAfter(f.sent), f.call
		f.callEnds(now)
		if len(signIns) > 0 {
			f.tries, f.call = signIns, out
		}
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
	for _, old := range append(slices.Clone(c.before), *c) {
		n.answered = append(n.answered, followAnswer{topic: old.topic, ends: old.ends, number: old.number, refused: no})
	}
}

func (f *follows) isStored(number uint64, r *native.SessionListResult, now time.Time) {
	n := followNews{answer: f.answers}
	var named []string
	refusals := map[string]*native.SessionTopicRefusal{}
	for _, no := range r.Refused {
		named, refusals[no.Topic] = append(named, no.Topic), &no
	}
	var later []string
	var again time.Time
	if r.Later != nil {
		later, again = r.Later.Topics, now.Add(namedWait(waitOf(r.Later.RetryAfterMs).wait, f.limits.spread))
	}
	f.changes = slices.DeleteFunc(f.changes, func(c *followChange) bool {
		if !c.ends && slices.Contains(later, c.topic) {
			c.at = again
			return false
		}
		if !slices.Contains(f.sent.changes, c.number) {
			return false
		}
		f.answersChange(&n, c, refusals[c.topic])
		return true
	})
	saved := f.willHave()
	for _, topic := range append(named, later...) {
		wishes, isCarried := f.standing(topic), slices.Contains(f.sent.topics, topic)
		switch {
		case isCarried && !f.sent.isWhole:
		case len(wishes) != 0 && wishes[len(wishes)-1].ends:
		case refusals[topic] != nil:
			if !slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.topic == topic }) && !f.isBeingRefused(topic, refusals[topic].Reason) {
				n.answered = append(n.answered, followAnswer{topic: topic, refused: refusals[topic]})
			}
		case len(wishes) == 0 && (!isCarried || saved.had(topic, r.List.CameBy)):
			f.deferred(&n, r.List.ListID, topic, again, now)
		}
	}
	if f.sent.isWhole {
		f.recovery = followRecovery{}
	}
	f.isSignedIn(number, r.List)
	f.restate.paidBy(number)
	f.reconciled(number, r.List.SessionListBase)
	f.fresh = false
	if f.sent.other != "" && !f.sent.isWhole {
		f.restated[followContexts{f.sent.context, f.sent.other}] = f.sent.at
	}
	f.restateAt, f.restateTries = time.Time{}, 0
	f.added = slices.Clone(r.Added)
	f.adopt(r, n, f.sent)
	if !slices.ContainsFunc(f.changes, func(c *followChange) bool { return !c.ends }) {
		f.oneByOne = false
	}
	if len(f.saved) == 0 && !slices.ContainsFunc(f.changes, func(c *followChange) bool { return c.ends }) {
		f.most = 0
	}
}

func (f *follows) isSignedIn(number uint64, l *native.SessionList) {
	was := f.mail().signedIn
	f.signs.paidBy(number)
	f.owes.paidBy(number)
	if f.first.logID != l.LogID {
		f.first = listNumber{l.LogID, l.ListSeq}
	}
	if !was && f.mail().signedIn {
		f.sign++
	}
}

func (f *follows) isBeingRefused(topic, reason string) bool {
	return slices.ContainsFunc(f.news, func(n *followNews) bool {
		return slices.ContainsFunc(n.answered, func(a followAnswer) bool {
			return a.topic == topic && a.number == 0 && a.refused != nil && a.refused.Reason == reason
		})
	})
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
	f.log, f.hasTaken = l.LogID, true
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
	has := followed{topics: slices.Clone(l.Topics), leaves: map[string][]string{}, takenOff: reasons(l.TakenOff), leftOut: l.LeftOut, leftOutSince: l.LeftOutSince, path: f.willHave().path, at: &l.SessionListBase, cameBy: l.CameBy}
	for _, gap := range l.LeavesOut {
		has.leaves[gap.Topic] = slices.Clone(gap.What)
	}
	return has
}

func (f *follows) tell(n followNews) {
	if n.list == nil && len(n.answered) == 0 && len(n.changes) == 0 && !n.gone && !n.listWasAsked && !n.listAskIsOver {
		return
	}
	last := len(f.news) - 1
	if last >= 0 && !f.news[last].prepared && !n.standsAlone() && !f.news[last].standsAlone() && !f.isBack(f.news[last]) {
		old := f.news[last]
		old.settles(&n)
		if n.list != nil {
			old.list, old.isAdopted = n.list, old.isAdopted || n.isAdopted
			old.removals = append(old.removals, n.removals...)
			old.answer = max(old.answer, n.answer)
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

func (n *followNews) settles(next *followNews) {
	for _, a := range next.answered {
		delete(n.brought, a.topic)
		if n.list != nil && !slices.Contains(n.list.topics, a.topic) {
			n.lost = without(n.lost, a.topic)
		}
	}
	for _, t := range next.ours {
		n.lost = without(n.lost, t)
	}
	if next.list == nil {
		return
	}
	maps.DeleteFunc(n.brought, func(t, _ string) bool { return !slices.Contains(next.list.topics, t) })
	if n.brought == nil {
		n.brought = map[string]string{}
	}
	maps.Copy(n.brought, next.brought)
	for _, t := range next.lost {
		if !slices.Contains(n.lost, t) {
			n.lost = append(n.lost, t)
		}
	}
}

func without(topics []string, topic string) []string {
	return slices.DeleteFunc(slices.Clone(topics), func(t string) bool { return t == topic })
}

func (f *follows) judges(n *followNews, r *native.SessionListResult) {
	was, has := f.willHave(), n.list
	isComparable := was.compares(has.cameBy)
	answered := map[string]bool{}
	for _, a := range n.answered {
		answered[a.topic] = !a.ends && a.refused == nil
	}
	n.brought = map[string]string{}
	for _, t := range has.topics {
		follows, isAnswered := answered[t]
		isUntold := slices.Contains(was.untold, t) && !isAnswered
		had := slices.Contains(was.topics, t) && !isUntold
		if isAnswered {
			had = follows
		}
		switch {
		case had, f.isOwnName(t):
		case slices.Contains(r.Added, t):
			n.brought[t] = takenOnByMove
		case isUntold:
			if len(r.Added) == 0 {
				has.untold = append(has.untold, t)
			}
		case f.hasTried(t):
			n.ours = append(n.ours, t)
		case f.wished(t).follows:
		case isComparable:
			n.brought[t] = changedElsewhere
		default:
			has.untold = append(has.untold, t)
		}
	}
	if !isComparable {
		return
	}
	for _, t := range was.topics {
		follows, isAnswered := answered[t]
		switch {
		case slices.Contains(has.topics, t), has.takenOff[t] != "", slices.Contains(n.restored, t), f.isOwnName(t):
		case isAnswered && !follows, f.wished(t).ends:
		case r.Later != nil && slices.Contains(r.Later.Topics, t):
		default:
			n.lost = append(n.lost, t)
		}
	}
}

func (f *follows) says(n followNews) *followNews {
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
	told := slices.Clone(f.known.topics)
	for _, a := range n.answered {
		told = without(told, a.topic)
		if !a.ends && a.refused == nil {
			told = append(told, a.topic)
		}
	}
	newest := func(t string) (c followChange) {
		if wishes := f.standing(t); len(wishes) > 0 {
			c = wishes[len(wishes)-1]
		}
		return c
	}
	for _, t := range n.lost {
		switch {
		case !slices.Contains(told, t) || n.takenOff[t] != "" || n.takenOn[t] != "":
		case slices.Contains(n.list.topics, t):
			n.takenOn[t] = changedElsewhere
		case newest(t).ends:
		default:
			n.takenOff[t] = changedElsewhere
		}
	}
	for t, reason := range n.brought {
		c := newest(t)
		if n.takenOn[t] == "" && (reason != changedElsewhere || c.topic == "" || c.ends) {
			n.takenOn[t] = reason
		}
	}
	n.answered = append(slices.Clone(n.answered), f.endedBy(n.removals)...)
	return &n
}

func (f *follows) isOwnName(topic string) bool {
	if owner, isSubagent := contracts.TaskSubagentTopicOwner(topic); isSubagent {
		return owner == f.session
	}
	twin, _ := contracts.LegacyTwin(topic)
	return slices.Contains([]string{topic, twin}, contracts.LegacyAgentSubject(f.session))
}

func (f *follows) isSaved(number uint64, now time.Time) { if broken == "rec-55" { f.isSaved__50(number, now); return };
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
		f.recovery.topics = slices.DeleteFunc(f.recovery.topics, func(t string) bool {
			return t == r.topic && f.removals[t] == r && (f.recovery.isRemembered || f.pending(t) == nil)
		})
	}
	f.known.saves(n)
	if n.listAskIsOver {
		f.listWasAsked = false
		if n.recovery == f.recovering {
			f.recovering = 0
		}
	}
	if n.listWasAsked {
		f.listWasAsked = true
		f.recovers(now)
	}
	if n.gone {
		f.sendsWhole(nil, nil, now)
	}
	if n.list != nil {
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
	if f.state().isTheEnd() {
		return confirmed
	}
	if h.names && !f.signs.is && h.answers >= f.started {
		f.signs = followNeed{true, f.calls}
	}
	if f.log == "" && !f.hasTaken || h.answers != f.answers {
		return confirmed
	}
	switch f.state() {
	case listRests, listOwesSignIn, listWaitsForNotice:
		if f.log == "" || h.list.logID != f.log {
			f.otherLog(h.list.logID)
			return confirmed
		}
		if names := (native.SessionListBase{LogID: h.list.logID, ListSeq: h.list.seq, Write: h.write}); names != *f.base() {
			f.differs = names
			if !f.reconcile.is {
				f.reconcile = followNeed{true, f.calls}
			}
		}
	}
	if h.list.seq == 0 {
		return confirmed
	}
	has := f.willHave().followed
	has.takenOff = f.undecided(reasons(h.takenOff))
	n, list := followNews{list: &has}, h.list
	if a := f.adoption; a != nil && a.result.List.LogID == list.logID {
		list.seq = max(list.seq, a.result.List.ListSeq)
	}
	f.hearsRemovals(&n, list, h.saves, native.SessionListRequest{})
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
	if f.state() == listWaitsToEnd {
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
	if f.online && !f.call.beat && f.goes(now) {
		soon(f.call.at)
		soon(f.passiveUntil())
	}
	return at
}

func (f *follows) isSaved__50(number uint64, now time.Time) {
	if f.news[0].number != number {
		return
	}
	n := f.news[0]
	f.news, f.given = f.news[1:], false
	f.newsAt = now
	f.saves++
	for _, r := range n.removals {
		r.isTold, r.saves = true, f.saves
		f.dropsMarked(r.topic)
		f.recovery.topics = slices.DeleteFunc(f.recovery.topics, func(t string) bool {
			return t == r.topic && f.removals[t] == r && (f.recovery.isRemembered || f.pending(t) == nil)
		})
	}
	f.known.saves(n)
	if n.listAskIsOver {
		f.listWasAsked = false
		if n.recovery == f.recovering {
			f.recovering = 0
		}
	}
	if n.listWasAsked {
		f.listWasAsked = true
		f.recovers(now)
	}
	if n.gone {
		f.sendsWhole(nil, nil, now)
	}
	if n.list != nil {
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
