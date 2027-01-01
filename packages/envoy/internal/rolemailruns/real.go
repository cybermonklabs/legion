package rolemailruns

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Service is a role service that a play asks in place of the model of one. The judge then goes by what the
// Service shows. A play calls it from one goroutine at a time, and each call returns at once.
//
// Call answers one call by its bytes, nil where no answer comes. Beat takes the heartbeat of a process, the
// last one where it ends. Send stores a message of one of the script's kinds, which can be read on as the kind
// says. Expire notes that mail of the role ended unread. LoseMail loses what waits for the role, and the next
// message gets the number next. LoseLeases empties the leases, LeaseBack gives the role the lease again that it had
// under an older epoch, and while HoldClaims is on each claim is told to wait.
type Service interface {
	Call(session, rights, verb string, body []byte) []byte
	Beat(session, process string, ends bool)
	Send(r Role, name, kind string)
	Expire(r Role)
	LoseMail(r Role, next uint64)
	LoseLeases()
	LeaseBack(r Role, epoch uint64)
	HoldClaims(on bool)
	Shows(r Role) Shown
}

// Shown is what a Service has of one role: its lease, and the copies that nobody has ended. Epoch is 0 for no
// lease, and Session is empty for a role that was released.
type Shown struct {
	Session, Process, Rights string
	Epoch, GapAt             uint64
	ClaimedAt, HandedBackAt  time.Time
	Unread                   []native.RoleMailCopy
}

// StartService starts a Service, which gives push each push that it sends: the session, its rights and the
// bytes. push returns at once, and can be called from anywhere.
type StartService func(t *testing.T, push func(session, rights string, body []byte)) Service

func (w *world) isThere(r *role, m *stored) bool {
	return slices.ContainsFunc(r.shown.Unread, func(c native.RoleMailCopy) bool { return c.Copy == m.copy.Copy })
}

func (w *world) looks() {
	for l, r := range w.of {
		s := w.real.Shows(w.Named(l))
		r.shown, r.gapAt = s, s.GapAt
		switch x := r.lease; {
		case s.Epoch == 0:
			r.lease = nil
		case x == nil || x.epoch != s.Epoch:
			w.writes(l, &lease{session: s.Session, process: s.Process, epoch: s.Epoch, at: s.ClaimedAt, rights: s.Rights})
		}
		if x := r.lease; x != nil {
			x.rights, x.released, x.handedBack, x.backAt = s.Rights, s.Session == "", !s.HandedBackAt.IsZero(), s.HandedBackAt
		}
		for _, m := range r.mail {
			if !m.isLost {
				m.ended = !w.isThere(r, m)
			}
		}
	}
}

func (w *world) askReal(c call, session, rights string, sentAt time.Time) []byte {
	r := w.of[c.l]
	before, open := r.lease, []*stored{}
	for _, m := range r.mail {
		if !m.ended {
			open = append(open, m)
		}
	}
	raw := w.real.Call(session, rights, c.verb, []byte(c.body))
	w.looks()
	a := readAnswer(c, raw)
	if c.verb == native.RoleCallVerbClaim {
		if r.lease != nil && r.lease != before {
			w.judgeForce(c, before, sentAt)
		}
		if time.Now().Before(w.leasesLost) {
			w.real.LoseLeases()
			w.looks()
		}
		w.say("     claim %s: %s %s", c.l, a.word, a.reason)
	}
	for _, m := range open {
		m.ended = m.ended || m.isLost && m.copy.Copy == c.copyOf && a.word == native.RoleEndResultDone
		if m.ended {
			w.say("     %s ends by a %s", m.name, c.verb)
			w.judgeEnd(c.verb, m)
		}
	}
	return raw
}

func (w *world) sendReal(l, name, kind string) {
	r := w.of[l]
	w.real.Send(w.Named(l), name, kind)
	w.looks()
	for _, c := range r.shown.Unread {
		if !slices.ContainsFunc(r.mail, func(m *stored) bool { return m.copy.Copy == c.Copy }) {
			r.mail = append(r.mail, &stored{name: name, number: len(r.mail) + 1, kind: kind, losses: r.losses, copy: c})
			w.say("%s is stored (%s)", name, kind)
		}
	}
}

func (w *world) pushReal(session, rights string, body []byte) {
	w.later(0, func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		push, err := native.DecodeRolePush(body)
		if err != nil {
			w.fail("the limits", "the push %s cannot be read: %v", body, err)
			return
		}
		if w.out == nil || w.out.env.Session != session {
			return
		}
		for l, r := range w.of {
			if r.lease != nil && r.lease.epoch == push.HolderEpoch && w.Named(l).Name == push.Role {
				w.sendPush(l, rights, body)
			}
		}
	})
}

func (w *world) otherCalls(session, verb string, body []byte, err error) answer {
	raw := w.real.Call(session, "full", verb, must(body, err))
	w.looks()
	return readAnswer(call{verb: verb}, raw)
}

func (w *world) otherTakes(l, session, process string) {
	name := w.Named(l)
	body, err := native.EncodeRoleClaimRequest(native.RoleClaimRequest{Role: name.Name, Project: name.Project, ClientInstanceID: process, Mode: native.RoleClaimModeHard})
	if x := w.of[l].lease; x != nil && !x.released && !x.handedBack && x.session == session && x.process == process {
		w.otherGives(l, native.RoleReleaseModeRelease)
	}
	w.real.Beat(session, process, false)
	if a := w.otherCalls(session, native.RoleCallVerbClaim, body, err); a.word != native.RoleClaimResultHeld {
		w.fail("the run", "the other session's claim by force of role %s is answered %q %q, want it held", l, a.word, a.reason)
	}
}

func (w *world) otherGives(l, mode string) {
	if w.of[l].lease == nil {
		w.fail("the run", "nobody has role %s, so no other session can give it up", l)
		return
	}
	body, err := native.EncodeRoleReleaseRequest(native.RoleReleaseRequest{HeldRole: w.heldReal(l), Mode: mode})
	w.otherCalls(otherSession, native.RoleCallVerbRelease, body, err)
}

func (w *world) heldReal(l string) native.HeldRole {
	return native.HeldRole{Role: w.Named(l).Name, Project: w.Named(l).Project, HolderEpoch: w.of[l].lease.epoch}
}

func (w *world) otherReads(l string) {
	for _, m := range w.of[l].mail {
		if !m.ended && !m.isLost && gives(m) {
			body, err := native.EncodeRoleReceiptRequest(native.RoleReceiptRequest{HeldRole: w.heldReal(l), Copy: m.copy.Copy, Seq: m.copy.Seq})
			w.otherCalls(otherSession, native.RoleCallVerbReceipt, body, err)
		}
	}
}
