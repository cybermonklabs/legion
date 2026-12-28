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
	firstWait       = 5 * time.Second
	mostOpen        = 16
	pause           = 400 * time.Millisecond
	lostWithin      = 5500 * time.Millisecond
	beatWithin      = 40 * time.Second
	longestBeatWait = 30 * time.Second
	endWithin       = 10 * time.Second
	readWithin      = 10 * time.Second
	soonWithin      = time.Second
	mostCalls       = 2000
)

func must(raw []byte, err error) []byte {
	if err != nil {
		panic(err)
	}
	return raw
}

func readsAfter(verb string, body []byte) uint64 {
	if verb != native.RoleCallVerbCatchup {
		return 0
	}
	r, _ := native.DecodeRoleCatchupRequest(body)
	return r.After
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

func unreadable(verb string, body []byte) []byte {
	if r, err := native.DecodeRoleCatchupRequest(body); verb == native.RoleCallVerbCatchup && err == nil && r.After > 0 {
		return must(native.EncodeRoleCatchupAnswer(native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, Next: r.After, More: true}))
	}
	return []byte(`{"protocol":1,"result":"a_later_word"}`)
}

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

func (w *world) judgeCall(verb, l string, epoch uint64, copyOf, body string) {
	now := time.Now()
	_, repeats := w.of[l].unanswered[verb+copyOf]
	if epoch != 0 && epoch == w.of[l].mayHear {
		w.hears(l, epoch)
	}
	for _, m := range w.of[l].mail {
		if m.copy.Copy == copyOf {
			w.ends[m.name] = epoch
		}
	}
	if epoch != 0 && w.dead[fmt.Sprint(l, epoch)] {
		w.fail("epoch", "a %s of %s goes out for an epoch that was answered superseded", verb, l)
	}
	if w.ended {
		w.fail("the end", "a %s of %s goes out after the last heartbeat", verb, l)
	}
	if since, left := now.Sub(w.of[l].gaveUp), w.leftOpen(l); verb == native.RoleCallVerbRelease && left != "" && since < w.bound && epoch == w.of[l].heard && !w.of[l].barred && !w.of[l].noLease {
		w.fail("the end", "role %s is released %v after the host gave it up, while %s is open", l, since, left)
	}
	if m := w.unsent(l, epoch); verb == native.RoleCallVerbRelease && epoch == w.of[l].heard && m != "" && !w.of[l].barred {
		w.fail("the end", "role %s is released, and no receipt or refusal of %s went out for the epoch that goes", l, m)
	}
	if verb == native.RoleCallVerbRelease {
		w.of[l].goes = epoch
		if r, err := native.DecodeRoleReleaseRequest([]byte(body)); err == nil && !repeats && epoch == w.of[l].heard && !w.of[l].wanted && !w.of[l].gone && !w.of[l].barred && w.of[l].handsBack != (r.Mode == native.RoleReleaseModeHandBack) {
			w.fail("the end", "role %s goes by %s, and the host handed it back: %v", l, r.Mode, w.of[l].handsBack)
		}
	}
	if w.stopping && verb == native.RoleCallVerbRelease && w.of[l].wanted {
		w.fail("the end", "role %s is released at the program's end", l)
	}
	if verb == native.RoleCallVerbClaim && !w.beaten {
		w.fail("heartbeat first", "a claim of %s goes out before the first heartbeat of its connection", l)
	}
	if asksWho(verb) {
		if o := w.of[l].holdOpen; o != nil && now.Sub(o.at) < firstWait {
			w.fail("one at a time", "a %s of %s goes out while a %s has no answer", verb, l, o.body)
		}
		if w.up {
			w.of[l].holdOpen = &sent{verb, now, w.conn0()}
		}
	}
	if verb == native.RoleCallVerbCatchup {
		mark := fmt.Sprint(epoch)
		if readsAfter(verb, []byte(body)) == 0 {
			w.readsAnew(l)
			w.of[l].readFor = w.reconnects
		}
		if o := w.of[l].mailOpen; o != nil && o.body == mark && now.Sub(o.at) < firstWait {
			w.fail("one at a time", "a second read of %s's mail goes out while one has no answer", l)
		}
		if w.up {
			w.of[l].mailOpen = &sent{mark, now, w.conn0()}
		}
	}
	wait := fmt.Sprint(verb, l, copyOf)
	if until := w.notUntil[wait]; now.Before(until) {
		w.fail("no spin", "a %s of %s goes again %.0f s before the wait that the service named", verb, l, until.Sub(now).Seconds())
	}
	causes := w.of[l].causes
	if verb == native.RoleCallVerbClaim {
		causes = w.of[l].asks
	}
	w.spin(verb+body, verb+" of "+l, causes)
	claims := verb == native.RoleCallVerbClaim && !repeats && !w.of[l].mayClaim
	if verb == native.RoleCallVerbClaim {
		if w.of[l].lost && w.of[l].asked == "" && !repeats {
			w.fail("epoch", "a claim of %s goes out, the host was told that the role is lost, and has not asked for it again", l)
		}
		if req, _ := native.DecodeRoleClaimRequest([]byte(body)); w.of[l].asked != native.RoleClaimModeHard || req.Mode == native.RoleClaimModeHard {
			w.of[l].lost, w.of[l].asked = false, ""
		}
		w.of[l].mayClaim = false
		w.of[l].causes++
	}
	if w.of[l].barred && (claims || verb == native.RoleCallVerbCatchup) {
		w.fail("only what it may get", "a %s of %s goes out after a not_allowed for the present rights", verb, l)
	}
}

