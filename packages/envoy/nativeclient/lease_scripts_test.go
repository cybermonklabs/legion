package nativeclient

import (
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	scriptLag           = 50 * time.Millisecond
	scriptMostInAMinute = 6
)

type leaseScript struct {
	name   string
	starts string
	beats  float64
	calls  string
	steps  string
	until  float64

	heard  string
	holder string
	forced string
	most   string
}

type scriptRule struct {
	verb     string
	from, to float64
	what     []string
}

type scriptEvent struct {
	at time.Time
	do func()
}

type scriptLease struct {
	leaseHolder
	epoch uint64
	free  bool

	handedBack bool
	isAway     bool
	backAt     time.Time
}

type leasePlay struct {
	t      testing.TB
	lease  leaseChecked
	part   uint32
	now    time.Time
	events []scriptEvent
	timer  int
	rules  []scriptRule
	mail   leaseMail

	held        *scriptLease
	saved       scriptLease
	older       scriptLease
	epochs      uint64
	old         leaseAnswer
	isOld, isMe bool
	isHidden    bool
	isUnseen    bool
	isLosing    bool

	heard, forced, trace []string
	modes                []string
	heardAt              []float64
	count                map[string]int
	sentAt               map[string][]time.Time
	step                 leaseStep
	running              uint64
	isOnline             bool
	connections          int

	open               []scriptCall
	until              map[string]time.Time
	isWanted, isEnding bool
	endsBy             time.Time
	isForgotten        bool
	mayLook            bool
	given              uint64
	endedAt            time.Time
	saidAt             []time.Time

	won     map[uint64]int
	granted int
	harms   []string
}

type scriptCall struct {
	leaseCall
	number     uint64
	at         time.Time
	connection int
	isRepeat   bool
}

func scriptSeconds(s string) float64 {
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		panic(err)
	}
	return v
}

func scriptTime(seconds float64) time.Time {
	return leaseStart.Add(time.Duration(seconds * float64(time.Second)))
}

func (p *leasePlay) clock() float64 { return p.now.Sub(leaseStart).Seconds() }

func (p *leasePlay) says(format string, args ...any) {
	p.trace = append(p.trace, fmt.Sprintf("%8.2f ", p.clock())+fmt.Sprintf(format, args...))
}

func (p *leasePlay) at(at time.Time, do func()) {
	if at.Before(p.now) {
		at = p.now
	}
	p.events = append(p.events, scriptEvent{at, do})
}

func (p *leasePlay) after(d time.Duration, do func()) { p.at(p.now.Add(d), do) }

func (p *leasePlay) grants(h leaseHolder) {
	p.epochs++
	p.held = &scriptLease{leaseHolder: h, epoch: p.epochs}
}

func (p *leasePlay) isMine() bool {
	return p.held != nil && !p.held.free && p.held.session == "me" && p.held.process == "now"
}

func (p *leasePlay) holder() leaseHolder {
	if p.held == nil || p.held.free {
		return leaseHolder{}
	}
	return p.held.leaseHolder
}

func (p *leasePlay) refuses() leaseAnswer {
	a := leaseAnswer{result: "refused", reason: "held_by_other", holder: p.holder(), handedBack: p.held.handedBack, isAway: p.held.isAway}
	if p.isHidden {
		a = leaseAnswer{result: "refused", reason: "held_by_other"}
	}
	return a
}

func (p *leasePlay) serves(c leaseCall, isUnseen bool) leaseAnswer {
	l := p.held
	isFree := l == nil || l.free || l.handedBack && !p.now.Before(l.backAt.Add(5*time.Minute))
	switch c.verb {
	case native.RoleCallVerbClaim:
		switch {
		case isUnseen:
			return leaseAnswer{result: "refused", reason: "not_allowed"}
		case p.isMe:
			return leaseAnswer{result: "refused", reason: "held_by_other", holder: leaseHolder{session: "me", process: "now"}}
		case p.isMine() && !l.handedBack:
		case isFree, p.isMine():
			p.grants(leaseHolder{session: "me", process: "now"})
		case c.mode == native.RoleClaimModeHard && (c.seen == 0 || c.seen == l.epoch):
			p.grants(leaseHolder{session: "me", process: "now"})
		case c.mode == native.RoleClaimModeHard, !l.isAway && l.leaseHolder != (leaseHolder{session: c.previous, process: "now"}):
			return p.refuses()
		default:
			p.grants(leaseHolder{session: "me", process: "now"})
		}
		epoch := p.held.epoch
		if p.isLosing {
			p.held = nil
		}
		return leaseAnswer{result: "held", epoch: epoch}
	case native.RoleCallVerbRead:
		switch {
		case p.isOld:
			return p.old
		case isUnseen && !p.isMine():
			return leaseAnswer{result: "not_allowed"}
		case l == nil, p.isHidden && !p.isMine() && !l.free:
			return leaseAnswer{result: "no_lease"}
		}
		return leaseAnswer{result: "lease", epoch: l.epoch, holder: p.holder(), handedBack: !l.free && l.handedBack, isAway: !l.free && l.isAway}
	}
	result := p.ends(c.epoch)
	if result == "done" && c.verb == native.RoleCallVerbRelease {
		l.free, l.handedBack = c.mode == native.RoleReleaseModeRelease, c.mode == native.RoleReleaseModeHandBack
	}
	return leaseAnswer{result: result}
}

