package rolemailruns

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	firstWait  = 5 * time.Second // the shortest wait for an answer before a call goes again
	mostOpen   = 16
	pause      = 400 * time.Millisecond  // a call that goes again sooner did not wait
	lostWithin = 5500 * time.Millisecond // the word that a role is lost comes 5 seconds after superseded
	mostCalls  = 2000                    // far above any run of a sound client
)

func must(raw []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return raw
}

func readCall(verb string, body []byte) (role Role, epoch uint64, copyOf string, err error) {
	held := func(h native.HeldRole) { role, epoch = Role{h.Project, h.Role}, h.HolderEpoch }
	switch verb {
	case native.RoleCallVerbClaim:
		r, e := native.DecodeRoleClaimRequest(body)
		role, err = Role{r.Project, r.Role}, e
	case native.RoleCallVerbRead:
		r, e := native.DecodeRoleLeaseReadRequest(body)
		role, err = Role{r.Project, r.Role}, e
	case native.RoleCallVerbCatchup:
		r, e := native.DecodeRoleCatchupRequest(body)
		held(r.HeldRole)
		err = e
	case native.RoleCallVerbReceipt:
		r, e := native.DecodeRoleReceiptRequest(body)
		held(r.HeldRole)
		copyOf, err = r.Copy, e
	case native.RoleCallVerbRefuse:
		r, e := native.DecodeRoleRefuseRequest(body)
		held(r.HeldRole)
		copyOf, err = r.Copy, e
	case native.RoleCallVerbRelease:
		r, e := native.DecodeRoleReleaseRequest(body)
		held(r.HeldRole)
		err = e
	default:
		err = errors.New("no such call")
	}
	return role, epoch, copyOf, err
}

func brief(verb string, epoch uint64, copyOf string, body []byte) string {
	out := ""
	if epoch != 0 {
		out = fmt.Sprintf("epoch …%06d", epoch%1e9/1e3)
	}
	if copyOf != "" {
		out += " copy " + strings.TrimLeft(copyOf, "0")
	}
	if r, err := native.DecodeRoleCatchupRequest(body); verb == native.RoleCallVerbCatchup && err == nil {
		out += fmt.Sprintf(" after %d", r.After)
	}
	if r, err := native.DecodeRoleClaimRequest(body); verb == native.RoleCallVerbClaim && err == nil {
		out += " " + r.Mode
	}
	return out
}

func unavailable(verb string, after time.Duration) []byte {
	ms := uint64(after.Milliseconds())
	switch verb {
	case native.RoleCallVerbClaim:
		return must(native.EncodeRoleClaimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultUnavailable, RetryAfterMs: ms}))
	case native.RoleCallVerbRead:
		return must(native.EncodeRoleLeaseRead(native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: ms}))
	case native.RoleCallVerbCatchup:
		return must(native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultUnavailable, RetryAfterMs: ms}))
	}
	return must(native.EncodeRoleEndAnswer(native.RoleEndAnswer{Result: native.RoleEndResultUnavailable, RetryAfterMs: ms}))
}

// unreadable is an answer that a library cannot take: for a read of mail, a page that says more and
// goes no further, and for any other call an unknown result.
func unreadable(verb string, body []byte) []byte {
	if r, err := native.DecodeRoleCatchupRequest(body); verb == native.RoleCallVerbCatchup && err == nil && r.After > 0 {
		return must(native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, Next: r.After, More: true}))
	}
	return []byte(`{"protocol":1,"result":"a_later_word"}`)
}

// laterWord is a result that no decoder of today knows.
const laterWord = "a_later_word"

func result(raw []byte) (word string, retry time.Duration) {
	var a struct {
		Result string `json:"result"`
		Retry  uint64 `json:"retry_after_ms"`
	}
	_ = json.Unmarshal(raw, &a)
	return a.Result, time.Duration(a.Retry) * time.Millisecond
}

func asksWho(verb string) bool {
	return verb == native.RoleCallVerbClaim || verb == native.RoleCallVerbRead || verb == native.RoleCallVerbRelease
}

