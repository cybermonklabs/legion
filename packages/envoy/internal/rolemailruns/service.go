package rolemailruns

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type lease struct {
	session, process string
	epoch            uint64
	rights           string
	released         bool
	handedBack       bool
	// unseen says that the caller may not see the session: a read says no_lease, and a refusal names nobody.
	unseen     bool
	at, backAt time.Time
}

type stored struct {
	name, kind string
	number     int
	copy       native.RoleMailCopy
	ended      bool
	missed     bool
	losses     uint64
	isLost     bool
}

const lossBits = 40

func placeAfter(losses, seq uint64) uint64 { return losses<<lossBits | seq }

func (m *stored) at() uint64 { return placeAfter(m.losses, m.copy.Seq) }

func (w *world) losesMail(l string, next uint64) {
	r := w.of[l]
	for _, m := range r.mail {
		m.isLost = m.isLost || !m.ended
	}
	r.losses, r.next, r.gapAt = r.losses+1, next, uint64(time.Now().UnixMilli())
	r.lossesAt[r.gapAt] = r.losses
}

func (w *world) push(l string) {
	x := w.of[l].lease
	if w.real != nil || x == nil || x.released || x.session == otherSession || !w.live(x) {
		return
	}
	gap := time.Since(time.UnixMilli(int64(w.of[l].gapAt))) < gapPushes
	if !gap && !slices.ContainsFunc(w.of[l].mail, func(m *stored) bool { return !m.ended && !m.isLost && w.sees(x.rights, l, m) }) {
		return
	}
	body, _ := json.Marshal(map[string]any{"protocol": 1, "role": w.Named(l).Name, "holder_epoch": x.epoch})
	w.sendPush(l, x.rights, body)
}

func (w *world) sendPush(l, rights string, body []byte) {
	f := w.fault("push", l)
	conn, out, client := w.conn, w.out, w.client
	w.later(w.data.World.AnswerAfter.d()/2, func() {
		w.mu.Lock()
		ok := w.up && conn == w.conn && rights == w.rights && out == w.out && !w.meets(f, "push_lost")
		if ok {
			w.say("push %s", l)
			w.of[l].pushedAt = time.Now()
			w.moves(l)
		}
		w.mu.Unlock()
		if ok {
			client.Push(body)
		}
	})
}

func (w *world) state(x *lease) native.HolderState {
	at, stands := w.beat[x.session+x.process]
	switch age := time.Since(at); {
	case x.session == otherSession && !w.otherGone:
		return native.HolderLive
	case x.session == otherSession, !stands, age > goneAfter:
		return native.HolderGone
	case age > w.data.World.LiveFor.d():
		return native.HolderUnresponsive
	}
	return native.HolderLive
}

func (w *world) live(x *lease) bool { return w.state(x) == native.HolderLive }

func (w *world) noneHolds(x *lease) bool {
	return x == nil || x.released || x.handedBack && time.Since(x.backAt) >= w.data.World.LiveFor.d()
}

func (w *world) keeps(x *lease, previous, process string) bool {
	return !w.noneHolds(x) && w.live(x) && !(x.session == previous && x.process == process)
}

func (w *world) writes(l string, x *lease) {
	w.of[l].lease = x
	w.of[l].written = append(w.of[l].written, *x)
}

func (w *world) comesBack(l string, isOwn bool) {
	r := w.of[l]
	for _, x := range slices.Backward(r.written) {
		if own := x.session == w.session() && x.process == w.out.env.Process; own != isOwn || x.handedBack || r.lease != nil && x.epoch == r.lease.epoch && !r.lease.released && !r.lease.handedBack {
			continue
		}
		if r.lease = &x; w.real != nil {
			w.real.LeaseBack(w.Named(l), x.epoch)
			w.looks()
		}
		if isOwn {
			r.goes, r.gone = 0, 0
		}
		delete(w.dead, fmt.Sprint(l, x.epoch))
		w.moves(l)
		if isOwn && len(w.run.Faults) == 0 && w.run.Stuck == "" {
			w.judgeSlowLook(l, r.lease)
		}
		return
	}
}

func (w *world) nextEpoch() uint64 {
	w.lastEpoch = max(w.lastEpoch+1, uint64(time.Now().UnixMicro()))
	return w.lastEpoch
}