func (p *leasePlay) ends(epoch uint64) string {
	switch {
	case p.held == nil:
		return "claim_again"
	case !p.isMine() || p.held.epoch != epoch:
		return "superseded"
	}
	return "done"
}

func (p *leasePlay) takes(what string, out leaseOut) {
	p.runsMail(what, out)
	for _, w := range out.words {
		text := []string{"", "held", "pending", "lost", "not_allowed"}[w.kind]
		if w.kind == heardLost && w.holder.session != "" {
			text += " " + w.holder.session
		}
		p.says("  the host hears %s", text)
		if !p.isWanted {
			p.t.Errorf("at %.2f the host hears %s of a role that it has given up", p.clock(), text)
		}
		p.heard, p.heardAt = append(p.heard, text), append(p.heardAt, p.clock())
		if w.kind == heardHeld {
			p.granted = len(p.saidAt)
		}
	}
	if out.mail == leaseHold {
		p.reads(out.epoch)
	}
	p.goes(what)
}

func (p *leasePlay) runsMail(what string, out leaseOut) {
	if out.mail != leaseNoStep {
		p.says("  mail: %s %d", []string{"", "hold", "suspend", "leave", "drop"}[out.mail], out.epoch)
		p.step, p.running = out.mail, 0
	}
	if out.mail == leaseHold {
		p.running = out.epoch
	}
	last := ""
	if len(p.heard) != 0 && p.isWanted && !p.isForgotten {
		last = p.heard[len(p.heard)-1]
	}
	for _, w := range out.words {
		p.isForgotten = false
		last = []string{"", "held", "pending", "lost", "not_allowed"}[w.kind]
		if (w.kind == heardPending || w.holder.session != "") && p.step != leaseDrop {
			p.t.Errorf("at %.2f the host hears %s of %+v, and the mail goes on with step %d", p.clock(), last, w.holder, p.step)
		}
	}
	isOut := slices.ContainsFunc(p.open, func(o scriptCall) bool { return o.verb == native.RoleCallVerbRelease && o.epoch == p.running })
	if p.running != 0 && (p.running != p.given || !p.isOnline || last != "held" || isOut || p.isEnding) {
		p.t.Errorf("%s: at %.2f the mail runs under %d, the last epoch given is %d, and the host has heard %q\n%s", what, p.clock(), p.running, p.given, last, strings.Join(p.trace, "\n"))
	}
	if out.mail == leaseDrop && (strings.HasPrefix(what, "page") || strings.HasPrefix(what, "receipt") || what == "a page") {
		p.t.Errorf("%s: at %.2f what is owed is dropped, and nobody has said who has the role", what, p.clock())
	}
}

func (p *leasePlay) reads(epoch uint64) {
	var result string
	link, rights := p.connections, p.lease.changes
	p.after(scriptLag, func() {
		if result = p.ends(epoch); p.isUnseen {
			result = "not_allowed"
		}
	})
	p.after(2*scriptLag, func() {
		switch {
		case link != p.connections, result == "done":
		case result == "not_allowed":
			p.says("a page is not allowed")
			p.mayLook = true
			p.takes("a page", p.lease.isNotAllowed(rights, p.now))
		default:
			p.says("a page under %d says %s", epoch, result)
			p.mayLook = p.mayLook || result == native.RoleEndResultSuperseded
			p.takes("a page", p.lease.mailEnds(leaseMailEnd{epoch: epoch, rights: rights, result: result, isPage: true}, p.now))
		}
	})
}

func (p *leasePlay) goes(what string) {
	for range 20 {
		before := p.lease.clone()
		if p.isEnding {
			p.mail.by, p.mail.of = p.endsBy, p.lease.epoch()
		}
		due := p.lease.next(p.now, p.mail)
		if !reflect.DeepEqual(before, p.lease.lease) {
			p.t.Fatalf("%s: next changes the value", what)
		}
		if due.call.verb == "" {
			p.timer++
			if timer := p.timer; !due.at.IsZero() {
				p.at(due.at, func() {
					if timer == p.timer {
						p.takes("a timer", p.lease.waited(p.now))
					}
				})
			}
			return
		}
		p.sends(due.call)
	}
	p.t.Fatalf("%s: at %.2f calls go without an end\n%s", what, p.clock(), strings.Join(p.trace, "\n"))
}