func (w *World) judgeCall(verb, l string, epoch uint64, copyOf, body string) {
	now := time.Now()
	_, repeats := w.unanswered[l][verb+copyOf]
	for _, m := range w.mail[l] {
		if m.copy.Copy == copyOf {
			w.inWork[m.name] = true
		}
	}
	if epoch != 0 && w.dead[fmt.Sprint(l, epoch)] {
		w.fail("epoch", "a %s of %s goes out for an epoch that was answered superseded", verb, l)
	}
	if w.ended {
		w.fail("the end", "a %s of %s goes out after the last heartbeat", verb, l)
	}
	if since, left := now.Sub(w.gaveUp[l]), w.leftOpen(l); verb == native.RoleCallVerbRelease && left != "" && since < w.bound && epoch == w.heard[l] {
		w.fail("the end", "role %s is released %v after the host gave it up, while %s is open", l, since, left)
	}
	if w.stopping && verb == native.RoleCallVerbRelease && w.wants[l] {
		w.fail("the end", "role %s is released at the program's end", l)
	}
	if verb == native.RoleCallVerbClaim && !w.beaten {
		w.fail("heartbeat first", "a claim of %s goes out before the first heartbeat of its connection", l)
	}
	if asksWho(verb) {
		if o, open := w.holdOpen[l]; open && now.Sub(o.at) < firstWait {
			w.fail("one at a time", "a %s of %s goes out while a %s has no answer", verb, l, o.body)
		}
		if w.up {
			w.holdOpen[l] = sent{verb, now, w.conn0()}
		}
	}
	if verb == native.RoleCallVerbCatchup {
		mark := fmt.Sprint(epoch)
		if o, open := w.mailOpen[l]; open && o.body == mark && now.Sub(o.at) < firstWait {
			w.fail("one at a time", "a second read of %s's mail goes out while one has no answer", l)
		}
		if w.up {
			w.mailOpen[l] = sent{mark, now, w.conn0()}
		}
	}
	wait := fmt.Sprint(verb, l, copyOf)
	if until := w.notUntil[wait]; now.Before(until) {
		w.fail("no spin", "a %s of %s goes again %.0f s before the wait that the service named", verb, l, until.Sub(now).Seconds())
	}
	causes := w.causes[l]
	if verb == native.RoleCallVerbClaim {
		causes = w.asks[l]
	}
	w.spin(verb+body, verb+" of "+l, causes)
	claims := verb == native.RoleCallVerbClaim && !repeats && !w.mayClaim[l]
	if verb == native.RoleCallVerbClaim {
		w.mayClaim[l] = false
		w.causes[l]++ // who holds the role can be asked again after it
	}
	if w.barred[l] && (claims || verb == native.RoleCallVerbCatchup) {
		w.fail("only what it may get", "a %s of %s goes out after a not_allowed for the present rights", verb, l)
	}
}

func (w *World) judgeBeat(end bool) {
	if w.ended && !end {
		w.fail("the end", "a heartbeat goes out after the last one")
	}
	w.ended = w.ended || end
	w.beaten = true
	for l := range w.data.World.Roles {
		w.asks[l]++
		w.causes[l]++ // each regular heartbeat brings a read of the holder
	}
	if w.causes[""] != w.beatCause {
		w.beats, w.beatCause = nil, w.causes[""]
	}
	if w.beats = append(w.beats, time.Now()); len(w.beats) > 3 {
		if w.beats = w.beats[1:]; time.Since(w.beats[0]) < pause {
			w.fail("no spin", "three heartbeats go out within %v", pause)
		}
	}
}

// spin finds a request that goes again without a pause, and with no cause since it last went.
func (w *World) spin(key, what string, causes int) {
	now := time.Now()
	last, went := w.went[key]
	used := last.used
	if went && now.Sub(last.at) < pause {
		if used == causes {
			w.fail("no spin", "the same %s goes again after %v, and nothing had moved", what, now.Sub(last.at))
		}
		used = causes
	}
	if !went || now.Sub(last.at) >= pause {
		used = last.seen // what came since it went before still allows one repeat
	}
	w.went[key] = going{at: now, used: used, seen: causes}
}

// moves notes a cause for role l to ask again at once: a reconnect, a new hold, new rights, a push,
// or a step forward. With no role named it is one for each role and for the heartbeat.
func (w *World) moves(l string) {
	w.causes[l]++
	if l == "" {
		for r := range w.data.World.Roles {
			w.begun[r]++
			w.causes[r]++
			w.asks[r]++
			w.mayClaim[r] = true
		}
	}
}

