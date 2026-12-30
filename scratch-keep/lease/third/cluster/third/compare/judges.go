package main

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	frozen "thirdcomparison/compare/frozen"
	model "thirdcomparison/compare/model"
	part "thirdcomparison/compare/part"
	native "thirdcomparison/compare/wire"
)

// observation is what one of the three says of the role: the highest epoch that it knows, whether that epoch is one of
// this process and over, whether it is one of this process and not over, and who holds the role.
type observation struct {
	Top         uint64
	Over, Lives bool
	Who         string
}

func (o observation) String() string {
	return fmt.Sprintf("epoch %d, own epoch over %t, own epoch lives %t, holder %s", o.Top, o.Over, o.Lives, o.Who)
}

const (
	unknownWho = "unknown"
	hiddenWho  = "hidden"
	twinWho    = "twin"
	twin       = "old-process"
)

func holderText(h model.Holder) string {
	return [...]string{unknownWho, mineKnown, twinWho, h.Name, hiddenWho, nobodyKnown}[h.Kind]
}

func answerText(r model.Result) string {
	return [...]string{"held", "refused", "lease", "released", "no_lease", "done", "superseded", "claim_again", "unavailable", "not_allowed"}[r]
}

func verbText(op model.Operation) string { return [...]string{"claim", "read", "release"}[op] }

type answerKey struct {
	op     model.Operation
	mail   bool
	result model.Result
	epoch  int
	holder model.Holder
}

var raws = map[answerKey][]byte{}

// rawAnswer writes an answer in the shape that the service sends.
func rawAnswer(op model.Operation, e model.Event) []byte {
	key := answerKey{op, e.Kind == model.MailEnd, e.Result, e.Epoch, e.Holder}
	if raw, ok := raws[key]; ok {
		return raw
	}
	var holder *native.RoleLeaseHolder
	switch e.Holder.Kind {
	case model.Self:
		holder = &native.RoleLeaseHolder{Session: mySession, ClientInstanceID: myProcess}
	case model.SameSession:
		holder = &native.RoleLeaseHolder{Session: mySession, ClientInstanceID: twin}
	case model.OtherSession:
		holder = &native.RoleLeaseHolder{Session: e.Holder.Name, ClientInstanceID: "other"}
	}
	var a any
	switch {
	case e.Result == model.Unavailable:
		a = struct {
			Result string `json:"result"`
			Wait   uint64 `json:"retry_after_ms"`
		}{"unavailable", 1000}
	case key.mail || op == model.Release:
		a = struct {
			Result string `json:"result"`
		}{answerText(e.Result)}
	case e.Result == model.NotAllowed && op == model.Claim:
		a = native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed}
	case op == model.Read && e.Result == model.Released:
		if holder != nil {
			holder.HandedBack = true
		}
		a = native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: uint64(e.Epoch), Holder: holder}
	case op == model.Read:
		a = native.RoleLeaseRead{Result: answerText(e.Result), HolderEpoch: uint64(e.Epoch), Holder: holder}
	case e.Result == model.Refused:
		a = native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: holder}
	default:
		a = native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: uint64(e.Epoch)}
	}
	raw, err := json.Marshal(a)
	if err != nil {
		panic(err)
	}
	raws[key] = raw
	return raw
}

const mostCalls = 6

// system is all that the judges and the third version know after some events. It is copied for each next event, so it
// holds no pointer into itself, but for the lists of the part, which copied stands apart from. The judges' lists of open calls stay empty: they decide what is due, not who holds.
type system struct {
	library, leaving judge
	tester           known
	third, omitting  model.Value
	frozen           frozen.Value
	part             part.Lease
	partCalls        [mostCalls]uint64
	// alone says that only the part is compared. beside is the part without the wrong change, if the two go side by side.
	alone            bool
	beside           *part.Lease
	besideCalls      [mostCalls]uint64
	libraryCalls     [mostCalls]outgoing
	leavingCalls     [mostCalls]outgoing
	testerCalls      [mostCalls]lateCall
	claims, lastRead int
	own              uint64
}

func newSystem() system {
	me := holderName{mySession, myProcess}
	// Every copy of this system writes to this one map. What an answer says of the holder never reads it.
	tried := map[string]time.Time{}
	return system{
		library: judge{this: me, tried: tried}, leaving: judge{this: me, leavesOut: true, tried: tried},
		third: model.Value{}, omitting: model.Value{LeavesOut: true},
		part: part.New(mySession, myProcess, time.Unix(1000, 0)),
	}
}

