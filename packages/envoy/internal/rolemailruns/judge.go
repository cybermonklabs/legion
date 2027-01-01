package rolemailruns

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	whatToHear      = "only what it has to hear"
	firstWait       = 5 * time.Second
	hostRefuses     = "host_refused"
	mostOpen        = 16
	pause           = 400 * time.Millisecond
	lostWithin      = 5500 * time.Millisecond
	beatWithin      = 40 * time.Second
	beatEvery       = 91 * time.Second
	longestWait     = 375 * time.Second
	saidWithin      = 5 * time.Minute
	stillWithin     = 3 * time.Minute
	longestBeatWait = 30 * time.Second
	canWinFor       = 5 * time.Second
	mayWaitFor      = 10 * time.Second
	endWithin       = 10 * time.Second
	readWithin      = 10 * time.Second
	soonWithin      = time.Second
	unansweredFor   = 2 * time.Minute
	idleEvery       = 90 * time.Second
	slowLookEvery   = 5 * time.Minute
	slowLookWithin  = 7 * time.Minute
	quickLooksFor   = 15 * time.Minute
	dropsApart      = time.Minute
	mostCalls       = 2000
)

func asksWho(verb string) bool {
	return verb == native.RoleCallVerbClaim || verb == native.RoleCallVerbRead || verb == native.RoleCallVerbRelease
}

func (w *world) judgeCall(c call, rights string) {
	now, r, l, verb := time.Now(), w.of[c.l], c.l, c.verb
	_, repeats := r.unanswered[c.key()]
	if c.epoch > r.heard && c.epoch == r.mayHear {
		w.hears(l, c.epoch)
	}
	w.judgeStates(c, rights)
	if m := w.copyIn(c); m != nil {
		if w.isLeft(l, m.name) && (now.After(r.otherAt) || w.wasReady(c, w.decidedAt[m.name])) {
			w.fail("epoch", "a %s of %s goes out for %s %v after an answer has named another holder", verb, l, m.name, now.Sub(r.otherAt))
		}
		w.ends[m.name] = c.epoch
	}
	if c.epoch != 0 && w.dead[fmt.Sprint(l, c.epoch)] {
		w.fail("epoch", "a %s of %s goes out for an epoch that was answered superseded", verb, l)
	}
	if w.ended {
		w.fail("the end", "a %s of %s goes out after the last heartbeat", verb, l)
	}
	causes := r.causes
	switch verb {
	case native.RoleCallVerbClaim:
		causes = r.asks
		w.judgeClaim(c, repeats)
	case native.RoleCallVerbRelease:
		w.judgeRelease(c, repeats)
	case native.RoleCallVerbCatchup:
		w.judgeCatchup(c)
		w.judgeIdleRead(l, repeats)
	case native.RoleCallVerbRead:
		w.judgeSlowLooks(l, repeats)
	}
	if asksWho(verb) {
		beside, o := w.goesBeside(l, verb), r.holdOpen
		over := o != nil && w.placeIsOver(l, verb)
		read, release := key(native.RoleCallVerbRead, l, ""), key(native.RoleCallVerbRelease, l, "")
		if verb == native.RoleCallVerbRead && (beside || over) && o.body == native.RoleCallVerbRelease && !r.besideFrom.Equal(r.began[release]) {
			delete(r.began, read)
			r.besideFrom = r.began[release]
		}
		if o != nil && now.Sub(o.at) < firstWait && !beside && !over {
			w.fail("one at a time", "a %s of %s goes out while a %s has no answer", verb, l, o.body)
		}
		if w.up && (!beside || !w.stopping || o.body == native.RoleCallVerbRead) {
			r.holdOpen = &sent{body: verb, at: now, rights: w.conn0()}
		}
	}
	if until := w.notUntil[c.key()]; now.Before(until) {
		w.fail("no spin", "a %s of %s goes again %.0f s before the wait that the service named", verb, l, until.Sub(now).Seconds())
	}
	w.spin(verb+c.body, verb+" of "+l, causes)
	if r.twiceAt.Equal(now) {
		w.sentAt[verb+c.body] = going{at: now, used: causes - 1}
	}
}

// isLeft says that an answer has named another holder since the host was done with the message: it is left to that one (rule 8).
func (w *world) isLeft(l, name string) bool {
	at := w.decidedAt[name]
	return !at.IsZero() && w.of[l].otherAt.After(at)
}

// wasReady says that the first receipt for what the host was done with at that time could have gone before this moment. In the very moment
// of another answer a library can still send a repeat, or what it has just heard from the host.
func (w *world) wasReady(c call, decidedAt time.Time) bool {
	_, isAgain := w.lastSent[c.key()]
	return !isAgain && time.Since(decidedAt) > w.data.World.TakenInAfter[c.l].d()+time.Millisecond
}

func (w *world) goesBeside(l, verb string) bool {
	r := w.of[l]
	o := r.holdOpen
	switch {
	case o == nil || verb == native.RoleCallVerbClaim:
		return false
	case w.stopping:
		return true
	case verb != native.RoleCallVerbRead:
		return false
	case o.body != native.RoleCallVerbRead && !r.notAllowedAt.IsZero() && (time.Since(r.notAllowedAt) < firstWait || !r.readAt.After(r.notAllowedAt)):
		return true
	}
	return time.Since(r.mayReadAt) < firstWait && o.at.Before(r.mayReadAt)
}

func (w *world) placeIsOver(l, verb string) bool {
	const read = native.RoleCallVerbRead
	r := w.of[l]
	body := r.holdOpen.body
	since, open := r.began[key(body, l, "")]
	leaves := verb == read && body != read || verb == native.RoleCallVerbRelease && body != verb ||
		verb == native.RoleCallVerbClaim && (body == read || body == verb && (r.askAt.After(r.holdOpen.at) || r.claimDueAt.After(r.holdOpen.at)))
	return leaves && open && time.Since(since) >= firstWait
}

func (w *world) copyIn(c call) *stored {
	for _, m := range w.of[c.l].mail {
		if m.copy.Copy == c.copyOf {
			return m
		}
	}
	return nil
}

func (w *world) judgeStates(c call, rights string) {
	const what = "what a call states"
	env, m := w.out.env, w.copyIn(c)
	if rights != w.rights {
		w.fail(what, "a %s of %s states the rights %q, and the present ones are %q", c.verb, c.l, rights, w.rights)
	}
	if c.verb == native.RoleCallVerbClaim && (c.process != env.Process || c.previous != "" && c.previous != env.Previous) {
		w.fail(what, "a claim of %s names the process %q and the session before it %q, and they are %q and %q", c.l, c.process, c.previous, env.Process, env.Previous)
	}
	if c.copyOf != "" && (m == nil || m.copy.Seq != c.seq) {
		w.fail(what, "a %s of %s names copy %s with the seq %d, and no page has given that", c.verb, c.l, c.copyOf, c.seq)
	}
	if c.verb == native.RoleCallVerbRefuse && m != nil && w.record[m.name] == Never && c.reason != w.data.World.Refusal && c.reason != hostRefuses {
		w.fail(what, "the refusal of %s gives the reason %q, and the host gave %q", m.name, c.reason, w.data.World.Refusal)
	}
}

func (w *world) judgeClaim(c call, repeats bool) {
	r := w.of[c.l]
	if !w.beaten {
		w.fail("heartbeat first", "a claim of %s goes out before the first heartbeat of its connection", c.l)
	}
	if w.stopping && time.Now().After(w.stoppedAt) {
		w.fail("the end", "a claim of %s goes out %v after the program was told to end", c.l, time.Since(w.stoppedAt))
	}
	if r.lost && !repeats {
		w.fail("epoch", "a claim of %s goes out, the host was told that the role is lost, and has not asked for it again", c.l)
	}
	if !r.wanted && !repeats && !r.twiceAt.Equal(time.Now()) {
		w.fail("the end", "a claim of %s goes out, and the host does not want the role", c.l)
	}
	switch isHard := c.mode == native.RoleClaimModeHard; {
	case !isHard && r.askMode == native.RoleClaimModeHard && r.foundNone:
		// After no_lease the claim for a word by force goes softly first, and its answer decides (K4).
		r.askMode, r.mayForce = native.RoleClaimModeSoft, true
	case isHard && r.askMode == native.RoleClaimModeSoft && r.mayForce:
		r.askMode, r.mayForce = native.RoleClaimModeHard, false
	}
	if c.mode == native.RoleClaimModeHard && r.askMode != native.RoleClaimModeHard && !(repeats && r.claimMode == native.RoleClaimModeHard && !w.lastSent[c.key()].Before(r.wordAt)) {
		w.fail("epoch", "a claim of %s goes out by force, and the host has not asked for that", c.l)
	}
	if c.mode == native.RoleClaimModeHard && c.ifEpoch == nil {
		if time.Since(r.namelessAt) > firstWait {
			w.fail("epoch", "a claim of %s goes out by force without an epoch, and none has just been refused without a name", c.l)
		}
		r.namelessAt = time.Time{}
	}
	if r.toldToClaim && !repeats {
		if r.askSent {
			if since := time.Since(r.claimedAsTold); since < firstWait && r.claimedOn == w.reconnects {
				w.fail("no spin", "a claim of %s follows a claim_again or no_lease %v after the last such claim", c.l, since)
			}
			r.claimedAsTold, r.claimedOn = time.Now(), w.reconnects
		}
		r.toldToClaim = false
	}
	if r.barred && !repeats {
		w.fail("only what it may get", "a claim of %s goes out after a not_allowed for the present rights", c.l)
	}
	if r.askMode != native.RoleClaimModeHard || c.mode == native.RoleClaimModeHard {
		r.askSent = true
	}
	r.claimMode, r.ifEpoch, r.movedAt = c.mode, c.ifEpoch, time.Now()
	r.claimsOut = append(r.claimsOut, c.at)
	r.unsettled, r.keptOpen, r.noneSince = append(r.unsettled, openClaim{at: c.at}), false, false
	r.causes++
}

