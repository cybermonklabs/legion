package nativeclient

import (
	"flag"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var slowFollowSeed = flag.Uint64("slow-follow-seed", 1, "the seed of the random orders with slow saves")

const (
	topicA, topicB, topicC = "notifications.a", "notifications.b", "notifications.c"

	closedWord = "private_project"
)

type followDisk struct {
	saved    followRecord
	pending  map[string]followChange
	followed map[string]bool
	isGone   bool
}

type waitingWish struct {
	topic  string
	number uint64
	by     time.Time
}

type airList struct {
	number  uint64
	request native.SessionListRequest
	at      time.Time
	lost    bool
	late    bool
	made    *native.SessionCallAnswer[native.SessionListResult]
	carries []uint64
	numbers []uint64
	givenUp bool
	losses  uint64
	unnamed map[string]int

	isAbandoned, maySignIn bool
}

func (w *followWorld) makes(c *airList) native.SessionCallAnswer[native.SessionListResult] {
	if c.made == nil {
		a := w.serves(c.request)
		c.made, c.losses = &a, w.losses
	}
	return *c.made
}

type heardList struct {
	at      native.SessionListBase
	topics  []string
	own     map[string]ownWish
	tried   map[string]ownWish
	stored  map[string]bool
	added   []string
	missed  []string
	word    string
	repeats map[string]int
}

type heardRemoval struct {
	list  listNumber
	saves uint64
}

func (w ownWish) explains(present bool) bool { return present && w.follows || !present && w.ends }

type failedNews struct {
	number uint64
	text   string
}

func textOf(n followNews) string {
	list := followed{}
	if n.list != nil {
		list = *n.list
	}
	return fmt.Sprintf("%+v %+v", n, list)
}

type followWorld struct {
	core *follows
	now  time.Time

	log            string
	seq            uint64
	has            bool
	topics         []string
	takenOff       map[string]string
	old            []string
	word           string
	isFirst        bool
	waiting        map[string]bool
	putOff         map[uint64]bool
	afterWhole     map[uint64]bool
	isMade         map[string]bool
	isUnread       bool
	carried        map[string]int
	closed         map[string]bool
	removals       map[string]int
	toldRemovals   map[string]int
	toldAgain      map[string]map[uint64]bool
	heardRemovals  map[string]heardRemoval
	repeated       map[string]map[int]bool
	overtaken      map[uint64]int
	overtakenAt    map[uint64]time.Time
	overtakenLists int
	skips          int
	isPumped       bool
	unjudged       map[string]bool
	logs           int
	room           int
	signed         int
	signedOn       map[string]bool
	names          bool
	over           bool
	closing        bool
	named          string
	endsBy         time.Time
	alone          bool
	isSplit        bool
	stands         bool
	isForLog       bool
	write          string
	context        string
	foreignContext string
	cameBy         uint64
	gap            *native.SessionMailPageGap
	entries        map[uint64]string
	unavailable    bool
	wholeWanted    bool
	beyond         map[string]bool
	storedHere     map[string]bool
	overtookSaved  map[string]bool
	turns          int
	unlisted       int
	pausedUntil    time.Time
	wasChanged     bool
	overtook       map[uint64]bool
	toldOn         map[string]bool
	token          bool
	positions      map[native.SessionListBase][]string
	saveEvery      bool

	disk         followDisk
	news         *followNews
	failed       failedNews
	asked        bool
	air          *airList
	early        *airList
	beat         *followBeat
	lists        []heardList
	stored       map[uint64]bool
	out          []*airList
	before       map[string]ownWish
	given        map[uint64]bool
	endedAway    bool
	settled      map[uint64]bool
	isAnswered   map[uint64]bool
	owesQuestion bool
	beatOff      map[string]bool
	reasons      map[string]string
	namedOff     map[string]string
	added        []string
	isSilent     map[string]bool
	isForgotten  map[string]uint64
	knownGaps    int
	followedAway bool
	mayHearOfA   bool
	stay         uint64
	goneIn       uint64

	heldRights string
	isFresh    bool

	wants    map[string]bool
	foreign  map[string]bool
	told     map[string]int
	again    map[string]int
	gave     map[uint64]bool
	gone     int
	isGone   bool
	mayWhole bool
	unknown  bool
	behind   bool
	firstOwn listNumber
	losses   uint64
	oldLog   string
	quiet    time.Time
	unread   *airList
	asks     map[string]int
	ended    bool
	endedAt  time.Time
	sentNow  int
	answers  int
	calls    []string
	heard    []string
	leaves   map[string][]string
	instead  string
	wrong    string

	changedBeats int
	parts        []uint64
	nextTry      waitingWish
}

func followSearchLimits() followLimits {
	return followLimits{
		putOff: putOffPause, repeat: 5 * time.Second, repeatList: 10 * time.Second, repeatMost: 30 * time.Second, stalled: 2 * time.Minute,
		spread: func(d time.Duration) time.Duration { return d },
	}
}

func newFollowWorld() *followWorld {
	w := &followWorld{
		now: boxStart, log: "l1", seq: 10, has: true, topics: []string{topicC}, takenOff: map[string]string{}, closed: map[string]bool{}, unjudged: map[string]bool{},
		disk:     followDisk{saved: followRecord{followed: followed{topics: []string{topicC}}}, pending: map[string]followChange{}, followed: map[string]bool{topicC: true}},
		room:     9,
		removals: map[string]int{}, toldRemovals: map[string]int{}, toldAgain: map[string]map[uint64]bool{}, heardRemovals: map[string]heardRemoval{}, repeated: map[string]map[int]bool{},
		overtaken: map[uint64]int{}, overtakenAt: map[uint64]time.Time{}, asks: map[string]int{},
		wants: map[string]bool{topicC: true}, foreign: map[string]bool{}, told: map[string]int{}, again: map[string]int{}, gave: map[uint64]bool{}, beyond: map[string]bool{}, waiting: map[string]bool{}, putOff: map[uint64]bool{}, signedOn: map[string]bool{}, afterWhole: map[uint64]bool{}, isMade: map[string]bool{}, carried: map[string]int{}, isSilent: map[string]bool{}, isForgotten: map[string]uint64{},
		write: callID(10), entries: map[uint64]string{10: callID(10)}, context: "ours", foreignContext: "ours",
		positions: map[native.SessionListBase][]string{{LogID: "l1", ListSeq: 10, Write: callID(10)}: {topicC}},
	}
	w.starts()
	return w
}

func (w *followWorld) fails(format string, args ...any) {
	if w.wrong == "" {
		w.wrong = fmt.Sprintf(format, args...)
	}
}

func (w *followWorld) starts() {
	w.failed = failedNews{}
	saved := w.disk.saved
	saved.topics, saved.takenOff = slices.Clone(saved.topics), maps.Clone(saved.takenOff)
	changes := slices.SortedFunc(maps.Values(w.disk.pending), func(a, b followChange) int {
		if (a.id != "") != (b.id != "") {
			if a.id != "" {
				return -1
			}
			return 1
		}
		if a.number < b.number {
			return -1
		}
		if a.number > b.number {
			return 1
		}
		return 0
	})
	hosts := uint64(0)
	for _, c := range changes {
		if c.id == "" {
			hosts = max(hosts, c.number)
		}
	}
	var handed []followChange
	putOff := w.putOff
	w.putOff, w.afterWhole = map[uint64]bool{}, map[uint64]bool{}
	for _, c := range changes {
		if c.id != "" {
			hosts++
			putOff[hosts] = putOff[c.number]
			c.number = hosts
			w.disk.pending[c.topic] = c
		}
		for _, wish := range append(slices.Clone(c.before), c) {
			w.putOff[wish.number] = putOff[wish.number]
			wish.before, wish.since, wish.at, wish.told = nil, w.now, time.Time{}, false
			handed = append(handed, wish)
		}
	}
	for _, t := range []string{topicA, topicB, topicC} {
		w.forgetsAnswers(t)
	}
	w.core, w.named = newFollows(me, followSearchLimits(), false, saved, handed), ""
	w.news, w.asked, w.air, w.early, w.beat, w.quiet, w.endedAt = nil, false, nil, nil, nil, time.Time{}, time.Time{}
	w.lists, w.toldOn, w.stored, w.storedHere, w.token, w.heldRights, w.isFresh = nil, map[string]bool{}, map[uint64]bool{}, map[string]bool{}, false, "", true
	w.out, w.before, w.given, w.settled, w.owesQuestion, w.beatOff = nil, map[string]ownWish{}, map[uint64]bool{}, map[uint64]bool{}, false, map[string]bool{}
	w.reasons = map[string]string{}
	for t, heard := range w.heardRemovals {
		w.heardRemovals[t] = heardRemoval{list: heard.list}
	}
	w.namedOff, w.added, w.isSplit = nil, nil, false
	w.isAnswered, w.overtookSaved = map[uint64]bool{}, map[string]bool{}
	for t, c := range w.disk.pending {
		for _, old := range append(slices.Clone(c.before), c) {
			w.before[t] = w.before[t].with(ownWish{follows: !old.ends, ends: old.ends})
		}
	}
	for t := range w.foreign {
		if isSaved := slices.Contains(saved.topics, t); w.comesOver(t) {
			w.wants[t] = true
		} else if w.hasNoneFor(saved.at) || !isSaved && !slices.Contains(w.topics, t) {
			w.wants[t] = isSaved
		} else if !saved.wasAsked && !w.isAhead(saved.at) {
			w.wants[t] = slices.Contains(w.topics, t)
		}
	}
	w.firstOwn, w.stands, w.isForLog, w.isGone = listNumber{}, false, false, false
	w.core.renewed(w.context, w.now)
	clear(w.overtaken)
	clear(w.overtakenAt)
	w.overtakenLists, w.skips, w.unread, w.wasChanged, w.overtook, w.unlisted, w.pausedUntil = 0, 0, nil, false, map[uint64]bool{}, 0, time.Time{}
	w.core.connect(true, w.now)
	w.pump()
}

func (w *followWorld) pump() {
	if w.skips > 0 {
		w.skips, w.isPumped = w.skips-1, false
		return
	}
	w.isPumped = true
	for range 12 {
		word := w.disk.saved.path
		due := w.core.next(w.now, false)
		if due.token {
			w.token = true
			w.asks["for a token"]++
		}
		if due.asksHost {
			w.asks["the host"]++
			w.owesQuestion = false
			if w.asked {
				w.fails("the host is asked for its list a second time")
			}
			w.asked = true
			if w.core.adoption == nil && !w.core.fresh && !w.disk.saved.wasAsked {
				w.fails("the host is asked for its list before the mark is saved")
			}
		}
		if n := due.news; !w.saveEvery && n != nil && n.list != nil && len(n.answered) == 0 && len(n.changes) == 0 && n.gap == nil && !n.listWasAsked && !n.listAskIsOver && len(n.takenOn) == 0 && len(n.takenOff) == 0 && maps.EqualFunc(n.list.leaves, w.disk.saved.leaves, slices.Equal) && slices.Equal(n.list.topics, w.disk.saved.topics) && n.list.leftOut == w.disk.saved.leftOut {
			w.derives(*n)
			w.savesInSilence(*n)
			w.endsUpTo(n.list.at)
			w.keeps(*n.list)
			w.core.isSaved(n.number, w.now)
			due.news = nil
		}
		if w.over && (due.news != nil || len(due.waits) > 0) {
			w.fails("the host hears of its topics after it has ended the session: %+v", due)
		}
		for _, wait := range due.waits {
			w.heard = append(w.heard, fmt.Sprintf("%s waits for %s", strings.TrimPrefix(wait.topic, "notifications."), w.now.Sub(wait.since)))
		}
		if due.refused != "" {
			w.heard = append(w.heard, "the call is refused: "+due.refused)
		}
		if n := due.news; n != nil {
			w.hears(*n)
			if w.news != nil {
				w.fails("the host is told %+v beside %+v, which it has not saved", *n, *w.news)
			}
			w.news = n
		}
		r := due.list
		if r != nil && r.Start && r.PathChangeSaved != word {
			w.fails("a start names the word %q of a move, and the host has saved %q", r.PathChangeSaved, word)
		}
		if r != nil {
			w.sends(*r)
		}
		if r == nil && due.news == nil && !due.asksHost {
			w.endsInTime()
			return
		}
	}
	w.fails("the library finds something due without end")
}

func (w *followWorld) notes(r native.SessionListRequest) {
	var words []string
	add := func(when bool, format string, args ...any) {
		if when {
			words = append(words, fmt.Sprintf(format, args...))
		}
	}
	short := func(topics []string) string {
		return strings.ReplaceAll(strings.Join(topics, " "), "notifications.", "")
	}
	add(r.End != "", "end %s", r.End)
	add(r.Start, "start")
	add(r.NewSession, "new")
	add(r.Whole, "whole [%s]", short(r.Add))
	add(r.CameBy != 0, "since the move %d", r.CameBy)
	add(!r.Whole && len(r.Add) > 0, "add %s", short(r.Add))
	add(len(r.Remove) > 0, "remove %s", short(r.Remove))
	add(len(r.Saved) > 0, "saved %s", short(r.Saved))
	add(r.PathChangeSaved != "", "path %s", r.PathChangeSaved)
	if r.Base != nil {
		add(true, "on %s:%d", r.Base.LogID, r.Base.ListSeq)
	}
	add(len(r.Replaces) > 0, "replaces %s", strings.Join(shortSessions(r.Replaces...), " "))
	w.calls = append(w.calls, strings.Join(words, ", "))
}

func (w *followWorld) hears(n followNews) {
	if n.list != nil && n.list.at == nil {
		w.fails("the host is to save a list without a place")
	}
	for t, reason := range n.takenOff {
		if heard := w.reasons[t]; reason == changedElsewhere && heard != "" {
			w.fails("the host hears that %s is gone without the reason %s, which a heartbeat has named", t, heard)
		}
		delete(w.reasons, t)
	}
	short := func(topic string) string { return strings.TrimPrefix(topic, "notifications.") }
	if n.gone {
		w.heard = append(w.heard, "gone")
	}
	if w.failed.number == n.number {
		if text := textOf(n); text != w.failed.text {
			w.fails("the save that failed comes again as %s, and it was %s", text, w.failed.text)
		}
	} else if n.list != nil {
		w.derives(n)
	}
	if n.list != nil {
		for _, t := range slices.Sorted(maps.Keys(n.takenOn)) {
			w.heard = append(w.heard, "taken on "+short(t)+": "+n.takenOn[t])
		}
		for _, t := range slices.Sorted(maps.Keys(n.takenOff)) {
			if w.disk.saved.takenOff[t] == "" {
				w.heard = append(w.heard, "taken off "+short(t)+": "+n.takenOff[t])
			}
		}
		for _, t := range slices.Sorted(maps.Keys(n.list.leaves)) {
			if !slices.Equal(w.disk.saved.leaves[t], n.list.leaves[t]) {
				w.heard = append(w.heard, short(t)+" leaves out "+strings.Join(n.list.leaves[t], " "))
			}
		}
		if n.list.leftOut != w.disk.saved.leftOut {
			w.heard = append(w.heard, fmt.Sprintf("%d left out since %d", n.list.leftOut, n.list.leftOutSince))
		}
	}
	for i, a := range n.answered {
		if slices.ContainsFunc(n.answered[i+1:], func(later followAnswer) bool { return later.topic == a.topic && later.number != a.number }) {
			continue
		}
		switch {
		case a.refused != nil && a.refused.Instead != "":
			w.heard = append(w.heard, "refused "+short(a.topic)+": "+a.refused.Reason+", instead "+a.refused.Instead)
		case a.refused != nil:
			w.heard = append(w.heard, "refused "+short(a.topic)+": "+a.refused.Reason)
		case a.ends:
			w.heard = append(w.heard, "ended "+short(a.topic))
		default:
			w.heard = append(w.heard, "followed "+short(a.topic))
		}
	}
}

func (w *followWorld) heardUpTo(at *native.SessionListBase) int {
	return 1 + slices.IndexFunc(w.lists, func(l heardList) bool { return at != nil && l.at == *at })
}

func (w *followWorld) endsUpTo(at *native.SessionListBase) {
	w.lists = w.lists[w.heardUpTo(at):]
}

type followTime struct{ wasMissing, isLost, isOurs bool }

func (w *followWorld) timeOf(n followNews, t string) (at followTime) {
	at.isOurs = true
	had := slices.Contains(w.disk.saved.topics, t)
	for _, l := range w.lists[:w.heardUpTo(n.list.at)] {
		has := slices.Contains(l.topics, t)
		follows, isStored := l.stored[t]
		switch {
		case has == had:
			continue
		case has:
			at.isLost = at.isLost && !(isStored && follows) && !l.tried[t].follows
		default:
			at.wasMissing = true
			at.isLost = at.isLost || !l.own[t].ends && !(isStored && !follows)
		}
		at.isOurs = l.own[t].explains(has) || isStored && follows == has
		had = has
	}
	return at
}

func (w *followWorld) lastHeard() (topics []string, at *native.SessionListBase) {
	topics, at = w.disk.saved.topics, w.disk.saved.at
	if len(w.lists) > 0 {
		l := w.lists[len(w.lists)-1]
		topics, at = l.topics, &l.at
	}
	return slices.DeleteFunc(slices.Clone(topics), func(t string) bool { return w.beatOff[t] }), at
}

func (w *followWorld) wasGiven(c followChange) bool {
	return w.gave[c.number] || slices.ContainsFunc(c.before, w.wasGiven)
}

func (w *followWorld) derives(n followNews) {
	isCompared := w.isGone && n.list.cameBy == w.goneIn || n.list.cameBy == w.disk.saved.cameBy && (w.disk.saved.at != nil || w.disk.saved.topics != nil)
	isRestored := func(t string) bool {
		c, waits := w.disk.pending[t]
		return waits && !slices.Contains(n.list.topics, t) && (c.provesFollow() || w.wasGiven(c) || isCompared && slices.Contains(w.disk.saved.topics, t))
	}
	for t := range n.takenOn {
		if !slices.Contains(n.list.topics, t) && !isRestored(t) {
			w.fails("the host hears that %s is back, and nothing proves that it was followed", t)
		}
	}
	w.hearsOfTheMove(n)
	if !isCompared {
		return
	}
	explains := func(t string, ends bool) bool {
		c, pending := w.disk.pending[t]
		if !pending || w.settled[c.number] {
			return false
		}
		return c.ends == ends
	}
	has := map[string]bool{}
	for _, t := range w.disk.saved.topics {
		has[t] = true
	}
	waits := func(t string) bool {
		c, waits := w.disk.pending[t]
		return waits && !c.ends && !slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.number == c.number })
	}
	for _, a := range n.answered {
		if !a.ends || !waits(a.topic) || !w.timeOf(n, a.topic).isLost {
			has[a.topic] = a.refused == nil && !a.ends
		}
	}
	for t, reason := range n.takenOff {
		c := w.disk.pending[t]
		if reason == changedElsewhere && (!has[t] && !c.provesFollow() && !(w.toldOn[t] && w.timeOf(n, t).isLost) || explains(t, true)) {
			w.fails("the host hears that %s is gone, and it did not have it", t)
		}
		has[t] = false
	}
	for t, reason := range n.takenOn {
		if (has[t] || explains(t, false) && reason != takenOnByMove) && !isRestored(t) && !(reason == takenOnByMove && (w.isSilent[t] || t == topicA && w.mayHearOfA)) && !w.timeOf(n, t).wasMissing {
			w.fails("the host hears that %s is new, and it had it", t)
		}
		has[t] = true
	}
	for t := range has {
		isAnswered := slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.topic == t })
		if w.timeOf(n, t).isLost && !isAnswered && n.takenOn[t] == "" && slices.Contains(n.list.topics, t) && slices.Contains(w.disk.saved.topics, t) {
			w.fails("%s was off the list for a while behind a slow save, and the host does not hear of it", t)
		}
	}
	for t := range w.toldOn {
		isAnswered := slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.topic == t })
		if w.toldOn[t] && w.timeOf(n, t).isLost && !isAnswered && !explains(t, true) && n.takenOn[t] == "" && n.takenOff[t] == "" && !slices.Contains(n.list.topics, t) {
			w.fails("%s has gone again, and the host has heard only that it is on again", t)
		}
	}
	for _, t := range n.list.topics {
		if at := w.disk.saved.at; at != nil && n.list.at != nil && *at == *n.list.at && !slices.Contains(w.disk.saved.topics, t) && n.takenOn[t] == "" {
			w.fails("a notice brings %s back onto the saved list", t)
		}
	}
	for i, a := range n.answered {
		isNewest := !slices.ContainsFunc(n.answered[i+1:], func(later followAnswer) bool { return later.topic == a.topic })
		if isNewest && a.refused == nil && !a.ends && !w.stored[a.number] && !(a.number&madeHere != 0 && w.storedHere[a.topic]) && (n.takenOff[a.topic] == "" || n.takenOff[a.topic] == changedElsewhere) {
			w.fails("the host hears that it follows %s, and no stored list carried it", a.topic)
		}
	}
	for _, t := range append(slices.Collect(maps.Keys(has)), n.list.topics...) {
		if real := slices.Contains(n.list.topics, t); has[t] != real && !explains(t, !real) && !w.timeOf(n, t).isOurs && (n.takenOn[t] == "" || !isRestored(t)) {
			w.fails("by what it is told the host has %s %t, and the list %t: %s", t, has[t], real, saveText(&n))
		}
	}
	for _, t := range w.disk.saved.topics {
		isEnded := !waits(t) && w.disk.pending[t].ends || slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.topic == t && (a.ends && !waits(t) || a.refused != nil) })
		if w.timeOf(n, t).isLost && !isEnded && !slices.Contains(n.list.topics, t) && n.takenOff[t] == "" && n.takenOn[t] == "" {
			w.fails("%s has gone, and the host has saved it and does not hear of it", t)
		}
	}
}