// conn0 names the present rights: a wait is for a call under the rights that made it.
func (w *World) conn0() string { return w.rights + w.rightsAt.String() }

func (w *World) judgeAnswer(verb, l, under string, epoch uint64, copyOf string, raw []byte, newest bool) {
	word, retry := result(raw)
	if newest && word != "" && word != laterWord && word != native.RoleEndResultUnavailable && word != native.RoleEndResultClaimAgain {
		if since, open := w.owed[l][verb+copyOf]; open && verb == native.RoleCallVerbCatchup && w.pushedAt[l].After(since) {
			w.causes[l]++ // a push during a read brings one read more
		}
		delete(w.owed[l], verb+copyOf)
	}
	if asksWho(verb) && w.holdOpen[l].rights == under {
		delete(w.holdOpen, l)
	}
	if verb == native.RoleCallVerbCatchup && w.mailOpen[l].rights == under && w.mailOpen[l].body == fmt.Sprint(epoch) {
		delete(w.mailOpen, l)
	}
	if verb == native.RoleCallVerbRelease && word != "" && word != native.RoleEndResultUnavailable {
		w.settled(l, "")
	}
	if under == w.conn0() && (word == native.RoleCatchupResultNotAllowed && verb == native.RoleCallVerbCatchup || strings.Contains(string(raw), `"reason":"not_allowed"`)) {
		w.barred[l] = true
	}
	w.judgeHolder(verb, l, raw)
	if (word == native.RoleEndResultClaimAgain || word == string(native.LeaseResultNoLease)) && time.Since(w.claimedAgain[l]) >= time.Minute {
		w.asks[l]++ // a claim that follows goes at once, and the next such one within a minute does not
		w.claimedAgain[l] = time.Now()
	}
	switch word {
	case native.RoleClaimResultHeld:
		if a, err := native.DecodeRoleClaimAnswer(raw); err == nil && a.HolderEpoch != w.heard[l] {
			w.heard[l] = a.HolderEpoch
			w.mayLose[l] = false
			w.noLease[l] = false
			w.steppedAt[l] = time.Now()
			w.forgetPages(l)
			w.moves(l)
		}
	case native.RoleCatchupResultPage:
		a, err := native.DecodeRoleCatchupAnswer(raw)
		if err == nil && a.Next > 0 {
			w.steppedAt[l] = time.Now()
			w.moves(l)
		}
		if err == nil && epoch == w.heard[l] && under == w.conn0() {
			for _, c := range a.Copies {
				w.brought[c.Copy] = true
			}
		}
	case native.RoleEndResultSuperseded:
		if mark := fmt.Sprint(l, epoch); w.supersededOf[l] != mark {
			w.supersededOf[l], w.supersededAt[l] = mark, time.Now()
		}
		w.mayLose[l] = true
		if newest {
			w.dead[fmt.Sprint(l, epoch)] = true
		}
		w.settled(l, "")
		if epoch == w.heard[l] && newest && !w.noLease[l] {
			w.forgetPages(l)
			out := w.out
			w.later(lostWithin, func() {
				w.mu.Lock()
				defer w.mu.Unlock()
				if out == w.out && epoch == w.heard[l] && w.told[l] == ToldHeld {
					w.fail("epoch", "5 seconds after a superseded, the host still takes role %s for held", l)
				}
			})
		}
	case native.RoleEndResultUnavailable:
		if under != w.conn0() || verb == native.RoleCallVerbCatchup && epoch != w.heard[l] {
			break // the library had given this call up
		}
		w.notUntil[fmt.Sprint(verb, l, copyOf)] = time.Now().Add(retry)
	case native.RoleEndResultClaimAgain:
		w.noLease[l] = w.noLease[l] || epoch == w.heard[l]
		if !w.wants[l] {
			w.settled(l, copyOf)
		}
	case native.RoleEndResultDone:
		w.steppedAt[l] = time.Now()
		w.moves(l)
		w.settled(l, copyOf)
	}
	w.say("     %s %s: %s", verb, l, word)
}