func (w *world) judgeRelease(c call, repeats bool) {
	r, l := w.of[c.l], c.l
	present := c.epoch == r.heard && !r.barred
	again := r.goes == c.epoch && (repeats || r.gone != c.epoch)
	if since, left := time.Since(r.gaveUp), w.leftOpen(l); left != "" && since < w.bound && present && !again && !r.noLease {
		w.fail("the end", "role %s is released %v after the host gave it up, while %s is open", l, since, left)
	}
	if m := w.unsettled(l); m != "" && present && again && !r.noLease && !w.stopping {
		w.fail("the end", "the release of role %s goes again on a new connection, and the receipt or refusal of %s has had no answer there for less than %v", l, m, firstWait)
	}
	if m := w.unsent(l, c.epoch); m != "" && present {
		w.fail("the end", "role %s is released, and no receipt or refusal of %s went out for the epoch that goes", l, m)
	}
	want := native.RoleReleaseModeRelease
	switch {
	case r.twiceAt.Equal(time.Now()), r.barred && !r.wanted && r.handsBack, !again && (r.gone == c.epoch || r.wanted && !r.shut):
		want = c.mode
	case r.barred || r.shut && r.wanted:
	case again && r.modeAt.Before(r.goesAt):
		want = r.goesBy
	case r.handsBack:
		want = native.RoleReleaseModeHandBack
	}
	if c.mode != want && again {
		w.fail("the end", "the release of %s goes again as %s, and it should as %s", l, c.mode, want)
	} else if c.mode != want {
		w.fail("the end", "role %s goes by %s, and it should by %s", l, c.mode, want)
	}
	if w.stopping && r.wanted && !r.lost {
		w.fail("the end", "role %s is released at the program's end", l)
	}
	r.goes, r.goesBy, r.goesAt = c.epoch, c.mode, time.Now()
}

func (w *world) judgeIdleRead(l string, repeats bool) {
	r, now := w.of[l], time.Now()
	if repeats {
		return
	}
	causes := r.causes - r.beatCauses
	if causes != r.readCauses || now.Sub(w.stoodAt) < unansweredFor {
		r.readCauses = causes
		return
	}
	if since := now.Sub(r.idleAt); since < idleEvery {
		w.fail("no spin", "the mail of %s is read again %v after the last time while no heartbeat is answered, and nothing asked for either", l, since)
	}
	r.idleAt = now
}

func (w *world) wantsHold(l string) bool {
	return w.of[l].wanted && w.sees(w.rights, l, nil) && !w.of[l].lost
}

func (w *world) judgeSlowLooks(l string, repeats bool) {
	r := w.of[l]
	if _, releases := r.unanswered[key(native.RoleCallVerbRelease, l, "")]; repeats || releases || w.wantsHold(l) || time.Since(r.movedAt) < quickLooksFor {
		return
	}
	if since := time.Since(r.readAt); since < slowLookEvery-pause {
		w.fail("no spin", "a read asks who holds role %s %v after the last answer, and nothing has moved for %v", l, since, quickLooksFor)
	}
}

func (w *world) judgeSlowLook(l string, x *lease) {
	out := w.out
	w.later(slowLookWithin, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if out == w.out && w.up && !w.stopping && w.of[l].lease == x && w.mine(l) && !w.wantsHold(l) {
			w.fail("the end", "role %s stands for the session %v after an older lease of it has come back, and the host does not have it", l, slowLookWithin)
		}
	})
}

func (w *world) isNewGap(l string, at, after uint64) bool {
	return at != 0 && after > 0 && !slices.Contains(w.of[l].gapsShown, at)
}

func (r *role) staysInRow(after uint64, more, isNewest bool) {
	switch {
	case after > 0 && !more && isNewest:
		r.droppedAt, r.rowMayBeOver = time.Time{}, false
	case after > 0, !more:
		r.rowMayBeOver = true
	}
}

func (w *world) dropsPage(c call) {
	r, l, now := w.of[c.l], c.l, time.Now()
	w.say("     that page shows a new gap of %s: nothing of it goes to the host", l)
	isAgain := !r.droppedAt.IsZero()
	either := isAgain && (r.rowMayBeOver || now.Sub(r.droppedAt) >= dropsApart)
	r.droppedAt, r.dropOpen, r.rowMayBeOver = now, true, false
	r.reading = reading{losses: r.losses}
	for at, gap := range r.gapsKnown {
		gap.isPassed = true
		r.gapsKnown[at] = gap
	}
	switch {
	case either:
		return
	case isAgain:
		r.startFrom = now.Add(firstWait)
		return
	}
	out, begun, isOff := w.out, r.begun, false
	var look func()
	look = func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if waits := now.Before(w.mayWait[key(native.RoleCallVerbCatchup, l, "")]); out != w.out || r != w.of[l] || begun != r.begun || !r.dropOpen || !r.droppedAt.Equal(now) || !w.holds(l) || w.stopping || waits {
			return
		}
		if isOff || r.putOff != nil {
			isOff = r.putOff != nil
			w.later(soonWithin, look)
			return
		}
		w.fail("only a new read", "a page has shown a new gap of %s, and %v later the mail is not read from its start", l, soonWithin)
	}
	w.later(soonWithin, look)
}

func (w *world) judgeCatchup(c call) {
	r, now, mark := w.of[c.l], time.Now(), fmt.Sprint(c.epoch)
	if r.dropOpen && c.after > 0 {
		w.fail("only a new read", "the mail of %s is read on, and the last page has shown a new gap", c.l)
	} else if now.Before(r.startFrom) {
		w.fail("no spin", "the mail of %s is read from its start again %v before the pause after a second dropped page is over", c.l, r.startFrom.Sub(now))
	}
	r.dropOpen, r.startFrom = false, time.Time{}
	if c.after == 0 {
		w.readsAnew(c.l)
		r.readFor = w.reconnects
	}
	if o := r.mailOpen; o != nil && o.body == mark && now.Sub(o.at) < firstWait && !r.modeAt.After(o.at) {
		w.fail("one at a time", "a second read of %s's mail goes out while one has no answer", c.l)
	}
	if w.up {
		r.mailOpen = &sent{body: mark, at: now, rights: w.conn0()}
	}
	if !r.wanted && !r.twiceAt.Equal(now) {
		w.fail("the end", "a read of %s's mail goes out after the host has given the role up", c.l)
	}
	if r.barred {
		w.fail("only what it may get", "a read of %s's mail goes out after a not_allowed for the present rights", c.l)
	}
	out, begun := w.out, r.begun
	w.later(0, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if r, stands := w.of[c.l], out == w.out; !stands || begun != r.begun {
			return
		}
		for _, m := range w.of[c.l].mail {
			if w.of[c.l].unhanded[m.name] && m.at() <= placeAfter(r.reading.losses, c.after) && gives(m) && w.sees(w.rights, c.l, m) && !m.ended && w.record[m.name] == "" {
				w.fail("the limits", "the next page of %s's mail is read, and the host has not had %s of the page before", c.l, m.name)
				return
			}
		}
	})
}

func (w *world) owesPage(l string, after uint64, copies []native.RoleMailCopy) {
	if after == 0 {
		w.of[l].unhanded = map[string]bool{}
	}
	for _, m := range w.of[l].mail {
		brings := slices.ContainsFunc(copies, func(x native.RoleMailCopy) bool { return x.Copy == m.copy.Copy })
		if brings && !w.isOpen(l, m.name) && !w.untaken[m.name] {
			w.of[l].unhanded[m.name] = true
		}
	}
}

func (w *world) judgeStop() {
	out, conn, stands := w.out, w.conn, w.up
	w.later(w.bound+soonWithin, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if out == w.out && !w.ended && stands && conn == w.conn && w.up {
			w.fail("the end", "no end has gone out %v after the program was told to end", w.bound+soonWithin)
		}
	})
}

func (w *world) judgeForce(c call, x *lease, sentAt time.Time) {
	if c.mode == native.RoleClaimModeHard && x != nil && !x.released && x.session == otherSession && c.ifEpoch == nil && w.live(x) && x.at.After(sentAt) {
		w.fail("epoch", "a repeated claim by force takes role %s from a holder that came after the host's word", c.l)
	}
}