func (w *followWorld) hearsOfTheMove(n followNews) {
	lists, word := w.lists[:w.heardUpTo(n.list.at)], w.disk.saved.path
	var added, missed []string
	for _, l := range lists {
		added, missed = joined(added, l.added), joined(missed, l.missed)
		if l.word != "" {
			word = l.word
		}
	}
	if n.list.path != word {
		w.fails("a save has the word %q of a move, and the answers up to it say %q", n.list.path, word)
	}
	hears := func(t string, isRefused bool) bool {
		return slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.topic == t && (a.refused != nil || !isRefused) })
	}
	for _, t := range added {
		_, waits := w.disk.pending[t]
		switch isNew := !slices.Contains(w.disk.saved.topics, t) || w.isSilent[t]; {
		case !slices.Contains(n.list.topics, t):
		case isNew && !waits && !hears(t, false) && n.takenOn[t] == "" && w.isForgotten[t] != 0 && w.isForgotten[t] != n.list.cameBy:
			w.knownGaps++
		case isNew && !waits && !hears(t, false) && n.takenOn[t] == "":
			w.fails("a move has added %s, and the host does not hear of it", t)
		case len(lists) == 1 && n.takenOn[t] == changedElsewhere:
			w.fails("a move has added %s, and the host hears that another program did", t)
		}
	}
	for _, t := range missed {
		if _, waits := w.disk.pending[t]; !waits && !hears(t, true) && !slices.Contains(n.list.topics, t) && !slices.ContainsFunc(slices.Collect(maps.Keys(w.told)), func(word string) bool { return strings.HasPrefix(word, "refused: "+t+":0 ") }) {
			w.fails("the list lacks %s of the old side, and the host does not hear of it", t)
		}
	}
	for t, reason := range n.takenOn {
		if reason == takenOnByMove && !slices.Contains(added, t) {
			w.fails("the host hears that a move has added %s, and no answer says so", t)
		}
	}
}

func (w *followWorld) savesInSilence(n followNews) {
	answered := newestAnswers(n.answered)
	for _, t := range n.list.topics {
		a, isAnswered := answered[t]
		isTold := n.takenOn[t] != "" || isAnswered && !a.ends && a.refused == nil
		w.isSilent[t] = !isTold && (w.isSilent[t] || isAnswered || !slices.Contains(w.disk.saved.topics, t))
	}
	maps.DeleteFunc(w.isSilent, func(t string, _ bool) bool { return !slices.Contains(n.list.topics, t) })
	for _, l := range w.lists[:w.heardUpTo(n.list.at)] {
		for t, isSilent := range w.isSilent {
			if isSilent && len(l.added) > 0 && !slices.Contains(l.added, t) {
				w.isForgotten[t] = n.list.cameBy
			}
		}
	}
	maps.DeleteFunc(w.isForgotten, func(t string, _ uint64) bool { return !w.isSilent[t] })
}

func (w *followWorld) isASignInOut() bool {
	return slices.ContainsFunc(w.out, func(c *airList) bool { return c.request.Start && (!c.late || c.givenUp) })
}

func (w *followWorld) endsInTime() {
	if !w.over || w.closing || w.isASignInOut() && w.now.Before(w.endsBy) {
		return
	}
	if w.named != "" {
		w.fails("the end of the list does not go out, and nothing holds it")
	}
	w.closes()
	w.ended = true
}

func (w *followWorld) waitsForNoPage() {
	if w.over && !w.closing && !w.stands && !w.isForLog && !w.core.mail().cannotRead && !slices.ContainsFunc(w.out, func(c *airList) bool { return c.maySignIn }) {
		w.fails("the end waits for a page, and nothing that is out can sign the session in")
	}
}

func (w *followWorld) signsOut(isForLog bool) {
	w.stands, w.isForLog = false, isForLog && (w.stands || w.isForLog)
	for _, c := range w.out {
		c.maySignIn = false
	}
}

func (w *followWorld) isFree() bool {
	return !w.over && w.air == nil && w.unread == nil && !w.asked && !w.token && !w.now.Before(w.quiet) && w.core.state() == listRests && (w.heldRights == "" || w.heldRights == w.context)
}

func (w *followWorld) closes() {
	w.closing = true
	if w.isASignInOut() && w.now.Before(w.endsBy) {
		w.fails("the end goes out, and a sign-in that is out can still be answered")
	}
	for _, c := range w.out {
		c.late, c.givenUp = true, false
	}
	if w.air != nil && w.air.lost {
		w.air = nil
	}
}

