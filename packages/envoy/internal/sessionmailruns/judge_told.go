package sessionmailruns

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	toldWithin = 10 * time.Second
	sinceSlack = givenUpAfter + time.Second
)

// span is the time over which one connection stood.
type span struct{ from, to time.Time }

type toldKnown struct {
	stands       []span
	unknownSince time.Time
	// mayUnknownSince is since when a late answer to a heartbeat says so, which the library may count.
	mayUnknownSince time.Time
	// wants are the moments from which a library may count the two minutes of the mail (rule 13): the first one at which it wants a page since
	// the last page that helped, and those that it may take in its place. It has to count from the last of them.
	wants []time.Time
	// wantsUnread says that no read has gone out since the first of them, wantsBehind that a list or the connection has held it back, and
	// wantsDown that no connection stood then. idleFrom is since when no page is wanted although none has helped.
	wantsUnread, wantsBehind, wantsDown bool
	idleFrom                            time.Time
	offSince                            map[string]time.Time
	// mayOffSince are messages put off that the present mailbox has not shown, and signSince is since when a sign-in is owed for
	// another log: live mail goes on, and no read does. The host may hear of a standstill for either, and need not.
	mayOffSince map[string]time.Time
	signSince   time.Time
	// leftSince is since when a receipt has had no answer whose mailbox has been left: it may count as not sent (rule 5).
	leftSince    time.Time
	unfitEarlier map[string]bool
	silent       bool
	silentAt     time.Time
	movedAt      time.Time
	movesFrom    time.Time
	wishSince    map[string]time.Time
	wishesSilent map[string]bool
	unfit        map[string]bool
	unfitTold    map[string]bool
	// unfitEnds are the ends that the service has called malformed, and whether the host has to hear of it: it may have heard so of an
	// earlier call of that kind.
	unfitEnds map[string]bool
	// mayHaveGivenUp says that the service has called a list malformed after another log was named: a library that has given that list up
	// by then for a sign-in hears no answer to it, and one that sends it again has to say so.
	mayHaveGivenUp bool
}

func newToldKnown() toldKnown {
	return toldKnown{offSince: map[string]time.Time{}, mayOffSince: map[string]time.Time{}, unfitEarlier: map[string]bool{}, wishSince: map[string]time.Time{}, wishesSilent: map[string]bool{}, unfit: map[string]bool{}, unfitTold: map[string]bool{}, unfitEnds: map[string]bool{}}
}

// watchesTheMail notes since when a page is wanted and none has helped. While the connection stands the host has to hear of it like of any
// other standstill; while it is down it may hear of it or not.
func (w *world) watchesTheMail() {
	now := time.Now()
	switch {
	case !w.owesStart && !w.noList:
		w.signSince = time.Time{}
	case w.signSince.IsZero():
		w.signSince = now
	}
	why, isFree := w.wantsAPage()
	switch {
	case why == "" || !isFree:
		if len(w.wants) > 0 && w.idleFrom.IsZero() {
			w.idleFrom = now
		}
		return
	case len(w.wants) == 0:
		w.wants, w.wantsUnread, w.wantsBehind, w.wantsDown = []time.Time{now}, true, false, !w.up
	case !w.idleFrom.IsZero():
		for i := range w.wants {
			w.wants[i] = w.wants[i].Add(now.Sub(w.idleFrom))
		}
		w.wants, w.wantsUnread = append(w.wants, now), true
	}
	w.idleFrom = time.Time{}
	w.wantsBehind = w.wantsBehind || !w.up || w.owesStart || w.owesRights || w.noList || w.recovers || w.mailNoList
}

// wantsAPage names the reason for which the library wants a page, and says whether the host leaves room for one.
func (w *world) wantsAPage() (why string, isFree bool) {
	isFree = w.reset || w.afterRecovery || w.owesAnother || w.openCalls() < mostOpen && w.firstWaiting() == nil
	switch {
	case !w.heardFirst:
		return "no page has come since the start", true
	case !w.firstPage || !w.up || !w.takesPages(time.Now()):
		return "no page of the connection has come", true
	case !w.paceOf(native.SessionCallVerbMail).since.IsZero():
		return "mail has no answer", true
	}
	for at, x := range w.unread {
		if name := x.message.name + " is known, and no read brings it"; at.box == w.box && x.owed && !w.hasGot(x.message) && (why == "" || name < why) {
			why = name
		}
	}
	if why == "" && (w.reset || w.more && !w.waitsAlone || w.owesReach() > w.number || w.gapsAsked || w.owesAnother || w.asksLeft != "" || w.afterRecovery) {
		why = "a page is wanted, and none has helped"
	}
	return why, isFree
}