func (w *world) judgeResent(l string) {
	r, out, reconnects, upAt := w.of[l], w.out, w.reconnects, w.upAt
	open := slices.Sorted(maps.Keys(r.unanswered))
	var look func()
	look = func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if out != w.out || reconnects != w.reconnects || !w.up || w.ended {
			return
		}
		who, asked := "", false
		for _, verb := range []string{native.RoleCallVerbClaim, native.RoleCallVerbRead, native.RoleCallVerbRelease} {
			asked = asked || !w.lastSent[key(verb, l, "")].Before(upAt) || time.Now().Before(w.mayWait[key(verb, l, "")])
		}
		for _, k := range open {
			if _, still := r.unanswered[k]; !still || !w.lastSent[k].Before(upAt) || time.Now().Before(w.mayWait[k]) {
				continue
			}
			verb, _, _ := strings.Cut(k, " ")
			switch {
			case w.stopping && (verb == native.RoleCallVerbClaim || verb == native.RoleCallVerbRead):
			case verb == native.RoleCallVerbClaim && (!r.wanted || r.barred || r.mayBar || r.lost || r.askUnclear):
			case verb == native.RoleCallVerbRead && (w.rightsAt.Equal(upAt) || r.told != ToldHeld && r.askMode == ""):
			case asksWho(verb):
				who = verb
			case verb == native.RoleCallVerbCatchup || !w.holds(l):
			case slices.ContainsFunc(r.mail, func(m *stored) bool { return key(verb, l, m.copy.Copy) == k && w.owes(m.name) }):
				w.fail("again at once", "a %s of %s had no answer when the connection broke, and has not gone again %v after it stands", verb, l, soonWithin)
			}
		}
		if who == native.RoleCallVerbRelease && !asked && w.endsFirst(l) {
			w.later(soonWithin, look)
			return
		}
		if who != "" && !asked {
			w.fail("again at once", "nothing asks for role %s %v after the connection stands, and a %s had no answer when it broke", l, soonWithin, who)
		}
	}
	w.later(soonWithin, look)
}

func (w *world) asksStill(l string) bool {
	return slices.ContainsFunc([]string{native.RoleCallVerbClaim, native.RoleCallVerbRead}, func(verb string) bool {
		return w.hasNoAnswer(l, verb, longestWait) || time.Now().Before(w.mayWait[key(verb, l, "")])
	})
}

func (w *world) hasNoAnswer(l, verb string, atMost time.Duration) bool {
	k := key(verb, l, "")
	_, open := w.of[l].unanswered[k]
	return open && time.Since(w.lastSent[k]) < atMost
}

func (w *world) releaseWaits(l string) bool {
	claim := native.RoleCallVerbClaim
	since, open := w.of[l].began[key(native.RoleCallVerbRead, l, "")]
	return w.hasNoAnswer(l, claim, longestWait) || time.Now().Before(w.mayWait[key(claim, l, "")]) || open && time.Since(since) < firstWait
}

func (w *world) endsFirst(l string) bool {
	r := w.of[l]
	return (w.upAt.After(r.modeAt) || w.upAt.After(r.goesAt) && !r.goesAt.IsZero()) && slices.ContainsFunc(r.mail, func(m *stored) bool {
		return slices.ContainsFunc([]string{native.RoleCallVerbReceipt, native.RoleCallVerbRefuse}, func(verb string) bool {
			at := w.lastSent[key(verb, l, m.copy.Copy)]
			return !at.Before(w.upAt) && time.Since(at) < firstWait+soonWithin
		})
	})
}

func (w *world) judgeGoes(l string) {
	r, out, modeAt, heard := w.of[l], w.out, w.of[l].modeAt, w.of[l].heard
	var look func()
	look = func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if out != w.out || modeAt != r.modeAt || heard != r.heard || r.wanted || w.stopping || !w.mine(l) || r.lease.epoch != heard || r.goes == heard {
			return
		}
		if !w.up || !w.beaten || w.releaseWaits(l) || w.endsFirst(l) || time.Now().Before(w.mayWait[key(native.RoleCallVerbRelease, l, "")]) || time.Since(w.upAt) < soonWithin {
			w.later(soonWithin, look)
			return
		}
		w.fail("the end", "role %s is still held %v after the host gave it up, and no release has gone out", l, time.Since(modeAt))
	}
	w.later(w.bound+soonWithin, look)
}

func (w *world) goneAfter(within time.Duration) {
	out, conn, stands := w.out, w.conn, w.up
	if stands {
		w.goneAt = time.Now().Add(within)
	}
	w.later(within, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if out != w.out {
			return
		}
		if !w.ended && stands && conn == w.conn {
			w.fail("the end", "the program is gone after %v, and no end went out", within)
		}
		w.say("== the program is gone")
		w.halt()
	})
}

func (w *world) judgeBeat(end bool) {
	if w.ended && !end {
		w.fail("the end", "a heartbeat goes out after the last one")
	}
	if end && !w.ended {
		w.beats = nil
	}
	w.ended = w.ended || end
	first := !w.beaten
	w.beaten, w.beatAt = true, time.Now()
	for l := range w.data.World.Roles {
		w.of[l].asks++
		w.of[l].causes++
		w.of[l].beatCauses++
		if first {
			w.judgeSoon(l)
			w.judgeRead(l)
			w.judgeResent(l)
		}
	}
	if w.reconnects != w.beatCause {
		w.beats, w.beatCause, w.beatNot = nil, w.reconnects, time.Time{}
	}
	if until := time.Until(w.beatNot); until > 0 && !end {
		w.fail("heartbeat again", "a heartbeat goes again %v before the wait that the service named", until)
	}
	w.beatNot = time.Time{}
	w.beats = append(w.beats[max(0, len(w.beats)-2):], time.Now())
	if len(w.beats) == 3 && time.Since(w.beats[0]) < pause {
		w.fail("no spin", "three heartbeats go out within %v", pause)
	}
}

func (w *world) judgeAgain(o *Outside, end, first bool) {
	at, on, limit, what := time.Now(), w.standing(), beatWithin, "heartbeat"
	if end {
		limit, what = endWithin, "end"
		if !w.goneAt.IsZero() {
			limit = time.Until(w.goneAt) - time.Millisecond
		}
	}
	w.beatOwed = true
	if !w.up || end && (!first || on != w.stoppedOn) {
		return
	}
	if !end {
		w.wantsBeat()
	}
	w.later(limit, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if o == w.out && on == w.standing() && w.beatOwed && w.beatAt.Equal(at) && (end || !w.stopping) {
			w.fail("heartbeat again", "the %s without an answer has not gone again after %v", what, limit)
		}
	})
}

func (w *world) wantsBeat() {
	out, conn, last := w.out, w.conn, w.beatAt
	w.later(beatEvery, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if out == w.out && conn == w.conn && w.up && w.beatAt.Equal(last) && !w.stopping {
			w.fail("heartbeat again", "no heartbeat has gone out for %v", beatEvery)
		}
	})
}

func (w *world) readsAnew(l string) {
	for _, m := range w.of[l].mail {
		delete(w.ready, m.copy.Copy)
	}
}

func (w *world) named(l string, m *stored) bool {
	now := time.Now()
	return now.Before(w.mayWait[key(native.RoleCallVerbReceipt, l, m.copy.Copy)]) || now.Before(w.mayWait[key(native.RoleCallVerbRefuse, l, m.copy.Copy)])
}

func (w *world) holds(l string) bool {
	r := w.of[l]
	return w.up && w.beaten && r.told == ToldHeld && r.wanted && !r.noLease && !r.unsure && !r.barred && !w.dead[fmt.Sprint(l, r.heard)]
}

// rests says that what the host has put off need not come again yet: an answer is less than 5 seconds old, or a later call is open.
func (w *world) rests(l string) bool {
	r := w.of[l]
	return r.putOff != nil && (time.Since(r.takenAt) < firstWait || slices.ContainsFunc(r.open, func(x *hostCall) bool { return x.laterThan(r.putOff) }))
}

// mayReadFirst says that the host has put off a gap from an earlier connection, and that a read of the mail waits: a library may take the
// gap as it takes a message from before, and give nothing until that read has come (rule 9).
func (w *world) mayReadFirst(l string) bool {
	k := key(native.RoleCallVerbCatchup, l, "")
	_, open := w.of[l].unanswered[k]
	return w.of[l].olderGapOff && (open || time.Now().Before(w.notUntil[k]))
}

// waiting is the message or the gap that could go to the host now.
func (w *world) waiting(l string) string {
	r := w.of[l]
	if !w.holds(l) || w.stopping || w.rests(l) || w.mayReadFirst(l) || r.mailOpen != nil || len(r.open)+r.onWay >= mostOpen {
		return ""
	}
	for _, m := range r.mail {
		if gives(m) && !m.ended && !m.missed && !m.isLost && w.sees(w.rights, l, m) && w.record[m.name] == "" && !w.isOpen(l, m.name) {
			if len(w.brought[m.copy.Copy]) == 0 || !w.ready[m.copy.Copy] || w.untaken[m.name] || w.owes(m.name) {
				return ""
			}
			return m.name
		}
	}
	for _, at := range slices.Sorted(slices.Values(r.gapsDue)) {
		if gap := gapName(l, at); r.reading.over && !slices.Contains(r.gapsSaved, at) && !w.isOpen(l, gap) && !w.untaken[gap] {
			return gap
		}
	}
	return ""
}

func (w *world) judgeSoon(l string) {
	if !w.holds(l) {
		return
	}
	out, reconnects, heard, taken := w.out, w.reconnects, w.of[l].heard, w.of[l].taken
	next := w.waiting(l)
	var owes []string
	for name, epoch := range w.ends {
		if epoch == 0 {
			owes = append(owes, name)
		}
	}
	w.later(soonWithin, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if out != w.out || reconnects != w.reconnects || heard != w.of[l].heard || !w.holds(l) || w.ended || w.stopping && time.Since(w.stoppedAt) > w.bound {
			return
		}
		if next != "" && taken == w.of[l].taken && w.waiting(l) == next {
			w.fail("each on its own", "%s could go to the host for %v, and has not", next, soonWithin)
		}
		for _, m := range w.of[l].mail {
			if epoch, still := w.ends[m.name]; still && epoch == 0 && !m.ended && slices.Contains(owes, m.name) && !w.named(l, m) {
				w.fail("each on its own", "the host is done with %s for %v, and no receipt or refusal has gone out", m.name, soonWithin)
			}
		}
	})
}