func (w *followWorld) sends(r native.SessionListRequest) {
	w.notes(r)
	if wish := w.nextTry; wish.number != 0 && !r.Start && r.End == "" {
		if w.nextTry = (waitingWish{}); w.disk.pending[wish.topic].number == wish.number && !slices.Contains(append(slices.Clone(r.Add), r.Remove...), wish.topic) {
			w.fails("the next list goes without the change of %s, which has waited for it", wish.topic)
		}
	}
	if r.End != "" && !w.closing {
		w.closes()
	}
	if w.ended {
		w.fails("a list goes out after the session's end was answered")
	}
	if w.over && (r.End == "" || r.End != w.named) {
		w.fails("after the host has ended the session %+v goes, and the newest list that an answer has named is %q", r, w.named)
	}
	if w.sentNow++; w.sentNow > 10 {
		w.fails("%d lists go out in one moment", w.sentNow)
	}
	for _, t := range append(slices.Clone(r.Add), r.Remove...) {
		c, _ := w.waits(t)
		number := c.number
		if at, isOvertaken := w.overtakenAt[number]; isOvertaken && !r.Whole && w.overtaken[number] > 1 && w.now.Before(at.Add(5*time.Second)) {
			w.fails("the change of %s goes again without a pause after %d times \"changed\"", t, w.overtaken[number])
		}
	}
	if w.asked && r.End == "" {
		w.fails("a list goes out while the host is asked for its topics")
	}
	if r.End == "" && w.heldRights != "" && w.heldRights != w.context && !w.isFresh {
		w.fails("a list goes out on a list with other rights, and no new token has come")
	}
	switch {
	case r.End != "":
		if d := w.now.Sub(w.endedAt); d < 250*time.Millisecond {
			w.fails("the end goes again after %s", d)
		}
		w.endedAt = w.now
	case w.now.Before(w.quiet):
		w.fails("a list goes %s before the service's wait is over", w.quiet.Sub(w.now))
	case w.unread != nil && w.now.Before(w.unread.at.Add(5*time.Second)) && w.unread.goesAgainAs(r) && !w.carriesANewWord(w.unread, r):
		w.fails("a list whose answer could not be read goes again after %s", w.now.Sub(w.unread.at))
	}
	if w.air != nil {
		if since := w.now.Sub(w.air.at); since < 10*time.Second && r.End == "" {
			w.fails("a second list goes %s after the first, which has no answer", since)
		}
		w.early = w.air
	}
	for _, c := range w.out {
		if r.Start && !c.request.Start {
			c.isAbandoned, c.late, c.maySignIn = c.isAbandoned || !c.late, true, false
		}
	}
	if (r.Start || !w.stands) && !r.Whole && len(r.Add)+len(r.Remove)+len(r.Saved) > 0 {
		w.fails("the first list under these rights carries a change: %+v", r)
	}
	if w.alone && len(r.Add) > 1-min(1, len(r.Remove)) {
		w.fails("after a call that was too long an end and a follow, or two follows, go together: %+v", r)
	}
	if r.Whole && !w.mayWhole {
		w.fails("the whole list goes out, and the service has not said that it has none")
	}
	for t, c := range w.disk.pending {
		if r.Whole && r.Base != nil && !w.isGone && !c.ends && !w.afterWhole[c.number] && w.mayHaveFollowed(c) && !w.core.isBeingTold(t) && !slices.Contains(r.Add, t) {
			w.fails("the whole list lacks %s, whose follow waits, and the session may have followed it", t)
		}
	}
	if r.Whole && (!r.Start || !r.NewSession && !w.disk.saved.wasAsked) {
		w.fails("a whole list goes without a start or a saved mark: %+v", r)
	}
	for _, t := range append(slices.Clone(r.Add), r.Remove...) {
		_, waits := w.unsaved(t)
		if _, pending := w.disk.pending[t]; !pending && !waits && !r.Whole {
			w.fails("%s goes out as a change, and the host has none of it", t)
		}
		if c, pending := w.disk.pending[t]; pending && !r.Whole && w.isAnswered[c.number] {
			w.fails("the change of %s goes out once more, and a stored list has answered it", t)
		}
	}
	for _, t := range r.Saved {
		if slices.Contains(r.Add, t) || slices.Contains(r.Remove, t) {
			w.fails("%s is named as saved, and changed in the same list", t)
		}
		if reason := w.disk.saved.takenOff[t]; (reason == "" && w.toldRemovals[t] == 0 || reason == changedElsewhere) && (!slices.Contains(w.added, t) || !slices.Contains(w.disk.saved.topics, t) || w.namedOff[t] != "" || w.beatOff[t]) {
			w.fails("%s is named as saved, and the host has not saved it", t)
		}
	}
	w.air = &airList{number: w.core.call.number, request: r, at: w.now, maySignIn: true}
	for _, t := range r.Add {
		w.air.carries = append(w.air.carries, w.disk.pending[t].number)
	}
	for _, t := range append(slices.Clone(r.Add), r.Remove...) {
		c, waits := w.waits(t)
		if c.ends != slices.Contains(r.Remove, t) || r.Whole && !waits {
			continue
		}
		for _, wish := range append(slices.Clone(c.before), c) {
			w.air.numbers = append(w.air.numbers, wish.number)
		}
	}
	w.out = append(w.out, w.air)
}

func (w *followWorld) mayHaveFollowed(c followChange) bool {
	return !c.ends && !w.settled[c.number] && (w.putOff[c.number] || c.wasFollowed) || slices.ContainsFunc(c.before, w.mayHaveFollowed)
}

func (w *followWorld) unsaved(topic string) (made followChange, isMade bool) {
	for _, n := range w.core.news {
		for _, c := range n.changes {
			if c.topic == topic {
				made, isMade = c, true
			}
		}
	}
	return made, isMade
}

func (w *followWorld) waits(topic string) (followChange, bool) {
	if c, waits := w.disk.pending[topic]; waits {
		return c, true
	}
	return w.unsaved(topic)
}

func (w *followWorld) everyWait() []followChange {
	waits := slices.Collect(maps.Values(w.disk.pending))
	for _, n := range w.core.news {
		for _, c := range n.changes {
			if _, pending := w.disk.pending[c.topic]; !pending {
				waits = append(waits, c)
			}
		}
	}
	return waits
}

func (w *followWorld) carriesANewWord(before *airList, r native.SessionListRequest) bool {
	return slices.ContainsFunc(slices.Concat(r.Add, r.Remove), func(t string) bool {
		wish, waits := w.disk.pending[t]
		return waits && !slices.Contains(before.numbers, wish.number) && !slices.Contains(before.carries, wish.number)
	})
}

func (c *airList) goesAgainAs(r native.SessionListRequest) bool {
	was, now := slices.Concat(c.request.Add, c.request.Remove, c.request.Saved), slices.Concat(r.Add, r.Remove, r.Saved)
	carriesTheSame := len(was) == 0 && len(now) == 0 || slices.ContainsFunc(was, func(t string) bool { return slices.Contains(now, t) })
	return c.request.Start == r.Start && carriesTheSame
}

func (w *followWorld) isAhead(base *native.SessionListBase) bool {
	return base != nil && base.LogID == w.log && base.ListSeq > w.seq
}

func (w *followWorld) isBeyond(base *native.SessionListBase) bool {
	return w.isAhead(base) && w.beyond[base.Write]
}

func (w *followWorld) hasNoneFor(base *native.SessionListBase) bool {
	if w.isAhead(base) && !w.isBeyond(base) {
		return true
	}
	return !w.has || w.wholeWanted && (base == nil || base.LogID != w.log || w.isBeyond(base))
}

func (w *followWorld) serves(r native.SessionListRequest) native.SessionCallAnswer[native.SessionListResult] {
	list := func() *native.SessionList {
		l := &native.SessionList{SessionListBase: native.SessionListBase{LogID: w.log, ListSeq: w.seq, Write: w.write}, ListID: fmt.Sprint("i", w.signed), Topics: slices.Clone(w.topics), TakenOff: map[string][]string{}, CameBy: w.cameBy}
		for t, reason := range w.takenOff {
			l.TakenOff[reason] = append(l.TakenOff[reason], t)
		}
		for _, t := range slices.Sorted(maps.Keys(w.leaves)) {
			if slices.Contains(w.topics, t) {
				l.LeavesOut = append(l.LeavesOut, native.SessionTopicGap{Topic: t, What: w.leaves[t]})
			}
		}
		return l
	}
	result := &native.SessionListResult{}
	answer := native.SessionCallAnswer[native.SessionListResult]{RequestID: r.RequestID, Result: result}
	if r.End != "" {
		if w.has && r.End == fmt.Sprint("i", w.signed) {
			w.has, w.topics, w.takenOff = false, nil, map[string]string{}
		}
		result.Status = native.SessionListStatusEnded
		return answer
	}
	switch {
	case w.unavailable:
		return native.SessionCallAnswer[native.SessionListResult]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 1000}}
	case w.hasNoneFor(r.Base) && (!r.Whole || r.CameBy != w.cameBy):
		result.Status, result.CameBy = native.SessionListStatusNoList, w.cameBy
		return answer
	case !w.hasNoneFor(r.Base) && (r.Base == nil || r.Base.LogID != w.log || r.Base.ListSeq != w.seq || r.Base.Write != w.write):
		result.Status, result.List, result.ContextID = native.SessionListStatusChanged, list(), w.foreignContext
		if r.Base != nil && !w.isBeyond(r.Base) && w.entries[r.Base.ListSeq] != r.Base.Write {
			result.Gap = w.gap
		}
		return answer
	}
	if w.isFirst && w.isUnread {
		return native.SessionCallAnswer[native.SessionListResult]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 1000}}
	}
	added := 0
	for _, t := range r.Add {
		if !w.closed[t] && !w.unjudged[t] && !slices.Contains(w.topics, t) {
			added++
		}
	}
	if !r.Whole && added > w.room {
		return native.SessionCallAnswer[native.SessionListResult]{RequestID: r.RequestID, Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalListTooLarge}}
	}
	if r.Whole {
		w.has, w.topics, w.takenOff, w.waiting = true, nil, map[string]string{}, map[string]bool{}
		w.wholeWanted = false
		if w.isAhead(r.Base) && !w.isBeyond(r.Base) {
			w.seq = r.Base.ListSeq
		}
		result.Gap = w.gap
	}
	if r.Start {
		w.signed++
		w.names, w.signedOn[w.log] = false, true
	}
	result.Status = native.SessionListStatusStored
	for _, t := range r.Add {
		delete(w.takenOff, t)
		delete(w.waiting, t)
		switch {
		case w.closed[t]:
			result.Refused = append(result.Refused, native.SessionTopicRefusal{Topic: t, Reason: closedWord, Instead: w.instead})
		case r.Whole && len(w.topics) >= w.room:
			result.Refused = append(result.Refused, native.SessionTopicRefusal{Topic: t, Reason: "list_full"})
		case w.unjudged[t]:
			if result.Later == nil {
				result.Later = &native.SessionTopicsLater{RetryAfterMs: 30000}
			}
			result.Later.Topics = append(result.Later.Topics, t)
			w.waiting[t] = true
		default:
			w.takes(t)
		}
	}
	for _, t := range r.Remove {
		w.drops(t)
		delete(w.takenOff, t)
		delete(w.waiting, t)
	}
	for _, t := range r.Saved {
		delete(w.takenOff, t)
	}
	if r.Start && w.word != "" && !w.isUnread {
		if result.PathChangeSaved = w.word; r.PathChangeSaved != w.word {
			w.namesTheOldSide(r, result)
		}
	}
	w.isFirst = false
	w.writes()
	w.foreignContext = w.context
	result.List = list()
	return answer
}

func (w *followWorld) namesTheOldSide(r native.SessionListRequest, result *native.SessionListResult) {
	if w.isFirst {
		w.takesOver(r.Add)
	}
	for _, t := range w.old {
		switch {
		case slices.Contains(r.Add, t), w.takenOff[t] != "":
		case slices.Contains(w.topics, t):
			result.Added = append(result.Added, t)
		case w.waiting[t]:
			if result.Later == nil {
				result.Later = &native.SessionTopicsLater{RetryAfterMs: 30000}
			}
			result.Later.Topics = append(result.Later.Topics, t)
		case w.closed[t]:
			result.Refused = append(result.Refused, native.SessionTopicRefusal{Topic: t, Reason: closedWord})
		default:
			result.Refused = append(result.Refused, native.SessionTopicRefusal{Topic: t, Reason: native.SessionTopicReasonNotTakenOver})
		}
	}
}

func (w *followWorld) takesOver(named []string) {
	w.isFirst = false
	for _, t := range w.old {
		_, waits := w.disk.pending[t]
		switch {
		case slices.Contains(named, t):
		case w.closed[t], !w.unjudged[t] && len(w.topics) >= w.room:
			w.wants[t] = w.wants[t] && waits
		case w.unjudged[t]:
			w.waiting[t] = true
		default:
			w.takes(t)
		}
	}
}

func (w *followWorld) comesOver(t string) bool {
	return slices.Contains(w.old, t) && (w.isFirst && !w.closed[t] || w.waiting[t] && !w.isMade[t])
}

func (w *followWorld) comesBack(brings []string, without string) {
	old, _ := w.lastHeard()
	switch {
	case w.has:
		old = slices.Clone(w.topics)
	case w.isFirst:
		old = slices.Clone(w.old)
	}
	if !w.happens("the list is lost in a move") {
		w.cameBy += 7
	}
	w.old = slices.DeleteFunc(joined(old, brings), func(t string) bool { return t == without })
	w.isMade = map[string]bool{}
	w.word, w.isFirst = fmt.Sprintf("%d.%s", w.cameBy, w.log), true
	for _, t := range w.old {
		if w.carried[t]++; w.carried[t] > 1 {
			w.again["refused: "+t+":0"]++
		}
		if _, waits := w.disk.pending[t]; !waits && !w.closed[t] {
			w.wants[t], w.foreign[t] = true, true
		}
	}
}

func (w *followWorld) writes() {
	w.seq++
	w.write = callID(w.seq + w.losses<<32 + uint64(w.logs)<<48)
	w.entries[w.seq] = w.write
	w.positions[native.SessionListBase{LogID: w.log, ListSeq: w.seq, Write: w.write}] = slices.Clone(w.topics)
}

func (w *followWorld) takes(t string) {
	delete(w.takenOff, t)
	delete(w.waiting, t)
	if !slices.Contains(w.topics, t) {
		w.topics = append(w.topics, t)
	}
}

func (w *followWorld) drops(t string) {
	w.topics = slices.DeleteFunc(w.topics, func(have string) bool { return have == t })
}