// goesForAPage is for a read: the two minutes may begin with the first one that goes after a list.
func (w *world) goesForAPage() {
	if w.watchesTheMail(); w.wantsUnread && w.wantsBehind && len(w.wants) > 0 {
		w.wants = append(w.wants, time.Now())
	}
	w.wantsUnread = false
}

// pageHelps ends the count where a page has brought something, has taken the reading further or has left nothing more to read. The first
// page of the program may count as one that took it further, or not, and so may one of a mailbox that had been read as far before.
func (w *world) pageHelps(isNew, isFurther, mayCount bool) {
	why, _ := w.wantsAPage()
	switch {
	case isNew, why == "", isFurther && !mayCount:
		w.wants, w.idleFrom, w.movedAt = nil, time.Time{}, time.Now()
	case mayCount:
		w.wants, w.movedAt = append(w.wants, time.Now()), time.Now()
	}
}

func (w *world) lastWant() time.Time {
	if len(w.wants) == 0 || !w.idleFrom.IsZero() {
		return time.Time{}
	}
	return w.wants[len(w.wants)-1]
}

func (w *world) standsSince() (time.Time, string) {
	var since time.Time
	why := ""
	first := func(at time.Time, text string) {
		if !at.IsZero() {
			at = latest(at, w.movesFrom)
		}
		if !at.IsZero() && (since.IsZero() || at.Before(since)) {
			since, why = at, text
		}
	}
	isOver := map[string]bool{}
	for _, r := range w.refusals {
		isOver[r.key()] = w.isOver(r.message, r.seq)
	}
	for key, p := range inOrder(w.pace) {
		if verb, _, _ := strings.Cut(key, " "); !isOver[key] && verb != callHeartbeat && verb != native.SessionCallVerbList && verb != native.SessionCallVerbMail {
			first(p.since, key+" has no answer")
		}
	}
	if late := w.answeredLate; late == nil || !late.isKnown() {
		first(w.unknownSince, "the service does not know the mail")
	}
	reason, _ := w.wantsAPage()
	first(w.lastWant(), reason)
	for name, at := range inOrder(w.offSince) {
		first(at, name+" is put off")
	}
	return since, why
}

func (w *world) mayStand(since time.Time) bool {
	may := func(at time.Time) bool {
		return !at.IsZero() && latest(at, w.movesFrom).Sub(since).Abs() <= sinceSlack && time.Since(latest(at, w.movesFrom)) >= silentAfter-sinceSlack
	}
	if w.idleFrom.IsZero() && slices.ContainsFunc(w.wants, may) || w.answeredLate != nil && may(w.unknownSince) || may(w.mayUnknownSince) {
		return true
	}
	if slices.ContainsFunc(w.items, func(i *held) bool { return i.open && may(i.givenAt) }) {
		return true
	}
	for _, p := range w.pace {
		if p.mayStillWait() && may(p.mayWaitSince) {
			return true
		}
	}
	return may(w.signSince) || may(w.leftSince) || slices.ContainsFunc(slices.Collect(maps.Values(w.mayOffSince)), may)
}

func (w *world) owesWords() []debt {
	var out []debt
	unfit := func(verb string) {
		if !w.unfitTold[verb] {
			out = append(out, debt{key: "unfit " + verb, statement: "standstill", text: "the host does not hear that the service called " + verb + " malformed", within: atOnce})
		}
	}
	for verb, isOwed := range w.unfitEnds {
		if isOwed {
			unfit(verb)
		}
	}
	if w.stopping || w.ending {
		return out
	}
	if w.mayHearHandled != "" {
		out = append(out, debt{key: "last handled", statement: "handled", text: "the host does not hear which message was handled last", within: atOnce})
	}
	since, why := w.standsSince()
	if !w.silent && !since.IsZero() && (w.up || !since.Equal(latest(w.lastWant(), w.movesFrom))) {
		out = append(out, debt{key: "silent " + since.String(), statement: "standstill", text: "the host does not hear that the mail stands still: " + why, from: since.Add(silentAfter), within: max(toldWithin-w.stoodSince(since.Add(silentAfter)), atOnce)})
	}
	isLong := func(i *held) bool { return i.open && time.Since(i.givenAt) >= silentAfter-sinceSlack }
	if w.silent && since.IsZero() && w.signSince.IsZero() && w.leftSince.IsZero() && len(w.mayOffSince) == 0 && !slices.ContainsFunc(w.items, isLong) && !slices.ContainsFunc(slices.Collect(maps.Values(w.pace)), (*pacing).mayStillWait) {
		out = append(out, debt{key: "moves", statement: "standstill", text: "the host does not hear that the mail moves again", within: atOnce})
	}
	for topic, at := range w.wishSince {
		if !w.wishesSilent[topic] {
			out = append(out, debt{key: "wish silent " + topic, statement: "standstill", text: fmt.Sprintf("the host does not hear that %s has had no answer", w.data.shortTopic(topic)), from: w.waitsSince(topic, at).Add(silentAfter), within: toldWithin})
		}
	}
	for topic := range w.wishesSilent {
		if _, waits := w.wishSince[topic]; !waits {
			out = append(out, debt{key: "wish answered " + topic, statement: "standstill", text: fmt.Sprintf("the host does not hear that %s has an answer", w.data.shortTopic(topic)), within: atOnce})
		}
	}
	for verb := range w.unfit {
		unfit(verb)
	}
	return out
}