func (w *world) judgeRead(l string) {
	if !w.holds(l) || w.stopping {
		return
	}
	out, reconnects, heard := w.out, w.reconnects, w.of[l].heard
	w.later(readWithin, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if out != w.out || reconnects != w.reconnects || heard != w.of[l].heard || !w.holds(l) || w.stopping || w.of[l].readFor == reconnects {
			return
		}
		if time.Now().After(w.mayWait[key(native.RoleCallVerbCatchup, l, "")]) {
			w.fail("only a new read", "the connection stands for %v, and the mail of role %s has not been read from its start", readWithin, l)
		}
	})
}

func (w *world) failUnlessBeat(at time.Time, what string) {
	w.later(time.Millisecond, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.beatAt.Before(at) {
			w.fail("no spin", "%s", what)
		}
	})
}

func (w *world) spin(key, what string, causes int) {
	now := time.Now()
	last, went := w.sentAt[key]
	least := pause
	if w.stopping && strings.HasPrefix(key, native.RoleCallVerbRead) {
		if quarter := w.within / 4; quarter > 0 && quarter < pause {
			least = quarter
		}
	}
	if went && now.Sub(last.at) < least && last.used == causes {
		w.failUnlessBeat(last.at.Add(-time.Millisecond), fmt.Sprintf("the same %s goes again after %v, and nothing had moved", what, now.Sub(last.at)))
	}
	w.sentAt[key] = going{at: now, used: causes}
}

func (r *role) begin() {
	r.begun++
	r.period++
	r.dropOpen, r.startFrom = false, time.Time{}
	for at, gap := range r.gapsKnown {
		gap.isPassed = false
		r.gapsKnown[at] = gap
	}
	r.reading = reading{losses: r.reading.losses}
}

func (r *role) readsOn(c call, page native.RoleCatchupAnswer) {
	if c.after == 0 && r.lossesAt[page.GapAt] != r.reading.losses {
		r.reading = reading{losses: r.lossesAt[page.GapAt]}
	}
	if c.after <= r.reading.reached {
		r.reading = reading{reached: max(r.reading.reached, page.Next), over: r.reading.over || !page.More, losses: r.reading.losses}
	}
}

func (w *world) moves(l string) { w.of[l].causes, w.of[l].movedAt = w.of[l].causes+1, time.Now() }

func (w *world) movesAll() {
	w.reconnects++
	for _, r := range w.of {
		r.begin()
		r.causes++
		r.movedAt = time.Now()
		r.asks++
	}
}

func (w *world) conn0() string { return w.rights + w.rightsAt.String() }

func (w *world) adopts(c call) bool {
	r := w.of[c.l]
	return c.epoch == r.heard && !r.noLease && c.period == r.period
}

func (w *world) settles(c call, a answer) {
	r := w.of[c.l]
	isClaim := c.verb == native.RoleCallVerbClaim
	switch {
	case a.word == "":
		return
	case a.word == native.RoleEndResultUnavailable:
		for i := range r.unsettled {
			if isClaim && r.unsettled[i].at.Equal(c.at) {
				r.unsettled[i].told = time.Now()
			}
		}
		return
	}
	decides := c.verb == native.RoleCallVerbRead || isClaim && a.reason == native.RoleClaimRefusalHeldByOther
	r.unsettled = slices.DeleteFunc(r.unsettled, func(o openClaim) bool {
		return isClaim && o.at.Equal(c.at) || decides && (c.at.Sub(o.at) >= canWinFor || !o.told.IsZero() && !c.at.Before(o.told))
	})
}

func (w *world) settledBy(l string) (rest time.Duration) {
	for _, o := range w.of[l].unsettled {
		rest = max(rest, time.Until(o.at.Add(mayWaitFor)))
	}
	return rest
}

func (w *world) judgeAnswer(c call, under string, a answer, newest bool) {
	r, l, k := w.of[c.l], c.l, c.key()
	own := a.reason == native.RoleClaimRefusalHeldByOther && a.holder != nil && a.holder.Session == w.out.env.Session && a.holder.ClientInstanceID == w.out.env.Process
	if own && newest && r.ownSince.IsZero() {
		r.ownSince = time.Now()
		if since, isOwed := r.owed[k]; isOwed {
			r.ownSince = w.waitsSince(l, k, since)
		}
	}
	if c.verb == native.RoleCallVerbClaim && a.word != "" {
		r.claimsOut = slices.DeleteFunc(r.claimsOut, c.at.Equal)
	}
	w.settles(c, a)
	said := a.word
	if said == "" {
		said = "an answer that cannot be read"
	}
	switch {
	case a.word != "":
	case c.verb == native.RoleCallVerbClaim:
		r.unreadAt = time.Now()
	case c.copyOf != "":
		r.unreadEndAt = time.Now()
	}
	if newest && a.word != "" {
		delete(r.unanswered, k)
		if a.word != native.RoleEndResultUnavailable && a.word != native.RoleEndResultClaimAgain && !own {
			if since, open := r.owed[k]; open && c.verb == native.RoleCallVerbCatchup && r.pushedAt.After(since) {
				r.causes++
			}
			delete(r.owed, k)
		}
	}
	if o := r.holdOpen; asksWho(c.verb) && o != nil && o.rights == under {
		r.holdOpen = nil
	}
	if newest && a.word != native.RoleEndResultUnavailable && a.word != "" {
		delete(r.began, k)
	}
	if o := r.mailOpen; c.verb == native.RoleCallVerbCatchup && o != nil && o.rights == under && o.body == fmt.Sprint(c.epoch) && (newest || !c.at.Before(r.modeAt) || o.at.Before(r.modeAt)) {
		r.mailOpen = nil
	}
	if c.verb == native.RoleCallVerbRelease && a.word != native.RoleEndResultUnavailable {
		if a.word != "" {
			r.gone = c.epoch
		}
		w.settled(l, "")
	}
	stands := newest && under == w.conn0()
	counts := stands
	switch c.verb {
	case native.RoleCallVerbCatchup:
		counts = newest && w.adopts(c)
	case native.RoleCallVerbReceipt, native.RoleCallVerbRefuse:
		m := w.copyIn(c)
		counts = stands && m != nil && w.owes(m.name)
	}
	if a.word == native.RoleCatchupResultNotAllowed || a.reason == native.RoleClaimRefusalNotAllowed {
		r.barred = r.barred || counts && c.verb != native.RoleCallVerbRead
		r.shut = r.shut || r.barred
		if stands {
			r.askMode, r.askUnclear = "", false
		}
		if under == w.conn0() {
			if !r.mayBar && c.verb != native.RoleCallVerbRead {
				w.moves(l)
			}
			r.mayBar, r.notAllowedAt = true, time.Now()
		}
	}
	if stands && c.mode == native.RoleClaimModeSoft && a.reason == native.RoleClaimRefusalHeldByOther && a.holder == nil && r.askMode == native.RoleClaimModeSoft && r.mayForce {
		// A live session that the caller may not see has the role: the word by force stays open, and one claim by force goes for it (K4).
		r.askSent = false
		r.asks++
		r.askMode, r.mayForce, r.namelessAt = native.RoleClaimModeHard, false, time.Now()
	}
	if stands && !own && c.verb == native.RoleCallVerbClaim && a.reason == native.RoleClaimRefusalHeldByOther && r.askSent && r.askMode != "" {
		w.judgeRefused(c, a.holder)
	}
	r.lostAgain = r.lostAgain || a.reason == native.RoleClaimRefusalHeldByOther && r.askSent && r.askMode != ""
	if h := a.holder; stands && c.mode == native.RoleClaimModeHard && a.reason == native.RoleClaimRefusalHeldByOther && h != nil && (h.HolderState != native.HolderLive || h.HandedBack) && r.askMode != "" {
		r.askMode, r.askSent = native.RoleClaimModeSoft, false
		r.asks++
		own = true
	}
	isReturned := false
	if h := a.holder; stands && c.mode == native.RoleClaimModeSoft && a.reason == native.RoleClaimRefusalHeldByOther && h != nil && h.Session == otherSession && h.HandedBack && h.HolderState == native.HolderLive && r.askMode != "" {
		own, isReturned = true, true
		r.returnedAt = time.Now()
	}
	if c.verb == native.RoleCallVerbClaim && newest && r.askSent && !own && (a.word == native.RoleClaimResultHeld || a.word == native.RoleClaimResultRefused) {
		if r.keptOpen = stands && a.reason == native.RoleClaimRefusalHeldByOther && len(r.unsettled) > 0; r.keptOpen {
			r.asks++
		} else if stands {
			r.askMode, r.askUnclear = "", false
			r.lost = r.lost || a.word == native.RoleClaimResultRefused && r.told == ToldLost
		} else if r.askMode != "" {
			r.heldSinceAsk, r.askUnclear = true, r.askUnclear || r.told == ToldLost
		}
	}
	if a.word != "" && a.word != native.RoleEndResultUnavailable && (c.verb == native.RoleCallVerbRead || c.verb == native.RoleCallVerbClaim) {
		r.whoAt = time.Now()
	}
	if c.verb == native.RoleCallVerbRead && a.word != "" && a.word != native.RoleEndResultUnavailable && under == w.conn0() {
		r.readAt = time.Now()
	}
	w.judgeHolder(c, a, stands)
	if stands && a.word == native.RoleClaimResultRefused && !own {
		w.wantsWord(l)
	}
	noLease := c.verb == native.RoleCallVerbRead && a.word == string(native.LeaseResultNoLease)
	// After a refusal by a holder that has handed the role back the next claim goes after a pause, as for a pending role (K2).
	if r.wanted && (a.word == native.RoleEndResultClaimAgain || noLease || own && !isReturned) && (time.Since(r.claimedAgain) >= time.Minute || time.Since(r.claimedAsTold) >= time.Minute) {
		r.asks++
		r.claimedAgain = time.Now()
	}
	r.unsure = r.unsure || noLease
	if newest && (noLease || own || a.word == native.RoleEndResultClaimAgain && c.epoch == r.heard) {
		r.claimDueAt = time.Now()
		r.toldToClaim = r.toldToClaim || !c.at.Before(r.askAt)
	}
	switch a.word {
	case native.RoleClaimResultHeld:
		if newest {
			if w.lastSent[k].After(r.goesAt) {
				r.goes, r.gone = 0, 0
			}
			w.hears(l, a.epoch)
		} else if a.epoch > r.heard {
			r.mayHear = a.epoch
		}
	case native.RoleCatchupResultPage:
		r.gapsGiven = append(r.gapsGiven, a.page.GapAt)
		if at := a.page.GapAt; counts && at != 0 && !slices.Contains(r.gapsDue, at) {
			r.gapsDue = append(r.gapsDue, at)
		}
		if a.page.Next > c.after {
			r.steppedAt = time.Now()
			w.moves(l)
		}
		at := a.page.GapAt
		isNew := w.isNewGap(l, at, c.after)
		drops := counts && isNew
		if counts {
			r.gapsShown = append(r.gapsShown, at)
		}
		if drops {
			a.page.Copies = nil
		}
		if counts && !drops {
			w.owesPage(l, c.after, a.page.Copies)
		}
		if w.adopts(c) && (counts || !isNew) {
			w.firstPage(l, a.page)
			if _, known := r.gapsKnown[at]; at != 0 && !known {
				losses := r.reading.losses
				if c.after == 0 {
					losses = r.lossesAt[at]
				}
				r.gapsKnown[at] = namedGap{after: placeAfter(losses, c.after), bound: placeAfter(losses, c.after)}
			}
		}
		if drops {
			w.dropsPage(c)
		} else if w.adopts(c) {
			r.staysInRow(c.after, a.page.More, counts)
			r.readsOn(c, a.page)
			for _, m := range a.page.Copies {
				w.brought[m.Copy] = append(w.brought[m.Copy], m)
				w.ready[m.Copy] = w.ready[m.Copy] || counts
			}
			if counts {
				w.judgeSoon(l)
			}
		}
	case native.RoleEndResultSuperseded:
		w.judgeLoss(c, stands, counts)
	case native.RoleEndResultUnavailable:
		if counts {
			w.notUntil[k] = time.Now().Add(a.retry)
		}
		r.keeper = r.keeper || stands && c.verb == native.RoleCallVerbClaim && r.keeperRead
		w.mayWait[k] = time.Now().Add(max(a.retry, time.Second) * 5 / 4)
	case native.RoleEndResultClaimAgain:
		r.noLease = r.noLease || c.epoch == r.heard
		if !r.wanted {
			w.settled(l, c.copyOf)
		}
	case native.RoleEndResultDone:
		r.steppedAt = time.Now()
		w.moves(l)
		w.settled(l, c.copyOf)
	}
	w.say("     %s %s: %s %s", c.verb, l, said, a.reason)
	w.comes(c.verb + " " + l + ": " + a.word)
}