func (w *followWorld) comes(c *airList, a native.SessionCallAnswer[native.SessionListResult]) {
	answers := w.core.answers
	if a.Result != nil {
		w.mayTellAgain(c.losses)
	}
	if a.Result == nil && a.Refusal.Code == native.SessionCallRefusalUnavailable && w.isFirst && w.isUnread && !c.late {
		w.quiet = slices.MaxFunc([]time.Time{w.quiet, w.now.Add(time.Second)}, time.Time.Compare)
	}
	isDefinite := a.Result != nil || a.Refusal.Code == native.SessionCallRefusalListTooLarge
	isLast := !c.late && isDefinite
	if isDefinite {
		isDropped := a.Refusal != nil && len(c.request.Add) == 1 && len(c.request.Remove)+len(c.request.Saved) == 0
		for _, number := range c.numbers {
			w.given[number], w.settled[number] = false, w.settled[number] || isDropped
		}
	}
	if isDefinite && (!c.late || c.givenUp || c.isAbandoned) && (a.Result == nil || a.Result.Status != native.SessionListStatusStored) {
		w.out = slices.DeleteFunc(slices.Clone(w.out), func(other *airList) bool { return other == c })
	}
	list := (*native.SessionList)(nil)
	if a.Result != nil {
		list = a.Result.List
	}
	isMarked := w.disk.saved.wasAsked
	if isLast && w.air != nil {
		w.early, w.air = w.air, nil
		if w.early.lost {
			w.early = nil
		}
	}
	for _, other := range w.out {
		if isLast && other != c {
			other.late, other.givenUp, other.isAbandoned, other.maySignIn = true, false, false, false
		}
	}
	if isLast {
		w.alone = a.Refusal != nil
		if w.alone {
			w.isSplit, w.parts = true, append(w.parts, c.numbers...)
		}
	}
	for _, other := range w.out {
		if w.over && isDefinite && (!c.late || c.isAbandoned || c.givenUp) && other != c && !c.request.Start && !other.request.Start {
			other.maySignIn = false
		}
	}
	if w.over && !w.closing && a.Result != nil && c.maySignIn {
		hasNone := a.Result.Status == native.SessionListStatusNoList
		w.stands, w.isForLog = a.Result.Status == native.SessionListStatusStored || w.stands && !hasNone, w.isForLog && !hasNone
	}
	switch {
	case c.late:
	case a.Result != nil && a.Result.Status == native.SessionListStatusNoList:
		w.mayWhole, w.stay = true, a.Result.CameBy
		if !w.over {
			w.signsOut(false)
		}
	case a.Result != nil:
		w.mayWhole, w.behind, w.stands = false, false, w.stands || a.Result.Status == native.SessionListStatusStored
	}
	if !w.closing && (!c.late || c.givenUp || c.isAbandoned) && a.Result != nil && a.Result.List != nil {
		w.named = a.Result.List.ListID
	}
	w.unread, w.ended = nil, w.ended || c.request.End != "" && a.Result != nil
	w.core.answered(c.number, &a, w.now)
	if wasGivenUp, wasAbandoned := c.givenUp, c.isAbandoned; isDefinite && (wasGivenUp || wasAbandoned) {
		for _, other := range w.out {
			if wasGivenUp && other.givenUp {
				other.givenUp, other.maySignIn = false, false
			}
			other.isAbandoned = other.isAbandoned && !wasAbandoned
		}
		if w.air != nil && w.air.late {
			w.early, w.air = w.air, nil
		}
	}
	counts := a.Result != nil && !c.late && !w.over
	switch isCounted := w.core.answers != answers; {
	case w.over:
		w.waitsForNoPage()
	case isCounted && c.late:
		w.fails("a second answer to one call counts")
	case isCounted != counts:
		w.fails("an answer counts %t, want %t: %+v", isCounted, counts, a.Result)
	}
	if counts {
		w.wasChanged = a.Result.Status == native.SessionListStatusChanged
		if carries := len(c.numbers)+len(c.request.Saved) > 0; carries && !c.request.Whole {
			w.unlisted = map[string]int{native.SessionListStatusNoList: w.unlisted + 1, native.SessionListStatusChanged: w.unlisted}[a.Result.Status]
		}
		for _, number := range c.numbers {
			w.overtook[number] = w.overtook[number] || w.wasChanged
		}
	}
	_, before := w.lastHeard()
	isOwed := c.request.Start || !w.stands || len(c.numbers)+len(c.request.Saved) > 0 || w.heldRights != "" && w.heldRights != w.context
	switch {
	case !counts || list == nil:
	case a.Result.Status == native.SessionListStatusStored:
		w.pausedUntil = time.Time{}
	case !c.request.Start && len(c.numbers)+len(c.request.Saved) == 0:
		w.pausedUntil = w.now.Add(30*time.Second + 30*time.Second/4)
	}
	if counts && list != nil && a.Result.Status == native.SessionListStatusChanged && w.air == nil {
		for _, number := range c.numbers {
			w.overtaken[number]++
			w.overtakenAt[number] = w.now
		}
		if isOwed {
			w.overtakenLists++
		}
		for _, t := range c.request.Saved {
			w.overtookSaved[t] = true
		}
		if before != nil && before.LogID != list.LogID {
			w.signsOut(true)
		}
	}
	if counts && list != nil {
		for _, t := range list.Topics {
			w.again["refused: "+t+":0"]++
			delete(w.reasons, t)
		}
		for _, no := range a.Result.Refused {
			if newest, waits := w.disk.pending[no.Topic]; waits && c.request.Whole && slices.Contains(c.request.Add, no.Topic) && !slices.Contains(c.numbers, newest.number) {
				w.again["refused: "+no.Topic+":0"]++
			}
		}
		w.lists = append(w.lists, w.hearsList(c, a.Result))
		w.keepsWhatIsAhead()
		w.out, w.before, w.beatOff = nil, map[string]ownWish{}, map[string]bool{}
		if w.namedOff = reasons(list.TakenOff); a.Result.Status == native.SessionListStatusStored {
			w.added = a.Result.Added
		}
		held := a.Result.ContextID
		if a.Result.Status == native.SessionListStatusStored {
			for _, number := range c.numbers {
				w.settled[number] = true
				delete(w.overtaken, number)
			}
			if a.Result.Later != nil {
				for _, t := range a.Result.Later.Topics {
					c, _ := w.waits(t)
					w.putOff[c.number] = true
					delete(w.afterWhole, c.number)
					delete(w.settled, c.number)
					delete(w.overtaken, c.number)
				}
			}
			for _, number := range c.numbers {
				w.isAnswered[number] = w.settled[number]
			}
			for _, t := range c.request.Saved {
				delete(w.overtookSaved, t)
			}
			isOpen := slices.ContainsFunc(w.added, func(t string) bool { return w.overtookSaved[t] })
			held = w.context
			if w.firstOwn.logID != list.LogID {
				w.firstOwn = listNumber{list.LogID, list.ListSeq}
			}
			for _, number := range c.carries {
				w.stored[number] = true
			}
			for _, t := range c.request.Add {
				w.storedHere[t] = true
			}
			waits, isShared := w.everyWait(), slices.ContainsFunc(w.parts, func(number uint64) bool { return w.overtook[number] })
			isPart := func(c followChange) bool { return !w.settled[c.number] && slices.Contains(w.parts, c.number) }
			if !isOpen && len(c.request.Saved)+len(w.disk.saved.takenOff) == 0 && !slices.ContainsFunc(waits, func(c followChange) bool {
				return isShared && isPart(c) || !w.settled[c.number] && (w.overtaken[c.number] > 0 || w.overtook[c.number])
			}) {
				w.overtakenLists = 0
				if !slices.ContainsFunc(waits, isPart) {
					w.parts = nil
				}
			}
		}
		w.isFresh = w.isFresh && held == w.heldRights
		w.heldRights = held
	}
	c.late, c.givenUp, c.maySignIn = true, false, false
	w.isPumped = false
	w.pump()
	if isFirst := counts && list != nil && a.Result.Status == native.SessionListStatusChanged && w.overtakenLists == 1; isFirst && len(c.numbers) > 0 && !c.request.Start && w.isPumped && w.isFree() && w.core.goes(w.now) {
		w.fails("a change waits after its first \"changed\"")
	}
	if b := c.request.Base; counts && list != nil && a.Result.Status == native.SessionListStatusChanged && b != nil && !c.request.Whole && !w.asked && !w.over &&
		(b.LogID == list.LogID && list.ListSeq < b.ListSeq || c.request.Start && isMarked && b.LogID != list.LogID) {
		if w.owesQuestion = true; w.isPumped && w.news == nil && w.failed.number == 0 {
			w.fails("%s:%d comes for %s:%d, and the host is not asked for its topics", list.LogID, list.ListSeq, b.LogID, b.ListSeq)
		}
	}
}

func (w *followWorld) hearsList(c *airList, r *native.SessionListResult) heardList {
	l := heardList{at: r.List.SessionListBase, topics: r.List.Topics, own: map[string]ownWish{}, tried: maps.Clone(w.before), stored: map[string]bool{}, added: r.Added, word: r.PathChangeSaved, repeats: map[string]int{}}
	for t := range reasons(r.List.TakenOff) {
		if removal, isUnnamed := c.unnamed[t]; isUnnamed {
			l.repeats[t] = removal
		}
	}
	for _, no := range r.Refused {
		if !slices.Contains(c.request.Add, no.Topic) {
			l.missed = append(l.missed, no.Topic)
		}
	}
	for _, other := range w.out {
		if other == c {
			continue
		}
		for _, t := range other.request.Add {
			l.tried[t] = l.tried[t].with(ownWish{follows: true})
		}
		for _, t := range other.request.Remove {
			l.tried[t] = l.tried[t].with(ownWish{ends: true})
		}
	}
	if r.Status == native.SessionListStatusStored {
		for _, t := range c.request.Add {
			l.stored[t] = true
		}
		for _, t := range c.request.Remove {
			l.stored[t] = false
		}
		for _, no := range r.Refused {
			delete(l.stored, no.Topic)
		}
	}
	maps.Copy(l.own, l.tried)
	for t, wish := range w.disk.pending {
		if _, isStored := l.stored[t]; !isStored || !slices.Contains(c.carries, wish.number) {
			l.own[t] = l.own[t].with(ownWish{follows: !wish.ends, ends: wish.ends})
		}
	}
	if r.Later != nil {
		for _, t := range r.Later.Topics {
			delete(l.stored, t)
			l.own[t] = l.own[t].with(ownWish{ends: true})
		}
	}
	return l
}

func (w *followWorld) owesSaved() bool {
	isTold := func(t string) bool { return w.toldRemovals[t] > 0 }
	heard := joined(slices.Collect(maps.Keys(w.namedOff)), slices.Collect(maps.Keys(w.beatOff)))
	return slices.ContainsFunc(heard, isTold) || slices.ContainsFunc(w.added, func(t string) bool { return slices.Contains(w.disk.saved.topics, t) })
}

func (w *followWorld) agent(topic string, ends bool) {
	if !w.over {
		_, waits := w.waits(topic)
		for _, c := range w.everyWait() {
			waits = waits || w.overtaken[c.number] > 0 || slices.ContainsFunc(c.before, func(old followChange) bool { return w.overtaken[old.number] > 0 })
		}
		owesSaved := w.owesSaved()
		isFree, calls := w.isFree() && !waits && (owesSaved || !w.core.goes(w.now)) && !w.core.isBeingTold(topic), len(w.calls)
		w.isPumped = false
		w.agentAlone(topic, ends)
		w.pump()
		switch {
		case !isFree || !w.isPumped || len(w.calls) != calls:
		case !owesSaved:
			w.fails("the change of %s waits, and nothing else was owed", topic)
		case !w.alone && len(w.parts) == 0:
			w.nextTry = waitingWish{topic, w.disk.pending[topic].number, w.now.Add(30*time.Second + 30*time.Second/4)}
		}
	}
}

func (w *followWorld) agentAlone(topic string, ends bool) {
	if !slices.ContainsFunc(w.everyWait(), func(c followChange) bool { return !c.ends && !w.settled[c.number] }) {
		w.alone, w.isSplit = false, false
	}
	have, waits := w.disk.pending[topic]
	c := followChange{topic: topic, ends: ends, wasFollowed: !ends && w.disk.followed[topic]}
	if waits {
		c.wasFollowed = !ends && have.wasFollowed
		c.before, have.before = have.before, nil
		c.before = append(slices.Clone(c.before), have)
	}
	c.number = w.core.wishes(topic, ends, c.wasFollowed, w.now)
	w.afterWhole[c.number] = w.core.recovery.isWhole
	w.disk.pending[topic] = c
	w.wants[topic] = !ends
	delete(w.foreign, topic)
	w.forgets(topic)
	w.forgetsRefusals(topic, c.number)
	delete(w.reasons, topic)
}

func (w *followWorld) mayTellAgain(losses uint64) {
	told := slices.Collect(maps.Keys(w.toldRemovals))
	if w.news != nil {
		told = joined(told, slices.Collect(maps.Keys(w.news.takenOff)))
	}
	told = joined(told, slices.Collect(maps.Keys(w.beatOff)))
	for _, t := range told {
		if w.toldAgain[t] == nil {
			w.toldAgain[t] = map[uint64]bool{}
		}
		for loss := losses; loss < w.losses; loss++ {
			w.toldAgain[t][loss] = true
		}
	}
}

func (w *followWorld) namesNoRemoval(h followBeat) {
	named := reasons(h.takenOff)
	for t, heard := range w.heardRemovals {
		if h.saves < heard.saves || h.list.logID != heard.list.logID || h.list.seq <= heard.list.seq || named[t] != "" {
			continue
		}
		for _, c := range w.out {
			if c.unnamed == nil {
				c.unnamed = map[string]int{}
			}
			c.unnamed[t] = w.removals[t]
		}
	}
}

func (w *followWorld) isTakenOff(t string, at *native.SessionListBase) {
	for _, l := range w.lists[:w.heardUpTo(at)] {
		if removal, repeats := l.repeats[t]; repeats {
			if w.repeated[t] == nil {
				w.repeated[t] = map[int]bool{}
			}
			w.repeated[t][removal] = true
		}
	}
	if at != nil {
		w.heardRemovals[t] = heardRemoval{listNumber{at.LogID, at.ListSeq}, w.core.saves + 1}
	}
	w.toldRemovals[t]++
	if w.toldRemovals[t] > w.removals[t]+len(w.toldAgain[t])+len(w.repeated[t]) {
		w.fails("the host hears of %d removals of %s, and the service has made %d", w.toldRemovals[t], t, w.removals[t])
	}
	c, waits := w.disk.pending[t]
	if !waits {
		return
	}
	left := slices.DeleteFunc(append(slices.Clone(c.before), c), followChange.isMarked)
	if len(left) == 0 {
		delete(w.disk.pending, t)
		return
	}
	c = left[len(left)-1]
	c.before = left[:len(left)-1]
	w.disk.pending[t] = c
	w.wants[t] = !c.ends
}

func (w *followWorld) keeps(list followed) {
	if at := w.disk.saved.at; at == nil || list.at == nil || *list.at != *at {
		w.isGone, w.disk.isGone = false, false
	}
	w.disk.saved.followed = list
}