func (p *leasePlay) checks(c leaseCall) {
	fails := func(format string, args ...any) {
		p.t.Errorf("at %.2f a %s goes %s\n%s", p.clock(), c.verb, fmt.Sprintf(format, args...), strings.Join(p.trace, "\n"))
	}
	isAtOnce := c.verb == native.RoleCallVerbRead && p.mayLook
	for _, o := range p.open {
		if o.connection == p.connections && !o.isRepeat && p.now.Sub(o.at) < 5*time.Second && !isAtOnce && !p.isEnding {
			fails("beside %s %d, before its five seconds are over", o.verb, o.number)
		}
		if c.verb == native.RoleCallVerbClaim && o.verb == native.RoleCallVerbRelease && p.isMine() && p.held.epoch == o.epoch {
			fails("beside release %d, which has no answer", o.number)
		}
	}
	if c.verb == native.RoleCallVerbClaim && !p.isWanted {
		fails("for a role that the host has given up")
	}
	if p.now.Before(p.until[c.verb]) {
		fails("before the wait that the service named is over")
	}
}

func (p *leasePlay) hearsBack(c scriptCall, a leaseAnswer) {
	p.open = slices.DeleteFunc(p.open, func(o scriptCall) bool {
		return o.number == c.number || c.verb == native.RoleCallVerbRelease && o.verb == c.verb && a.isDefinite()
	})
	if until := p.now.Add(a.wait); !a.isDefinite() && until.After(p.until[c.verb]) {
		p.until[c.verb] = until
	}
}

func (p *leasePlay) sends(c leaseCall) {
	var what []string
	for i, rule := range p.rules {
		if rule.verb == c.verb && p.clock() >= rule.from-0.001 && (rule.to == 0 || p.clock() <= rule.to) {
			if what = rule.what; rule.to == 0 {
				p.rules = slices.Delete(slices.Clone(p.rules), i, i+1)
			}
			break
		}
	}
	if slices.Contains(what, "unsent") {
		p.says("%s can't be sent", c.verb)
		p.lease.unsent(c, p.part, p.now)
		return
	}
	p.checks(c)
	number := p.lease.sent(c, p.part, p.now)
	p.mayLook = p.mayLook && c.verb != native.RoleCallVerbRead
	call := scriptCall{leaseCall: c, number: number, at: p.now, connection: p.connections}
	call.isRepeat = slices.ContainsFunc(p.open, func(o scriptCall) bool {
		return o.connection == call.connection && o.verb == c.verb && (c.verb == native.RoleCallVerbRelease || o.mode == c.mode)
	})
	p.open = append(p.open, call)
	p.count[c.verb]++
	p.sentAt[c.verb] = append(p.sentAt[c.verb], p.now)
	switch {
	case c.verb == native.RoleCallVerbRelease:
		p.modes = append(p.modes, c.mode)
	case c.mode == native.RoleClaimModeHard:
		p.forced = append(p.forced, map[bool]string{true: "none", false: strconv.FormatUint(c.seen, 10)}[c.seen == 0])
	}
	name := fmt.Sprintf("%s %d", c.verb, number)
	p.says("%s goes (%s, sees %d, epoch %d): %s", name, c.mode, c.seen, c.epoch, strings.Join(what, " "))
	at := func(text string) time.Duration {
		if later, isLater := strings.CutPrefix(text, "+"); isLater {
			return time.Duration(scriptSeconds(later) * float64(time.Second))
		}
		return scriptTime(scriptSeconds(text)).Sub(p.now)
	}
	arrives, answers := scriptLag, 2*scriptLag
	var answer leaseAnswer
	isUnseen := p.isUnseen
	isServed, isStored, isNameless := false, false, false
	for i := 0; i < len(what); i++ {
		switch what[i] {
		case "quick":
		case "nameless":
			isNameless = true
		case "stored":
			isStored = true
		case "lost":
			return
		case "unheard":
			answers = -1
		case "arrives":
			i++
			arrives = at(what[i])
			answers = arrives + scriptLag
		case "answers":
			i++
			answers = at(what[i])
		case "waits":
			i++
			isServed, answer = true, leaseAnswer{result: "unavailable", wait: time.Duration(scriptSeconds(what[i]) * float64(time.Second))}
		default:
			panic("no such word: " + what[i])
		}
	}
	link, said := p.connections, len(p.saidAt)
	p.after(arrives, func() {
		if isStored {
			stored := p.serves(c, isUnseen)
			p.wins(stored, said)
			p.says("  %s is stored: %+v", name, stored)
		}
		if !isServed {
			isServed, answer = true, p.serves(c, isUnseen)
			if isNameless {
				answer.holder = leaseHolder{}
			}
			p.says("  %s is served: %+v", name, answer)
			p.wins(answer, said)
			p.givesBack(c, answer)
		}
	})
	if answers >= 0 {
		p.after(max(answers, arrives), func() {
			if link == p.connections {
				p.says("%s is answered: %+v", name, answer)
				if answer.result == native.RoleClaimResultHeld {
					p.granted = max(p.granted, said)
				}
				p.hearsBack(call, answer)
				p.mayLook = p.mayLook || call.verb != native.RoleCallVerbRead && (answer.isBarred() || answer.result == native.RoleEndResultSuperseded)
				if answer.result == native.RoleClaimResultHeld || answer.holder == p.lease.me && !answer.handedBack {
					p.given = max(p.given, answer.epoch)
				}
				p.takes(name, p.lease.answered(number, answer, p.now))
			}
		})
	}
}

