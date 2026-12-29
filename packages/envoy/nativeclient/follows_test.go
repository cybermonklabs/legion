package nativeclient

import (
	"flag"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

var everyFollowOrder = flag.Bool("every-follow-order", false, "play every order of four events on the list of topics, and not only of three")

const (
	topicA, topicB, topicC = "notifications.a", "notifications.b", "notifications.c"

	closedWord = "private_project"
)

type followDisk struct {
	saved   followed
	pending map[string]followChange
}

type airList struct {
	number  uint64
	request native.SessionListRequest
	at      time.Time
	lost    bool
	asked   uint64
}

type followWorld struct {
	core *follows
	now  time.Time

	log      string
	seq      uint64
	has      bool
	topics   []string
	takenOff map[string]string
	moved    []string
	closed   map[string]bool
	unjudged map[string]bool
	logs     int
	room     int
	signed   int
	signedOn string
	names    bool
	over     bool
	alone    bool
	stands   bool

	disk   followDisk
	news   *followNews
	asked  bool
	air    *airList
	early  *airList
	beat   *followBeat
	beatOf uint64

	wants    map[string]bool
	foreign  map[string]bool
	told     map[string]int
	gone     int
	mayWhole bool
	unknown  bool
	behind   bool
	first    uint64
	oldLog   string
	quiet    time.Time
	sentNow  int
	calls    []string
	heard    []string
	leaves   map[string][]string
	instead  string
	wrong    string
}

func followSearchLimits() followLimits {
	return followLimits{
		putOff: putOffPause, repeat: 5 * time.Second, repeatMost: 30 * time.Second, stalled: 2 * time.Minute,
		spread: func(d time.Duration) time.Duration { return d },
	}
}

func newFollowWorld() *followWorld {
	w := &followWorld{
		now: boxStart, log: "l1", seq: 10, has: true, topics: []string{topicC}, takenOff: map[string]string{}, closed: map[string]bool{}, unjudged: map[string]bool{},
		disk:  followDisk{saved: followed{topics: []string{topicC}}, pending: map[string]followChange{}},
		room:  9,
		wants: map[string]bool{topicC: true}, foreign: map[string]bool{}, told: map[string]int{},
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
	saved := w.disk.saved
	saved.topics, saved.takenOff = slices.Clone(saved.topics), maps.Clone(saved.takenOff)
	changes := slices.SortedFunc(maps.Values(w.disk.pending), func(a, b followChange) int { return int(a.number) - int(b.number) })
	for i := range changes {
		changes[i].since, changes[i].at, changes[i].told = w.now, time.Time{}, false
	}
	w.core = newFollows(followSearchLimits(), false, saved, changes)
	w.news, w.asked, w.air, w.early, w.beat, w.quiet = nil, false, nil, nil, nil, time.Time{}
	if !w.has {
		for t := range w.foreign {
			w.wants[t] = slices.Contains(saved.topics, t)
		}
	}
	w.first, w.stands = 0, false
	w.core.connect(true, w.now)
	w.pump()
}

func (w *followWorld) pump() {
	for range 12 {
		due := w.core.next(w.now)
		if due.asksHost {
			if w.asked {
				w.fails("the host is asked for its list a second time")
			}
			w.asked = true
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
		if r != nil {
			w.sends(*r)
		}
		if r == nil && due.news == nil && !due.asksHost {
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
	add(!r.Whole && len(r.Add) > 0, "add %s", short(r.Add))
	add(len(r.Remove) > 0, "remove %s", short(r.Remove))
	add(len(r.Saved) > 0, "saved %s", short(r.Saved))
	add(r.PathChangeSaved != "", "path %s", r.PathChangeSaved)
	if r.Base != nil {
		add(true, "on %s:%d", r.Base.LogID, r.Base.ListSeq)
	}
	w.calls = append(w.calls, strings.Join(words, ", "))
}

func (w *followWorld) hears(n followNews) {
	short := func(topic string) string { return strings.TrimPrefix(topic, "notifications.") }
	if n.gone {
		w.heard = append(w.heard, "gone")
	}
	if n.list != nil {
		w.derives(n)
		for _, t := range slices.Sorted(maps.Keys(n.takenOn)) {
			w.heard = append(w.heard, "taken on "+short(t)+": "+n.takenOn[t])
		}
		for _, t := range slices.Sorted(maps.Keys(n.list.takenOff)) {
			if w.disk.saved.takenOff[t] == "" {
				w.heard = append(w.heard, "taken off "+short(t)+": "+n.list.takenOff[t])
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
	for _, a := range n.answered {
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

func (w *followWorld) derives(n followNews) {
	isOwn := func(t string) bool {
		_, pending := w.disk.pending[t]
		answered := slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.topic == t && a.number == w.disk.pending[t].number })
		return pending && !answered || slices.ContainsFunc(n.waits, func(c followChange) bool { return c.topic == t })
	}
	has := map[string]bool{}
	for _, t := range w.disk.saved.topics {
		has[t] = true
	}
	for _, a := range n.answered {
		has[a.topic] = a.refused == nil && !a.ends
	}
	for t, reason := range n.list.takenOff {
		if reason == changedElsewhere && (!has[t] || isOwn(t)) {
			w.fails("the host hears that %s is gone, and it did not have it", t)
		}
		has[t] = false
	}
	for t := range n.takenOn {
		if has[t] || isOwn(t) {
			w.fails("the host hears that %s is new, and it had it", t)
		}
		has[t] = true
	}
	for _, t := range append(slices.Collect(maps.Keys(has)), n.list.topics...) {
		if real := slices.Contains(n.list.topics, t); has[t] != real && !isOwn(t) {
			w.fails("by what it is told the host has %s %t, and the list %t: %+v", t, has[t], real, n)
		}
	}
}

func (w *followWorld) sends(r native.SessionListRequest) {
	w.notes(r)
	if w.core.ended {
		w.fails("a list goes out after the session's end was answered")
	}
	if w.over && len(r.Add)+len(r.Remove)+len(r.Saved) > 0 {
		w.fails("a change goes out after the host has ended the session: %+v", r)
	}
	if w.sentNow++; w.sentNow > 10 {
		w.fails("%d lists go out in one moment", w.sentNow)
	}
	if w.now.Before(w.quiet) {
		w.fails("a list goes %s before the service's wait is over", w.quiet.Sub(w.now))
	}
	if w.air != nil {
		if since := w.now.Sub(w.air.at); since < 5*time.Second {
			w.fails("a second list goes %s after the first, which has no answer", since)
		}
		w.early = w.air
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
	if r.Whole && (!r.Start || r.Base != nil) {
		w.fails("a whole list goes without a start, or on a base: %+v", r)
	}
	for _, t := range append(slices.Clone(r.Add), r.Remove...) {
		waits := slices.ContainsFunc(w.core.news, func(n *followNews) bool {
			return slices.ContainsFunc(n.waits, func(c followChange) bool { return c.topic == t })
		})
		if _, pending := w.disk.pending[t]; !pending && !waits && !r.Whole {
			w.fails("%s goes out as a change, and the host has none of it", t)
		}
	}
	for _, t := range r.Saved {
		if slices.Contains(r.Add, t) || slices.Contains(r.Remove, t) {
			w.fails("%s is named as saved, and changed in the same list", t)
		}
		if reason := w.disk.saved.takenOff[t]; (reason == "" || reason == changedElsewhere) && (!slices.Contains(w.moved, t) || !slices.Contains(w.disk.saved.topics, t)) {
			w.fails("%s is named as saved, and the host has not saved it", t)
		}
	}
	w.air = &airList{number: w.core.call.number, request: r, at: w.now}
}

func (w *followWorld) serves(r native.SessionListRequest) native.SessionCallAnswer[native.SessionListResult] {
	list := func() *native.SessionList {
		l := &native.SessionList{SessionListBase: native.SessionListBase{LogID: w.log, ListSeq: w.seq}, ListID: fmt.Sprint("i", w.signed), Topics: slices.Clone(w.topics), TakenOff: map[string][]string{}}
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
	case !w.has && !r.Whole:
		result.Status = native.SessionListStatusNoList
		return answer
	case w.has && (r.Base == nil || r.Base.LogID != w.log || r.Base.ListSeq != w.seq):
		result.Status, result.List = native.SessionListStatusChanged, list()
		return answer
	}
	added := 0
	for _, t := range r.Add {
		if !w.closed[t] && !w.unjudged[t] && !slices.Contains(w.topics, t) {
			added++
		}
	}
	if w.alone = !r.Whole && added > w.room; w.alone {
		return native.SessionCallAnswer[native.SessionListResult]{RequestID: r.RequestID, Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalListTooLarge}}
	}
	if r.Whole {
		w.has, w.topics, w.takenOff = true, nil, map[string]string{}
	}
	if r.Start {
		w.signed++
		w.names, w.signedOn = false, w.log
		for _, t := range w.moved {
			w.takes(t)
		}
	}
	result.Status = native.SessionListStatusStored
	for _, t := range r.Add {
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
		default:
			w.takes(t)
		}
	}
	for _, t := range r.Remove {
		w.drops(t)
		delete(w.takenOff, t)
	}
	for _, t := range r.Saved {
		delete(w.takenOff, t)
	}
	w.moved = slices.DeleteFunc(w.moved, func(t string) bool { return slices.Contains(r.Remove, t) || slices.Contains(r.Saved, t) })
	result.Added = slices.Clone(w.moved)
	w.seq++
	result.List = list()
	return answer
}

func (w *followWorld) takes(t string) {
	delete(w.takenOff, t)
	if !slices.Contains(w.topics, t) {
		w.topics = append(w.topics, t)
	}
}

func (w *followWorld) drops(t string) {
	w.topics = slices.DeleteFunc(w.topics, func(have string) bool { return have == t })
}

func (w *followWorld) comes(c *airList, a native.SessionCallAnswer[native.SessionListResult]) {
	switch {
	case a.Result != nil && a.Result.Status == native.SessionListStatusNoList:
		w.mayWhole = true
	case a.Result != nil:
		w.mayWhole, w.behind, w.stands = false, false, w.stands || a.Result.Status == native.SessionListStatusStored
		if a.Result.Status == native.SessionListStatusStored && w.first == 0 {
			w.first = a.Result.List.ListSeq
		}
	}
	w.core.answered(c.number, &a, w.now)
	w.pump()
}

func (w *followWorld) agent(topic string, ends bool) {
	if !w.over {
		w.agentAlone(topic, ends)
		w.pump()
	}
}

func (w *followWorld) agentAlone(topic string, ends bool) {
	number := w.core.wishes(topic, ends, w.now)
	w.disk.pending[topic] = followChange{topic: topic, ends: ends, number: number}
	w.wants[topic] = !ends
	delete(w.foreign, topic)
	w.forgets(topic)
	delete(w.told, "refused: "+topic)
}

func (w *followWorld) saves() {
	n := w.news
	w.news = nil
	if n.gone {
		w.gone++
		w.disk.saved.topics = nil
		for t := range w.wants {
			if _, pending := w.disk.pending[t]; !pending {
				delete(w.wants, t)
			}
		}
	}
	if n.list != nil {
		for _, t := range n.list.topics {
			w.forgets(t)
		}
		for t, reason := range n.list.takenOff {
			if w.disk.saved.takenOff[t] != reason {
				w.told["taken off: "+t+": "+reason]++
			}
		}
		w.disk.saved = *n.list
		w.disk.saved.takenOff = maps.Clone(n.list.takenOff)
	}
	for _, a := range n.answered {
		if a.refused != nil {
			w.told["refused: "+a.topic]++
		}
		if have, pending := w.disk.pending[a.topic]; pending && have.number == a.number || a.number == 0 {
			delete(w.disk.pending, a.topic)
			if a.refused != nil {
				w.wants[a.topic] = false
			}
		}
	}
	for _, c := range n.waits {
		w.disk.pending[c.topic] = c
	}
	if n.list != nil {
		for t := range n.list.takenOff {
			w.hasHeard(t, false)
		}
		for t := range n.takenOn {
			w.hasHeard(t, true)
		}
	}
	w.core.isSaved(n.number, w.now)
	w.pump()
}

func (w *followWorld) forgets(topic string) {
	maps.DeleteFunc(w.told, func(word string, _ int) bool { return strings.HasPrefix(word, "taken off: "+topic) })
}

func (w *followWorld) hasHeard(t string, on bool) {
	if _, pending := w.disk.pending[t]; !pending {
		w.wants[t] = w.has && slices.Contains(w.topics, t) || !w.has && on
	}
}

func (w *followWorld) beats() {
	h := followBeat{list: listNumber{w.log, w.seq}, takenOff: map[string][]string{}, answers: w.core.answers, names: w.names}
	if !w.has {
		h.list.seq = 0
	}
	for t, reason := range w.takenOff {
		h.takenOff[reason] = append(h.takenOff[reason], t)
	}
	w.beat = &h
}

var followEvents = []string{
	"the agent follows A", "the agent ends A", "the agent follows B", "the agent ends C", "another program ends C", "another program follows B",
	"another program ends A", "another program follows C",
	"the list is answered", "the answer is lost", "the request is lost", "the list is told to wait", "an earlier list is answered",
	"the host saves", "the host puts it off", "the program starts again", "the connection breaks", "the rights change",
	"the service has no list any more", "the log is restored", "C is closed", "A is closed", "A cannot be judged", "A can be judged",
	"a heartbeat goes out", "the heartbeat is answered", "time passes", "the host gives its list", "the host knows no list",
	"the log loses its end", "a live copy comes", "a live copy of the old log comes",
	"one topic more fits", "no topic more fits", "the names are wanted", "the host ends the session",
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
	w.seq++
	w.behind = true
	if _, pending := w.disk.pending[topic]; !pending {
		w.wants[topic], w.foreign[topic] = !ends, true
	}
	return true
}

func (w *followWorld) happens(event string) (happened bool) {
	w.sentNow = 0
	switch event {
	case "the agent follows A":
		w.agent(topicA, false)
	case "the agent ends A":
		w.agent(topicA, true)
	case "the agent follows B":
		w.agent(topicB, false)
	case "the agent ends C":
		w.agent(topicC, true)
	case "another program ends C", "another program ends A":
		return w.changesElsewhere(map[bool]string{true: topicC, false: topicA}[event == "another program ends C"], true)
	case "another program follows B", "another program follows C":
		return w.changesElsewhere(map[bool]string{true: topicB, false: topicC}[event == "another program follows B"], false)
	case "the list is answered", "the answer is lost", "the request is lost", "the list is told to wait":
		c := w.air
		if c == nil || c.lost {
			return false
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
		a := w.serves(c.request)
		if event == "the answer is lost" {
			c.lost = true
			return true
		}
		w.air = nil
		w.comes(c, a)
	case "an earlier list is answered":
		c := w.early
		if c == nil {
			return false
		}
		w.early = nil
		w.comes(c, w.serves(c.request))
	case "the host saves", "the host puts it off":
		if w.news == nil {
			return false
		}
		if event == "the host saves" {
			w.saves()
			return true
		}
		n := w.news.number
		w.news = nil
		w.core.isPutOff(n, w.now)
		w.pump()
	case "the program starts again":
		if w.over {
			return false
		}
		w.starts()
	case "the connection breaks", "the rights change":
		w.core.disconnect()
		w.air, w.early, w.beat = nil, nil, nil
		if event == "the rights change" {
			w.first, w.stands = 0, false
		}
		w.core.connect(event == "the rights change", w.now)
		w.pump()
	case "the service has no list any more":
		if !w.has {
			return false
		}
		w.has, w.topics, w.takenOff, w.behind = false, nil, map[string]string{}, false
		for t := range w.foreign {
			w.wants[t] = slices.Contains(w.core.latest.topics, t)
		}
	case "the log is restored":
		w.logs++
		w.oldLog, w.log, w.seq, w.first = w.log, fmt.Sprint("l", 1+w.logs), 5, 0
	case "the log loses its end":
		if w.seq < 5 {
			return false
		}
		w.seq -= 4
		w.first = min(w.first, w.seq)
	case "a live copy comes", "a live copy of the old log comes":
		log := map[string]string{"a live copy comes": w.log, "a live copy of the old log comes": w.oldLog}[event]
		if log == "" {
			return false
		}
		calls := w.core.calls
		w.core.otherLog(log)
		w.pump()
		if log == w.oldLog && w.core.log == w.log && w.core.calls != calls {
			w.fails("a live copy of the old log brings a sign-in")
		}
	case "C is closed", "A is closed":
		t := map[string]string{"C is closed": topicC, "A is closed": topicA}[event]
		if w.closed[t] {
			return false
		}
		w.closed[t] = true
		if slices.Contains(w.topics, t) {
			w.drops(t)
			w.takenOff[t] = closedWord
			w.seq++
		}
	case "A cannot be judged", "A can be judged":
		if w.unjudged[topicA] == (event == "A cannot be judged") {
			return false
		}
		w.unjudged[topicA] = event == "A cannot be judged"
	case "one topic more fits", "no topic more fits":
		w.room = map[string]int{"one topic more fits": 1, "no topic more fits": 0}[event]
	case "the names are wanted":
		if w.names {
			return false
		}
		w.names = true
	case "the host ends the session":
		if w.over {
			return false
		}
		w.over, w.news, w.asked = true, nil, false
		w.core.end(w.now)
		w.pump()
	case "a heartbeat goes out":
		if w.beat != nil {
			return false
		}
		w.beats()
	case "the heartbeat is answered":
		if w.beat == nil {
			return false
		}
		h := *w.beat
		w.beat = nil
		w.core.beats(h, w.now)
		w.pump()
	case "time passes":
		at := w.core.wake(w.now)
		if at.IsZero() {
			return false
		}
		w.now = at
		w.pump()
	case "the host gives its list", "the host knows no list":
		if !w.asked {
			return false
		}
		w.asked = false
		topics := slices.Clone(w.disk.saved.topics)
		w.unknown = w.unknown || event == "the host knows no list"
		w.core.hostList(topics, event == "the host gives its list", w.now)
		w.pump()
	}
	return true
}

func (w *followWorld) settles() {
	w.unjudged = map[string]bool{}
	for range 60 {
		before := w.now
		switch {
		case w.asked:
			w.happens("the host gives its list")
		case w.news != nil:
			w.happens("the host saves")
		case w.air != nil && !w.air.lost:
			w.happens("the list is answered")
		case w.happens("time passes"):
		case w.beat != nil:
			w.happens("the heartbeat is answered")
		default:
			w.happens("a heartbeat goes out")
			w.happens("the heartbeat is answered")
			if w.air == nil && w.news == nil && !w.asked && w.now.Equal(before) {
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
	if w.over {
		if w.has || !w.core.ended {
			w.fails("the host has ended the session, and the service still has its list")
		}
		return
	}
	if w.names {
		w.fails("the names are wanted, and no sign-in has gone out")
	}
	if f := w.core.first; f.logID != w.log || f.seq > w.seq || f.seq < w.first {
		w.fails("live copies count from the list %+v on, want %d of %s, and the list has %d", f, w.first, w.log, w.seq)
	}
	if !w.has {
		w.fails("the service has no list in the end")
	}
	if w.signedOn != w.log {
		w.fails("the session has signed in on the log %s in the end, and the log is %s", w.signedOn, w.log)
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
	if !w.core.listed || !w.core.ready {
		w.fails("the session is not signed in in the end")
	}
	for word, n := range w.told {
		if n > 1 {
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

func TestFollows_EveryOrderOfAFewEvents(t *testing.T) {
	t.Parallel()
	depth := 3
	if *everyFollowOrder {
		depth = 4
	}
	played, wrong := 0, map[string]string{}
	var play func(events []string)
	play = func(events []string) {
		w, happened := replayFollows(events)
		if !happened {
			return
		}
		if w.wrong == "" {
			w.settles()
		}
		played++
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
		t.Errorf("%s, after: %s", why, wrong[why])
	}
}
