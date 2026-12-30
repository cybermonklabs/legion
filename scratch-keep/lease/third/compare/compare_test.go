package main

import (
	"crypto/md5"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	model "thirdcomparison/compare/model"
)

// A lease as the service has it. The zero lease is none: nobody has claimed, or the leases were lost.
type lease struct {
	epoch  int
	owner  string
	isFree bool
}

// asked is a question on its way: the service has answered it once answer is set.
type asked struct {
	id, epoch int
	op        string
	hidden    bool // a call for mail, whose question the sequences do not show
	answer    *model.Event
	since     int
}

// simulated is a service with one library before it. It is written from the shapes of the calls and shares nothing with
// history.isPossible, so that each can find a fault in the other.
type simulated struct {
	answers   int
	restores  bool
	seen      map[[16]byte]bool
	sequences map[string]bool
}

type moment struct {
	lease    lease
	past     []lease
	top      int
	restored bool
	open     []asked
	sent     int
	arrived  int
	events   []model.Event
	learned  map[int]bool
	// releasing says that a release has gone out and none has been answered since.
	releasing bool
	sys       system
}

func (m moment) copied() moment {
	m.open, m.events, m.past, m.learned = slices.Clone(m.open), slices.Clone(m.events), slices.Clone(m.past), maps.Clone(m.learned)
	return m
}

func (s *simulated) key(m moment) [16]byte {
	var b strings.Builder
	fmt.Fprint(&b, m.lease, m.past, m.top, m.restored, m.learned, m.releasing)
	for _, q := range m.open {
		fmt.Fprint(&b, q.id, q.op, q.epoch)
		if q.answer != nil {
			fmt.Fprint(&b, *q.answer)
		}
	}
	for _, e := range m.events {
		fmt.Fprint(&b, e.Kind, e.ID, e.Op, e.Result, e.Epoch, e.Holder)
	}
	return md5.Sum([]byte(b.String()))
}

// meanwhile gives each lease that the service can have after things that this library does not see. A lease that comes
// back can be one of which no answer has told, so then two such things in a row matter.
func (s *simulated) meanwhile(m moment, each func(moment)) {
	if !s.restores {
		s.changes(m, each)
		return
	}
	s.changes(m, func(n moment) { s.changes(n, each) })
}

func (s *simulated) changes(m moment, each func(moment)) {
	next := func(l lease, isRestored bool) {
		n := m.copied()
		n.lease, n.restored = l, m.restored || isRestored
		n.top = max(n.top, l.epoch)
		if !slices.Contains(n.past, l) {
			n.past = append(n.past, l)
		}
		each(n)
	}
	from := []lease{m.lease}
	restored := []bool{false}
	if s.restores && !m.restored {
		for _, l := range m.past {
			from, restored = append(from, l), append(restored, true)
		}
	}
	for i, l := range from {
		next(l, restored[i])
		if l.epoch != 0 && !l.isFree && (l.owner != "self" || m.learned[l.epoch]) {
			next(lease{l.epoch, l.owner, true}, restored[i])
		}
		next(lease{}, restored[i])
		for _, owner := range []string{"self", "twin", "hidden", "x", "y"} {
			next(lease{m.top + 1, owner, false}, restored[i])
			if owner != "self" {
				next(lease{m.top + 1, owner, true}, restored[i])
			}
		}
	}
}

// lives says whether a library holds the epoch, one that counts each read or one that leaves the overtaken ones out.
func (s *system) lives(epoch int) bool {
	a, b := ofThird(s.third), ofThird(s.omitting)
	return a.Lives && int(a.Top) == epoch || b.Lives && int(b.Top) == epoch
}

func holderOf(owner string) model.Holder {
	switch owner {
	case "self":
		return model.Holder{Kind: model.Self}
	case "twin":
		return model.Holder{Kind: model.SameSession}
	case "hidden":
		return model.Holder{Kind: model.HiddenSession}
	}
	return model.Holder{Kind: model.OtherSession, Name: owner}
}