func (p *leasePlay) beats(every time.Duration, connection int) {
	p.after(every, func() {
		if connection == p.connections {
			p.says("a heartbeat")
			p.takes("a heartbeat", p.lease.beats(p.now))
			p.beats(every, connection)
		}
	})
}

func (p *leasePlay) connects(every time.Duration) {
	p.connections++
	p.isOnline = true
	p.takes("a connection", p.lease.connects(p.now))
	p.beats(every, p.connections)
}

func (p *leasePlay) does(what string, every time.Duration) {
	p.says("%s", what)
	others := map[string]leaseHolder{"B": {session: "B", process: "b"}, "C": {session: "C", process: "c"}, "D": {session: "D", process: "d"}, "twin": {session: "me", process: "before"}}
	name, does, _ := strings.Cut(what, " ")
	switch {
	case what == "host claim", what == "host force":
		p.isWanted, p.saidAt = true, append(p.saidAt, p.now)
		p.takes(what, p.lease.claim(what == "host force", p.now))
	case what == "host release", what == "host back":
		p.isWanted, p.isForgotten, p.saidAt = false, true, append(p.saidAt, p.now)
		p.mail.by, p.mail.of = p.now.Add(10*time.Second), p.lease.epoch()
		p.takes(what, p.lease.letsGo(what == "host back", p.now))
	case name == "receipt", name == "page":
		words := strings.Fields(does)
		if words[0] == "not_allowed" {
			p.mayLook = true
			p.takes(what, p.lease.isNotAllowed(p.lease.changes, p.now))
			return
		}
		p.mayLook = p.mayLook || words[1] == native.RoleEndResultSuperseded
		p.takes(what, p.lease.mailEnds(leaseMailEnd{epoch: uint64(scriptSeconds(words[0])), rights: p.lease.changes, result: words[1], isPage: name == "page"}, p.now))
	case what == "rights", what == "rights unseen", what == "rights seen":
		p.isUnseen = what == "rights unseen"
		p.connections++
		p.isOnline = false
		p.takes(what, p.lease.changesRights(p.now))
		p.after(time.Millisecond, func() { p.connects(every) })
	case what == "cut":
		p.connections++
		p.isOnline = false
		p.takes(what, p.lease.disconnects(p.now))
	case what == "back":
		p.connects(every)
	case what == "owes", what == "paid":
		p.mail.owed = what == "owes"
		p.goes(what)
	case what == "opens", what == "closes":
		p.mail.open = what == "opens"
		p.goes(what)
	case what == "hides":
		p.isHidden = true
	case what == "loses":
		p.isLosing = true
	case does == "takes":
		p.grants(others[name])
	case name == "other":
		if l := p.held; l != nil && !l.free && !p.isMine() {
			l.free, l.isAway = l.free || does == "lets go", l.isAway || does == "is gone"
			if does == "hands back" {
				l.handedBack, l.backAt = true, p.now
			}
		}
	case what == "free":
		p.held.free = true
	case what == "gone":
		p.held = nil
	case what == "save":
		p.saved = *p.held
	case what == "save older":
		p.older = *p.held
	case what == "goes older":
		l := p.older
		p.held = &l
	case what == "restored":
		l := p.saved
		p.held = &l
	case what == "push":
		if epoch := p.lease.epoch(); epoch != 0 {
			p.reads(epoch)
		}
	case what == "break":
		p.connections++
		p.isOnline = false
		p.takes(what, p.lease.disconnects(p.now))
		p.after(time.Millisecond, func() { p.connects(every) })
	case what == "remember":
		p.old = p.serves(leaseCall{verb: native.RoleCallVerbRead}, false)
	case what == "old looks":
		p.isOld = true
	case what == "own name":
		p.isMe = true
	case what == "handed back":
		p.held.handedBack, p.held.backAt = true, p.now
	case what == "holder gone":
		p.held.isAway = true
	case what == "holder is back":
		p.held.isAway, p.held.handedBack = false, false
	case what == "right again":
		p.isOld, p.isMe = false, false
	case what == "end":
		p.isEnding, p.endedAt, p.endsBy = true, p.now, p.now.Add(48*time.Second)
		p.takes(what, p.lease.finishes(time.Minute, p.now))
	default:
		panic("no such step: " + what)
	}
}