func (w *world) judgeLoss(c call, stands, counts bool) {
	r, l, out := w.of[c.l], c.l, w.out
	if mark := fmt.Sprint(l, c.epoch); c.epoch == r.heard {
		isFirst := r.supersededOf != mark
		if isFirst {
			r.supersededOf, r.supersededAt = mark, time.Now()
			w.moves(l)
		}
		if isFirst || w.lastSent[key(native.RoleCallVerbRead, l, "")].Before(r.supersededAt) {
			r.mayReadAt = time.Now()
		}
	}
	r.mayLose = true
	if stands && (c.verb != native.RoleCallVerbCatchup || !r.gaveUp.After(w.lastSent[c.key()])) {
		w.dead[fmt.Sprint(l, c.epoch)] = true
	}
	w.settled(l, "")
	if c.epoch != r.heard || !counts || r.noLease {
		return
	}
	w.forgetPages(l)
	w.judgeAsksWho(l)
	at := time.Now()
	w.later(lostWithin, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if out == w.out && c.epoch == r.heard && r.told == ToldHeld && r.ownAt.Before(at) {
			w.fail("epoch", "5 seconds after a superseded, the host still takes role %s for held", l)
		}
	})
}

func (w *world) judgeAsksWho(l string) {
	r, out, conn, at := w.of[l], w.out, w.conn0(), w.of[l].supersededAt
	heard, reconnects := r.heard, w.reconnects
	who := func(verb string) bool {
		k := key(verb, l, "")
		_, open := r.unanswered[k]
		return !w.lastSent[k].Before(at) || (verb != native.RoleCallVerbClaim || r.claimMode == native.RoleClaimModeHard) && (open || time.Now().Before(w.mayWait[k]))
	}
	w.later(soonWithin, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if out != w.out || conn != w.conn0() || reconnects != w.reconnects || !w.up || w.stopping || !r.wanted || r.barred || r.heard != heard || r.told != ToldHeld {
			return
		}
		if !slices.ContainsFunc([]string{native.RoleCallVerbRead, native.RoleCallVerbRelease, native.RoleCallVerbClaim}, who) {
			w.fail("epoch", "a call of role %s was answered superseded, and %v later nothing has asked who holds it", l, soonWithin)
		}
	})
}

func (w *world) hears(l string, epoch uint64) {
	w.judgeOwnName(l)
	if epoch == w.of[l].heard {
		return
	}
	w.of[l].newerTold = 0
	w.of[l].heard, w.of[l].isOthers = epoch, false
	w.of[l].mayLose, w.of[l].mayPend = false, false
	w.of[l].noLease, w.of[l].unsure, w.of[l].toldToClaim = false, false, false
	w.of[l].steppedAt = time.Now()
	w.forgetPages(l)
	w.moves(l)
	w.judgeSoon(l)
}

func (w *world) judgeOwnName(l string) {
	r := w.of[l]
	if !r.ownSince.IsZero() && r.wanted && !w.stopping && r.silentAt.Before(r.ownSince) && time.Since(r.ownSince) > saidWithin {
		w.fail(whatToHear, "each claim of role %s was refused in the session's own name for %v, and the host has not heard that it stands still", l, time.Since(r.ownSince))
	}
	r.ownSince = time.Time{}
}