// judgeHolder notes that an answer lets the library tell the host of a loss.
func (w *World) judgeHolder(verb, l string, raw []byte) {
	var holder *native.RoleLeaseHolder
	switch verb {
	case native.RoleCallVerbClaim:
		a, err := native.DecodeRoleClaimAnswer(raw)
		if err != nil || a.Result != native.RoleClaimResultRefused || a.Reason != native.RoleClaimRefusalHeldByOther {
			return
		}
		holder = a.Holder
	case native.RoleCallVerbRead:
		a, err := native.DecodeRoleLeaseRead(raw)
		if err != nil || a.Result != native.LeaseResultLease {
			return
		}
		holder = a.Holder
	default:
		return
	}
	if holder == nil || holder.Session != w.out.env.Session {
		w.mayLose[l] = true
	}
}

// forgetPages is rule 9: from now on only a new read says what is unread.
func (w *World) forgetPages(l string) {
	w.begun[l]++
	for _, m := range w.mail[l] {
		delete(w.brought, m.copy.Copy)
	}
}

// settled takes a copy out of work; with no copy named, every one of the role.
func (w *World) settled(l, copyOf string) {
	for _, m := range w.mail[l] {
		if copyOf == "" || m.copy.Copy == copyOf {
			delete(w.inWork, m.name)
		}
	}
}

func gives(m *stored) bool { return m.kind != "broken" && m.kind != "newer" }

func (w *World) judgeHandle(l string, m *stored) {
	switch t := w.told[l]; {
	case t != ToldHeld:
		w.fail("epoch", "the host gets %s, but the last word on role %s was %q", m.name, l, t)
	case !gives(m):
		w.fail("only what it may get", "the host gets %s, which is %s", m.name, m.kind)
	case !w.sees(w.rights, l, m):
		w.fail("only what it may get", "the host gets %s, which the present rights do not see", m.name)
	case !w.brought[m.copy.Copy]:
		w.fail("only a new read", "the host gets %s, which no page brought in the present hold, connection and rights", m.name)
	case w.inWork[m.name]:
		w.fail("order", "%s comes back while its receipt has no answer", m.name)
	}
	if w.isOpen(l, m.name) {
		w.fail("order", "the host gets %s beside its open call", m.name)
	}
	for _, e := range w.mail[l] {
		if e == m {
			return
		}
		if !e.ended && !e.missed && gives(e) && w.sees(w.rights, l, e) && w.record[e.name] == "" && !w.isOpen(l, e.name) && !w.untaken[e.name] {
			w.fail("order", "the host gets %s before %s", m.name, e.name)
			return
		}
	}
}

// leftOpen names a message of the role that the host still has, or whose receipt has no answer.
func (w *World) leftOpen(l string) string {
	for _, m := range w.mail[l] {
		if w.isOpen(l, m.name) || w.inWork[m.name] {
			return m.name
		}
	}
	return ""
}

func (w *World) isOpen(l, what string) bool {
	return slices.ContainsFunc(w.open[l], func(c *hostCall) bool { return c.what == what })
}

// judgeStart: a call carries how many "not now"s the library had taken in. The first that carries a new
// one starts 5 seconds after the last answer, once no later call than the one put off is open.
func (w *World) judgeStart(l string, c *hostCall) {
	if c.number != w.taken[l] {
		w.fail("the number", "%s carries %d, and the library has taken in %d", c.what, c.number, w.taken[l])
	}
	if w.taken[l] == w.carried[l] {
		return
	}
	w.carried[l] = w.taken[l]
	later := slices.ContainsFunc(w.open[l], func(x *hostCall) bool { return x.place > w.offs[l] })
	if rest := time.Since(w.lastOff[l]); later || rest < firstWait {
		w.fail("order", "the host gets %s %v after the last answer to what it put off, with a later call open: %v", c.what, rest, later)
	}
	delete(w.offs, l)
}

// judgeTaken notes an answer that the library takes in now.
func (w *World) judgeTaken(l string, c *hostCall, a Answer) {
	delete(w.untaken, c.what)
	first, off := w.offs[l]
	if a == NotNow {
		w.taken[l]++
		if !off || c.place < first {
			w.offs[l] = c.place
		}
		for _, m := range w.mail[l] {
			if m.name == c.what && c.begun != w.begun[l] {
				delete(w.brought, m.copy.Copy) // only a new read brings it again
			}
		}
	}
	if a == NotNow || off && c.place > first {
		w.lastOff[l] = time.Now()
	}
}