func (p *leasePlay) runs(until time.Time) {
	for {
		next := -1
		for i, e := range p.events {
			if !e.at.After(until) && (next < 0 || e.at.Before(p.events[next].at)) {
				next = i
			}
		}
		if next < 0 {
			p.now = until
			return
		}
		e := p.events[next]
		p.events = slices.Delete(p.events, next, next+1)
		p.now = e.at
		e.do()
	}
}

func (p *leasePlay) wins(a leaseAnswer, said int) {
	if a.result == native.RoleClaimResultHeld {
		p.won[a.epoch] = said
	}
}

func (p *leasePlay) hasHeardLost() bool {
	return len(p.heard) != 0 && strings.HasPrefix(p.heard[len(p.heard)-1], "lost")
}

func (p *leasePlay) givesBack(c leaseCall, a leaseAnswer) {
	isDone := c.verb == native.RoleCallVerbRelease && a.result == native.RoleEndResultDone
	if isDone && p.isWanted && !p.isEnding && !p.isUnseen && p.hasHeardLost() && p.won[c.epoch] == len(p.saidAt) && p.granted < len(p.saidAt) {
		p.harms = append(p.harms, "the library gives back a role that a claim for the host's last word has won, and the host has heard that it is lost")
	}
}

func newLeasePlay(t testing.TB, part uint32) *leasePlay {
	p := &leasePlay{t: t, lease: leaseChecked{lease: newLease("me", "now", "", DefaultTimes())}, part: part, now: leaseStart, count: map[string]int{}, sentAt: map[string][]time.Time{}, until: map[string]time.Time{}, won: map[uint64]int{}}
	p.lease.tellsOnce(t, func() string { return fmt.Sprintf("at %.2f\n%s", p.clock(), strings.Join(p.trace, "\n")) })
	p.lease.tellsLost = true
	return p
}

func playLeaseScript(t testing.TB, s leaseScript, part uint32) *leasePlay {
	p := newLeasePlay(t, part)
	p.plays(s)
	return p
}

func (p *leasePlay) plays(s leaseScript) {
	for line := range strings.SplitSeq(s.calls, ",") {
		words := strings.Fields(line)
		if len(words) == 0 {
			continue
		}
		verb, when, _ := strings.Cut(words[0], "@")
		from, to, isWindow := strings.Cut(when, "-")
		rule := scriptRule{verb: verb, from: scriptSeconds(from), what: words[1:]}
		if isWindow {
			rule.to = scriptSeconds(to)
		}
		p.rules = append(p.rules, rule)
	}
	every := 90 * time.Second
	if s.beats > 0 {
		every = time.Duration(s.beats * float64(time.Second))
	}
	if s.starts == "twin" {
		p.grants(leaseHolder{session: "me", process: "before"})
	}
	if s.starts != "none" {
		p.does("host claim", every)
	}
	p.connects(every)
	for step := range strings.SplitSeq(s.steps, ",") {
		at, what, _ := strings.Cut(strings.TrimSpace(step), " ")
		p.at(scriptTime(scriptSeconds(at)), func() { p.does(what, every) })
	}
	p.runs(scriptTime(s.until))
}