func (w *world) goneAfter(within time.Duration) {
	out, conn, stands := w.out, w.conn, w.up && w.beaten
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
		if first {
			w.judgeSoon(l)
			w.judgeRead(l)
		}
	}
	if w.reconnects != w.beatCause {
		w.beats, w.beatCause, w.beatNot = nil, w.reconnects, time.Time{}
	}
	if until := time.Until(w.beatNot); until > 0 && !end {
		w.fail("heartbeat again", "a heartbeat goes again %v before the wait that the service named", until)
	}
	w.beatNot = time.Time{}
	if w.beats = append(w.beats, time.Now()); len(w.beats) > 3 {
		if w.beats = w.beats[1:]; time.Since(w.beats[0]) < pause {
			w.fail("no spin", "three heartbeats go out within %v", pause)
		}
	}
}

// judgeAgain wants a heartbeat that got no answer to be followed by another one, and so the first end.
func (w *world) judgeAgain(o *Outside, end, first bool) {
	at, conn, limit, what := time.Now(), w.conn, beatWithin, "heartbeat"
	if end {
		limit, what = endWithin, "end"
		if !w.goneAt.IsZero() {
			limit = time.Until(w.goneAt) - time.Millisecond
		}
	}
	w.beatOwed = true
	if !w.up || end && !first {
		return
	}
	w.later(limit, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if o == w.out && conn == w.conn && w.beatOwed && w.beatAt.Equal(at) && (end || !w.stopping) {
			w.fail("heartbeat again", "the %s without an answer has not gone again after %v", what, limit)
		}
	})
}

// readsAnew notes that what an earlier page brought may be left to a new read from the start.
func (w *world) readsAnew(l string) {
	for _, m := range w.of[l].mail {
		delete(w.ready, m.copy.Copy)
	}
}

func (w *world) named(l string, m *stored) bool {
	now := time.Now()
	return now.Before(w.mayWait[fmt.Sprint(native.RoleCallVerbReceipt, l, m.copy.Copy)]) || now.Before(w.mayWait[fmt.Sprint(native.RoleCallVerbRefuse, l, m.copy.Copy)])
}

func (w *world) holds(l string) bool {
	r := w.of[l]
	return w.up && w.beaten && r.told == ToldHeld && r.wanted && !r.noLease && !r.unsure && !r.barred && !w.dead[fmt.Sprint(l, r.heard)]
}

func (w *world) waiting(l string) string {
	r := w.of[l]
	if !w.holds(l) || w.stopping || r.putOffAt != nil || r.mailOpen != nil || len(r.open)+r.onWay >= mostOpen {
		return ""
	}
	for _, m := range r.mail {
		if gives(m) && !m.ended && !m.missed && w.sees(w.rights, l, m) && w.record[m.name] == "" && !w.isOpen(l, m.name) {
			if !w.brought[m.copy.Copy] || !w.ready[m.copy.Copy] || w.untaken[m.name] || w.owes(m.name) {
				return ""
			}
			return m.name
		}
	}
	return ""
}