func (w *followWorld) saves() {
	n := w.news
	w.news, w.failed = nil, failedNews{}
	isMoved := n.list != nil && n.list.cameBy != w.disk.saved.cameBy
	if n.list != nil {
		w.savesInSilence(*n)
	}
	if n.listWasAsked {
		w.disk.saved.wasAsked = true
	}
	if n.listAskIsOver {
		w.disk.saved.wasAsked = false
	}
	if n.gone {
		w.gone++
		w.isGone, w.goneIn, w.disk.isGone = true, w.stay, true
		w.disk.saved.topics, w.disk.saved.leaves, w.isSilent = nil, nil, map[string]bool{}
		for t := range w.wants {
			if _, pending := w.disk.pending[t]; !pending {
				delete(w.wants, t)
			}
		}
	}
	for _, a := range n.answered {
		if !a.ends && a.refused == nil {
			w.forgets(a.topic)
		}
	}
	if n.list != nil {
		for _, t := range n.list.topics {
			w.forgets(t)
			w.forgetsRefusals(t, 0)
		}
		for t, reason := range n.takenOff {
			if reason != changedElsewhere {
				w.isTakenOff(t, n.list.at)
			} else if w.disk.saved.takenOff[t] != reason {
				w.told["taken off: "+t+": "+reason]++
			}
		}
		w.keeps(*n.list)
		w.endedAway, w.followedAway = false, false
	}
	if n.gone {
		w.disk.followed = map[string]bool{}
	}
	for _, a := range n.answered {
		w.disk.followed[a.topic] = !a.ends && a.refused == nil
		if a.refused != nil {
			w.told[fmt.Sprintf("refused: %s:%d %s", a.topic, a.number, a.refused.Reason)]++
		}
		if isWaiting := w.given[a.number]; isWaiting && a.number != 0 && !a.isRemoved {
			w.fails("a save strikes the change %d of %s, which the host has given since the answer came", a.number, a.topic)
		}
		have, pending := w.disk.pending[a.topic]
		if pending && have.number != a.number {
			have.before = slices.DeleteFunc(slices.Clone(have.before), func(old followChange) bool { return old.number == a.number })
			w.disk.pending[a.topic] = have
			continue
		}
		delete(w.disk.pending, a.topic)
		if a.refused != nil {
			w.wants[a.topic] = false
		}
	}
	for _, c := range n.changes {
		w.isMade[c.topic] = true
		if have, pending := w.disk.pending[c.topic]; !pending || have.id != "" && have.id == c.id {
			w.disk.pending[c.topic] = c
		}
	}
	if n.list != nil {
		for t := range w.wants {
			if w.foreign[t] || isMoved {
				w.hasHeard(t, slices.Contains(n.list.topics, t))
			}
		}
		for t := range n.takenOff {
			w.hasHeard(t, false)
			w.disk.followed[t] = false
		}
		w.mayHearOfA = w.mayHearOfA && n.takenOn[topicA] == ""
		for t := range n.takenOn {
			w.hasHeard(t, true)
			w.disk.followed[t] = true
		}
		for t := range n.takenOff {
			delete(w.toldOn, t)
		}
		for t := range w.toldOn {
			if _, waits := w.disk.pending[t]; !waits {
				delete(w.toldOn, t)
			}
		}
		for t := range n.takenOn {
			w.forgets(t)
			_, w.toldOn[t] = w.disk.pending[t]
			if c, waits := w.disk.pending[t]; waits {
				c.wasFollowed, c.before = false, slices.Clone(c.before)
				for i := range c.before {
					c.before[i].wasFollowed = false
				}
				w.disk.pending[t] = c
			}
		}
	}
	if n.list != nil {
		w.endsUpTo(n.list.at)
	}
	w.core.isSaved(n.number, w.now)
	w.pump()
}

func (w *followWorld) forgetsRefusals(topic string, number uint64) {
	maps.DeleteFunc(w.told, func(word string, _ int) bool {
		return strings.HasPrefix(word, fmt.Sprintf("refused: %s:%d ", topic, number))
	})
}

func (w *followWorld) forgetsAnswers(topic string) {
	isPending := fmt.Sprintf("refused: %s:%d ", topic, w.disk.pending[topic].number)
	maps.DeleteFunc(w.told, func(word string, _ int) bool {
		return strings.HasPrefix(word, "refused: "+topic+":") && !strings.HasPrefix(word, "refused: "+topic+":0 ") && !strings.HasPrefix(word, isPending)
	})
}

func (w *followWorld) forgets(topic string) {
	maps.DeleteFunc(w.told, func(word string, _ int) bool { return strings.HasPrefix(word, "taken off: "+topic) })
}

func (w *followWorld) hasHeard(t string, on bool) {
	if _, pending := w.disk.pending[t]; !pending {
		_, b := w.lastHeard()
		w.wants[t] = on
		if w.comesOver(t) {
			w.wants[t], w.foreign[t] = true, true
		} else if has := slices.Contains(w.topics, t); w.has && !w.wholeWanted && !w.isAhead(b) && has != on {
			w.wants[t], w.foreign[t] = has, true
		}
	}
}

func (w *followWorld) beats() {
	h := followBeat{list: listNumber{w.log, w.seq}, write: w.write, listRead: true, sent: w.now, takenOff: map[string][]string{}, answers: w.core.answers, saves: w.core.saves, names: w.names}
	if !w.has {
		h.list.seq = 0
	}
	for t, reason := range w.takenOff {
		h.takenOff[reason] = append(h.takenOff[reason], t)
	}
	w.beat = &h
}

var followEvents = []string{
	"the agent follows A", "the agent ends A", "the agent follows B", "the agent follows C", "the agent ends C", "another program ends C", "another program follows B",
	"another program ends A", "another program follows C", "another program confirms each removal",
	"the list is answered", "the answer cannot be read", "the answer is lost", "the request is lost", "the list is told to wait", "an earlier list is answered", "an earlier list is told to wait", "an earlier list is malformed",
	"the host saves", "the host puts it off", "the program starts again", "the connection breaks", "the rights change",
	"the service has no list any more", "the log is restored", "the log before comes back", "C is closed", "A is closed", "C is open again", "A cannot be judged", "A can be judged",
	"a heartbeat goes out", "the heartbeat is answered", "time passes", "the host gives its list", "the host knows no list",
	"the log loses its end", "the log loses a million lists", "a live copy comes", "a live copy of the old log comes", "a page comes",
	"the record is read to its end", "another program stores its list", "one topic more fits", "no topic more fits", "the names are wanted", "the host ends the session",
	"the loop is busy", "the mail says no list", "another program stays ahead",
	"the service takes the list", "another program begins a list", "a program with other rights stores the list", "the new token comes", "the list is lost in a move",
	"the agent ends C on the other path", "the agent follows A on the other path", "a move brings A and B",
	"the record of the move cannot be read", "the record of the move can be read",
}

func (w *followWorld) changesElsewhere(topic string, ends bool) (happened bool) {
	if !w.has || slices.Contains(w.topics, topic) != ends || !ends && w.closed[topic] {
		return false
	}
	if ends {
		w.drops(topic)
	} else {
		w.takes(topic)
	}
	w.writes()
	w.wholeWanted, w.behind, w.foreignContext = false, true, w.context
	if _, pending := w.disk.pending[topic]; !pending {
		w.foreign[topic] = true
		if !ends || !slices.Contains(w.disk.saved.topics, topic) {
			w.wants[topic] = !ends
		}
	}
	w.keepsWhatIsAhead()
	return true
}

func (w *followWorld) keepsWhatIsAhead() (isAhead bool) {
	known, at := w.lastHeard()
	if isAhead = w.hasNoneFor(at); isAhead {
		w.keepsForeign(known)
	}
	return isAhead
}

func (w *followWorld) keepsWhatCounts() {
	if !w.keepsWhatIsAhead() {
		w.keepsForeign(w.topics)
	}
}

func (w *followWorld) keepsForeign(topics []string) {
	for t := range w.foreign {
		if _, pending := w.disk.pending[t]; !pending {
			w.wants[t] = slices.Contains(topics, t) || w.comesOver(t)
		}
	}
}

func (w *followWorld) signsInAgain(before string) {
	if before == "" || w.core.log != "" {
		return
	}
	w.signsOut(true)
	for _, c := range w.out {
		if !c.late {
			c.late, c.givenUp, c.isAbandoned = true, c.request.Start, !c.request.Start
		}
	}
}

func (w *followWorld) isOvertakenForAMinute() {
	lists, questions, most, until := len(w.calls), 0, 8, w.now.Add(time.Minute)
	for w.wrong == "" && !w.now.After(until) {
		switch {
		case w.asked:
			questions++
			w.happens("the host gives its list")
		case w.token:
			w.happens("the new token comes")
		case w.news != nil:
			if w.now.After(until.Add(-time.Minute)) {
				most = 10
			}
			w.happens("the host saves")
		case w.air != nil && !w.air.lost:
			w.writes()
			w.wholeWanted, w.behind = false, true
			w.happens("the list is answered")
		case !w.happens("time passes"):
			return
		}
		if n := len(w.calls) - lists; n > most || questions > 8 {
			w.fails("%d lists and %d questions to the host go in %s", n, questions, w.now.Sub(until.Add(-time.Minute)))
		}
	}
}