// judgeShown is the host's own rule: it shows nothing past a message that it has put off.
func (w *World) judgeShown(l string, m *stored) {
	delete(w.waits, m.name)
	for _, e := range w.mail[l] {
		if e == m {
			return
		}
		if w.waits[e.name] && !e.missed && !e.ended && w.record[e.name] == "" && w.sees(w.rights, l, e) {
			w.fail("the number", "the host shows %s past %s, which it has put off", m.name, e.name)
		}
	}
}

func (w *World) judgeGap(l string, at uint64) {
	if t := w.told[l]; t != ToldHeld {
		w.fail("epoch", "the host gets a gap, but the last word on role %s was %q", l, t)
	}
	if w.saved[l] >= at && w.savedIn[l] == w.out.env.Process {
		w.fail("order", "the host gets a gap of %s again that it has saved", l)
	}
}

func (w *World) judgeEnd(verb string, m *stored) {
	switch {
	case verb == native.RoleCallVerbReceipt && w.record[m.name] != Handled:
		w.fail("no loss", "a receipt ends %s, and the host has no record of it", m.name)
	case verb == native.RoleCallVerbRefuse && m.kind != "broken" && w.record[m.name] != Never:
		w.fail("no loss", "a refusal ends %s, which is %s, and the host did not refuse it", m.name, m.kind)
	}
}

func (w *World) mine(l string) bool {
	x := w.leases[l]
	return x != nil && !x.released && !x.handedBack && w.out != nil && x.session == w.out.env.Session && x.process == w.out.env.Process
}

func (w *World) judgeTold(l string, t Told) {
	if t == ToldHeld {
		return
	}
	w.settled(l, "")
	if t == ToldLost && !w.mayLose[l] {
		w.fail("epoch", "the host is told that role %s is lost, and no answer has said so", l)
	}
	if x := w.leases[l]; t == ToldLost && w.told[l] == ToldHeld && x != nil && !x.released && x.session == w.out.env.Session && x.process != w.out.env.Process && w.live(x) && time.Since(w.supersededAt[l]) < lostWithin-time.Second {
		w.fail("epoch", "the host is told that role %s is lost, and another process of its session has it", l)
	}
	if t == ToldLost && w.told[l] == ToldHeld && w.mine(l) && w.heard[l] == w.leases[l].epoch {
		w.fail("epoch", "the host is told that role %s is lost, and the service has the session as its holder", l)
	}
}

func (w *World) judgeQuiet() {
	for l := range w.data.World.Roles {
		if strings.HasSuffix(w.run.Stuck, " "+l) {
			continue // this role stays broken for ever, and the other one has to finish
		}
		x := w.leases[l]
		other := x != nil && !x.released && x.session == otherSession
		want := w.wants[l] && w.sees(w.rights, l, nil) && !other && w.told[l] != ToldLost
		switch held := w.told[l] == ToldHeld; {
		case want && !w.mine(l):
			w.fail("at the end", "the host wants role %s and nobody else holds it, and the session does not hold it", l)
		case want && !held:
			w.fail("at the end", "the session holds role %s, and its host was last told %q", l, w.told[l])
		case !want && w.mine(l):
			w.fail("at the end", "the session still holds role %s, which it should not", l)
		case !want && w.wants[l] && held:
			w.fail("at the end", "the host still takes role %s for held", l)
		}
		if !want {
			continue
		}
		for _, m := range w.mail[l] {
			switch {
			case !w.sees(w.rights, l, m) || m.ended && m.kind != "newer":
			case m.kind == "newer" && m.ended:
				w.fail("no loss", "%s is newer than the library knows, and it is gone", m.name)
			case m.kind == "newer":
			default:
				w.fail("at the end", "%s (%s) is still in the mailbox; the host's record of it is %q", m.name, m.kind, w.record[m.name])
			}
		}
		if w.gapAt[l] > w.saved[l] {
			w.fail("at the end", "the host has not saved the last gap of role %s", l)
		}
	}
	if w.run.Stuck != "" && !w.hits[w.run.Stuck] {
		w.fail("the run", "no %q went out, so none stayed without an answer", w.run.Stuck)
	}
	for _, a := range w.run.Faults {
		if len(w.run.Faults) == 1 && !w.hits[a.Call] {
			w.fail("the run", "the call %q never went out, so the fault did not happen", a.Call)
		}
	}
}