// judgeSoon wants what can go on now to go on, whatever else waits.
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
		if out != w.out || reconnects != w.reconnects || heard != w.of[l].heard || !w.holds(l) || w.ended {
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

// judgeRead wants the mail of a held role to be read from its start on a new connection.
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
		if time.Now().After(w.mayWait[fmt.Sprint(native.RoleCallVerbCatchup, l, "")]) {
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
	last, went := w.went[key]
	if went && now.Sub(last.at) < pause && last.used == causes {
		w.failUnlessBeat(last.at.Add(-time.Millisecond), fmt.Sprintf("the same %s goes again after %v, and nothing had moved", what, now.Sub(last.at)))
	}
	w.went[key] = going{at: now, used: causes}
}

func (w *world) moves(l string) { w.of[l].causes++ }

func (w *world) movesAll() {
	w.reconnects++
	for _, r := range w.of {
		r.begun++
		r.causes++
		r.asks++
		r.mayClaim = true
	}
}

func (w *world) conn0() string { return w.rights + w.rightsAt.String() }

func (w *world) judgeAnswer(verb, l, under string, epoch uint64, copyOf string, after uint64, raw []byte, newest bool) {
	word, retry := result(raw)
	if newest && word != "" && word != laterWord && word != native.RoleEndResultUnavailable && word != native.RoleEndResultClaimAgain {
		if since, open := w.of[l].owed[verb+copyOf]; open && verb == native.RoleCallVerbCatchup && w.of[l].pushedAt.After(since) {
			w.of[l].causes++
		}
		delete(w.of[l].owed, verb+copyOf)
	}
	if o := w.of[l].holdOpen; asksWho(verb) && o != nil && o.rights == under {
		w.of[l].holdOpen = nil
	}
	if o := w.of[l].mailOpen; verb == native.RoleCallVerbCatchup && o != nil && o.rights == under && o.body == fmt.Sprint(epoch) {
		w.of[l].mailOpen = nil
	}
	if verb == native.RoleCallVerbRelease && word != "" && word != native.RoleEndResultUnavailable {
		w.of[l].gone = w.of[l].gone || word != laterWord
		w.settled(l, "")
	}
	stands := newest && under == w.conn0()
	counts := stands
	switch verb {
	case native.RoleCallVerbCatchup:
		counts = stands && epoch == w.of[l].heard && !w.of[l].noLease
	case native.RoleCallVerbReceipt, native.RoleCallVerbRefuse:
		counts = stands && slices.ContainsFunc(w.of[l].mail, func(m *stored) bool { return m.copy.Copy == copyOf && w.owes(m.name) })
	}
	if counts && (word == native.RoleCatchupResultNotAllowed && verb == native.RoleCallVerbCatchup || strings.Contains(string(raw), `"reason":"not_allowed"`)) {
		w.of[l].barred = true
	}
	w.judgeHolder(verb, l, raw)
	if (word == native.RoleEndResultClaimAgain || word == string(native.LeaseResultNoLease)) && time.Since(w.of[l].claimedAgain) >= time.Minute {
		w.of[l].asks++
		w.of[l].claimedAgain = time.Now()
	}
	if verb == native.RoleCallVerbRead && word == string(native.LeaseResultNoLease) {
		w.of[l].unsure = true
	}
	switch word {
	case native.RoleClaimResultHeld:
		if a, err := native.DecodeRoleClaimAnswer(raw); err == nil && newest {
			w.hears(l, a.HolderEpoch)
		} else if err == nil {
			w.of[l].mayHear = a.HolderEpoch
		}
	case native.RoleCatchupResultPage:
		a, err := native.DecodeRoleCatchupAnswer(raw)
		if err == nil && a.Next > after {
			w.of[l].steppedAt = time.Now()
			w.moves(l)
		}
		if err == nil && epoch == w.of[l].heard && under == w.conn0() {
			for _, c := range a.Copies {
				w.brought[c.Copy] = true
				w.ready[c.Copy] = w.ready[c.Copy] || counts
			}
			if counts {
				w.judgeSoon(l)
			}
		}
	case native.RoleEndResultSuperseded:
		if mark := fmt.Sprint(l, epoch); w.of[l].supersededOf != mark {
			w.of[l].supersededOf, w.of[l].supersededAt = mark, time.Now()
		}
		w.of[l].mayLose = true
		if stands {
			w.dead[fmt.Sprint(l, epoch)] = true
		}
		w.settled(l, "")
		if epoch == w.of[l].heard && counts && !w.of[l].noLease {
			w.forgetPages(l)
			out := w.out
			w.later(lostWithin, func() {
				w.mu.Lock()
				defer w.mu.Unlock()
				if out == w.out && epoch == w.of[l].heard && w.of[l].told == ToldHeld {
					w.fail("epoch", "5 seconds after a superseded, the host still takes role %s for held", l)
				}
			})
		}
	case native.RoleEndResultUnavailable:
		if counts {
			w.notUntil[fmt.Sprint(verb, l, copyOf)] = time.Now().Add(retry)
			w.mayWait[fmt.Sprint(verb, l, copyOf)] = time.Now().Add(max(retry, time.Second) * 5 / 4)
		}
	case native.RoleEndResultClaimAgain:
		w.of[l].noLease = w.of[l].noLease || epoch == w.of[l].heard
		if !w.of[l].wanted {
			w.settled(l, copyOf)
		}
	case native.RoleEndResultDone:
		w.of[l].steppedAt = time.Now()
		w.moves(l)
		w.settled(l, copyOf)
	}
	w.say("     %s %s: %s", verb, l, word)
}

// hears notes the epoch that the library goes on with.
func (w *world) hears(l string, epoch uint64) {
	if epoch == w.of[l].heard {
		return
	}
	w.of[l].newerTold = 0
	w.of[l].heard = epoch
	w.of[l].mayLose = false
	w.of[l].noLease, w.of[l].unsure = false, false
	w.of[l].steppedAt = time.Now()
	w.forgetPages(l)
	w.moves(l)
	w.judgeSoon(l)
}

func (w *world) judgeHolder(verb, l string, raw []byte) {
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
	switch {
	case holder == nil || holder.Session != w.out.env.Session:
		w.of[l].mayLose = true
	case holder.ClientInstanceID != w.out.env.Process && holder.HolderState == native.HolderLive:
		w.of[l].mayLose = false
	case holder.ClientInstanceID == w.out.env.Process && verb == native.RoleCallVerbRead && w.of[l].lost && w.of[l].asked == "":
		w.judgeLate(l)
	}
}

// judgeLate wants the release of a lease that a late claim brought for a role that the host has heard is lost.
func (w *world) judgeLate(l string) {
	x, out, conn := w.of[l].lease, w.out, w.conn
	w.later(firstWait, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if out != w.out || conn != w.conn || !w.up || x != w.of[l].lease || x == nil || x.released || !w.of[l].lost || w.of[l].asked != "" {
			return
		}
		if w.of[l].goes != x.epoch {
			w.fail("epoch", "role %s is lost for the host, a late claim has made the session its holder, and no release has gone out for %v", l, firstWait)
		}
	})
}