func (w *followWorld) happens(event string) (happened bool) {
	w.sentNow = 0
	if event != "time passes" && event != "the host saves" {
		w.nextTry = waitingWish{}
	}
	switch event {
	case "the agent follows A":
		w.agent(topicA, false)
	case "the agent ends A":
		w.agent(topicA, true)
	case "the agent follows B":
		w.agent(topicB, false)
	case "the agent ends C":
		w.agent(topicC, true)
	case "the agent follows C":
		w.agent(topicC, false)
	case "another program ends C", "another program ends A":
		return w.changesElsewhere(map[bool]string{true: topicC, false: topicA}[event == "another program ends C"], true)
	case "another program follows B", "another program follows C":
		return w.changesElsewhere(map[bool]string{true: topicB, false: topicC}[event == "another program follows B"], false)
	case "the list is answered", "the answer is lost", "the request is lost", "the list is told to wait":
		c := w.air
		if c == nil || c.lost {
			return false
		}
		if c.late && event != "the list is answered" {
			w.air = nil
			return true
		}
		switch event {
		case "the request is lost":
			c.lost = true
			return true
		case "the list is told to wait":
			w.air, w.quiet = nil, w.now.Add(20*time.Second)
			w.comes(c, native.SessionCallAnswer[native.SessionListResult]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 20000}})
			return true
		}
		a := w.makes(c)
		if event == "the answer is lost" {
			c.lost = true
			return true
		}
		w.air = nil
		w.comes(c, a)
	case "the answer cannot be read":
		c := w.air
		if c == nil || c.lost {
			return false
		}
		w.makes(c)
		w.air, w.unread = nil, c
		c.late, c.givenUp, c.isAbandoned, c.maySignIn = true, false, false, false
		w.core.answered(c.number, nil, w.now)
		w.pump()
	case "an earlier list is answered", "an earlier list is told to wait", "an earlier list is malformed":
		c := w.early
		if c == nil {
			return false
		}
		w.early = nil
		if event == "an earlier list is malformed" {
			if c.late || w.over {
				return false
			}
			next, isRested := w.core.wake(w.now), w.isPumped
			w.comes(c, native.SessionCallAnswer[native.SessionListResult]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalBadRequest}})
			if isRested && w.core.wake(w.now) != next {
				w.fails("an earlier try was malformed, and the next list no longer goes at %s", next.Sub(boxStart))
			}
			return true
		}
		if event == "an earlier list is told to wait" {
			if c.late {
				return false
			}
			w.quiet = w.now.Add(20 * time.Second)
			w.comes(c, native.SessionCallAnswer[native.SessionListResult]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 20000}})
			return true
		}
		w.comes(c, w.makes(c))
	case "the service takes the list":
		if w.air == nil || w.air.lost || w.air.made != nil {
			return false
		}
		w.makes(w.air)
	case "another program confirms each removal":
		if !w.has || len(w.takenOff) == 0 {
			return false
		}
		w.takenOff = map[string]string{}
		w.writes()
		w.keepsWhatIsAhead()
	case "another program begins a list":
		if w.has || w.isFirst && (w.isUnread || slices.ContainsFunc(w.old, func(t string) bool { return w.unjudged[t] })) {
			return false
		}
		w.has, w.wholeWanted, w.behind = true, false, true
		w.topics, w.foreignContext, w.waiting = []string{topicB}, w.context, map[string]bool{}
		if w.isFirst {
			w.takesOver([]string{topicB})
		}
		w.signed++
		if _, pending := w.disk.pending[topicB]; !pending {
			w.wants[topicB], w.foreign[topicB] = true, true
		}
		w.writes()
		w.keepsWhatIsAhead()
	case "a program with other rights stores the list":
		if !w.has {
			return false
		}
		w.wholeWanted, w.behind, w.foreignContext = false, true, "theirs"
		w.writes()
		w.keepsWhatCounts()
	case "the new token comes":
		if !w.token {
			return false
		}
		w.token, w.isFresh, w.unread = false, true, nil
		w.core.renewed(w.context, w.now)
		w.pump()
	case "the host saves", "the host puts it off":
		if w.news == nil {
			return false
		}
		if event == "the host saves" {
			w.saves()
			return true
		}
		w.failed = failedNews{w.news.number, textOf(*w.news)}
		w.news = nil
		w.core.isPutOff(w.failed.number, w.now)
		w.pump()
	case "the program starts again":
		if w.over {
			return false
		}
		w.starts()
	case "the connection breaks", "the rights change":
		w.core.disconnect()
		w.air, w.early, w.beat, w.unread = nil, nil, nil, nil
		for _, c := range w.out {
			c.late, c.givenUp, c.isAbandoned, c.maySignIn = true, false, false, false
		}
		if event == "the rights change" {
			w.firstOwn, w.stands, w.isForLog, w.token, w.isFresh = listNumber{}, false, false, false, true
			w.context += "+"
			w.core.renewed(w.context, w.now)
		}
		calls := len(w.calls)
		w.isPumped = false
		w.core.connect(event == "the rights change", w.now)
		w.pump()
		isPaused := w.now.Before(w.quiet) || w.overtakenLists > 1 || w.unlisted > 1 || w.now.Before(w.pausedUntil)
		if !w.over && !w.stands && w.isPumped && !isPaused && !w.asked && !w.token && w.news == nil && w.failed.number == 0 && len(w.calls) == calls {
			w.fails("on the new connection no list goes, and the mail waits for one")
		}
	case "the agent ends C on the other path":
		c, waits := w.disk.pending[topicC]
		if w.over || waits && c.ends || !waits && (w.endedAway || !slices.Contains(w.disk.saved.topics, topicC)) {
			return false
		}
		w.comesBack(nil, topicC)
		delete(w.disk.pending, topicC)
		delete(w.foreign, topicC)
		w.disk.followed[topicC], w.wants[topicC], w.endedAway = false, false, true
		w.starts()
	case "the agent follows A on the other path":
		if c, waits := w.disk.pending[topicA]; w.over || w.closed[topicA] || waits && !c.ends || !waits && (w.followedAway || slices.Contains(w.disk.saved.topics, topicA)) {
			return false
		}
		w.comesBack([]string{topicA}, "")
		delete(w.disk.pending, topicA)
		delete(w.foreign, topicA)
		w.disk.followed[topicA], w.wants[topicA], w.followedAway = true, true, true
		delete(w.isSilent, topicA)
		w.mayHearOfA = true
		w.starts()
	case "the record of the move cannot be read", "the record of the move can be read":
		if w.word == "" || w.isUnread == (event == "the record of the move cannot be read") {
			return false
		}
		w.isUnread = !w.isUnread
	case "a move brings A and B":
		if !w.has {
			return false
		}
		w.comesBack([]string{topicA, topicB}, "")
	case "the service has no list any more", "the list is lost in a move":
		if !w.has {
			return false
		}
		if event == "the list is lost in a move" {
			w.cameBy += 7
			w.old, w.word, w.isFirst = nil, "", false
		}
		w.losses++
		w.mayTellAgain(w.losses - 1)
		known, _ := w.lastHeard()
		w.has, w.topics, w.takenOff, w.behind = false, nil, map[string]string{}, false
		w.keepsForeign(known)
		w.wholeWanted = true
	case "the log is restored":
		w.logs++
		w.oldLog, w.log, w.seq = w.log, fmt.Sprint("l", 1+w.logs), 5
		w.keepsWhatIsAhead()
	case "the log before comes back":
		if w.oldLog == "" {
			return false
		}
		w.logs++
		w.oldLog, w.log, w.seq = w.log, w.oldLog, 5
		w.write = callID(w.seq + w.losses<<32 + uint64(w.logs)<<48)
		w.entries[w.seq] = w.write
		w.keepsWhatIsAhead()
	case "the log loses its end", "the log loses a million lists":
		if w.seq < 5 {
			return false
		}
		known, _ := w.lastHeard()
		delete(w.entries, w.seq)
		w.losses++
		w.mayTellAgain(w.losses - 1)
		w.seq -= 4
		if event == "the log loses a million lists" {
			for at := range w.positions {
				w.beyond[at.Write] = w.beyond[at.Write] || at.ListSeq > w.seq
			}
		}
		w.write = callID(w.seq + w.losses<<32 + uint64(w.logs)<<48)
		w.entries[w.seq] = w.write
		w.wholeWanted = true
		w.keepsForeign(known)
	case "a live copy comes", "a live copy of the old log comes":
		log := map[string]string{"a live copy comes": w.log, "a live copy of the old log comes": w.oldLog}[event]
		if log == "" {
			return false
		}
		calls, before, isRested := len(w.calls), w.core.log, w.isPumped
		w.core.otherLog(log)
		w.signsInAgain(before)
		w.pump()
		if isRested && w.air != nil && w.air.request.Start && log == w.oldLog && w.core.log == w.log && len(w.calls) != calls {
			w.fails("a live copy of the old log brings a sign-in")
		}
	case "a page comes":
		if !w.core.mail().reads {
			return false
		}
		before := w.core.log
		w.core.pageNames(w.log)
		w.signsInAgain(before)
		w.pump()
	case "another program stores its list":
		if !w.has || !w.wholeWanted {
			return false
		}
		w.wholeWanted, w.foreignContext = false, w.context
		w.writes()
		w.keepsWhatCounts()
	case "the record is read to its end":
		if !w.core.mail().reads {
			return false
		}
		w.core.recordIsRead(true)
		w.pump()
	case "C is closed", "A is closed":
		t := map[string]string{"C is closed": topicC, "A is closed": topicA}[event]
		if w.closed[t] {
			return false
		}
		w.closed[t] = true
		if slices.Contains(w.topics, t) {
			w.drops(t)
			w.removals[t]++
			w.takenOff[t] = closedWord
			if _, pending := w.disk.pending[t]; !pending && !slices.Contains(w.disk.saved.topics, t) {
				w.wants[t] = false
			}
			w.writes()
		}
	case "C is open again":
		if !w.closed[topicC] {
			return false
		}
		delete(w.closed, topicC)
	case "A cannot be judged", "A can be judged":
		if w.unjudged[topicA] == (event == "A cannot be judged") {
			return false
		}
		w.unjudged[topicA] = event == "A cannot be judged"
	case "one topic more fits", "no topic more fits":
		w.room = map[string]int{"one topic more fits": 1, "no topic more fits": 0}[event]
	case "another program stays ahead":
		if !w.has || w.air == nil || w.over {
			return false
		}
		w.isOvertakenForAMinute()
	case "the loop is busy":
		if w.skips > 0 {
			return false
		}
		w.skips = 2
	case "the mail says no list":
		if !w.core.mail().reads {
			return false
		}
		w.signsOut(false)
		w.core.mailHasNoList(w.now)
		w.pump()
	case "the names are wanted":
		if w.names {
			return false
		}
		w.names = true
	case "the host ends the session":
		if w.over {
			return false
		}
		w.over, w.news, w.asked, w.endsBy = true, nil, false, w.now.Add(10*time.Second)
		for _, c := range w.out {
			if !c.request.Start {
				c.isAbandoned, c.late = c.isAbandoned || !c.late, true
			}
		}
		w.core.end(w.endsBy, endPauseMost)
		w.waitsForNoPage()
		w.pump()
	case "a heartbeat goes out":
		if w.beat != nil {
			return false
		}
		w.beats()
		w.core.freed(w.now)
		w.pump()
	case "the heartbeat is answered":
		if w.beat == nil {
			return false
		}
		h := *w.beat
		w.beat = nil
		if h.answers == w.core.answers {
			for t, reason := range reasons(h.takenOff) {
				w.beatOff[t] = true
				if has := w.core.willHave(); has.at != nil && slices.Contains(has.topics, t) && w.core.pending(t) == nil && !w.over {
					w.reasons[t] = reason
				}
			}
			w.namesNoRemoval(h)
		}
		before := w.core.log
		w.core.beats(h, w.now)
		w.signsInAgain(before)
		w.pump()
	case "time passes":
		at := w.core.wake(w.now)
		if at.IsZero() && w.nextTry.number == 0 {
			return false
		}
		if !at.IsZero() {
			w.now = at
			w.pump()
		}
		if wish := w.nextTry; wish.number != 0 && (at.IsZero() || !w.now.Before(wish.by)) {
			w.fails("the change of %s has not gone with the next try", wish.topic)
		}
	case "the host gives its list", "the host knows no list":
		if !w.asked || (w.endedAway || w.followedAway) && event == "the host knows no list" {
			return false
		}
		w.asked = false
		topics := slices.DeleteFunc(slices.Clone(w.disk.saved.topics), func(t string) bool { return t == topicC && w.endedAway })
		if w.followedAway && !slices.Contains(topics, topicA) {
			topics = append(topics, topicA)
		}
		for _, t := range slices.Sorted(maps.Keys(w.disk.pending)) {
			if !w.disk.pending[t].ends && !slices.Contains(topics, t) {
				topics = append(topics, t)
			}
		}
		if len(w.lists) > 0 && w.wasChanged {
			own := w.lists[len(w.lists)-1].own
			for t, wish := range w.disk.pending {
				own[t] = own[t].with(ownWish{follows: !wish.ends, ends: wish.ends})
			}
		}
		w.unknown = w.unknown || event == "the host knows no list"
		known := event == "the host gives its list"
		var changes []followChange
		if known {
			for _, topic := range topics {
				if have, pending := w.disk.pending[topic]; pending {
					changes = append(changes, have)
					continue
				}
				w.core.numbers++
				c := followChange{topic: topic, number: w.core.numbers, since: w.now, wasFollowed: w.disk.followed[topic]}
				w.disk.pending[topic] = c
				w.wants[topic] = true
				if w.isSplit {
					w.parts = append(w.parts, c.number)
				}
				changes = append(changes, c)
			}
		}
		for _, c := range changes {
			w.given[c.number], w.gave[c.number] = !w.wasChanged, c.provesFollow()
		}
		w.core.hostList(changes, known, w.now)
		w.pump()
	}
	return true
}

func (w *followWorld) settles() {
	w.unjudged, w.isUnread = map[string]bool{}, false
	w.names = w.names || w.word != "" && w.disk.saved.path != w.word
	if w.skips > 0 {
		w.skips = 0
		w.pump()
	}
	for range 60 {
		before := w.now
		switch {
		case w.token:
			w.happens("the new token comes")
		case w.asked:
			w.happens("the host gives its list")
		case w.news != nil:
			w.happens("the host saves")
		case w.air != nil && !w.air.lost:
			w.happens("the list is answered")
		case w.disk.saved.wasAsked && w.core.mail().reads && !slices.ContainsFunc(w.core.news, func(n *followNews) bool { return n.listAskIsOver }):
			w.happens("the record is read to its end")
		case w.happens("time passes"):
		case w.beat != nil:
			w.happens("the heartbeat is answered")
		default:
			w.happens("a heartbeat goes out")
			w.happens("the heartbeat is answered")
			if w.air == nil && w.news == nil && !w.asked && w.now.Equal(before) && !w.core.goes(w.now) {
				w.isSettled()
				return
			}
		}
		if w.wrong != "" {
			return
		}
	}
	w.fails("the list does not come to rest")
}

func (w *followWorld) isSettled() {
	if w.disk.saved.at != nil && !w.disk.isGone {
		topics, ok := w.positions[*w.disk.saved.at]
		topics = slices.DeleteFunc(slices.Clone(topics), func(t string) bool { return w.disk.saved.takenOff[t] != "" })
		if ok && !slices.Equal(topics, w.disk.saved.topics) {
			w.fails("saved position and topics name different lists")
		}
	}
	if w.over {
		if w.has && w.named == fmt.Sprint("i", w.signed) || !w.ended {
			w.fails("the host has ended the session, and the service still has its list")
		}
		return
	}
	if w.owesQuestion {
		w.fails("a lower list has come, and the host has not been asked for its topics since")
	}
	if w.names {
		w.fails("the names are wanted, and no sign-in has gone out")
	}
	if f := w.core.first; f.logID != w.log || f != w.firstOwn {
		w.fails("live copies count from the list %+v on, want the first of this session's own, %+v, in the log %s", f, w.firstOwn, w.log)
	}
	if !w.has {
		w.fails("the service has no list in the end")
	}
	if !w.signedOn[w.log] {
		w.fails("the session has signed in on the logs %v in the end, and the log is %s", w.signedOn, w.log)
	}
	for t, wanted := range w.wants {
		if has := slices.Contains(w.topics, t); has != wanted {
			w.fails("the service follows %s %t in the end, want %t", t, has, wanted)
		}
	}
	if a, b := slices.Sorted(slices.Values(w.disk.saved.topics)), slices.Sorted(slices.Values(w.topics)); !w.behind && !slices.Equal(a, b) {
		w.fails("the host has the topics %v in the end, and the service %v", a, b)
	}
	if len(w.disk.pending) != 0 || len(w.core.changes) != 0 {
		w.fails("changes are left without an answer: %v", w.disk.pending)
	}
	if len(w.takenOff) != 0 {
		w.fails("the service still tells of %v, which the host has saved", w.takenOff)
	}
	if !w.core.mail().reads {
		w.fails("the session is not signed in in the end")
	}
	if w.disk.saved.wasAsked || w.core.recovering != 0 {
		w.fails("the mark of a recovery stands in the end")
	}
	for word, n := range w.told {
		if n > 1+w.again[word[:strings.LastIndex(word, " ")]] {
			w.fails("the host has heard %d times: %s", n, word)
		}
	}
	if w.gone > 0 && !w.unknown {
		w.fails("the host hears that its follows are gone, and it had given its list")
	}
}

func replayFollows(events []string) (w *followWorld, happened bool) {
	w = newFollowWorld()
	for _, e := range events {
		if !w.happens(e) {
			return w, false
		}
		if w.wrong != "" {
			return w, true
		}
	}
	return w, true
}