func (w *world) judgeHolder(c call, a answer, stands bool) {
	r, env := w.of[c.l], w.out.env
	asked := c.verb == native.RoleCallVerbRead && a.word == string(native.LeaseResultLease)
	refused := c.verb == native.RoleCallVerbClaim && a.reason == native.RoleClaimRefusalHeldByOther
	if h := a.holder; asked || refused {
		r.yields = h != nil && h.Session != env.Session && (h.HolderState != native.HolderLive || h.HandedBack || h.Session == env.Previous && h.ClientInstanceID == env.Process)
		r.givenUp = refused && r.yields && c.mode == native.RoleClaimModeSoft && h.HandedBack && h.HolderState == native.HolderLive
		r.mayPend = r.mayPend || r.givenUp && !r.lost
		isOtherProcess := h != nil && h.Session == env.Session && h.ClientInstanceID != env.Process
		hasHandedBack := h != nil && h.Session != env.Session && h.HandedBack && h.HolderState == native.HolderLive
		if stands && (isOtherProcess || hasHandedBack) {
			if r.told == ToldPending {
				w.judgeOwnName(c.l)
			}
			// A library may leave out the answer to a call that it has given up by then.
			if time.Since(c.at) <= firstWait {
				r.pendsBy = time.Now()
				w.judgeStill(c.l)
			}
		}
		r.yields = r.yields && (asked || r.givenUp || c.mode == native.RoleClaimModeHard)
	}
	if asked && stands {
		claim := key(native.RoleCallVerbClaim, c.l, "")
		_, out := r.unanswered[claim]
		isOutFor := func(margin time.Duration) bool {
			return slices.ContainsFunc(r.claimsOut, func(at time.Time) bool { return c.at.Sub(at) < margin })
		}
		waits := !out && !isOutFor(canWinFor) && time.Now().Before(w.mayWait[claim])
		// A word by force whose first look found nobody ends by a later one also before a claim has gone for it (section 2).
		foundNobody := (r.askMode == native.RoleClaimModeHard || r.mayForce) && r.isFound && r.found == nil
		mode, epoch, isKnown := r.claimMode, r.ifEpoch, true
		if !r.askSent && (waits || foundNobody) {
			// Two claims of the host before one can go share one, which goes out for the last word.
			mode, epoch, isKnown = r.askMode, r.found, r.isFound
		}
		soft := r.askMode == native.RoleClaimModeSoft && mode == native.RoleClaimModeSoft
		over := r.askMode == native.RoleClaimModeHard && mode == native.RoleClaimModeHard && isKnown && (epoch == nil || a.epoch > *epoch)
		// A look from before the refusal by a session that hands the role back says nothing newer than that refusal (rule 2).
		isNew := !c.at.Before(r.askAt) && !c.at.Before(r.returnedAt)
		r.keeperRead = (r.askSent || waits || foundNobody) && (soft || over) && isNew && w.keepsRole(a.holder)
		ends := waits || len(r.unsettled) == 0
		if r.keptOpen && r.keeperRead && len(r.unsettled) == 0 {
			r.keeper = true
			w.wantsToHear(c.l, ToldLost)
		} else if r.keeper = ends && r.keeperRead; r.keeper && waits && !isOutFor(mayWaitFor) && soft && time.Now().Before(w.notUntil[claim]) && time.Since(w.lastSent[c.key()]) < firstWait {
			w.wantsToHear(c.l, ToldLost)
		}
	}
	if isRead := asked || c.verb == native.RoleCallVerbRead && a.word == string(native.LeaseResultNoLease); isRead && stands && !w.lastSent[c.key()].Before(r.askAt) {
		r.noneSince = r.keptOpen && !asked
		if r.foundNone = !asked; !r.isFound {
			if r.isFound = true; asked {
				r.found = &a.epoch
			}
		}
	}
	if other := a.holder != nil && (a.holder.Session != env.Session || a.holder.ClientInstanceID != env.Process); other && stands && (asked || refused) && (a.epoch == 0 || a.epoch > r.heard) {
		r.otherAt, r.isOthers = time.Now(), true
	}
	switch {
	case !asked && !refused:
	case a.holder == nil || a.holder.Session != env.Session:
		r.mayLose, r.named = true, ""
		if a.holder != nil {
			r.named = a.holder.Session
		}
		r.lostAgain = r.lostAgain || r.named != "" && r.named != r.lostTo
	case a.holder.ClientInstanceID != env.Process:
		r.mayPend = true
		r.mayLose = r.mayLose && !(stands && a.holder.HolderState == native.HolderLive)
	case asked:
		if stands && !w.lastSent[c.key()].Before(r.supersededAt) {
			r.mayLose, r.ownAt = false, time.Now()
		}
		if a.epoch > r.heard {
			r.mayHear = a.epoch
		}
		if r.lost {
			w.judgeLate(c.l)
		}
	}
}

func (w *world) keepsRole(h *native.RoleLeaseHolder) bool {
	env := w.out.env
	return h != nil && h.Session != env.Session && h.HolderState == native.HolderLive && !h.HandedBack && !(h.Session == env.Previous && h.ClientInstanceID == env.Process)
}

func (w *world) judgeRefused(c call, h *native.RoleLeaseHolder) {
	switch r := w.of[c.l]; {
	case h != nil && h.Session == w.out.env.Session:
		w.wantsToHear(c.l, ToldPending)
	case h == nil || w.keepsRole(h):
		w.wantsBy(c.l, ToldLost, w.settledBy(c.l)+lostWithin)
	case c.mode == native.RoleClaimModeSoft && h.HandedBack && h.HolderState == native.HolderLive:
		r.heldSinceAsk = false
		w.wantsToHear(c.l, ToldPending)
	}
}

func (w *world) wantsToHear(l string, t Told) { w.wantsBy(l, t, lostWithin) }

func (w *world) wantsBy(l string, t Told, within time.Duration) {
	r, out, conn, at := w.of[l], w.out, w.conn0(), time.Now()
	asked, heard := r.askAt, r.heard
	w.later(within, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		same := out == w.out && conn == w.conn0() && w.up && !w.stopping && r.wanted && r.askAt.Equal(asked) && r.heard == heard && r.whoAt.Equal(at)
		if same && (r.told != t || t == ToldLost && r.toldAt.Before(asked)) {
			if within > lostWithin && w.asksStill(l) {
				return
			}
			w.fail(whatToHear, "an answer about role %s calls for the word %s, and %v later the host has not heard it: the last one is %q", l, t, within, r.told)
		}
	})
}

func (w *world) wantsWord(l string) {
	out, conn := w.out, w.conn
	w.later(lostWithin, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if out == w.out && conn == w.conn && w.up && !w.stopping && w.of[l].wanted && w.of[l].told == "" && w.of[l].askMode == "" {
			w.fail(whatToHear, "a claim of role %s was refused %v ago, and the host has heard nothing of the role", l, lostWithin)
		}
	})
}

func (w *world) asks(l, mode string) {
	holds := w.of[l].told == ToldHeld && !w.dead[fmt.Sprint(l, w.of[l].heard)]
	w.of[l].askMode, w.of[l].askSent, w.of[l].heldSinceAsk = mode, false, holds
	w.of[l].lost, w.of[l].askUnclear, w.of[l].mayHearAgain = false, false, true
	w.of[l].toldToClaim, w.of[l].isGranted = false, false
	w.of[l].keeper, w.of[l].keeperRead = false, false
	w.of[l].askAt, w.of[l].found, w.of[l].isFound, w.of[l].foundNone = time.Now(), nil, false, false
	w.of[l].mayForce, w.of[l].namelessAt = false, time.Time{}
}

func (w *world) judgeWish(l string) {
	r, out, askAt := w.of[l], w.out, w.of[l].askAt
	idle := 0
	var look func()
	look = func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if out != w.out || askAt != r.askAt || r.askMode == "" || r.lost || r.askUnclear || w.stopping || !w.sees(w.rights, l, nil) {
			return
		}
		if !w.lastSent[key(native.RoleCallVerbClaim, l, "")].Before(askAt) || r.askMode == native.RoleClaimModeHard && !w.lastSent[key(native.RoleCallVerbRead, l, "")].Before(askAt) {
			return
		}
		release := key(native.RoleCallVerbRelease, l, "")
		_, releases := r.unanswered[release]
		busy := !w.up || !w.beaten || time.Since(w.upAt) < soonWithin || time.Since(r.modeAt) < w.bound+soonWithin || w.asksStill(l) || releases || time.Now().Before(w.mayWait[release])
		if idle++; busy {
			idle = 0
		}
		if idle > 2 {
			w.fail("epoch", "the host has asked for role %s, no other call on its holder is open, and no claim has gone out for it", l)
			return
		}
		w.later(soonWithin, look)
	}
	w.later(soonWithin, look)
}

func (w *world) judgeLate(l string) {
	x, out, conn := w.of[l].lease, w.out, w.conn
	w.later(firstWait, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if out != w.out || conn != w.conn || !w.up || w.stopping || x != w.of[l].lease || x == nil || x.released || !w.of[l].lost {
			return
		}
		if w.of[l].goes != x.epoch {
			w.fail("epoch", "role %s is lost for the host, a late claim has made the session its holder, and no release has gone out for %v", l, firstWait)
		}
	})
}

func (w *world) forgetPages(l string) {
	w.of[l].begin()
	for _, m := range w.of[l].mail {
		delete(w.brought, m.copy.Copy)
	}
}

func (w *world) settled(l, copyOf string) {
	for _, m := range w.of[l].mail {
		if copyOf == "" || m.copy.Copy == copyOf {
			delete(w.ends, m.name)
		}
	}
}

func gives(m *stored) bool { return m.kind != "broken" && m.kind != "newer" }

func (w *world) judgeHandle(l string, m *stored, c native.RoleMailCopy) {
	c.Seq = m.copy.Seq
	switch t := w.of[l].told; {
	case t != ToldHeld:
		w.fail("epoch", "the host gets message %s, but the last word on role %s was %q", m.name, l, t)
	case !gives(m):
		w.fail("only what it may get", "the host gets %s, which is %s", m.name, m.kind)
	case !w.sees(w.rights, l, m):
		w.fail("only what it may get", "the host gets %s, which the present rights do not see", m.name)
	case !slices.Contains(w.brought[m.copy.Copy], c) && len(w.brought[m.copy.Copy]) > 0:
		w.fail("only a new read", "the host gets %s changed: %+v", m.name, c)
	case len(w.brought[m.copy.Copy]) == 0:
		w.fail("only a new read", "the host gets %s, which no page brought in the present hold, connection and rights", m.name)
	case w.owes(m.name):
		w.fail("order", "%s comes back while its receipt or refusal is not settled", m.name)
	}
	if w.isOpen(l, m.name) {
		w.fail("order", "the host gets message %s beside its open call", m.name)
	}
	if e := w.comesFirst(l, placeOf(m.at()), func(*stored) bool { return true }); e != nil {
		w.fail("order", "the host gets %s before %s", m.name, e.name)
	}
}

func (w *world) comesFirst(l string, place uint64, among func(*stored) bool) *stored {
	for _, e := range w.of[l].mail {
		if placeOf(e.at()) >= place {
			break
		}
		if among(e) && !e.ended && !e.missed && (!e.isLost || len(w.brought[e.copy.Copy]) > 0) && gives(e) && w.sees(w.rights, l, e) && w.record[e.name] == "" && !w.isOpen(l, e.name) && !w.untaken[e.name] {
			return e
		}
	}
	return nil
}