var noTest testing.T

func at(e model.Event) time.Time {
	return time.Unix(1000, 0).Add(time.Duration(e.Time) * time.Millisecond)
}

// goes is judge.goes and lateOrder.goes, as far as they note what is known when a call goes out.
func (s *system) goes(e model.Event) {
	call := roleCall{verb: verbText(e.Op), epoch: uint64(e.Epoch)}
	note := func(j *judge) outgoing {
		return outgoing{roleCall: call, at: at(e), knew: j.top, own: j.own, over: j.over, who: j.who}
	}
	l, o := note(&s.library), note(&s.leaving)
	q := request{Verb: call.verb, At: at(e), Epoch: call.epoch}
	t := lateCall{q: q, knew: s.tester.top, holder: s.tester.holder}
	t.wasOver = q.Epoch != 0 && (q.Epoch < s.tester.top || q.Epoch == s.tester.top && s.tester.over)
	switch e.Op {
	case model.Claim:
		s.claims++
		s.library.claims, s.leaving.claims = s.claims, s.claims
		l.number, o.number = s.claims, s.claims
	case model.Read:
		s.lastRead = e.ID
		s.library.newestLook, s.leaving.newestLook = at(e), at(e)
	}
	s.libraryCalls[e.ID], s.leavingCalls[e.ID], s.testerCalls[e.ID] = l, o, t
	s.partCalls[e.ID] = s.part.Goes(call.verb, call.epoch, at(e))
	s.asRight(func() { s.besideCalls[e.ID] = s.beside.Goes(call.verb, call.epoch, at(e)) })
}

func (s *system) take(e model.Event) {
	switch e.Kind {
	case model.Unsent:
		// Neither judge notes anything of the holder for it, and the tester's never hears of it.
		s.part.GoesNot(verbText(e.Op), uint64(e.Epoch), at(e))
		s.asRight(func() { s.beside.GoesNot(verbText(e.Op), uint64(e.Epoch), at(e)) })
	case model.CallOut:
		s.goes(e)
	case model.MailEnd:
		c := outgoing{roleCall: roleCall{verb: native.RoleCallVerbCatchup, epoch: uint64(e.Epoch)}}
		t := lateCall{q: request{Verb: native.RoleCallVerbCatchup, Epoch: uint64(e.Epoch)}}
		s.answered(e, model.Read, &c, &c, &t)
	case model.Answer:
		s.answered(e, e.Op, &s.libraryCalls[e.ID], &s.leavingCalls[e.ID], &s.testerCalls[e.ID])
	}
	if e.Result == model.Held && e.Kind == model.Answer || e.Holder.Kind == model.Self && e.Epoch != 0 {
		s.own |= 1 << e.Epoch
	}
	s.third = model.Next(s.third, e)
	s.omitting = model.Next(s.omitting, e)
	if s.alone {
		return
	}
	s.frozen = frozen.Next(s.frozen, frozenEvent(e))
	// Of the two beliefs that the frozen version keeps after a read that may be left out, the last one has counted it.
	s.frozen.Beliefs = s.frozen.Beliefs[len(s.frozen.Beliefs)-1:]
}

// answered is judge.answered and latePending.Answer, as far as they lead to who holds the role.
func (s *system) answered(e model.Event, op model.Operation, l, o *outgoing, t *lateCall) {
	raw := rawAnswer(op, e)
	if e.Kind == model.MailEnd {
		s.part.MailEnds(uint64(e.Epoch), answerText(e.Result), at(e))
		s.asRight(func() { s.beside.MailEnds(uint64(e.Epoch), answerText(e.Result), at(e)) })
	} else {
		s.part.Answered(t.q.Verb, s.partCalls[e.ID], raw, at(e))
		s.asRight(func() { s.beside.Answered(t.q.Verb, s.besideCalls[e.ID], raw, at(e)) })
	}
	if s.alone {
		return
	}
	for _, x := range []struct {
		j *judge
		c *outgoing
	}{{&s.library, l}, {&s.leaving, o}} {
		if e.Result == model.Unavailable {
			// Where it notes how long to wait. That is no knowledge of the holder, and does not go on from here.
			x.j.waits, x.j.late = map[string]time.Time{}, map[string]time.Time{}
			defer func() { x.j.waits, x.j.late, x.j.cut = nil, nil, nil }()
		}
		switch x.c.verb {
		case native.RoleCallVerbClaim:
			a, _ := native.DecodeRoleClaimAnswer(raw)
			x.j.claimAnswered(at(e), x.c, a)
		case native.RoleCallVerbRead:
			a, _ := native.DecodeRoleLeaseRead(raw)
			x.j.lookAnswered(at(e), x.c, a)
		default:
			x.j.mailAnswered(at(e), x.c, raw)
		}
	}
	isLast := true
	switch t.q.Verb {
	case native.RoleCallVerbClaim:
		isLast = l.number == s.claims
	case native.RoleCallVerbRead:
		isLast = e.ID >= s.lastRead
	}
	answerClock, t.raw = at(e), raw
	was := s.tester
	s.tester.takes(&noTest, t, isLast)
	if s.tester.over && (!was.over || s.tester.top != was.top) {
		s.tester.since = at(e)
	} else if s.tester.since.IsZero() {
		s.tester.since = was.since
	}
}