// serves gives each answer that the service can have for a question on its present lease.
func (s *simulated) serves(m moment, q asked, each func(moment, model.Event)) {
	l := m.lease
	isMine := l.epoch != 0 && !l.isFree && l.owner == "self"
	gives := func(l lease, e model.Event) {
		n := m.copied()
		n.lease, n.top = l, max(n.top, l.epoch)
		if !slices.Contains(n.past, l) {
			n.past = append(n.past, l)
		}
		each(n, e)
	}
	switch q.op {
	case "claim":
		if l.epoch != 0 && !l.isFree && !isMine {
			gives(l, model.Event{Result: model.Refused, Holder: holderOf(l.owner)})
		}
		if isMine {
			gives(l, model.Event{Result: model.Held, Epoch: l.epoch})
			gives(l, model.Event{Result: model.Refused, Holder: holderOf("self")})
			return
		}
		won := lease{m.top + 1, "self", false}
		gives(won, model.Event{Result: model.Held, Epoch: won.epoch})
	case "read":
		switch {
		case l.epoch == 0, !l.isFree && l.owner == "hidden":
			gives(l, model.Event{Result: model.NoLease})
		case l.isFree:
			gives(l, model.Event{Result: model.Released, Epoch: l.epoch})
		default:
			gives(l, model.Event{Result: model.Lease, Epoch: l.epoch, Holder: holderOf(l.owner)})
		}
	default:
		isRelease := q.op == "release"
		switch {
		case l.epoch == 0:
			gives(l, model.Event{Result: model.ClaimAgain, Epoch: q.epoch})
		case isMine && l.epoch == q.epoch:
			if isRelease {
				gives(lease{l.epoch, l.owner, true}, model.Event{Result: model.Done, Epoch: q.epoch})
			}
		default:
			gives(l, model.Event{Result: model.Superseded, Epoch: q.epoch})
			if isRelease && l.isFree && l.epoch == q.epoch {
				gives(l, model.Event{Result: model.Done, Epoch: q.epoch})
			}
		}
	}
}

func (s *simulated) goesOn(m moment) {
	key := s.key(m)
	if s.seen[key] {
		return
	}
	s.seen[key] = true
	if len(m.open) == 0 && m.arrived > 0 {
		text := canonical(m.events)
		s.sequences[text] = true
	}
	if m.sent < s.answers {
		asks := func(op string, epoch int, isHidden bool) {
			n := m.copied()
			n.sent++
			n.releasing = n.releasing || op == "release"
			q := asked{id: n.sent, epoch: epoch, op: op, hidden: isHidden}
			if !isHidden {
				e := model.Event{Kind: model.CallOut, ID: n.sent, Number: 1, Claim: 1, Try: n.sent, Op: map[string]model.Operation{"claim": model.Claim, "read": model.Read, "release": model.Release}[op], Epoch: epoch}
				n.plays(e)
			}
			n.open = append(n.open, q)
			s.goesOn(n)
		}
		if !m.releasing {
			asks("claim", 0, false)
		}
		asks("read", 0, false)
		for epoch := range labels {
			if epoch > 0 && m.sys.lives(epoch) {
				asks("release", epoch, false)
				asks("mail", epoch, true)
			}
		}
	}
	for i, q := range m.open {
		if q.answer == nil {
			s.meanwhile(m, func(n moment) {
				s.serves(n, q, func(n moment, e model.Event) {
					n.open[i].answer = &e
					s.goesOn(n)
				})
			})
			continue
		}
		n := m.copied()
		n.open = slices.Delete(n.open, i, i+1)
		e := *q.answer
		e.Kind, e.ID = model.Answer, q.id
		e.Op = map[string]model.Operation{"claim": model.Claim, "read": model.Read, "release": model.Release, "mail": model.Read}[q.op]
		if q.hidden {
			e.Kind = model.MailEnd
		}
		n.arrived++
		n.releasing = n.releasing && q.op != "release"
		n.plays(e)
		for epoch := range labels {
			if epoch > 0 && n.sys.lives(epoch) {
				n.learned[epoch] = true
			}
		}
		s.goesOn(n)
	}
}

func (m *moment) plays(e model.Event) {
	e.Time = int64(len(m.events)+1) * 6000
	m.events = append(m.events, e)
	m.sys.take(e)
}