// unsettled is a message whose receipt or refusal goes first on the connection that stands: a release that goes again there waits for its
// answer, for 5 seconds at most, else the next holder can get the message once more (E3).
func (w *world) unsettled(l string) string {
	r := w.of[l]
	if !w.upAt.After(r.goesAt) || r.isOthers {
		return ""
	}
	for _, m := range r.mail {
		for _, verb := range []string{native.RoleCallVerbReceipt, native.RoleCallVerbRefuse} {
			k := key(verb, l, m.copy.Copy)
			_, open := r.unanswered[k]
			waits := w.lastSent[k].Before(w.upAt) || time.Since(w.firstHere[k]) < firstWait
			if open && waits && r.unreadEndAt.Before(w.lastSent[k]) && !w.named(l, m) && !w.isLeft(l, m.name) {
				return m.name
			}
		}
	}
	return ""
}

func (w *world) leftOpen(l string) string {
	for _, m := range w.of[l].mail {
		if w.isOpen(l, m.name) || w.owes(m.name) && !w.of[l].isOthers && !w.isLeft(l, m.name) {
			return m.name
		}
	}
	return ""
}

func (w *world) unsent(l string, epoch uint64) string {
	for _, m := range w.of[l].mail {
		if last, owes := w.ends[m.name]; owes && last != epoch && !m.ended && !w.isOpen(l, m.name) && !w.named(l, m) && !w.of[l].isOthers && !w.isLeft(l, m.name) {
			return m.name
		}
	}
	return ""
}

func (w *world) owes(name string) bool {
	_, owes := w.ends[name]
	return owes
}

func (w *world) isOpen(l, what string) bool {
	return slices.ContainsFunc(w.of[l].open, func(c *hostCall) bool { return c.what == what })
}

func (w *world) firstPage(l string, page native.RoleCatchupAnswer) {
	w.pages++
	brings := []string{gapName(l, page.GapAt)}
	for _, m := range w.of[l].mail {
		if slices.ContainsFunc(page.Copies, func(c native.RoleMailCopy) bool { return c.Copy == m.copy.Copy }) {
			brings = append(brings, m.name)
		}
	}
	for _, name := range brings {
		if w.firstPages[name] == 0 {
			w.firstPages[name] = w.pages
		}
	}
}

func (w *world) judgeStart(l string, c *hostCall) {
	if since := time.Since(w.stoppedAt); w.stopping && since >= pause {
		w.fail("the end", "the host gets %s %v after the program was told to end", c.what, since)
	}
	if len(w.of[l].open) >= mostOpen {
		w.fail("the limits", "%d calls of role %s are with the host", len(w.of[l].open)+1, l)
	}
	if c.number != w.of[l].taken {
		w.fail("the number", "%s carries %d, and the library has taken in %d", c.what, c.number, w.of[l].taken)
	}
	w.of[l].gapsOff = slices.DeleteFunc(w.of[l].gapsOff, func(g *hostCall) bool { return g.gap == c.gap })
	if c.gap == 0 && slices.ContainsFunc(w.of[l].gapsOff, func(g *hostCall) bool {
		return c.laterThan(g) && w.firstPages[c.what] >= w.firstPages[g.what] && !(g.begun != w.of[l].begun && c.isLowerAfterLoss(g))
	}) {
		w.fail("order", "the host gets %s, and a gap that it put off before has not come again", c.what)
	}
	if w.of[l].taken == w.of[l].carried {
		return
	}
	w.of[l].carried = w.of[l].taken
	first := w.of[l].putOff
	later := slices.ContainsFunc(w.of[l].open, func(x *hostCall) bool { return first != nil && x.laterThan(first) })
	if rest := time.Since(w.of[l].lastOff); later || rest < firstWait {
		w.fail("order", "the host gets %s %v after the last answer to what it put off, with a later call open: %v", c.what, rest, later)
	}
	w.of[l].putOff = nil
}

func (w *world) judgeTaken(l string, c *hostCall, a Answer) {
	delete(w.untaken, c.what)
	first := w.of[l].putOff
	if a == NotNow {
		w.of[l].taken++
		if first == nil || first.laterThan(c) {
			w.of[l].putOff = c
		}
		if c.gap != 0 {
			w.of[l].gapsOff = append(w.of[l].gapsOff, c)
			w.of[l].olderGapOff = w.of[l].olderGapOff || c.begun != w.of[l].begun
		}
		for _, m := range w.of[l].mail {
			if m.name == c.what && c.begun != w.of[l].begun {
				delete(w.brought, m.copy.Copy)
				w.of[l].reading = reading{losses: w.of[l].reading.losses}
				w.readsAnew(l)
				w.moves(l)
			}
		}
	}
	if held := w.of[l].told == ToldHeld || !w.of[l].wanted && w.of[l].goes != w.of[l].heard; a != NotNow && held && c.what != "" && !w.dead[fmt.Sprint(l, w.of[l].heard)] {
		if _, owes := w.ends[c.what]; !owes {
			w.ends[c.what] = 0
		}
	}
	soon := func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.judgeSoon(l)
	}
	w.of[l].takenAt = time.Now()
	if a == NotNow || first != nil && c.laterThan(first) {
		w.of[l].lastOff = w.of[l].takenAt
	}
	w.later(0, soon)
	if w.of[l].putOff != nil {
		w.later(firstWait, soon)
	}
}

func (w *world) judgeShown(l string, m *stored) {
	delete(w.waits, m.name)
	for _, e := range w.of[l].mail {
		if e == m {
			return
		}
		if w.waits[e.name] && !e.missed && !e.ended && (!e.isLost || len(w.brought[e.copy.Copy]) > 0) && w.record[e.name] == "" && w.sees(w.rights, l, e) {
			w.fail("the number", "the host shows %s past %s, which it has put off", m.name, e.name)
		}
	}
}

func (w *world) judgeGap(l, key string, at uint64) {
	if t := w.of[l].told; t != ToldHeld {
		w.fail("epoch", "the host gets a gap, but the last word on role %s was %q", l, t)
	}
	if !slices.Contains(w.of[l].gapsGiven, at) {
		w.fail("only a new read", "the host gets a gap of %s at %d, and no page gave that time", l, at)
	}
	if slices.Contains(w.of[l].savedHere, at) {
		w.fail("order", "the host gets a gap of %s again that it has saved", l)
	}
	if w.isOpen(l, key) {
		w.fail("order", "the host gets a gap of %s beside its open call", l)
	}
	r, gap := w.of[l], w.of[l].gapsKnown[at]
	if !w.up {
		w.fail("order", "the host gets a gap of %s while the connection is down", l)
	}
	if gap.bound > placeAfter(r.reading.losses, r.reading.reached) && !r.reading.over && !gap.isPassed {
		w.fail("order", "the host gets a gap of %s, and the read has not come as far as its place", l)
	}
	if e := w.comesFirst(l, behind(gap.bound), func(m *stored) bool {
		return len(w.brought[m.copy.Copy]) > 0 && (m.at() <= gap.after || w.firstPages[m.name] < w.firstPages[key])
	}); e != nil {
		w.fail("order", "the host gets a gap of %s before %s", l, e.name)
	}
	for _, x := range w.of[l].gapsDue {
		older := gapName(l, x)
		if x < at && !slices.Contains(w.of[l].gapsSaved, x) && !w.isOpen(l, older) && !w.untaken[older] {
			w.fail("order", "the host gets a gap of %s, and not an older one that this session knows and the host has not saved", l)
			break
		}
	}
}

func (w *world) judgeEnd(verb string, m *stored) {
	switch {
	case verb == native.RoleCallVerbReceipt && w.record[m.name] != Handled:
		w.fail("no loss", "a receipt ends %s, and the host has no record of it", m.name)
	case verb == native.RoleCallVerbRefuse && m.kind != "broken" && w.record[m.name] != Never:
		w.fail("no loss", "a refusal ends %s, which is %s, and the host did not refuse it", m.name, m.kind)
	}
}

func (w *world) mine(l string) bool {
	x := w.of[l].lease
	return x != nil && !x.released && !x.handedBack && w.out != nil && x.session == w.out.env.Session && x.process == w.out.env.Process
}