// waitsSince is when the two minutes of a topic begin at the latest: a removal can have ended each follow but one that the library has made
// since, and that one counts from when it was made (rule 12).
func (w *world) waitsSince(topic string, at time.Time) time.Time {
	if waits := w.waiting(topic); len(waits) == 1 && waits[0].ID == w.made[topic].ID {
		return latest(at, w.madeAt[topic])
	}
	return at
}

// stoodSince is how long the connections before this one have stood since then.
func (w *world) stoodSince(at time.Time) time.Duration {
	stood := time.Duration(0)
	for _, x := range w.stands {
		if from := latest(x.from, at); x.to.After(from) {
			stood += x.to.Sub(from)
		}
	}
	return stood
}

func (w *world) watchWishes() {
	topics := maps.Clone(w.wishSince)
	for _, c := range w.host.Changes {
		topics[c.Topic] = time.Time{}
	}
	for topic := range w.made {
		topics[topic] = time.Time{}
	}
	for topic := range inOrder(topics) {
		_, counts := w.wishSince[topic]
		switch waits := len(w.waiting(topic)) > 0; {
		case !waits:
			delete(w.wishSince, topic)
		case !counts:
			w.wishSince[topic] = time.Now()
		}
	}
}

func (w *world) judgeTold(t Told) {
	defer w.check()
	now := time.Now()
	switch t.Kind {
	case ToldLastHandled:
		if t.MessageID != w.mayHearHandled {
			w.fail("handled", "the host hears that %s was handled last, and no page said so", w.nameOf(t.MessageID))
		}
		w.mayHearHandled = ""
	case ToldMailSilent:
		since, why := w.standsSince()
		switch {
		case now.Sub(t.Since) < silentAfter-clockGrain:
			w.fail("standstill", "the host hears that the mail stands still since %s, and that is no two minutes ago", t.Since.Sub(w.begin))
		case w.silent:
			w.fail("standstill", "the host hears again that the mail stands still")
		case w.mayStand(t.Since) && (since.IsZero() || t.Since.Sub(since).Abs() > sinceSlack):
		case since.IsZero() || now.Sub(since) < silentAfter-sinceSlack:
			w.fail("standstill", "the host hears that the mail stands still, and it has moved")
		case t.Since.Sub(since).Abs() > sinceSlack:
			w.fail("standstill", "the host hears that the mail stands still since %s, and it does since %s: %s", t.Since.Sub(w.begin), since.Sub(w.begin), why)
		}
		w.silent, w.silentAt = true, now
	case ToldMailAnswers:
		if since, why := w.standsSince(); !w.silent || !since.IsZero() && now.Sub(since) > silentAfter-sinceSlack && !w.movedAt.After(w.silentAt) {
			w.fail("standstill", "the host hears that the mail moves again: it was told of a standstill %v, and still %s", w.silent, why)
		}
		w.silent, w.movesFrom = false, now
	case ToldChangesSilent:
		first := now
		for _, topic := range t.Topics {
			at, waits := w.wishSince[topic]
			if !waits || w.wishesSilent[topic] || now.Sub(at) < silentAfter-sinceSlack {
				w.fail("standstill", "the host hears that %s has had no answer for two minutes: it waits %v, heard before %v", w.data.shortTopic(topic), waits, w.wishesSilent[topic])
			}
			w.wishesSilent[topic] = true
			if waits && at.Before(first) {
				first = at
			}
		}
		isOwn := func(topic string) bool {
			at, made := w.madeAt[topic]
			return made && t.Since.Sub(at).Abs() <= sinceSlack
		}
		if t.Since.Sub(first).Abs() > sinceSlack && !slices.ContainsFunc(t.Topics, isOwn) {
			w.fail("standstill", "the host hears that a change has had no answer since %s, and it was %s", t.Since.Sub(w.begin), first.Sub(w.begin))
		}
	case ToldChangesAnswered:
		for _, topic := range t.Topics {
			if _, waits := w.wishSince[topic]; waits || !w.wishesSilent[topic] {
				w.fail("standstill", "the host hears that %s has an answer: it still waits %v", w.data.shortTopic(topic), waits)
			}
			delete(w.wishesSilent, topic)
		}
	case ToldCallUnfit:
		_, isEnd := w.unfitEnds[t.Call]
		if !w.unfit[t.Call] && !w.unfitEarlier[t.Call] && !isEnd || w.unfitTold[t.Call] {
			w.fail("standstill", "the host hears that %s is malformed, and the service has not said so or it was told", t.Call)
		}
		w.unfitTold[t.Call] = true
	default:
		w.fail("standstill", "the host hears %q, which is no word of this file", t.Kind)
	}
}