func (w *world) forgetPages(l string) {
	w.of[l].begun++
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

func (w *world) judgeHandle(l string, m *stored) {
	switch t := w.of[l].told; {
	case t != ToldHeld:
		w.fail("epoch", "the host gets %s, but the last word on role %s was %q", m.name, l, t)
	case !gives(m):
		w.fail("only what it may get", "the host gets %s, which is %s", m.name, m.kind)
	case !w.sees(w.rights, l, m):
		w.fail("only what it may get", "the host gets %s, which the present rights do not see", m.name)
	case !w.brought[m.copy.Copy]:
		w.fail("only a new read", "the host gets %s, which no page brought in the present hold, connection and rights", m.name)
	case w.owes(m.name):
		w.fail("order", "%s comes back while its receipt or refusal is not settled", m.name)
	}
	if w.isOpen(l, m.name) {
		w.fail("order", "the host gets %s beside its open call", m.name)
	}
	for _, e := range w.of[l].mail {
		if e == m {
			return
		}
		if !e.ended && !e.missed && gives(e) && w.sees(w.rights, l, e) && w.record[e.name] == "" && !w.isOpen(l, e.name) && !w.untaken[e.name] {
			w.fail("order", "the host gets %s before %s", m.name, e.name)
			return
		}
	}
}

func (w *world) leftOpen(l string) string {
	for _, m := range w.of[l].mail {
		if w.isOpen(l, m.name) || w.owes(m.name) {
			return m.name
		}
	}
	return ""
}

func (w *world) unsent(l string, epoch uint64) string {
	for _, m := range w.of[l].mail {
		if last, owes := w.ends[m.name]; owes && last != epoch && !m.ended && !w.isOpen(l, m.name) && !w.named(l, m) {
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

func (w *world) judgeStart(l string, c *hostCall) {
	if c.number != w.of[l].taken {
		w.fail("the number", "%s carries %d, and the library has taken in %d", c.what, c.number, w.of[l].taken)
	}
	if w.of[l].taken == w.of[l].carried {
		return
	}
	w.of[l].carried = w.of[l].taken
	first := w.of[l].putOffAt
	later := slices.ContainsFunc(w.of[l].open, func(x *hostCall) bool { return first != nil && x.place > *first })
	if rest := time.Since(w.of[l].lastOff); later || rest < firstWait {
		w.fail("order", "the host gets %s %v after the last answer to what it put off, with a later call open: %v", c.what, rest, later)
	}
	w.of[l].putOffAt = nil
}

func (w *world) judgeTaken(l string, c *hostCall, a Answer) {
	delete(w.untaken, c.what)
	first := w.of[l].putOffAt
	if a == NotNow {
		w.of[l].taken++
		if first == nil || c.place < *first {
			w.of[l].putOffAt = &c.place
		}
		for _, m := range w.of[l].mail {
			if m.name == c.what && c.begun != w.of[l].begun {
				delete(w.brought, m.copy.Copy)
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
	if a == NotNow || first != nil && c.place > *first {
		w.of[l].lastOff = time.Now()
	}
	w.later(0, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.judgeSoon(l)
	})
}

func (w *world) judgeShown(l string, m *stored) {
	delete(w.waits, m.name)
	for _, e := range w.of[l].mail {
		if e == m {
			return
		}
		if w.waits[e.name] && !e.missed && !e.ended && w.record[e.name] == "" && w.sees(w.rights, l, e) {
			w.fail("the number", "the host shows %s past %s, which it has put off", m.name, e.name)
		}
	}
}

func (w *world) judgeGap(l, key string, at uint64) {
	if t := w.of[l].told; t != ToldHeld {
		w.fail("epoch", "the host gets a gap, but the last word on role %s was %q", l, t)
	}
	if w.of[l].saved >= at && w.of[l].savedIn == w.out.env.Process {
		w.fail("order", "the host gets a gap of %s again that it has saved", l)
	}
	if w.isOpen(l, key) {
		w.fail("order", "the host gets a gap of %s beside its open call", l)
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
	w.of[l].lost = t == ToldLost
	if t == ToldHeld {
		return
	}
	w.settled(l, "")
	if x := w.of[l].lease; t == ToldLost && x != nil && !x.released && x.process == w.out.env.Process && x.session != w.out.env.Session {
		w.fail("epoch", "the host is told that role %s is lost, and the last session of its own process has it", l)
	}
	if t == ToldPending && w.of[l].barred {
		w.fail("only what it may get", "the host is told that role %s is pending, and the present rights do not allow it", l)
	}
	if t == ToldLost && !w.of[l].mayLose {
		w.fail("epoch", "the host is told that role %s is lost, and no answer has said so", l)
	}
	if x := w.of[l].lease; t == ToldLost && w.of[l].told == ToldHeld && x != nil && !x.released && x.session == w.out.env.Session && x.process != w.out.env.Process && w.live(x) && time.Since(w.of[l].supersededAt) < lostWithin-time.Second {
		w.fail("epoch", "the host is told that role %s is lost, and another process of its session has it", l)
	}
	if t == ToldLost && w.of[l].told == ToldHeld && w.mine(l) && w.of[l].heard == w.of[l].lease.epoch {
		w.fail("epoch", "the host is told that role %s is lost, and the service has the session as its holder", l)
	}
}

func (w *world) judgeQuiet() {
	for l := range w.data.World.Roles {
		if strings.HasSuffix(w.run.Stuck, " "+l) {
			continue
		}
		x := w.of[l].lease
		other := x != nil && !x.released && x.session == otherSession
		want := w.of[l].wanted && w.sees(w.rights, l, nil) && !other && w.of[l].told != ToldLost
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
			case !w.sees(w.rights, l, m) || m.ended && m.kind != "newer":
			case m.kind == "newer" && m.ended:
				w.fail("no loss", "%s is newer than the library knows, and it is gone", m.name)
			case m.kind == "newer":
			default:
				w.fail("at the end", "%s (%s) is still in the mailbox; the host's record of it is %q", m.name, m.kind, w.record[m.name])
			}
		}
		if w.of[l].gapAt > w.of[l].saved {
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