func (w *world) serve(c call, env Env, rights string, sentAt time.Time, misses func(*stored) bool) []byte {
	if w.real != nil {
		return w.askReal(c, env.Session, rights, sentAt)
	}
	now, l := time.Now(), c.l
	x := w.of[l].lease
	ends := func(result string) []byte {
		raw, err := native.EncodeRoleEndAnswer(native.RoleEndAnswer{Result: result})
		return must(raw, err)
	}
	holder := func() *native.RoleLeaseHolder {
		if x.unseen {
			return nil
		}
		return &native.RoleLeaseHolder{Session: x.session, ClientInstanceID: x.process, HolderState: w.state(x), HandedBack: x.handedBack}
	}
	mine := x != nil && !x.released && x.session == env.Session && x.epoch == c.epoch
	switch c.verb {
	case native.RoleCallVerbClaim:
		a := native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther}
		same := !w.noneHolds(x) && x.session == env.Session && x.process == c.process
		forced := c.mode == native.RoleClaimModeHard
		switch {
		case !w.sees(rights, l, nil):
			a.Reason = native.RoleClaimRefusalNotAllowed
		case now.Before(w.claimsWait):
			return unavailable(c.verb, w.claimsWait.Sub(now))
		case now.Before(w.ownUntil):
			a.Holder = &native.RoleLeaseHolder{Session: env.Session, ClientInstanceID: c.process, HolderState: native.HolderLive}
		case same && !x.handedBack:
			x.rights = rights
			a = native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: x.epoch}
		case !w.noneHolds(x) && !same && (forced && c.ifEpoch != nil && *c.ifEpoch != x.epoch || !forced && w.keeps(x, c.previous, c.process)):
			a.Holder = holder()
		default:
			w.judgeForce(c, x, sentAt)
			x = &lease{session: env.Session, process: c.process, epoch: w.nextEpoch(), rights: rights, at: now}
			w.writes(l, x)
			a = native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: x.epoch}
			if now.Before(w.leasesLost) {
				w.of[l].lease = nil
			}
		}
		w.say("     claim %s: %s %s", l, a.Result, a.Reason)
		return must(native.EncodeRoleClaimAnswer(a))
	case native.RoleCallVerbRead:
		a := native.RoleLeaseRead{Result: native.LeaseResultNoLease}
		switch {
		case !w.sees(rights, l, nil) && (w.noneHolds(x) || x.session != env.Session):
			a.Result = native.LeaseResultNotAllowed
		case x != nil && w.noneHolds(x):
			a = native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: x.epoch}
		case x != nil && !x.unseen:
			a = native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: x.epoch, Holder: holder()}
		}
		return must(native.EncodeRoleLeaseRead(a))
	case native.RoleCallVerbCatchup:
		a := native.RoleCatchupAnswer{Result: native.RoleCatchupResultPage, Next: c.after, GapAt: w.of[l].gapAt}
		switch {
		case !w.sees(rights, l, nil):
			a = native.RoleCatchupAnswer{Result: native.RoleCatchupResultNotAllowed}
		case x == nil:
			a = native.RoleCatchupAnswer{Result: native.RoleCatchupResultClaimAgain}
		case !mine:
			a = native.RoleCatchupAnswer{Result: native.RoleCatchupResultSuperseded}
		default:
			looked, asked := 0, false
			for _, m := range w.of[l].mail {
				if m.ended || m.isLost || m.copy.Seq <= c.after {
					continue
				}
				if looked == w.data.World.PageLooksAt {
					a.More = true
					break
				}
				looked++
				a.Next = m.copy.Seq
				if !w.sees(rights, l, m) {
					continue
				}
				if !asked && !w.isNewGap(l, a.GapAt, c.after) && len(w.brought[m.copy.Copy]) == 0 && !w.isOpen(l, m.name) && !w.owes(m.name) && w.record[m.name] == "" {
					asked = true
					if misses(m) {
						continue
					}
				}
				given := m.copy
				given.Repeat = given.FirstAt < uint64(x.at.UnixMilli())
				a.Copies = append(a.Copies, given)
			}
		}
		return must(native.EncodeRoleCatchupAnswer(a))
	case native.RoleCallVerbRelease:
		switch {
		case x == nil:
			return ends(native.RoleEndResultClaimAgain)
		case !mine:
			return ends(native.RoleEndResultSuperseded)
		case c.mode == native.RoleReleaseModeHandBack:
			if !x.handedBack {
				x.handedBack, x.backAt = true, now
			}
		default:
			x.released = true
		}
		return ends(native.RoleEndResultDone)
	}
	switch {
	case x == nil:
		return ends(native.RoleEndResultClaimAgain)
	case !mine:
		return ends(native.RoleEndResultSuperseded)
	}
	for _, m := range w.of[l].mail {
		if m.copy.Copy == c.copyOf && !m.ended && w.sees(rights, l, m) {
			m.ended = true
			w.say("     %s ends by a %s", m.name, c.verb)
			w.judgeEnd(c.verb, m)
		}
	}
	return ends(native.RoleEndResultDone)
}

func (w *world) store(l, kind string) {
	w.seq++
	n, seq := len(w.of[l].mail)+1, w.seq
	if r := w.of[l]; r.losses > 0 {
		seq, r.next = r.next, r.next+1
	}
	name := fmt.Sprintf("%s%d", l, n)
	if w.real != nil {
		w.sendReal(l, name, kind)
		return
	}
	body := fmt.Sprintf(`{"event_id":%q,"source":"agent","source_event_id":%q,"topic":"notifications.role.reviewer","dedupe_key":%q,"issued_at":1,"payload_summary":%q,"trace_id":"trace","sender":{"session_id":"ses_a"}}`, name, name, name, name)
	switch kind {
	case "broken":
		body = body[:len(body)-1]
	case "newer":
		body = `{"format":2,` + body[1:]
	}
	m := &stored{name: name, number: n, kind: kind, losses: w.of[l].losses, copy: native.RoleMailCopy{
		Copy: fmt.Sprintf("%064x", w.seq), Seq: seq, FirstAt: uint64(time.Now().UnixMilli()),
		PublicationDigest: fmt.Sprintf("%064x", w.seq), OriginSubject: "envoy.roles.v1.send.session.ses_a.c", OriginProject: w.Named(l).Project, Body: body}}
	w.of[l].mail = append(w.of[l].mail, m)
	w.say("%s is stored (%s)", name, kind)
}