func (w *world) judgeAsked(s Status, says Said) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.run.Faults) > 0 || w.out == nil {
		return
	}
	got := Said{
		Number: s.Mail.Number, Answered: s.Mail.Answered, HandledAbove: s.Mail.HandledAbove, CameLive: s.Mail.CameLive, CameByPage: s.Mail.CameByPage,
		DroppedLive: s.DroppedLive, Reads: s.Mail.Reads, OpenFor: says.OpenFor, Reach: s.Mail.Reach, MovedAgo: says.MovedAgo,
	}
	open := time.Duration(0)
	if !s.Mail.OldestOpenSince.IsZero() {
		open = time.Since(s.Mail.OldestOpenSince)
	}
	moved := time.Since(s.Mail.AnsweredMovedAt)
	if got.DroppedLive > says.DroppedLive && got.DroppedLive <= says.DroppedLive+w.behindHoles {
		got.DroppedLive = says.DroppedLive
	}
	reads := uint64(0)
	for _, n := range got.Reads {
		reads += n
	}
	if w.readsForOthers && reads == uint64(w.readsGone) && got.CameLive+got.CameByPage == says.CameLive+says.CameByPage {
		got.CameLive, got.CameByPage, got.Reads = says.CameLive, says.CameByPage, says.Reads
	}
	if !reflect.DeepEqual(got, says) || (open-says.OpenFor.d()).Abs() > atOnce || (moved-says.MovedAgo.d()).Abs() > atOnce {
		w.fail("told", "the library says of its mail %+v, open for %s, moved %s ago, want %+v", got, open, moved, says)
	}
}

// hearsUnfit owes the host a word on the answer to the newest try. That of an earlier one ends its own try alone (rule 13), and may
// be told or not. Where no newer one has gone, the library may go on with its pauses or wait for the regular heartbeat (rule 11).
func (w *world) hearsUnfit(c call, isOpen bool) {
	isTold := slices.Contains(calls5[1:], c.verb)
	p := w.paceOf(w.keyOf(c))
	delete(w.carrying, c.requestID)
	if !isOpen {
		w.unfitEarlier[c.verb] = w.unfitEarlier[c.verb] || isTold
		if p.open == nil && p.last == c.requestID {
			p.until = latest(p.until, w.regular.Add(regularSlack))
		}
		return
	}
	p.open, p.unfit, p.mayGoAnew, p.anewUntil, p.free, p.goes, p.least = nil, true, false, time.Time{}, false, 0, 0
	p.refused++
	p.malformed = c.list
	switch {
	case c.list != nil && w.otherLog != "":
		w.unfitEarlier[c.verb], w.mayHaveGivenUp = true, true
	case isTold:
		w.unfit[c.verb] = true
	}
}

// hearsUnfitEnd takes in that the service calls an end malformed. That answers it as `ended` does, to any of its tries (rule 14). The host has
// to hear of it for the end of the list, and may for the end of the presence, which a library can also name in its log. An answer that comes
// once the time for the ends is over leaves nothing to tell.
func (w *world) hearsUnfitEnd(c call) {
	p := w.paceOf(w.keyOf(c))
	if p.open != nil && p.open.requestID == c.requestID {
		p.open = nil
	}
	isOver, tries := w.gone, w.presenceEnd
	if c.list != nil {
		isOver, tries, w.endAnswered = w.endAnswered, w.listEnd, true
	} else {
		w.gone = true
	}
	if _, heard := w.unfitEnds[c.verb]; !heard && !isOver && time.Until(w.triesUntil(tries)) > clockGrain {
		w.unfitEnds[c.verb] = c.list != nil && !w.unfitTold[c.verb]
		delete(w.unfitTold, c.verb)
	}
}

// signInIsAnother says that a sign-in has come to be owed since a list was called malformed: it is another call, so it goes by its own time.
func (w *world) signInIsAnother() bool {
	r := w.paceOf(native.SessionCallVerbList).malformed
	return r != nil && !r.Start && (w.owesStart || w.mayNames || w.otherLog != "")
}

func (w *world) hearsFit(c call) {
	delete(w.unfit, c.verb)
	delete(w.unfitEarlier, c.verb)
	delete(w.unfitTold, c.verb)
	w.mayHaveGivenUp = w.mayHaveGivenUp && c.list == nil
}