// canonical writes a sequence so that only the order of its epochs and the first use of each name and number count.
func canonical(events []model.Event) string {
	ranks, names, ids := ranksOf(events), map[string]string{}, map[int]int{}
	var b strings.Builder
	for _, e := range events {
		if e.Kind == model.MailEnd {
			fmt.Fprintf(&b, "mail %s %d; ", answerText(e.Result), ranks[e.Epoch])
			continue
		}
		if ids[e.ID] == 0 {
			ids[e.ID] = len(ids) + 1
		}
		who := holderText(e.Holder)
		if e.Holder.Kind == model.OtherSession {
			if names[who] == "" {
				names[who] = string(rune('B' + len(names)))
			}
			who = names[who]
		}
		if e.Kind == model.CallOut {
			fmt.Fprintf(&b, "%s#%d? %d; ", verbText(e.Op), ids[e.ID], ranks[e.Epoch])
			continue
		}
		fmt.Fprintf(&b, "#%d %s %d %s; ", ids[e.ID], answerText(e.Result), ranks[e.Epoch], who)
	}
	return b.String()
}

// Finds a sequence that the search plays and no service gives, and one that a service gives and the search leaves out.
func TestTheSearchPlaysWhatAServiceCanGive(t *testing.T) {
	for _, run := range []struct {
		answers  int
		restores bool
	}{{1, false}, {2, false}, {2, true}, {3, false}} {
		t.Run(fmt.Sprintf("%d answers, restores %t", run.answers, run.restores), func(t *testing.T) {
			if testing.Short() && (run.answers == 3 || run.restores) {
				t.Skip("the simulation takes minutes here")
			}
			played := map[string]bool{}
			search := search{settings: settings{answers: run.answers, restores: run.restores}, tally: newTally()}
			search.whole = func(p *path) {
				text := canonical(p.events[:p.n])
				if played[text] {
					t.Fatalf("played twice: %s", text)
				}
				played[text] = true
			}
			search.run()
			service := &simulated{answers: run.answers, restores: run.restores, seen: map[[16]byte]bool{}, sequences: map[string]bool{}}
			service.goesOn(moment{sys: newSystem(), learned: map[int]bool{}, past: []lease{{}}})
			for text := range played {
				if !service.sequences[text] {
					t.Errorf("played, and no service gives it: %s", text)
				}
			}
			for text := range service.sequences {
				if !played[text] {
					t.Errorf("a service gives it, and it is not played: %s", text)
				}
			}
			t.Logf("%d sequences by the search, %d by the service", len(played), len(service.sequences))
		})
	}
}

// played reads a sequence of words: r1 a read goes, c2 a claim, l3/1 a release under 1; r1=B1 it names B with 1, r1=free1,
// r1=none; c2+1 it is held with 1, c2-B it is refused in B's name, c2-? without a name; l3=done; m1=superseded.
func played(t *testing.T, text string) system {
	sys, open := newSystem(), map[string]model.Event{}
	holders := map[string]model.Holder{"self": {Kind: model.Self}, "twin": {Kind: model.SameSession}, "?": {Kind: model.HiddenSession}}
	for _, name := range []string{"B", "C", "D"} {
		holders[name] = model.Holder{Kind: model.OtherSession, Name: name}
	}
	now := int64(0)
	for word := range strings.FieldsSeq(text) {
		at := strings.IndexAny(word, "=+-")
		e := model.Event{Kind: model.CallOut, Number: 1, Claim: 1}
		id := word
		if at >= 0 {
			id = word[:at]
		}
		epochOf := func(s string) int { return int(s[len(s)-1] - '0') }
		if at < 0 {
			e.ID, e.Op = int(id[1]-'0'), map[byte]model.Operation{'c': model.Claim, 'r': model.Read, 'l': model.Release}[id[0]]
			if e.Op == model.Release {
				id, e.Epoch = id[:2], epochOf(id)
			}
			open[id] = e
		} else {
			q, says := open[id], word[at+1:]
			e = model.Event{Kind: model.Answer, ID: q.ID, Op: q.Op, Epoch: q.Epoch}
			switch {
			case id[0] == 'm':
				e.Kind, e.Op, e.Epoch = model.MailEnd, model.Read, epochOf(id)
				e.Result = map[string]model.Result{"superseded": model.Superseded, "claim_again": model.ClaimAgain}[says]
			case word[at] == '+':
				e.Result, e.Epoch = model.Held, epochOf(says)
			case word[at] == '-':
				e.Result, e.Holder = model.Refused, holders[says]
			case says == "none":
				e.Result = model.NoLease
			case says == "done":
				e.Result = model.Done
			case strings.HasPrefix(says, "free"):
				e.Result, e.Epoch = model.Released, epochOf(says)
			default:
				e.Result, e.Epoch, e.Holder = model.Lease, epochOf(says), holders[says[:len(says)-1]]
			}
		}
		now += 6000
		e.Time = now
		sys.take(e)
	}
	return sys
}