func (p *leasePlay) judges(s leaseScript) (wrong []string) {
	fails := func(format string, args ...any) { wrong = append(wrong, fmt.Sprintf(format, args...)) }
	var want []string
	for i, w := range strings.Split(s.heard, ",") {
		if s.heard == "" {
			break
		}
		word, by, _ := strings.Cut(strings.TrimSpace(w), "@")
		want = append(want, word)
		if i < len(p.heardAt) && i < len(p.heard) && p.heard[i] == word && p.heardAt[i] > scriptSeconds(by) {
			fails("the host hears %q at %.2f, not by %s", word, p.heardAt[i], by)
		}
	}
	if !slices.Equal(p.heard, want) {
		fails("the host hears %q, not %q", p.heard, want)
	}
	holder := p.holder().session
	if p.holder().process == "before" {
		holder = "twin"
	}
	if holder != s.holder {
		fails("%q has the role in the end, not %q", holder, s.holder)
	}
	if forced := strings.Join(p.forced, " "); forced != s.forced {
		fails("claims by force name %q, not %q", forced, s.forced)
	}
	for verb, sent := range p.sentAt {
		for _, first := range sent {
			in := func(all []time.Time) (n int) {
				for _, at := range all {
					if !at.Before(first) && at.Sub(first) < time.Minute && (p.endedAt.IsZero() || at.Before(p.endedAt)) {
						n++
					}
				}
				return n
			}
			if n, words := in(sent), in(p.saidAt); n > scriptMostInAMinute+words {
				fails("%d calls of %s go in the minute from %.1f, with %d words of the host", n, verb, first.Sub(leaseStart).Seconds(), words)
				break
			}
		}
	}
	for limit := range strings.SplitSeq(s.most, ",") {
		words := strings.Fields(limit)
		if len(words) == 0 {
			continue
		}
		switch rest := words[1:]; words[0] {
		case "exactly":
			if p.count[rest[0]] != int(scriptSeconds(rest[1])) {
				fails("%d calls of %s go, not %s", p.count[rest[0]], rest[0], rest[1])
			}
		case "modes":
			if !slices.Equal(p.modes, rest) {
				fails("the releases say %q, not %q", p.modes, rest)
			}
		case "times":
			var at []string
			isRight := len(p.sentAt[rest[0]]) == len(rest)-1
			for i, sent := range p.sentAt[rest[0]] {
				went := sent.Sub(leaseStart).Seconds()
				at = append(at, fmt.Sprintf("%.1f", went))
				isRight = isRight && went > scriptSeconds(rest[i+1])-0.3 && went < scriptSeconds(rest[i+1])+0.3
			}
			if p.part == 0 && !isRight {
				fails("the calls of %s go at %q, not at %q", rest[0], at, rest[1:])
			}
		default:
			if p.count[words[0]] > int(scriptSeconds(rest[0])) {
				fails("%d calls of %s go, more than %s", p.count[words[0]], words[0], rest[0])
			}
		}
	}
	return wrong
}

