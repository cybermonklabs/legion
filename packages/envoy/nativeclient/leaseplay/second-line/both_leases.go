package nativeclient

import (
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

var bothSeen = struct {
	sync.Mutex
	kinds map[string]int
	plays, differ int
}{kinds: map[string]int{}}

type bothLeases struct {
	lease
	old     old_lease
	seed    uint64
	isOver  bool
	runs    [2]uint64
	event   string
	due     old_leaseCall
	went    map[string][]time.Time
	said    []time.Time
	why     []string
}

const bothMostInAMinute = 6

func (b *bothLeases) counts(verb string, now time.Time) {
	if b.lease.ending.order != 0 {
		return
	}
	if b.went == nil {
		b.went = map[string][]time.Time{}
	}
	b.went[verb] = append(b.went[verb], now)
	in := func(all []time.Time) (n int) {
		for i := len(all) - 1; i >= 0 && now.Sub(all[i]) < time.Minute; i-- {
			n++
		}
		return n
	}
	sent, reasons := in(b.went[verb]), in(b.said)
	if sent <= bothMostInAMinute+reasons {
		return
	}
	key := fmt.Sprintf("%d of a %s in a minute over %d and a reason each", sent-bothMostInAMinute-reasons, verb, bothMostInAMinute)
	bothSeen.Lock()
	defer bothSeen.Unlock()
	if bothSeen.kinds[key]++; bothSeen.kinds[key] <= 3 {
		fmt.Fprintf(os.Stderr, "DIFF %s | seed %d at %.2f, calls %.1f, reasons %s\n", key, b.seed, now.Sub(leaseStart).Seconds(), secondsOf(b.went[verb][len(b.went[verb])-sent:]), strings.Join(b.why[max(0, len(b.why)-reasons):], " "))
	}
}

func secondsOf(all []time.Time) (seconds []float64) {
	for _, at := range all {
		seconds = append(seconds, at.Sub(leaseStart).Seconds())
	}
	return seconds
}

func (b *bothLeases) gives(why string, now time.Time) {
	b.said, b.why = append(b.said, now), append(b.why, fmt.Sprintf("%s@%.1f", why, now.Sub(leaseStart).Seconds()))
}

func newBoth(session, process, previous string, limits leaseLimits) bothLeases {
	bothSeen.Lock()
	bothSeen.plays++
	bothSeen.Unlock()
	return bothLeases{lease: newLease(session, process, previous, limits), old: old_newLease(session, process, previous, old_leaseDefaults())}
}

func (b *bothLeases) differs(format string, args ...any) {
	b.isOver = true
	t, state := b.lease.latest("claim"), "no claim yet"
	if t != nil {
		state = "the last claim has no answer"
		switch {
		case b.lease.unsents[0].run != 0:
			state = "the last claim could not be sent"
		case t.answer.isRefusal() && b.lease.isMe(t.answer.holder):
			state = "the last claim was refused in the own name"
		case t.answer.isRefusal():
			state = "the last claim was refused"
		case t.answer.isDefinite():
			state = "the last claim was answered " + t.answer.result
		case !t.isOpen():
			state = "the last claim was told to wait"
		}
	}
	who := []string{"nobody", "ours", "another process", "another session", "hidden", "unknown", "again"}[b.lease.known.who]
	key := fmt.Sprintf(format, args...) + " | after " + b.event + " | knows " + who + " | " + state
	bothSeen.Lock()
	defer bothSeen.Unlock()
	bothSeen.differ++
	if bothSeen.kinds[key]++; bothSeen.kinds[key] <= 3 {
		fmt.Fprintf(os.Stderr, "DIFF %s | seed %d at %.2f\n", key, b.seed, bothNow.Sub(leaseStart).Seconds())
	}
}

var bothNow time.Time

func (b *bothLeases) hears(event string, out leaseOut, old old_leaseOut, now time.Time) leaseOut {
	b.event, bothNow = event, now
	if b.isOver {
		return out
	}
	texts := [2]string{}
	kinds := []string{"", "held", "pending", "lost", "not_allowed"}
	for _, w := range out.words {
		texts[0] += kinds[w.kind] + " " + w.holder.session + "/" + w.holder.process
	}
	for _, w := range old.words {
		texts[1] += kinds[w.kind] + " " + w.holder.session + "/" + w.holder.process
	}
	if texts[0] != texts[1] {
		b.differs("the host hears %q in place of %q", shorter(texts[0]), shorter(texts[1]))
		return out
	}
	for i, o := range []struct {
		step  int
		epoch uint64
	}{{int(out.mail), out.epoch}, {int(old.mail), old.epoch}} {
		switch {
		case o.step == int(leaseHold):
			b.runs[i] = o.epoch
		case o.step != int(leaseNoStep):
			b.runs[i] = 0
		}
	}
	if b.runs[0] != b.runs[1] {
		b.differs("the mail runs: %t in place of %t", b.runs[0] != 0, b.runs[1] != 0)
	}
	return out
}

func shorter(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

func oldAnswer(a leaseAnswer) old_leaseAnswer {
	o := old_leaseAnswer{result: a.result, reason: a.reason, epoch: a.epoch, wait: a.wait}
	o.holder.session, o.holder.process = a.holder.session, a.holder.process
	o.handedBack = a.handedBack
	return o
}

func (b *bothLeases) claim(byForce bool, now time.Time) leaseOut {
	b.gives("claim", now)
	return b.hears("a claim", b.lease.claim(byForce, now), b.old.claim(byForce, now), now)
}

func (b *bothLeases) letsGo(back bool, now time.Time) leaseOut {
	b.gives("release", now)
	return b.hears("a release", b.lease.letsGo(back, now), b.old.letsGo(back, now), now)
}

func (b *bothLeases) connects(now time.Time) leaseOut {
	b.gives("connection", now)
	return b.hears("a connection", b.lease.connects(now), b.old.connects(now), now)
}

func (b *bothLeases) disconnects(now time.Time) leaseOut {
	return b.hears("a lost connection", b.lease.disconnects(now), b.old.disconnects(now), now)
}

func (b *bothLeases) changesRights(now time.Time) leaseOut {
	b.gives("rights", now)
	return b.hears("new rights", b.lease.changesRights(now), b.old.changesRights(now), now)
}

func (b *bothLeases) beats(now time.Time) leaseOut {
	return b.hears("a heartbeat", b.lease.beats(now), b.old.beats(now), now)
}

func (b *bothLeases) waited(now time.Time) leaseOut {
	return b.hears("a timer", b.lease.waited(now), b.old.waited(now), now)
}

func (b *bothLeases) finishes(now time.Time) leaseOut {
	return b.hears("the end", b.lease.finishes(now), b.old.finishes(now), now)
}

func (b *bothLeases) isNotAllowed(rights uint64, now time.Time) leaseOut {
	return b.hears("a page not allowed", b.lease.isNotAllowed(rights, now), b.old.isNotAllowed(rights, now), now)
}

func (b *bothLeases) mailEnds(e leaseMailEnd, now time.Time) leaseOut {
	b.gives("mail", now)
	return b.hears("the mail's "+e.result, b.lease.mailEnds(e, now), b.old.mailEnds(old_leaseMailEnd(e), now), now)
}

func (b *bothLeases) answered(number uint64, a leaseAnswer, now time.Time) leaseOut {
	event := "an answer"
	if t := b.lease.tried(number); t != nil {
		event = "a " + t.call.verb + "'s " + a.result
	}
	return b.hears(event, b.lease.answered(number, a, now), b.old.answered(number, oldAnswer(a), now), now)
}

func (b *bothLeases) next(now time.Time, mail leaseMail) leaseDue {
	due := b.lease.next(now, mail)
	bothNow = now
	if b.isOver {
		return due
	}
	old := b.old.next(now, old_leaseMail(mail))
	b.due = old.call
	text := func(verb, mode string, epoch, seen, word uint64, at time.Time) string {
		switch {
		case verb != "":
			return fmt.Sprintf("a %s goes %s", verb, mode)
		case at.IsZero():
			return "nothing is due"
		}
		return "a call goes later"
	}
	x := text(due.call.verb, due.call.mode, due.call.epoch, due.call.seen, due.call.word, due.at)
	y := text(old.call.verb, old.call.mode, old.call.epoch, old.call.seen, old.call.word, old.at)
	switch {
	case x != y:
		b.differs("%s, before: %s", x, y)
	case due.call.epoch != old.call.epoch, due.call.seen != old.call.seen, due.call.word != old.call.word:
		b.differs("%s, but for another word or epoch", x)
	case due.call.verb == "" && due.at.After(old.at):
		b.differs("the next call goes later than before")
	case due.call.verb == "" && due.at.Before(old.at):
		b.differs("the next call goes earlier than before")
	}
	return due
}

func (b *bothLeases) sent(call leaseCall, part uint32, now time.Time) uint64 {
	b.counts(call.verb, now)
	if !b.isOver {
		b.old.sent(b.due, part, now)
	}
	return b.lease.sent(call, part, now)
}

func (b *bothLeases) unsent(call leaseCall, part uint32, now time.Time) {
	if !b.isOver {
		b.old.unsent(b.due, part, now)
	}
	b.lease.unsent(call, part, now)
}

func bothTells() string {
	bothSeen.Lock()
	defer bothSeen.Unlock()
	text := fmt.Sprintf("%d orders, %d differ\n", bothSeen.plays, bothSeen.differ)
	for kind, n := range bothSeen.kinds {
		text += fmt.Sprintf("KIND %d %s\n", n, kind)
	}
	return text
}