// The runs of the list that say who holds the role, as far as answers alone can say it. A third version that does not
// follow them is no measure for the judges.
func TestTheThirdFollowsTheRunsOfTheList(t *testing.T) {
	for _, run := range []struct {
		name, events string
		want         observation
		// also is a second form that the list calls right.
		also observation
	}{
		{"K13, second", "r1 r1=B1 r2 c3 c3-C r2=B1", observation{Top: 1, Who: "C"}, observation{}},
		{"K13, third, before the repeat's answer", "r1 r1=B1 c2 c3 c2-B", observation{Top: 1, Who: "B"}, observation{}},
		{"K13, third", "r1 r1=B1 c2 c3 c2-B c3+2", observation{Top: 2, Lives: true, Who: mineKnown}, observation{}},
		{"K13, fourth", "r1 r1=B1 c2 c3 c2+2 c3-B", observation{Top: 2, Lives: true, Who: mineKnown}, observation{}},
		{"K13, fifth", "c1 c1+1 c2 c3 c2+1 c3-B", observation{Top: 1, Over: true, Who: "B"}, observation{}},
		{"K13, sixth", "r1 c2 c2+1 r1=B2", observation{Top: 2, Who: "B"}, observation{}},
		{"K13, seventh, the refusal first", "c1 c1+1 c2 c3 c2-B c3+1", observation{Top: 1, Over: true, Who: unknownWho}, observation{}},
		{"K13, seventh, the held first", "c1 c1+1 c2 c3 c3+1 c2-B", observation{Top: 1, Over: true, Who: unknownWho}, observation{}},
		{"K13, eighth", "r1 c2 c2-C r1=D1", observation{Top: 1, Who: "D"}, observation{}},
		{"K13, ninth", "c1 r2 r2=B2 c1+1", observation{Top: 2, Who: "B"}, observation{}},
		{"K13, tenth", "c1 r2 r2=free2 c1+1", observation{Top: 2, Who: nobodyKnown}, observation{}},
		{"K13, eleventh", "r1 r1=B1 c2 r3 r3=B1 c2-C", observation{Top: 1, Who: "C"}, observation{}},
		{"K13, twelfth", "c1 r2 r2=twin2 c1+1", observation{Top: 2, Who: twinWho}, observation{}},
		{"K13, thirteenth", "c1 c1+1 c2 m1=superseded c2+1", observation{Top: 1, Over: true, Who: unknownWho}, observation{}},
		{"K13, fourteenth", "c1 r2 r2=free1 c1-B", observation{Top: 1, Who: nobodyKnown}, observation{}},
		{"K13, fifteenth", "c1 c1+1 c2 c3 c3+1 c2-?", observation{Top: 1, Over: true, Who: unknownWho}, observation{}},
		{"K6", "c1 c1+1 c2 c2+2 m1=superseded", observation{Top: 2, Lives: true, Who: mineKnown}, observation{}},
		{"rule 8, the release of an epoch that came back", "c1 c1+1 r2 r2=B2 r3 r3=self1 l4/1 l4=done", observation{Top: 2, Who: nobodyKnown}, observation{}},
		{"an own epoch that a read shows as released", "r1 c2 c2+1 r1=free1", observation{Top: 1, Over: true, Who: nobodyKnown}, observation{}},
		{"a lower epoch in answer to a later question", "c1 c1+1 r2 r2=D2 r3 r3=free1", observation{Top: 2, Who: nobodyKnown}, observation{}},
		{"two reads under one epoch, and the older one says nobody", "r1 r2 r2=B1 r1=free1", observation{Top: 1, Who: nobodyKnown}, observation{Top: 1, Who: "B"}},
		{"a released epoch is known, and a read from before that names a holder", "r1 r2 r1=free1 r2=B1", observation{Top: 1, Who: nobodyKnown}, observation{Top: 1, Who: "B"}},
		{"a released epoch, and then a look that names its holder again", "r1 r1=free1 r2 r2=B1", observation{Top: 1, Who: "B"}, observation{}},
		{"a released epoch against a holder whom a refusal has named", "r1 r1=B1 c2 r3 c2-C r3=free1", observation{Top: 1, Who: "C"}, observation{}},
		{"T1, first: the refusal names the holder who was known", "r1 r1=B1 c2 r3 r3=free1 c2-B", observation{Top: 1, Who: nobodyKnown}, observation{}},
		{"T1, second: the refusal names a new holder", "c1 r2 c1+1 c3 c3-B r2=free1", observation{Top: 1, Over: true, Who: "B"}, observation{}},
		{"a lower epoch against a refusal, asked before it came", "r1 r1=B2 c2 r3 c2-C r3=B1", observation{Top: 2, Who: "C"}, observation{}},
		{"a lower epoch against a refusal that names nobody new", "r1 r1=B2 c2 r3 c2-B r3=C1", observation{Top: 2, Who: "B"}, observation{}},
		{"a lower epoch beside a refusal that counts for nothing", "c1 r2 r2=B2 r3 c1-C r3=D1", observation{Top: 2, Who: "D"}, observation{}},
		{"a holder under a lower epoch, and the higher one as released", "r1 r2 r1=twin2 r3 r3=B1 r2=free2", observation{Top: 2, Who: "B"}, observation{}},
		{"a holder's name, asked between two reads that show the epoch as released", "r1 r1=free1 r2 r3 r3=free1 r2=B1", observation{Top: 1, Who: nobodyKnown}, observation{Top: 1, Who: "B"}},
		{"the same, and the release is heard again from the older of two reads", "r1 r1=free1 r2 r3 r2=free1 r3=B1", observation{Top: 1, Who: nobodyKnown}, observation{Top: 1, Who: "B"}},
		{"a lower epoch against a refusal in another process's name", "r1 r1=twin2 c2 r3 c2-twin r3=B1", observation{Top: 2, Who: twinWho}, observation{}},
		{"an older released epoch against a refusal that names nobody new", "r1 r2 r1=B1 c3 c3-B r2=free1", observation{Top: 1, Who: "B"}, observation{}},
		{"a lower epoch after a release of the own one", "c1 c1+2 r2 l3/2 l3=done r2=B1", observation{Top: 2, Over: true, Who: "B"}, observation{}},
		{"no_lease after superseded, with a renewal in between", "c1 c1+1 r2 c3 c3+1 m1=superseded r2=none", observation{Top: 1, Over: true, Who: nobodyKnown}, observation{Top: 1, Over: true, Who: unknownWho}},
		{"released after superseded, with a renewal in between", "r1 c2 c2+1 m1=superseded r1=free1", observation{Top: 1, Over: true, Who: nobodyKnown}, observation{Top: 1, Over: true, Who: unknownWho}},
		{"done for an epoch that came back, and a higher one learned since", "c1 c1+2 c2 c2+1 l3/1 r4 r4=B3 l3=done", observation{Top: 3, Who: "B"}, observation{}},
		{"a refusal that names nobody new, and a later no_lease", "c1 c1-B c2 r3 c2-B r3=none", observation{Who: nobodyKnown}, observation{}},
		{"done after the epoch had ended", "c1 c1+1 c2 l3/1 c2-B l3=done", observation{Top: 1, Over: true, Who: "B"}, observation{}},
	} {
		t.Run(run.name, func(t *testing.T) {
			sys := played(t, run.events)
			if got := ofThird(sys.third); got != run.want {
				t.Errorf("the third version says %v, and the list %v", got, run.want)
			}
			isRight := func(got observation) bool { return got == run.want || run.also != (observation{}) && got == run.also }
			if got := sys.ofLibrary(&sys.library); !isRight(got) {
				t.Errorf("the library's judge says %v, and the list %v", got, run.want)
			}
			if got := sys.ofTester(); !isRight(got) && !sys.tester.either {
				t.Errorf("the tester's judge says %v, and the list %v", got, run.want)
			}
			if got := sys.ofPart(); !isRight(got) {
				t.Errorf("the lease part says %v, and the list %v", got, run.want)
			}
		})
	}
}