func (w *world) judgeTold(l string, t Told) {
	r := w.of[l]
	switch t {
	case ToldNewer:
		w.judgeNewer(l)
		return
	case ToldSilent:
		w.judgeSilent(l)
		return
	case r.told:
		if !r.mayHearAgain && !(t == ToldLost && r.lostAgain) {
			w.fail(whatToHear, "the host is told twice that role %s is %s", l, t)
		}
	case ToldHeld:
		if r.lost {
			w.fail("epoch", "the host is told that role %s is held again, was told that it is lost, and has not asked for it", l)
		}
	case ToldNotAllowed:
		if !r.mayBar {
			w.fail(whatToHear, "the host is told that role %s is not allowed, and no answer has said so", l)
		}
	case ToldPending:
		if !r.mayPend {
			w.fail(whatToHear, "the host is told that role %s is pending, and no answer has named another process of its session", l)
		}
	}
	if r.isUp && t != ToldNotAllowed {
		w.fail(whatToHear, "the host has given role %s up, and is told that it is %s", l, t)
	}
	r.mayHearAgain, r.lostAgain = false, false
	if t == ToldLost && r.noneSince && r.told != ToldHeld {
		w.fail("no early end", "the host hears that role %s is lost, and since the refusal a read has said that nobody holds it", l)
	}
	if n := len(r.unsettled); t == ToldLost && n > 0 && r.told != ToldHeld && !r.isGranted && (r.toldAt.Before(r.askAt) || r.told == "" || r.told == ToldPending) {
		w.fail("no early end", "the host hears that role %s is lost, and a claim of %v before can still win", l, time.Since(r.unsettled[n-1].at))
	}
	if t == ToldLost {
		r.keptOpen = false
		r.lostTo = r.named
	}
	if t == ToldNotAllowed {
		r.askMode = ""
	}
	if t == ToldPending || t == ToldLost || t == ToldNotAllowed {
		r.ownSince = time.Time{}
	}
	if t == ToldLost && r.keeper {
		r.askMode = ""
	}
	r.keeper, r.keeperRead = false, false
	asked := r.askMode != ""
	r.lost = t == ToldLost && !asked
	r.isGranted = r.isGranted || t == ToldHeld
	r.askUnclear = t == ToldLost && asked && r.heldSinceAsk
	if t == ToldHeld {
		r.heldSinceAsk = asked
		return
	}
	w.settled(l, "")
	if x := r.lease; t == ToldLost && x != nil && !x.released && r.heard == 0 && x.process == w.out.env.Process && x.session != w.out.env.Session {
		w.fail("epoch", "the host is told that role %s is lost, and the last session of its own process has it", l)
	}
	if t == ToldPending && r.told == ToldHeld && r.givenUp {
		w.fail("epoch", "the host is told that role %s is pending, and not first that its hold is over", l)
	}
	if t == ToldPending && r.barred {
		w.fail("only what it may get", "the host is told that role %s is pending, and the present rights do not allow it", l)
	}
	if t == ToldLost && time.Since(r.supersededAt) < firstWait && r.whoAt.Before(r.supersededAt) {
		w.fail("epoch", "the host is told that role %s is lost %v after a superseded, and no answer has said who holds it", l, time.Since(r.supersededAt))
	}
	if t == ToldLost && r.askMode != "" && r.yields && r.told != ToldHeld {
		w.fail("epoch", "the host is told that role %s is lost, and its claim still wins against that holder", l)
	}
	if t == ToldLost && !r.mayLose {
		w.fail("epoch", "the host is told that role %s is lost, and no answer has said so", l)
	}
	if x := r.lease; t == ToldLost && r.told == ToldHeld && x != nil && !x.released && x.session == w.out.env.Session && x.process != w.out.env.Process && w.live(x) && time.Since(r.supersededAt) < lostWithin-time.Second {
		w.fail("epoch", "the host is told that role %s is lost, and another process of its session has it", l)
	}
	if t == ToldLost && r.told == ToldHeld && w.mine(l) && r.heard == r.lease.epoch {
		w.fail("epoch", "the host is told that role %s is lost, and the service has the session as its holder", l)
	}
}

func (w *world) judgeNewer(l string) {
	r, newer := w.of[l], 0
	r.toldNewer = true
	r.newerTold++
	for _, m := range r.mail {
		if m.kind == "newer" {
			newer++
		}
	}
	if r.newerTold > newer {
		w.fail(whatToHear, "the host is told %d times that a message of role %s waits for a newer release, and there are %d", r.newerTold, l, newer)
	}
}

// waitsSince is from when a call without an answer counts. For a claim nothing counts from before the host asked for the role again after
// it had let it go. A host that has heard pending knows why the role stands, as long as answers still name that process or session: only a
// call that has had no answer at all counts from before the last one, and unavailable is an answer here (rule 13).
func (w *world) waitsSince(l, k string, since time.Time) time.Time {
	r := w.of[l]
	if r.told == ToldPending && since.Before(r.pendsBy) {
		since = r.pendsBy
		if first, open := r.unanswered[k]; open && first.Before(since) {
			since = first
		}
	}
	if k == key(native.RoleCallVerbClaim, l, "") && since.Before(r.askedAgain) {
		return r.askedAgain
	}
	return since
}

// judgeStill asks for the word that the role stands still where the host has heard pending and no claim is settled from now on: this is
// the first try of a claim that gets no answer at all, or the last answer that names the other process (rule 13). An answer that cannot
// be read may count as one.
func (w *world) judgeStill(l string) {
	out, at := w.out, time.Now()
	w.later(stillWithin, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		r, claim := w.of[l], key(native.RoleCallVerbClaim, l, "")
		stands := out == w.out && w.up && !w.stopping && !w.upAt.After(at) && !r.modeAt.After(at) && !r.wordAt.After(at)
		pends := r.wanted && r.told == ToldPending && !r.toldAt.After(at.Add(time.Second))
		first, open := r.unanswered[claim]
		_, owed := r.owed[claim]
		if stands && pends && (open && first.Equal(at) && r.unreadAt.Before(at) || owed && r.pendsBy.Equal(at) && r.ownSince.IsZero()) && r.silentAt.Before(r.toldAt) {
			w.fail(whatToHear, "no claim of role %s has been settled for %v since the word pending, and the host has not heard that it stands still", l, stillWithin)
		}
	})
}

func (w *world) judgeSilent(l string) {
	r := w.of[l]
	r.silentAt = time.Now()
	longest := time.Duration(0)
	if !r.ownSince.IsZero() {
		longest = time.Since(r.ownSince)
	}
	for k, since := range r.owed {
		if r.steppedAt.Before(since) {
			since = r.steppedAt
		}
		longest = max(longest, min(time.Since(w.waitsSince(l, k, since)), time.Since(r.gaveUp)))
	}
	if longest < silentAfter {
		w.fail(whatToHear, "the host is told that role %s has no answer, and it has waited for %v", l, longest)
	}
}

func (w *world) judgeQuiet() {
	for l := range w.data.World.Roles {
		w.judgeOwnName(l)
		oldest := time.Now()
		for k, since := range w.of[l].owed {
			if k == key(native.RoleCallVerbRead, l, "") && w.of[l].told == ToldPending {
				continue
			}
			if since = w.waitsSince(l, k, since); since.Before(oldest) && time.Since(w.lastSent[k]) < longestWait {
				oldest = since
			}
		}
		if w.of[l].wanted && w.of[l].silentAt.Before(oldest) && time.Since(oldest) > saidWithin {
			w.fail("at the end", "a call of role %s has had no answer for %v, and the host has not heard it", l, time.Since(oldest))
		}
		if strings.HasSuffix(w.run.Stuck, " "+l) {
			continue
		}
		x := w.of[l].lease
		other := x != nil && x.session == otherSession && w.keeps(x, "", "")
		if w.of[l].askUnclear || w.stopping && w.of[l].wanted && !w.heldAtStop[l] {
			continue
		}
		if r := w.of[l]; r.wanted && r.askMode == native.RoleClaimModeHard && !r.heldSinceAsk && r.told != ToldHeld && w.sees(w.rights, l, nil) {
			w.fail("at the end", "the host has asked for role %s by force, and no claim by force has gone out for it", l)
		}
		want := w.of[l].wanted && w.sees(w.rights, l, nil) && !other && !w.of[l].lost
		switch held := w.of[l].told == ToldHeld; {
		case want && !w.mine(l):
			w.fail("at the end", "the host wants role %s and nobody else holds it, and the session does not hold it", l)
		case want && !held:
			w.fail("at the end", "the session holds role %s, and its host was last told %q", l, w.of[l].told)
		case !want && w.mine(l):
			w.fail("at the end", "the session still holds role %s, which it should not", l)
		case !want && w.of[l].wanted && held:
			w.fail("at the end", "the host still takes role %s for held", l)
		}
		if !want {
			continue
		}
		for _, m := range w.of[l].mail {
			switch {
			case !w.sees(w.rights, l, m) || m.ended && m.kind != "newer" || m.isLost:
			case m.kind == "newer" && m.ended:
				w.fail("no loss", "%s is newer than the library knows, and it is gone", m.name)
			case m.kind == "newer":
				if !w.of[l].toldNewer {
					w.fail("at the end", "the host has not heard that %s waits for a newer release", m.name)
				}
			default:
				w.fail("at the end", "%s (%s) is still in the mailbox; the host's record of it is %q", m.name, m.kind, w.record[m.name])
			}
		}
		if at := w.of[l].gapAt; at != 0 && !slices.Contains(w.of[l].gapsSaved, at) {
			w.fail("at the end", "the host has not saved the last gap of role %s", l)
		}
		for _, at := range w.of[l].gapsDue {
			if !slices.Contains(w.of[l].gapsSaved, at) {
				w.fail("at the end", "the host has not saved each gap of role %s that this session knows", l)
			}
		}
	}
	if want := w.run.Script.Seen; w.run.Stuck == "" && len(w.run.Faults) == 0 && w.inOrder < len(want) {
		w.fail("the run", "%q did not come in its order, so the script did not bring about what it is for", want[w.inOrder])
	}
	if w.run.Stuck != "" && w.acted[w.run.Stuck] == 0 {
		w.missed = true
		w.fail("the run", "no %q went out, so none stayed without an answer", w.run.Stuck)
	}
	for _, a := range w.run.Faults {
		if len(w.run.Faults) == 1 && w.acted[a.Call] == 0 {
			w.missed = true
			w.fail("the run", "the call %q never went out, or its fault found nothing to do", a.Call)
		}
	}
}

func (w *world) judgeBack(l string, c *hostCall, number int) {
	if number != w.of[l].taken {
		w.fail("the number", "the library gives %d back for %s, and it has taken in %d", number, c.what, w.of[l].taken)
	}
}