func (s *system) ofLibrary(j *judge) observation {
	who := j.who.session
	switch {
	case j.who == notNamed:
		who = unknownWho
	case j.who == nobodyHas:
		who = nobodyKnown
	case j.who == somebodyHas:
		who = hiddenWho
	case j.who != j.this && who == mySession:
		who = twinWho
	}
	return observation{j.top, j.over && s.own>>j.top&1 != 0, j.lives(), who}
}

func (s *system) ofTester() observation {
	who := s.tester.holder
	switch who {
	case "":
		who = unknownWho
	case againKnown:
		who = nobodyKnown
	case twinKnown:
		who = twinWho
	case unseenKnown:
		who = hiddenWho
	}
	return observation{s.tester.top, s.tester.over && s.own>>s.tester.top&1 != 0, s.tester.holder == mineKnown && !s.tester.over, who}
}

func (s *system) ofPart() observation { return s.ofLease(&s.part) }

func (s *system) ofBeside() observation { return s.ofLease(s.beside) }

func (s *system) ofLease(l *part.Lease) observation {
	epoch, isOver, lives, who, session, isTold := l.Knows()
	text := unknownWho
	switch {
	case !isTold:
	case who == part.Nobody, who == part.Again:
		text = nobodyKnown
	case who == part.Ours:
		text = mineKnown
	case who == part.Twin:
		text = twinWho
	case who == part.Hidden:
		text = hiddenWho
	case who == part.Other:
		text = session
	}
	return observation{epoch, isOver && s.own>>epoch&1 != 0, lives, text}
}

// copied gives the same knowledge in a value of its own.
func (s *system) copied() system {
	c := *s
	c.part = s.part.Clone()
	if s.beside != nil {
		beside := s.beside.Clone()
		c.beside = &beside
	}
	return c
}

// asRight does something with the part that goes beside, without the wrong change.
func (s *system) asRight(do func()) {
	if s.beside != nil {
		part.SetMutant(0)
		do()
		part.SetMutant(playing)
	}
}

// playing is the number of the wrong change that is played, or 0.
var playing int

func ofThird(v model.Value) observation {
	if len(v.Beliefs) == 0 {
		return observation{Who: unknownWho}
	}
	return ofBelief(v.Beliefs[0])
}

func ofBelief(b model.Belief) observation {
	return thirdSays(b.High, b.Own, b.Over, b.HolderEpoch, holderText(b.Holder))
}

func ofFrozen(v frozen.Value) observation {
	if len(v.Beliefs) == 0 {
		return observation{Who: unknownWho}
	}
	b := v.Beliefs[0]
	return thirdSays(b.High, b.Own, b.Over, b.HolderEpoch, holderText(model.Holder{Kind: model.HolderKind(b.Holder.Kind), Name: b.Holder.Name}))
}

func thirdSays(high int, own, over uint64, holderEpoch int, who string) observation {
	bit := uint64(1) << high
	return observation{uint64(high), high > 0 && own&over&bit != 0, who == mineKnown && holderEpoch == high && over&bit == 0, who}
}

func frozenEvent(e model.Event) frozen.Event {
	return frozen.Event{
		Kind: frozen.Kind(e.Kind), Time: e.Time, ID: e.ID, Number: e.Number, Claim: e.Claim, Try: e.Try, Op: frozen.Operation(e.Op), Epoch: e.Epoch,
		Result: frozen.Result(e.Result), Holder: frozen.Holder{Kind: frozen.HolderKind(e.Holder.Kind), Name: e.Holder.Name},
	}
}
