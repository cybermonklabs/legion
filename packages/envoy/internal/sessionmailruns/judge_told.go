package sessionmailruns

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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
	blockedSince time.Time
	offSince     map[string]time.Time
	// mayOffSince are messages put off that the present mailbox has not shown, and signSince is since when a sign-in is owed for
	// another log: live mail goes on, and no read does. The host may hear of a standstill for either, and need not.
	mayOffSince  map[string]time.Time
	signSince    time.Time
	unfitEarlier map[string]bool
	silent       bool
	silentAt     time.Time
	movedAt      time.Time
	movesFrom    time.Time
	wishSince    map[string]time.Time
	wishesSilent map[string]bool
	unfit        map[string]bool
	unfitTold    map[string]bool
}

func newToldKnown() toldKnown {
	return toldKnown{offSince: map[string]time.Time{}, mayOffSince: map[string]time.Time{}, unfitEarlier: map[string]bool{}, wishSince: map[string]time.Time{}, wishesSilent: map[string]bool{}, unfit: map[string]bool{}, unfitTold: map[string]bool{}}
}

// takesNoPage notes since when no page can come that counts: the connection is down, or the sign-in has no answer. While the
// connection stands the host has to hear of it like of any other standstill; while it is down it may hear of it or not.
func (w *world) takesNoPage() {
	switch {
	case !w.owesStart && !w.noList:
		w.signSince = time.Time{}
	case w.signSince.IsZero():
		w.signSince = time.Now()
	}
	if w.firstPage && w.up && w.takesPages(time.Now()) {
		w.blockedSince = time.Time{}
	} else if w.blockedSince.IsZero() {
		w.blockedSince = time.Now()
	}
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
	for key, p := range inOrder(w.pace) {
		if verb, _, _ := strings.Cut(key, " "); verb != callHeartbeat && verb != native.SessionCallVerbList {
			first(p.since, key+" has no answer")
		}
	}
	first(w.unknownSince, "the service does not know the mail")
	first(w.blockedSince, "no page of the connection has come")
	if !w.heardFirst {
		first(w.startedAt, "no page has come since the start")
	}
	for at, x := range w.unread {
		if at.box == w.box && x.owed && !x.foreign && !w.hasGot(x.message) {
			first(x.since, x.message.name+" is known, and no read brings it")
		}
	}
	for name, at := range inOrder(w.offSince) {
		first(at, name+" is put off")
	}
	return since, why
}

func (w *world) mayStand(since time.Time) bool {
	may := func(at time.Time) bool {
		return !at.IsZero() && latest(at, w.movesFrom).Sub(since).Abs() <= sinceSlack && time.Since(latest(at, w.movesFrom)) >= silentAfter-sinceSlack
	}
	for at, x := range w.unread {
		if at.box == w.box && (may(x.at) || may(x.since)) {
			return true
		}
	}
	if slices.ContainsFunc(w.items, func(i *held) bool { return i.open && may(i.givenAt) }) {
		return true
	}
	return may(w.signSince) || slices.ContainsFunc(slices.Collect(maps.Values(w.mayOffSince)), may)
}

func (w *world) owesWords() []debt {
	var out []debt
	if w.stopping || w.ending {
		return nil
	}
	if w.mayHearHandled != "" {
		out = append(out, debt{key: "last handled", statement: "handled", text: "the host does not hear which message was handled last", within: atOnce})
	}
	since, why := w.standsSince()
	if !w.silent && !since.IsZero() && (w.up || !since.Equal(latest(w.blockedSince, w.movesFrom))) {
		out = append(out, debt{key: "silent " + since.String(), statement: "standstill", text: "the host does not hear that the mail stands still: " + why, from: since.Add(silentAfter), within: max(toldWithin-w.stoodSince(since.Add(silentAfter)), atOnce)})
	}
	isLong := func(i *held) bool { return i.open && time.Since(i.givenAt) >= silentAfter-sinceSlack }
	if w.silent && since.IsZero() && w.signSince.IsZero() && len(w.mayOffSince) == 0 && !slices.ContainsFunc(w.items, isLong) {
		out = append(out, debt{key: "moves", statement: "standstill", text: "the host does not hear that the mail moves again", within: atOnce})
	}
	for topic, at := range w.wishSince {
		if !w.wishesSilent[topic] {
			out = append(out, debt{key: "wish silent " + topic, statement: "standstill", text: fmt.Sprintf("the host does not hear that %s has had no answer", w.data.shortTopic(topic)), from: at.Add(silentAfter), within: toldWithin + aQuarterMore(listGivenUp-givenUpAfter)})
		}
	}
	for topic := range w.wishesSilent {
		if _, waits := w.wishSince[topic]; !waits {
			out = append(out, debt{key: "wish answered " + topic, statement: "standstill", text: fmt.Sprintf("the host does not hear that %s has an answer", w.data.shortTopic(topic)), within: atOnce})
		}
	}
	for verb := range w.unfit {
		if !w.unfitTold[verb] {
			out = append(out, debt{key: "unfit " + verb, statement: "standstill", text: "the host does not hear that the service called " + verb + " malformed", within: atOnce})
		}
	}
	return out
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
		if !w.unfit[t.Call] && !w.unfitEarlier[t.Call] || w.unfitTold[t.Call] {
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
	if !reflect.DeepEqual(got, says) || (open-says.OpenFor.d()).Abs() > atOnce || (moved-says.MovedAgo.d()).Abs() > atOnce {
		w.fail("told", "the library says of its mail %+v, open for %s, moved %s ago, want %+v", got, open, moved, says)
	}
}

// hearsUnfit owes the host a word on the answer to the newest try. That of an earlier one ends its own try alone (rule 13), and may
// be told or not. Where no newer one has gone, the library may go on with its pauses or wait for the regular heartbeat (rule 11).
func (w *world) hearsUnfit(c call, isOpen bool) {
	isTold := slices.Contains(calls5[1:], c.verb)
	p := w.paceOf(w.keyOf(c))
	if !isOpen {
		w.unfitEarlier[c.verb] = w.unfitEarlier[c.verb] || isTold
		if p.open == nil && p.last == c.requestID {
			p.until = latest(p.until, w.regular.Add(regularSlack))
		}
		return
	}
	p.open, p.unfit, p.mayGoAnew, p.free, p.goes, p.least = nil, true, false, false, 0, 0
	if isTold {
		w.unfit[c.verb] = true
	}
}

func (w *world) hearsFit(c call) {
	delete(w.unfit, c.verb)
	delete(w.unfitEarlier, c.verb)
	delete(w.unfitTold, c.verb)
}