func followStarts() map[string][]string {
	then := func(events []string, more ...string) []string { return append(slices.Clone(events), more...) }
	signedIn := []string{"the list is answered", "the list is answered"}
	isLost := then(signedIn, "the service has no list any more", "a heartbeat goes out", "the heartbeat is answered", "the list is answered")
	isStored := then(isLost, "the host saves", "the list is answered")
	isLower := then(signedIn, "the log loses a million lists", "another program stores its list")
	isGone := then(signedIn, "the agent follows B", "the list is answered", "the host saves", "the list is lost in a move", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the host saves", "the host knows no list", "the host saves")
	return map[string][]string{
		"just started":                            nil,
		"signed in":                               signedIn,
		"the mark waits for its save":             isLost,
		"a recovery is stored":                    isStored,
		"the end of a recovery waits":             append(slices.Clone(isStored), "the record is read to its end"),
		"the end of a recovery has failed":        append(slices.Clone(isStored), "the record is read to its end", "the host puts it off"),
		"a list is lost again in a recovery":      append(slices.Clone(isStored), "the service has no list any more", "a heartbeat goes out", "the heartbeat is answered"),
		"another program has a lower list":        isLower,
		"another program has stored after a loss": then(signedIn, "the log loses its end", "another program stores its list"),
		"a removal waits for its save":            append(slices.Clone(signedIn), "C is closed", "a heartbeat goes out", "the heartbeat is answered", "the list is answered"),
		"a made follow waits across a start":      then(signedIn, "the agent follows A", "the list is answered", "the host saves", "A cannot be judged", "the service has no list any more", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the host saves", "the list is answered", "the host saves", "the program starts again", "the service has no list any more"),
		"a topic is followed twice":               then(signedIn, "the agent follows A", "the agent follows A", "the list is answered"),
		"a topic went, and its own end came late": then(signedIn, "the agent follows A", "the list is answered", "the agent follows B", "another program ends C", "the list is answered", "the list is answered", "the agent ends C", "the list is answered", "the agent follows C"),
		"two tries of a follow are out":           then(signedIn, "the agent follows A", "time passes"),
		"the log is another one":                  then(signedIn, "the log is restored", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the list is answered"),
		"a removal and another log are named":     then(signedIn, "C is closed", "the log is restored", "a heartbeat goes out"),
		"two removals are told in one save":       append(slices.Clone(signedIn), "the agent follows A", "the list is answered", "the host saves", "C is closed", "A is closed", "a heartbeat goes out", "the heartbeat is answered", "the host saves"),
		"a removal is told":                       append(slices.Clone(signedIn), "C is closed", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the host saves"),
		"a topic is open again":                   append(slices.Clone(signedIn), "C is closed", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the host saves", "C is open again", "the agent follows C"),
		"a sign-in is stored late":                then(signedIn, "the agent follows A", "the names are wanted", "a heartbeat goes out", "the heartbeat is answered", "time passes", "the service takes the list", "the log loses its end", "another program stores its list", "an earlier list is answered"),
		"a sign-in is out beside a query":         then(isLower, "a heartbeat goes out", "the heartbeat is answered", "the names are wanted", "a heartbeat goes out", "the heartbeat is answered", "time passes"),
		"a sign-in is out beside two follows":     then(signedIn, "one topic more fits", "the loop is busy", "the agent follows A", "the agent follows B", "a heartbeat goes out", "the heartbeat is answered", "the names are wanted", "a heartbeat goes out", "the heartbeat is answered", "time passes"),
		"an end was refused with a follow":        then(signedIn, "no topic more fits", "the loop is busy", "the agent ends C", "the agent follows A", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the agent follows C"),
		"a whole list of the host has no answer":  {"the service has no list any more", "the list is answered", "the host saves", "the host gives its list"},
		"the host's own list came too late":       {"the service has no list any more", "the list is answered", "the host saves", "the host gives its list", "another program begins a list", "the list is answered", "the host saves"},
		"a token is as old as another list":       then(signedIn, "a program with other rights stores the list", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the new token comes", "another program follows B", "the list is answered", "the host saves", "a program with other rights stores the list"),
		"a passive list is out":                   then(signedIn, "a program with other rights stores the list", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the new token comes"),
		"a marked start cannot save its list":     then(isLost, "the host saves", "the program starts again", "another program begins a list", "the list is answered", "the host puts it off"),
		"the follows are gone":                    isGone,
		"a topic is off after gone":               then(isGone, "another program begins a list", "another program follows C", "C is closed"),
		"a move has brought two topics":           then(signedIn, "A cannot be judged", "a move brings A and B", "a heartbeat goes out", "the heartbeat is answered", "the list is answered", "the host saves", "the host gives its list", "the list is answered"),
		"another program goes first after a move": then(signedIn, "A is closed", "a move brings A and B", "the program starts again", "another program begins a list", "the list is answered"),
		"a topic is away behind a slow save":      then(signedIn, "the agent follows A", "the list is answered", "the agent follows B", "another program ends C", "the list is answered"),
	}
}

func playsFollows(events []string) (w *followWorld) {
	w = newFollowWorld()
	for _, e := range events {
		if w.happens(e); w.wrong != "" {
			return w
		}
	}
	w.settles()
	return w
}

func shortestFollows(events []string) []string {
	why := playsFollows(events).wrong
	for at := 0; at < len(events); {
		if less := slices.Delete(slices.Clone(events), at, at+1); playsFollows(less).wrong == why {
			events, at = less, 0
			continue
		}
		at++
	}
	return events
}

type listAnswer = native.SessionCallAnswer[native.SessionListResult]

type steadyFault struct {
	list        func(w *followWorld, c *airList) *listAnswer
	isInTurn    bool
	hasTwoLists bool
	putsOff     bool
	late        time.Duration
	host, token string
	beat        func(h *followBeat, n int)
}

func steadyAnswers() map[string]func(w *followWorld, c *airList) *listAnswer {
	refused := func(code string, wait uint64) func(*followWorld, *airList) *listAnswer {
		return func(*followWorld, *airList) *listAnswer {
			return &listAnswer{Refusal: &native.SessionCallRefusal{Code: code, RetryAfterMs: wait, MailboxID: map[string]string{native.SessionCallRefusalOtherMailbox: storeOne}[code]}}
		}
	}
	changed := func(at func(w *followWorld, n int) (context, logID string, seq uint64)) func(*followWorld, *airList) *listAnswer {
		return func(w *followWorld, _ *airList) *listAnswer {
			w.answers++
			context, logID, seq := at(w, w.answers)
			a := changedList(logID, seq, topicB)
			a.ContextID, a.List.CameBy = context, w.cameBy
			return &listAnswer{Result: &a}
		}
	}
	says := func(status string, change func(w *followWorld, n int, r *native.SessionListResult)) func(*followWorld, *airList) *listAnswer {
		return func(w *followWorld, c *airList) *listAnswer {
			w.answers++
			topics := slices.DeleteFunc(joined(slices.Clone(w.disk.saved.topics), c.request.Add), func(t string) bool { return slices.Contains(c.request.Remove, t) })
			r := native.SessionListResult{Status: status, List: listIn(w.log, 1000+uint64(w.answers), w.cameBy, topics...)}
			if status != native.SessionListStatusStored {
				r.ContextID = w.context
			}
			change(w, w.answers, &r)
			return &listAnswer{Result: &r}
		}
	}
	answers := map[string]func(w *followWorld, c *airList) *listAnswer{
		"no answer comes":           nil,
		"no answer can be read":     func(*followWorld, *airList) *listAnswer { return nil },
		"a code of a later release": refused("moved_away", 0),
		native.SessionListStatusEnded: func(*followWorld, *airList) *listAnswer {
			return &listAnswer{Result: &native.SessionListResult{Status: native.SessionListStatusEnded}}
		},
		native.SessionListStatusStored: func(w *followWorld, c *airList) *listAnswer { a := w.makes(c); return &a },
		"changed": changed(func(w *followWorld, n int) (string, string, uint64) {
			return w.context, w.log, 1000 + uint64(n)
		}),
		"changed, with other rights": changed(func(w *followWorld, n int) (string, string, uint64) {
			return "theirs", w.log, 1000 + uint64(n)
		}),
		"changed, with other rights each time": changed(func(w *followWorld, n int) (string, string, uint64) {
			return fmt.Sprint("theirs ", n), w.log, 1000 + uint64(n)
		}),
		"changed, and lower each time": changed(func(w *followWorld, n int) (string, string, uint64) {
			return w.context, w.log, 1000 - uint64(n)
		}),
		"changed, and another log each time": changed(func(w *followWorld, n int) (string, string, uint64) {
			return w.context, fmt.Sprint("m", n), 5
		}),
		"changed, with its own base": func(w *followWorld, c *airList) *listAnswer {
			a := changedList(w.log, 5, w.disk.saved.topics...)
			if base := c.request.Base; base != nil {
				a.List.SessionListBase = *base
			}
			a.ContextID, a.List.CameBy = w.context, w.cameBy
			return &listAnswer{Result: &a}
		},
		"no_list": func(w *followWorld, _ *airList) *listAnswer {
			return &listAnswer{Result: &native.SessionListResult{Status: native.SessionListStatusNoList, CameBy: w.cameBy}}
		},
		"no_list, of two stays in turn": func(w *followWorld, _ *airList) *listAnswer {
			w.answers++
			return &listAnswer{Result: &native.SessionListResult{Status: native.SessionListStatusNoList, CameBy: 70 + uint64(w.answers%2)}}
		},
		"no_list, with another last write each time": func(w *followWorld, _ *airList) *listAnswer {
			w.answers++
			return &listAnswer{Result: &native.SessionListResult{Status: native.SessionListStatusNoList, CameBy: w.cameBy, LastWrite: callID(uint64(w.answers))}}
		},
		"changed, of two stays in turn": func(w *followWorld, _ *airList) *listAnswer {
			w.answers++
			a := changedList(w.log, 1000+uint64(w.answers), topicB)
			a.ContextID, a.List.CameBy = w.context, 70+uint64(w.answers%2)
			return &listAnswer{Result: &a}
		},
		"changed, with two lists in turn": func(w *followWorld, _ *airList) *listAnswer {
			w.answers++
			a := changedList(w.log, 1000, topicB)
			if w.answers%2 == 0 {
				a = changedList(w.log, 1001, topicB, topicC)
			}
			a.ContextID, a.List.CameBy = w.context, w.cameBy
			return &listAnswer{Result: &a}
		},
		"changed, of two logs in turn": changed(func(w *followWorld, n int) (string, string, uint64) {
			return w.context, fmt.Sprint("m", n%2), 5
		}),
		"changed, with the rights of two programs in turn": changed(func(w *followWorld, n int) (string, string, uint64) {
			return fmt.Sprint("theirs ", n%2), w.log, 1000 + uint64(n)
		}),
		"try again, after two waits in turn": func(w *followWorld, c *airList) *listAnswer {
			w.answers++
			return refused(native.SessionCallRefusalUnavailable, 30000+15000*uint64(w.answers%2))(w, c)
		},
		"stored, and lower each time": says(native.SessionListStatusStored, func(_ *followWorld, n int, r *native.SessionListResult) {
			r.List.ListSeq = 1000 - uint64(n)
		}),
		"stored, and another log each time": says(native.SessionListStatusStored, func(_ *followWorld, n int, r *native.SessionListResult) {
			r.List.LogID = fmt.Sprint("m", n)
		}),
		"stored, of two stays in turn": says(native.SessionListStatusStored, func(_ *followWorld, n int, r *native.SessionListResult) {
			r.List.CameBy = 70 + uint64(n%2)
		}),
		"stored, without any topic": says(native.SessionListStatusStored, func(_ *followWorld, _ int, r *native.SessionListResult) {
			r.List.Topics = nil
		}),
	}
	for _, code := range native.SessionCallRefusals() {
		answers["refused: "+code] = refused(code, map[string]uint64{native.SessionCallRefusalUnavailable: 30000}[code])
	}
	for _, status := range native.SessionListStatuses() {
		if answers[status] == nil {
			answers[status] = says(status, func(*followWorld, int, *native.SessionListResult) {})
		}
	}
	for which, topic := range map[string]func(n int) string{
		"C":                       func(int) string { return topicC },
		"A and C in turn":         func(n int) string { return []string{topicA, topicC}[n%2] },
		"another topic each time": func(n int) string { return fmt.Sprint("notifications.t", n) },
	} {
		for how, change := range map[string]func(r *native.SessionListResult, t string){
			"takes off": func(r *native.SessionListResult, t string) { r.List.TakenOff = map[string][]string{closedWord: {t}} },
			"refuses": func(r *native.SessionListResult, t string) {
				r.Refused = []native.SessionTopicRefusal{{Topic: t, Reason: closedWord}}
			},
			"puts off": func(r *native.SessionListResult, t string) {
				r.Later = &native.SessionTopicsLater{Topics: []string{t}, RetryAfterMs: 30000}
			},
			"adds": func(r *native.SessionListResult, t string) { r.Added = []string{t} },
		} {
			for _, status := range []string{native.SessionListStatusStored, native.SessionListStatusChanged} {
				if status == native.SessionListStatusChanged && how != "takes off" {
					continue
				}
				answers[fmt.Sprintf("%s, and %s %s", status, how, which)] = says(status, func(_ *followWorld, n int, r *native.SessionListResult) {
					t := topic(n)
					r.List.Topics = slices.DeleteFunc(r.List.Topics, func(other string) bool { return other == t })
					if change(r, t); how == "adds" {
						r.List.Topics = append(r.List.Topics, t)
					}
				})
			}
		}
	}
	answers[native.SessionListStatusChanged+", and takes off each topic that the call does not confirm"] = func(w *followWorld, c *airList) *listAnswer {
		return says(native.SessionListStatusChanged, func(_ *followWorld, _ int, r *native.SessionListResult) {
			gone := slices.DeleteFunc([]string{topicA, topicB, topicC}, func(t string) bool { return slices.Contains(c.request.Saved, t) })
			r.List.TakenOff = map[string][]string{closedWord: gone}
			r.List.Topics = slices.DeleteFunc(r.List.Topics, func(t string) bool { return slices.Contains(gone, t) })
		})(w, c)
	}
	answers[native.SessionListStatusStored+", and takes off C, and B with it each second time"] = says(native.SessionListStatusStored, func(_ *followWorld, n int, r *native.SessionListResult) {
		gone := []string{topicC, topicB}[:1+n%2]
		r.List.TakenOff = map[string][]string{closedWord: gone}
		r.List.Topics = slices.DeleteFunc(r.List.Topics, func(t string) bool { return slices.Contains(gone, t) })
	})
	for _, status := range []string{native.SessionListStatusStored, native.SessionListStatusChanged} {
		answers[status+", and takes off C for two reasons in turn"] = says(status, func(_ *followWorld, n int, r *native.SessionListResult) {
			r.List.TakenOff = map[string][]string{[]string{closedWord, native.SessionTopicReasonLimitedMember}[n%2]: {topicC}}
			r.List.Topics = slices.DeleteFunc(r.List.Topics, func(t string) bool { return t == topicC })
		})
		for which, id := range map[string]func(n int) uint64{"one gap": func(int) uint64 { return 99 }, "another gap each time": func(n int) uint64 { return 100 + uint64(n) }} {
			answers[status+", with "+which] = says(status, func(_ *followWorld, n int, r *native.SessionListResult) {
				r.Gap = &native.SessionMailPageGap{GapID: callID(id(n)), Kind: "lost", Session: me, MailboxID: storeOne, Since: 17}
			})
		}
	}
	return answers
}

func steadyFaults() map[string]steadyFault {
	faults := map[string]steadyFault{}
	for name, list := range steadyAnswers() {
		faults[name] = steadyFault{list: list}
		if list != nil {
			faults[name+", late"] = steadyFault{list: list, late: 61 * time.Second}
		}
		if !strings.HasPrefix(name, "changed") && !strings.HasPrefix(name, "no_list") || strings.Contains(name, ", and takes off") {
			continue
		}
		for _, late := range []time.Duration{0, 61 * time.Second} {
			for _, says := range []string{"late", "never", "nothing known"} {
				faults[fmt.Sprintf("%s after %s, and the host answers: %s", name, late, says)] = steadyFault{list: list, late: late, host: says}
			}
			for _, says := range []string{"late", "never", "other rights", "the answer's rights", "on a new connection", "other rights, on a new connection", "the answer's rights, on a new connection"} {
				faults[fmt.Sprintf("%s after %s, and the token comes: %s", name, late, says)] = steadyFault{list: list, late: late, token: says}
			}
		}
	}
	inTurn := steadyAnswers()
	maps.DeleteFunc(inTurn, func(_ string, list func(*followWorld, *airList) *listAnswer) bool { return list == nil })
	names := slices.Sorted(maps.Keys(inTurn))
	for i, first := range names {
		for _, second := range names[i+1:] {
			faults[first+" and "+second+", in turn"] = steadyFault{isInTurn: true, list: func(w *followWorld, c *airList) *listAnswer {
				w.turns++
				return inTurn[[]string{second, first}[w.turns%2]](w, c)
			}}
		}
	}
	for name, beat := range map[string]func(h *followBeat, n int){
		"wants the names":      func(h *followBeat, _ int) { h.names = true },
		"names no list":        func(h *followBeat, _ int) { h.list, h.write = listNumber{logID: h.list.logID}, "" },
		"names another write":  func(h *followBeat, n int) { h.write = fmt.Sprint("another ", n) },
		"names another log":    func(h *followBeat, n int) { h.list.logID = fmt.Sprint("n", n) },
		"names a removal of C": func(h *followBeat, _ int) { h.takenOff = map[string][]string{closedWord: {topicC}} },
		"names another removal": func(h *followBeat, n int) {
			h.takenOff = map[string][]string{closedWord: {fmt.Sprint("notifications.b", n)}}
		},
		"names a lower number":     func(h *followBeat, _ int) { h.list.seq = 1 },
		"names a higher number":    func(h *followBeat, n int) { h.list.seq += 1000 * uint64(n+1) },
		"cannot read the list":     func(h *followBeat, _ int) { h.listRead = false },
		"says that there is a gap": func(h *followBeat, _ int) { h.gaps = true },
	} {
		faults["each heartbeat "+name+", and no list is answered"] = steadyFault{beat: beat}
		for _, answer := range names {
			faults["each heartbeat "+name+", and each list: "+answer] = steadyFault{isInTurn: true, list: inTurn[answer], beat: beat}
		}
	}
	for name, fault := range faults {
		fault.hasTwoLists = strings.Contains(name, "two lists in turn")
		fault.putsOff = strings.Contains(name, "puts off")
		faults[name] = fault
	}
	return faults
}

func (w *followWorld) staysWrong(fault steadyFault, between string) (why string) {
	const beat, comes, late = 90 * time.Second, 2 * time.Minute, 61 * time.Second
	type answer struct {
		at time.Time
		c  *airList
	}
	began, beats, fresh, goes := w.now, w.now.Add(w.core.limits.spread(beat)), []time.Time{w.now}, map[string][]time.Time{}
	for _, c := range w.core.changes {
		if c.at.After(w.now) {
			fresh = append(fresh, c.at)
		}
	}
	var answers []answer
	hears := func(c *airList) {
		if c.lost = true; fault.list != nil {
			answers = append(answers, answer{w.now.Add(fault.late), c})
		}
	}
	if w.air != nil && !w.air.lost {
		hears(w.air)
	}
	hostAt, tokenAt := w.now, w.now
	for w.now.Before(began.Add(10 * time.Minute)) {
		calls, asks := len(w.calls), maps.Clone(w.asks)
		switch {
		case len(answers) > 0 && !w.now.Before(answers[0].at):
			c := answers[0].c
			if answers = answers[1:]; w.air == c {
				w.air = nil
			}
			w.core.answered(c.number, fault.list(w, c), w.now)
			w.pump()
		case w.asked && fault.host != "never" && !w.now.Before(hostAt):
			if fault.host == "late" {
				fresh = append(fresh, w.now)
			}
			w.happens(map[bool]string{true: "the host knows no list", false: "the host gives its list"}[fault.host == "nothing known"])
		case w.token && fault.token != "never" && !w.now.Before(tokenAt):
			if fault.token == "late" {
				fresh = append(fresh, w.now)
			}
			had := w.context
			switch {
			case strings.HasPrefix(fault.token, "other rights"):
				w.context += "+"
			case strings.HasPrefix(fault.token, "the answer's rights") && w.heldRights != "":
				w.context = w.heldRights
			}
			isOther := w.context != had
			if !strings.HasSuffix(fault.token, "on a new connection") {
				w.happens("the new token comes")
				break
			}
			w.air, w.token, w.isFresh, w.stands, w.isForLog = nil, false, true, w.stands && !isOther, w.isForLog && !isOther
			w.core.disconnect()
			w.core.renewed(w.context, w.now)
			w.core.connect(isOther, w.now)
			w.pump()
		case w.news != nil:
			w.happens("the host saves")
		case between != "" && !w.now.Before(began.Add(comes)):
			w.happens(between)
			between, fresh = "", append(fresh, w.now)
		case !w.now.Before(beats):
			beats = beats.Add(w.core.limits.spread(beat))
			if w.now.Before(began.Add(comes + beat + beat/4)) {
				fresh = append(fresh, w.now)
			}
			if w.happens("a heartbeat goes out"); w.beat != nil && fault.beat != nil {
				fault.beat(w.beat, w.changedBeats)
				w.changedBeats++
			}
			w.happens("the heartbeat is answered")
		default:
			at := beats
			soon := func(t time.Time, isWaited bool) {
				if isWaited && t.After(w.now) && t.Before(at) {
					at = t
				}
			}
			soon(w.core.wake(w.now), true)
			soon(began.Add(comes), between != "")
			soon(hostAt, w.asked && fault.host != "never")
			soon(tokenAt, w.token && fault.token != "never")
			if len(answers) > 0 {
				soon(answers[0].at, true)
			}
			w.now = at
			w.pump()
		}
		if len(w.calls) > calls {
			goes["the list"] = append(goes["the list"], w.now)
			if w.air != nil && !w.air.lost {
				hears(w.air)
			}
		}
		for whom, n := range w.asks {
			if n == asks[whom] {
				continue
			}
			goes["the question "+whom] = append(goes["the question "+whom], w.now)
			if at := w.now.Add(map[bool]time.Duration{true: late}[fault.host == "late" && whom == "the host" || fault.token == "late" && whom != "the host"]); whom == "the host" {
				hostAt = at
			} else {
				tokenAt = at
			}
		}
		bound, inAll, within := 3, 33, time.Minute
		if fault.late > 0 {
			bound, inAll = 5, 50
		}
		if fault.isInTurn {
			bound, inAll = 8, 80
		}
		if grows := map[bool]time.Duration{false: time.Minute + beat/12, true: 3 * time.Minute}[fault.isInTurn]; slices.ContainsFunc(fresh, func(t time.Time) bool { return w.now.Sub(t) <= grows }) {
			bound = map[bool]int{false: 10, true: 22}[fault.isInTurn]
		}
		if fault.hasTwoLists {
			bound += 3
		}
		if fault.putsOff {
			bound, inAll, within = 20, 400, time.Second
		}
		for _, verb := range slices.Sorted(maps.Keys(goes)) {
			var lately []string
			for _, t := range goes[verb] {
				if t.After(w.now.Add(-within)) {
					lately = append(lately, t.Sub(began).String())
				}
			}
			if len(lately) > bound || len(goes[verb]) > inAll {
				return fmt.Sprintf("%s has gone %d times, in the last %s after %v", verb, len(goes[verb]), within, lately)
			}
		}
	}
	return ""
}

func TestFollows_ASteadyAnswerIsOneThatCanBeRead(t *testing.T) {
	t.Parallel()
	for name, answers := range steadyAnswers() {
		w, _ := replayFollows(followStarts()["signed in"])
		for range 2 {
			if answers == nil {
				break
			}
			a := answers(w, &airList{number: 1, request: native.SessionListRequest{RequestID: callID(1)}})
			if a == nil || a.Refusal != nil && !slices.Contains(native.SessionCallRefusals(), a.Refusal.Code) {
				continue
			}
			a.RequestID = callID(1)
			if r := a.Result; r != nil && r.List != nil {
				if r.List.ListID = "i1"; r.ContextID != "" {
					r.ContextID = strings.Repeat("a", 64)
				}
			}
			if _, err := native.EncodeSessionListAnswer(*a); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
}

func TestFollows_NoSteadyFaultBringsARoundWithoutAPause(t *testing.T) {
	t.Parallel()
	bringsNoRound(t, false, func(start int) bool { return start%2 == 0 })
}

func TestFollows_NoSteadyFaultBringsARoundWithoutAPauseFromTheLaterStarts(t *testing.T) {
	t.Parallel()
	bringsNoRound(t, false, func(start int) bool { return start%2 == 1 })
}

func TestFollows_NoTwoAnswersInTurnBringARoundWithoutAPause(t *testing.T) {
	t.Parallel()
	bringsNoRound(t, true, func(int) bool { return true })
}

func bringsNoRound(t *testing.T, isInTurn bool, playsFrom func(start int) bool) {
	faults := steadyFaults()
	limits := []string{
		"changed, and takes off another topic each time and stored, and another log each time, in turn",
		"changed, and takes off each topic that the call does not confirm and stored, and another log each time, in turn",
	}
	for _, which := range []string{"A and C in turn", "C", "C for two reasons in turn", "another topic each time"} {
		limits = append(limits, "changed, and takes off "+which+" and stored, and puts off another topic each time, in turn")
	}
	for _, limit := range limits {
		if _, isPlayed := faults[limit]; !isPlayed {
			t.Errorf("no kind is named %q", limit)
		}
		delete(faults, limit)
	}
	depth := "one steady fault each, from half of the starts"
	switch {
	case isInTurn && *EverySearch:
		depth = "two answers in turn, from each start"
	case isInTurn:
		depth = "two answers in turn, from one start each"
	}
	search := NewSearch(t, "%s", depth)
	for name, fault := range faults {
		if fault.isInTurn != isInTurn {
			continue
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ends := search.Part()
			played, wrong := 0, map[string][]string{}
			starts := followStarts()
			for i, start := range slices.Sorted(maps.Keys(starts)) {
				if !playsFrom(i) || fault.isInTurn && !*EverySearch && (i+len(name)+int(*slowFollowSeed))%len(starts) != 0 {
					continue
				}
				for _, between := range []string{"", "the connection breaks", "the rights change", "the agent follows A", "the agent ends C", "C is closed", "the names are wanted", "the mail says no list", "a live copy comes"} {
					if fault.host != "" && !strings.HasPrefix(between, "the connection") && between != "" ||
						fault.token != "" && !strings.HasPrefix(between, "the connection") && !strings.HasPrefix(between, "the agent") && between != "" || fault.isInTurn && !strings.HasPrefix(between, "the agent") && between != "" {
						continue
					}
					r := rand.New(rand.NewPCG(*slowFollowSeed, uint64(i)<<32|uint64(played)))
					for most, spread := range map[string]func(time.Duration) time.Duration{
						"no":          func(d time.Duration) time.Duration { return d },
						"the longest": func(d time.Duration) time.Duration { return d + d/4 },
						"a drawn":     func(d time.Duration) time.Duration { return d + time.Duration(r.Int64N(int64(d/4)+1)) },
					} {
						if fault.isInTurn && most != "a drawn" {
							continue
						}
						w, _ := replayFollows(starts[start])
						w.core.limits.spread = spread
						played++
						search.Plays.Add(1)
						if why := w.staysWrong(fault, between); why != "" {
							verb, _, _ := strings.Cut(why, " has gone")
							wrong[verb] = append(wrong[verb], fmt.Sprintf("from %q, with %q in between and %s random part: %s", start, between, most, why))
						}
					}
				}
			}
			for verb, orders := range wrong {
				search.Complains(t, len(orders), verb+" goes round", fmt.Sprintf("%s: one of %d plays is %s", name, played, slices.Min(orders)))
			}
			ends()
		})
	}
}

func TestFollows_MV2_TheModelsKnownGapIsStillThere(t *testing.T) {
	t.Parallel()
	w := playsFollows([]string{
		"the agent follows A on the other path", "another program begins a list", "another program stays ahead", "the list is answered",
		"a move brings A and B", "another program begins a list",
	})
	if w.wrong != "" || w.knownGaps == 0 || slices.Contains(w.heard, "taken on b: move") {
		t.Errorf("%q is wrong, and the host hears %q and misses %d words: once it hears that the move brought b, take isForgotten and knownGaps out of the model", w.wrong, w.heard, w.knownGaps)
	}
}

func TestFollows_RandomOrdersWithSlowSaves(t *testing.T) {
	t.Parallel()
	starts, rare := followStarts(), map[string]int{"the host saves": 4, "the host puts it off": 3, "the host ends the session": 6}
	names := slices.Sorted(maps.Keys(starts))
	events := append(slices.Clone(followEvents), "the list is answered", "the list is answered", "the list is answered", "an earlier list is answered", "time passes")
	const shares = 8
	plays := 500
	if *EverySearch {
		plays = 60_000
	}
	search := NewSearch(t, "random orders with slow saves on the list of topics, %d in each of %d shares, by the seed %d", plays, shares, *slowFollowSeed)
	for share := range shares {
		t.Run(fmt.Sprintf("share %d of %d", share+1, shares), func(t *testing.T) {
			t.Parallel()
			ends := search.Part()
			wrong := map[string][]string{}
			for i := range plays {
				search.Plays.Add(1)
				r := rand.New(rand.NewPCG(*slowFollowSeed, uint64(i*shares+share)))
				order := slices.Clone(starts[names[r.IntN(len(names))]])
				w, _ := replayFollows(order)
				for range 4 + r.IntN(20) {
					e := events[r.IntN(len(events))]
					if one := rare[e]; one > 0 && r.IntN(one) != 0 || w.wrong != "" || !w.happens(e) {
						continue
					}
					order = append(order, e)
				}
				if w.wrong == "" {
					w.settles()
				}
				kind, _, _ := strings.Cut(strings.Map(func(r rune) rune {
					if r >= '0' && r <= '9' {
						return -1
					}
					return r
				}, w.wrong), ": save")
				if have, known := wrong[kind]; w.wrong != "" && (!known || len(order) < len(have)) {
					wrong[kind] = order
				}
			}
			for _, kind := range slices.Sorted(maps.Keys(wrong)) {
				order := shortestFollows(wrong[kind])
				search.Complains(t, 1, playsFollows(order).wrong, strings.Join(order, "; "))
			}
			ends()
		})
	}
}

func TestFollows_EveryOrderOfAFewEvents(t *testing.T) {
	t.Parallel()
	few, first := 2, 3
	if *EverySearch {
		few, first = 4, 4
	}
	search := NewSearch(t, "orders of up to %d events on the list of topics from each start, and of up to %d from a program that has just started", few, first)
	for name, start := range followStarts() {
		depth := few
		if start == nil {
			depth = first
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if w, happened := replayFollows(start); !happened || w.wrong != "" {
				t.Fatalf("the start happens %t: %s; calls %q", happened, w.wrong, w.calls)
			}
			ends := search.Part()
			played, wrong := 0, map[string]string{}
			var play func(events []string)
			play = func(events []string) {
				w, happened := replayFollows(slices.Concat(start, events))
				if !happened {
					return
				}
				if w.wrong == "" {
					w.settles()
				}
				played++
				search.Plays.Add(1)
				if w.wrong != "" {
					if have, known := wrong[w.wrong]; !known || strings.Count(have, ",") > len(events) {
						wrong[w.wrong] = strings.Join(events, ", ")
					}
					return
				}
				if len(events) == depth {
					return
				}
				for _, e := range followEvents {
					play(append(slices.Clone(events), e))
				}
			}
			play(nil)
			t.Logf("%d orders played", played)
			for _, why := range slices.Sorted(maps.Keys(wrong)) {
				search.Complains(t, 1, why, name+": "+wrong[why])
			}
			ends()
		})
	}
}