var leaseScripts = []leaseScript{
	{"A1 the named wait of the last try is lost", "none", 0, "claim@0 answers 8, claim@4 waits 60 answers 9", "0 host claim, 15 host claim", 200, "held@8.1, held@77", "me", "", "times claim 0 5 69"},
	{"A2 a late look names the next holder", "held", 90, "read@78 arrives 92", "78 B takes, 78 push, 84 free, 84 host claim, 91 C takes", 200, "held@1, lost@83.2, held@85, lost C@92.2", "C", "", ""},
	{"B1 a late look after a refusal", "held", 90, "read@10 arrives 24", "10 B takes, 10 push, 16 host claim, 18 free, 18 host claim, 20 C takes", 120, "held@1, lost@15.2, lost B@16.2, held@18.2, lost C@24.2", "C", "", ""},
	{"B2 the last claim's refusal", "held", 90, "claim@10 answers 18, claim@14 arrives 19", "10 host claim, 13 C takes", 200, "held@1, held@18.1, lost C@19.2", "C", "", ""},
	{"B3 a named wait after a late held", "none", 0, "claim@0 answers 8, claim@4 waits 1800 answers 9", "0 host claim, 15 host release, 18 host claim", 400, "held@8.1", "", "", "claim 2, release 1"},
	{"B4 an old claim won the epoch that a look names", "none", 90, "claim@0 unheard, read@1-1799 lost, claim@1799 arrives +8", "0 host claim, 3 host release, 1799.5 host claim, 1801 host release, 1801.6 end", 1870, "", "", "", ""},
	{"B5 the refusal comes before the late held", "none", 90, "claim@0 answers 12", "0 host claim, 3 B takes", 120, "lost B@6.4", "B", "", ""},
	{"C1 a look for an epoch that is over", "held", 90, "claim@10 arrives 16, read@14 answers 18", "10 host claim, 14 host force, 15.5 B takes", 200, "held@1, lost B@16.2, held@18.5", "me", "2", ""},
	{"C2 a look after the claim behind no lease is overtaken", "held", 90, "read@10 arrives 22, read@10 quick, read@10 answers +5, claim@11 lost", "10 B takes, 10 push, 11 gone, 11 host force, 21.5 C takes, 200 free, 201 break", 400, "held@1, lost@15.2, held@21, lost C@28", "", "", ""},
	{"C3 an old look leaves out the epoch", "held", 90, "claim@10 arrives +6, read@11 answers +3", "10 host claim, 11 host force, 15.5 gone, 17 C takes", 200, "held@1, lost C@18.5, held@18.6", "me", "3", ""},
	{"C4 a claim by itself on a new connection", "held", 90, "claim@82 lost, claim@86 arrives 93", "82 host claim, 91 B takes, 200 free, 300 break", 330, "held@1, held@90.2, lost B@93.2", "", "", "claim 3"},
	{"D1 by force after an overtaken held", "held", 90, "read@10 arrives 17.5, claim@15 answers +4", "10 B takes, 10 push, 11 gone, 15.5 host force, 17 C takes", 200, "held@1, lost@15.2, lost C@20", "C", "", ""},
	{"D2 by force after a named wait", "none", 90, "claim@0 waits 120", "0 host claim, 1 host force, 5 B takes, 100 C takes", 330, "lost B@90.2, lost C@180.2", "C", "", "claim 1"},
	{"D3 a look without an answer after a refusal", "held", 90, "claim@82 lost, claim@86 arrives +4, read@91-99 lost", "82 host claim, 90.5 B takes, 94 free", 330, "held@1, held@90.2, lost B@92.5", "", "", "claim 3"},
	{"D4 old answers to each look", "held", 90, "", "5 remember, 10 B takes, 10 push, 20 old looks, 130 right again", 330, "held@1, lost B@10.3", "B", "", "read 5, release 1"},
	{"D5 refused in the own name", "held", 90, "", "10 gone, 10 own name, 10 push, 11 host claim, 21 right again", 330, "held@1, held@28.4", "me", "", "claim 7"},
	{"D6 a pending role that nobody claims", "twin", 14, "claim@4 lost, claim@9 arrives 16", "18 free", 500, "pending@1, held@94", "me", "", "claim 9"},
	{"D7 a hold after an overtaken refusal", "held", 90, "claim@82 lost, claim@86 arrives 91", "82 gone, 82 push, 90.5 B takes", 200, "held@1, lost B@91.2", "B", "", ""},
	{"D8 softly after an overtaken held", "held", 90, "claim@10 arrives 17, claim@14 answers +6", "10 host claim, 16.4 B takes, 18.5 free", 200, "held@1, lost B@17.3", "", "", "claim 3"},
	{"D9 by force after an overtaken renewal", "held", 90, "claim@10 arrives 17, claim@14 answers +6", "10 host force, 16.4 B takes", 200, "held@1, held@10.2, lost B@90.2", "B", "", ""},
	{"E1 one old look before a claim by force", "held", 90, "claim@10 answers 10.3", "5 gone, 5.5 remember, 10 push, 10.12 host force, 10.15 old looks, 11 right again", 200, "held@1, held@16.5", "me", "", ""},
	{"E2 one old look at a heartbeat", "none", 90, "", "0 remember, 1 host claim, 85 old looks, 95 right again", 400, "held@1.2", "me", "", "release 1"},
	{"E3 a claim that waits goes after a loss", "held", 0, "claim@0 arrives 1 answers 14.6, claim@4 answers 14.9, claim@9 waits 120 answers 15.1", "1.2 host claim, 7.9 B takes", 330, "held@14.7, lost B@15", "B", "", "claim 3"},
	{"V1 a claim by force waits, and a read names a holder", "none", 90, "claim@0 waits 120", "0 host force, 5 B takes, 100 C takes", 330, "lost B@90.2, lost C@180.2", "C", "", "claim 1"},
	{"V2 refused in the own name, the host silent", "held", 90, "", "10 gone, 10 own name, 10 push, 200 right again", 400, "held@1", "me", "", "claim 10"},
	{"V3 a held behind a new holder", "none", 90, "claim@88 answers 92", "88 host claim, 89 B takes", 330, "held@92.1, lost B@92.4", "B", "", "claim 1"},
	{"V4 a held behind a holder that has gone", "none", 90, "claim@88 answers 92", "88 host claim, 89 B takes, 89.5 free", 330, "held@92.1, lost@92.4", "", "", "claim 1"},
	{"V5 the library's own claim after a claim by force", "held", 90, "claim@10 lost", "10 host force, 12 B takes, 12 push", 200, "held@1, held@10.2, lost B@12.3", "B", "", "claim 2"},
	{"X1 a refusal that names a newer holder", "held", 90, "claim@82 lost, claim@86 arrives 92", "10 B takes, 10 push, 82 host claim, 91 C takes", 170, "held@1, lost B@10.3, lost C@92.2", "C", "", ""},
	{"V6 the library's claim is refused after no lease", "held", 90, "claim@88 arrives 92", "88 gone, 88 push, 91 B takes", 170, "held@1, lost B@92.2", "B", "", ""},
	{"V7 the leases come back from a restore", "held", 90, "claim@90 arrives 91", "5 save, 89 gone, 90.5 restored", 400, "held@1", "me", "", "release 1"},
	{"V8 a read from before the word names the holder", "held", 90, "read@90 arrives 97, read@90 quick, claim@90 waits 120", "80 host release, 90.5 host force, 95 B takes", 400, "held@1, held@247", "me", "2 2", ""},
	{"V9 the epoch that a claim by force names", "none", 90, "claim@10 waits 120", "5 B takes, 10 host force, 20 C takes", 330, "lost C@90.2", "C", "1", "claim 1"},
	{"V10 a claim by force waits, and no read has named the holder", "none", 90, "claim@0 waits 120", "0 host claim, 1 host force, 100 B takes", 330, "lost B@152", "B", "", "claim 2"},
	{"V11 a read names the older holder once more", "held", 90, "claim@88 arrives 92", "10 B takes, 10 push, 88 host claim, 91 C takes", 170, "held@1, lost B@10.3, lost C@92.2", "C", "", ""},
	{"V12 a held behind another process", "none", 90, "claim@88 answers 92", "88 host claim, 89 twin takes, 200 free", 400, "held@92.1, pending@92.4, held@280", "me", "", "claim 10"},
	{"V13 a held after superseded, and no read is answered", "held", 90, "claim@10 answers 14, read@11-60 lost", "10 host claim, 11 B takes, 11 push", 80, "held@1, lost@16.2", "B", "", "claim 2"},
	{"V14 a restore brings an old lease back", "held", 90, "", "5 save, 10 B takes, 10 push, 84 restored", 200, "held@1, lost B@10.3", "", "", "claim 1, release 1"},
	{"V15 a restore, and then a claim by force", "held", 90, "", "5 save, 10 B takes, 10 push, 84 restored, 85 host force", 200, "held@1, lost B@10.3, held@91", "me", "1", "release 1"},
	{"V16 old answers after a claim by force", "held", 90, "", "5 remember, 10 B takes, 10 push, 20 old looks, 30 host force, 130 right again", 330, "held@1, lost B@10.3, held@162", "me", "2", "read 12"},
	{"V17 a refusal behind a holder that has gone", "none", 90, "claim@88 answers 92", "5 B takes, 88 host claim, 89 free", 330, "lost B@92.1", "", "", "claim 1"},
	{"V18 a refusal without a name", "held", 90, "claim@10 arrives 17 nameless, claim@14 answers 17.5, read@17 lost, read@17 lost", "10 host claim, 16.4 B takes", 85, "held@1, lost@22.2", "B", "", "claim 3, read 3"},
	{"K1 a release is carried out before a newer holder comes", "held", 90, "release@10 answers 13, read@10 quick", "10 host release, 11 B takes", 200, "held@1", "B", "", "exactly release 1, claim 1"},
	{"K2 a slow read shows the epoch as released", "held", 90, "read@90 answers 93", "85 save, 90.02 free, 90.06 restored", 300, "held@1", "me", "", "exactly release 1, times claim 0 93 98.3"},
	{"P1 lost in place of pending", "held", 90, "claim@10-60 lost", "10 twin takes, 10.5 host force", 80, "held@1, pending@10.7, held@78", "me", "2 2 2 2 2", ""},
	{"P2 a refusal overtaken by another process", "held", 90, "claim@10 answers 14", "10 B takes, 10 host claim, 12 twin takes, 12 push", 200, "held@1, pending@12.3", "twin", "", "times claim 0 10 19 29.1 49.2 89.3 149.4"},
	{"K3 no lease, asked before a renewal", "held", 90, "read@90 arrives 91 answers 93, claim@90 answers 92", "90.02 host claim, 90.1 gone", 300, "held@1, held@98.9", "me", "", "times claim 0 93 98"},
	{"F1 a release waits, and the program ends", "held", 0, "release@1 waits 12", "1 host release, 1.2 end", 120, "held@1", "", "", "release 2"},
	{"T1 five seconds of margin before the end", "none", 0, "claim@0 arrives 12, claim@5 arrives +9.4, read@5 quick", "0 host claim, 6 host release, 12.5 end", 80, "", "", "", ""},
	{"T2 the refusal of an earlier try", "none", 90, "claim@10 answers 16, claim@14 answers 18", "5 B takes, 10 host claim, 13 free", 200, "held@18.1", "me", "", ""},
	{"T3 an older holder last", "held", 90, "read@10 answers 17, claim@15 answers 16", "10 B takes, 10 push, 14 C takes, 15 host claim", 85, "held@1, lost@15.2, lost C@16.1", "C", "", ""},
	{"T4 the held first, and then the refusal", "held", 90, "claim@10 arrives 17, claim@14 answers 17.5", "10 host claim, 16.4 B takes", 85, "held@1, lost B@17.3", "B", "", ""},
}

func playLeaseScripts(t *testing.T, scripts []leaseScript) {
	for _, s := range scripts {
		if only := os.Getenv("ORDER"); only != "" && !strings.HasPrefix(s.name, only+" ") {
			continue
		}
		t.Run(s.name, func(t *testing.T) {
			for _, part := range []uint32{0, 500_000} {
				p := playLeaseScript(t, s, part)
				if wrong := p.judges(s); len(wrong) != 0 {
					t.Errorf("with a random part of %d: %s", part, strings.Join(wrong, "; "))
				}
				if os.Getenv("ORDER") != "" {
					for _, line := range p.trace {
						t.Log(line)
					}
				}
			}
		})
	}
}

func TestLeaseKnownOrders(t *testing.T) { playLeaseScripts(t, leaseScripts) }
