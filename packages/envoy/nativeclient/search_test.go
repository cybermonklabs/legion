package nativeclient

import (
	"cmp"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestAClaimCanWinUntilItIsSettled(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	const never = -time.Hour
	for _, c := range []struct {
		name          string
		out           []time.Duration
		asked         time.Duration
		other, ofOurs bool
	}{
		{"nothing is out, and nobody has looked", nil, never, false, false},
		{"nothing is out", nil, time.Second, false, false},
		{"one is out, and nobody has looked", []time.Duration{0}, never, true, true},
		{"one is out, and the look went before it", []time.Duration{0}, -time.Second, true, true},
		{"one is out, and the look went with it", []time.Duration{0}, 0, true, true},
		{"one is out, and the look went after it", []time.Duration{0}, time.Millisecond, true, false},
		{"one is out for nearly the whole time", []time.Duration{0}, claimSettles - 1, true, false},
		{"one is out for the whole time", []time.Duration{0}, claimSettles, false, false},
		{"one is out for longer", []time.Duration{0}, time.Minute, false, false},
		{"two are out, and nobody has looked", []time.Duration{0, 5 * time.Second}, never, true, true},
		{"two are out, and the look went between them", []time.Duration{0, 5 * time.Second}, 3 * time.Second, true, true},
		{"two are out, and the look went with the second", []time.Duration{0, 5 * time.Second}, 5 * time.Second, true, true},
		{"two are out, and the look went after both", []time.Duration{0, 5 * time.Second}, 6 * time.Second, true, true},
		{"the first of two is settled by its age", []time.Duration{0, 5 * time.Second}, claimSettles, true, true},
		{"both of two are settled by their age", []time.Duration{0, 5 * time.Second}, 15 * time.Second, false, false},
		{"the look went before the second, which is out alone", []time.Duration{0, 12 * time.Second}, 11 * time.Second, true, true},
		{"three are out, and the first is settled by its age", []time.Duration{0, 5 * time.Second, 6 * time.Second}, 11 * time.Second, true, true},
	} {
		var out []try
		for i, went := range c.out {
			out = append(out, try{number: uint64(i + 1), went: start.Add(went)})
		}
		for _, seen := range []struct {
			name  string
			epoch uint64
			set   func(*holder)
			want  bool
		}{
			{"no epoch of ours", 0, func(*holder) {}, c.other},
			{"one that an answer named", 5, func(h *holder) { h.known.epoch = 5 }, c.other},
			{"one that an earlier look named", 5, func(h *holder) { answerLook(h, start.Add(-time.Minute), 5) }, c.other},
			{"a new one", 5, func(*holder) {}, c.ofOurs},
		} {
			h := loneHolder()
			seen.set(h)
			h.out = out
			if c.asked != never {
				answerLook(h, start.Add(c.asked), seen.epoch)
			}
			if got := len(h.out) > 0; got != seen.want {
				t.Errorf("%s, and it names %s: a claim can win %t, want %t", c.name, seen.name, got, seen.want)
			}
		}
	}
}

func numbers(tries []try) (all []uint64) {
	for _, t := range tries {
		all = append(all, t.number)
	}
	return all
}

func TestASightingBelongsToTheClaimsThatWereOut(t *testing.T) {
	t.Parallel()
	start := time.Now()
	for name, run := range map[string]struct {
		then func(*holder)
		want []uint64
	}{
		"the first is settled by its age":    {func(h *holder) { answerLook(h, start.Add(10*time.Second), 0) }, []uint64{2}},
		"the first is refused":               {func(h *holder) { h.claimAnswered(1, 0) }, nil},
		"the first has won the epoch":        {func(h *holder) { h.claimAnswered(1, 7) }, []uint64{2}},
		"the first has won an earlier epoch": {func(h *holder) { h.claimAnswered(1, 6) }, nil},
		"a third goes out, and the first is refused": {func(h *holder) {
			h.out = append(h.out, try{number: 3, went: start.Add(7 * time.Second)})
			h.claimAnswered(1, 0)
		}, []uint64{3}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := loneHolder()
			h.out = []try{{number: 1, went: start}, {number: 2, went: start.Add(5 * time.Second)}}
			answerLook(h, start.Add(6*time.Second), 7)
			run.then(h)
			if got := numbers(h.out); !slices.Equal(got, run.want) {
				t.Errorf("the claims %d can still win, want %d", got, run.want)
			}
		})
	}
	h := loneHolder()
	answerLook(h, start.Add(12*time.Second), 0)
	h.out = []try{{number: 1, went: start.Add(3 * time.Second)}}
	answerLook(h, start.Add(4*time.Second), 7)
	if len(h.out) != 1 {
		t.Error("a claim is settled by the late answer to a look that is older than another one")
	}
}

func TestAClaimOfLongAgoMayHaveWonTheEpochThatALookNames(t *testing.T) {
	t.Parallel()
	h, start := loneHolder(), time.Now()
	for i, went := range []time.Duration{0, 30 * time.Minute} {
		h.goesOut(&call{verb: native.RoleCallVerbClaim, open: uint64(i + 1), went: start.Add(went)})
	}
	answerLook(h, start.Add(30*time.Minute+time.Second), 7)
	if got := numbers(h.out); !slices.Equal(got, []uint64{2}) {
		t.Errorf("the claims %d can still win, want the second, since the first may have won the epoch", got)
	}
}

func TestAClaimIsSettledByTheSameTimeWhateverTheHostsBound(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.s.times.End = 2 * time.Second
	h.out = []try{{number: 1, went: now}}
	if answerLook(h, now.Add(claimSettles-1), 0); len(h.out) != 1 {
		t.Error("a claim is settled before its time")
	}
	if answerLook(h, now.Add(claimSettles), 0); len(h.out) != 0 {
		t.Error("a claim is not settled after its time")
	}
}

func TestTheEndingLooksWhileAClaimCanWin(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		set  func(*holder)
		want bool
	}{
		"the host has let the role go":                            {func(*holder) {}, true},
		"the host has let the role go, and its lease is known":    {func(h *holder) { h.held, h.epoch = true, 1 }, true},
		"no claim can win":                                        {func(h *holder) { h.out = nil }, false},
		"the host wants the role, and nothing is owed":            {func(h *holder) { h.wanted = true }, false},
		"the host wants the role, and a receipt is owed under it": {func(h *holder) { h.wanted, h.owes = true, true; h.end("one", 1, nil, time.Now()) }, true},
		"the session does not end":                                {func(h *holder) { h.ending = false }, false},
	} {
		h := loneHolder()
		h.ending, h.out = true, []try{{number: 1, went: time.Now()}}
		run.set(h)
		if got := h.searches(); got != run.want {
			t.Errorf("%s: the ending looks %t, want %t", name, got, run.want)
		}
	}
}

func leaseRead(t *testing.T, a native.RoleLeaseRead) []byte {
	t.Helper()
	raw, err := native.EncodeRoleLeaseRead(a)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestTheLooksOfTheEndingStandApart(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.ending, h.endSince, h.endUntil = true, now, now.Add(time.Minute)
	h.out = []try{{number: 1, went: now}, {number: 2, went: now.Add(time.Second)}}
	oldest, older, newer := h.newAsk(atEnd), h.newAsk(atEnd), h.newAsk(atEnd)
	h.looks = []*call{oldest, older, newer}
	for i, look := range h.looks {
		look.open, look.went = uint64(3+i), now.Add(time.Duration(2+i)*time.Second)
		look.since = look.went
	}
	waits := newer.since

	claim := h.newClaim(routine)
	claim.open, claim.went = 1, now
	raw, err := native.EncodeRoleClaimAnswer(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther})
	if err != nil {
		t.Fatal(err)
	}
	isAnswered(h, claim, 1, raw, nil)
	if slices.ContainsFunc(h.looks, func(look *call) bool { return look.open == 0 }) || len(h.looks) != 3 {
		t.Error("the answer to one claim ends the looks for another one")
	}

	isAnswered(h, newer, 5, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: 60000}), nil)
	until := h.pauses[native.RoleCallVerbRead].until
	for i, answer := range []native.RoleLeaseRead{{Result: native.LeaseResultUnavailable, RetryAfterMs: 1000}, {Result: native.LeaseResultNoLease}} {
		isAnswered(h, []*call{oldest, older}[i], uint64(3+i), leaseRead(t, answer), nil)
		if got := h.pauses[native.RoleCallVerbRead].until; until.IsZero() || !got.Equal(until) {
			t.Errorf("after an older look is answered %s the next one may go at %s, want the %s that the service named", answer.Result, got, until)
		}
		if got := h.begin(h.newAsk(atEnd), now).since; !got.Equal(waits) {
			t.Errorf("after an older look is answered %s the next one waits since %s, want %s, when the look went out that was told to wait", answer.Result, got, waits)
		}
	}
}

func TestTheEndingHonorsOnlyThePauseNamedForRead(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.finish(now.Add(10*time.Second), 15*time.Second)
	h.lastLook = now
	for _, verb := range []string{native.RoleCallVerbClaim, native.RoleCallVerbRelease, native.RoleCallVerbRead} {
		h.pauses = map[string]pause{verb: {until: now.Add(time.Minute)}}
		want := time.Second
		if verb == native.RoleCallVerbRead {
			want = time.Minute
		}
		if got := h.nextLook().Sub(now); got != want {
			t.Errorf("the service paused %s: the next look goes after %s, want %s", verb, got, want)
		}
	}
}

func noteLook(h *holder, asked time.Time) *call {
	c := h.newAsk(atEnd)
	c.went, c.knew = asked, h.known.epoch
	h.goesOut(c)
	h.looks = append(h.looks, c)
	return c
}

func answerLook(h *holder, asked time.Time, epoch uint64) {
	c := noteLook(h, asked)
	h.learns(c, try{went: asked, knew: c.knew}, verdict{named: true, own: epoch != 0, epoch: epoch}, true)
	h.forget(c)
}

type step int

const (
	nothingYet step = iota
	goesOut
	arrives
	answers
)

type move struct {
	what step
	call int
}

const (
	quiet = iota
	theLeasesAreLost
	anotherTakesTheRole
	theOtherLetsItGo
)

func TestNoOrderSettlesAClaimThatCanStillWin(t *testing.T) {
	t.Parallel()
	const margin = 10
	const nobodys, ours, theirs = 0, 1, 2
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	other := &native.RoleLeaseHolder{Session: "s2", ClientInstanceID: "p2", HolderState: native.HolderLive}
	played := 0
	for _, times := range [][4]int{{0, 5, 2, 7}, {0, 5, 2, 11}, {0, 5, 8, 16}, {0, 5, 11, 13}, {0, 12, 2, 11}, {0, 12, 13, 23}} {
		h := loneHolder()
		play := func(order []move) {
			played++
			h.out, h.unowned, h.looks, h.lookedAt, h.known = nil, nil, nil, time.Time{}, record{}
			var lease, last, known uint64
			var calls [4]*call
			var named [4]uint64
			var own, gone, fresh, overtaken [4]bool
			var done [4]step
			var settled [2]bool
			var candidates [4][2]bool
			whose := nobodys
			for i, m := range order {
				c, went := m.call, start.Add(time.Duration(times[m.call%4])*time.Second)
				if m.what != nothingYet {
					done[c] = m.what
				}
				switch {
				case m.what == nothingYet && m.call == theLeasesAreLost:
					lease, whose = 0, nobodys
				case m.what == nothingYet && m.call == anotherTakesTheRole:
					last++
					lease, whose = last, theirs
				case m.what == nothingYet:
					whose = nobodys
				case m.what == goesOut && c < 2:
					calls[c] = &call{verb: native.RoleCallVerbClaim, open: uint64(c), went: went, knew: known}
					h.goesOut(calls[c])
					for look := 2; look < 4; look++ {
						if done[look] != nothingYet && done[look] != answers {
							overtaken[look] = true
						}
					}
				case m.what == goesOut:
					calls[c] = noteLook(h, went)
					for i := range settled {
						candidates[c][i] = done[i] != nothingYet && !settled[i]
					}
				case m.what == arrives:
					if whose == nobodys && c < 2 {
						last++
						lease, whose = last, ours
					}
					if own[c] = whose == ours; own[c] || c >= 2 {
						named[c] = lease
					}
				case m.what == answers:
					v := verdict{named: true, own: own[c], epoch: named[c]}
					if !own[c] && whose == theirs {
						v.holder = other
					}
					gone[c] = !own[c]
					fresh[c] = c >= 2 && !overtaken[c] && own[c] && named[c] > known && (c == 3 || done[3] != answers)
					h.learns(calls[c], try{number: uint64(c), went: went, knew: calls[c].knew}, v, c != 0 || done[1] == nothingYet)
					if c < 2 {
						settled[c] = true
					} else {
						h.forget(calls[c])
						for i := range settled {
							settled[i] = settled[i] || done[i] != nothingYet && times[c] >= times[i]+margin
						}
					}
					known = max(known, named[c])
				}
				for look := 2; look < 4; look++ {
					if !fresh[look] {
						continue
					}
					left, count := -1, 0
					for candidate := range settled {
						if done[candidate] == answers && named[candidate] == named[look] {
							count = 2
							break
						}
						if candidates[look][candidate] && done[candidate] != answers {
							left, count = candidate, count+1
						}
					}
					if count == 1 {
						settled[left] = true
					}
				}
				for c := range settled {
					isOut := slices.ContainsFunc(h.out, func(t try) bool { return t.number == uint64(c) })
					canWin := done[c] == goesOut || done[c] == arrives && own[c] && named[c] == lease && whose == ours && lease > known
					switch {
					case canWin && !isOut:
						t.Fatalf("claim %d can still win and counts as settled after %v, sent and asked at %d", c, order[:i+1], times)
					case isOut && settled[c]:
						t.Fatalf("claim %d is settled and still looked for after %v, sent and asked at %d", c, order[:i+1], times)
					}
				}
				isOver := known == 0
				for c, call := range calls {
					isOver = isOver || gone[c] && cmp.Or(named[c], call.knew) == known
				}
				if h.known.epoch != known || h.known.ended(known) != isOver || isOver && known != 0 && whose == ours && lease == known {
					t.Fatalf("epoch %d is the highest that is known, and over %t, and the library knows %d, over %t, after %v, sent and asked at %d", known, isOver, h.known.epoch, h.known.over, order[:i+1], times)
				}
			}
		}
		var goOn func(order []move, done [4]step, world int)
		goOn = func(order []move, done [4]step, world int) {
			if done == [4]step{answers, answers, answers, answers} {
				play(order)
				return
			}
			last := move{goesOut, -1}
			if len(order) > 0 {
				last = order[len(order)-1]
			}
			turns := func(to int) { goOn(append(order[:len(order):len(order)], move{nothingYet, to}), done, to) }
			if world == quiet {
				if max(done[0], done[1]) >= arrives {
					turns(theLeasesAreLost)
				}
				turns(anotherTakesTheRole)
			}
			if world == anotherTakesTheRole {
				turns(theOtherLetsItGo)
			}
			for c, at := range times {
				if done[c] == answers || done[c] == nothingYet && slices.ContainsFunc([]int{0, 1, 2, 3}, func(o int) bool {
					return times[o] < at && done[o] == nothingYet || o < 2 && at >= times[o]+margin && done[o] < arrives
				}) {
					continue
				}
				next := done
				next[c]++
				atTheService := last.what == arrives || last.what == nothingYet
				if next[c] != arrives && atTheService && !(last.what == arrives && (c == last.call || next[c] == goesOut && last.call < 2 && at >= times[last.call]+margin)) {
					continue
				}
				goOn(append(order[:len(order):len(order)], move{next[c], c}), next, world)
			}
		}
		goOn(nil, [4]step{}, quiet)
	}
	if t.Logf("%d orders", played); played < 60000 {
		t.Error("these are not all")
	}
}

// Each question finds one of the leases, and no earlier one than the library knew when it asked. The host asks
// for the role again before each answer, and the session looks for the holder, so that each may tell it something.
func TestTheHostLastHearsOfTheHighestEpochThatAnAnswerNamed(t *testing.T) {
	t.Parallel()
	const second, third = "01a2a80a-e8ad-7241-9081-1218b905bbb0", "01a2a80a-e8ad-7241-9081-1218b905ccc0"
	const first = uint64(5)
	for _, sessions := range [][]string{{second, third}, {second, loneSession, third}, {loneSession, second, loneSession}} {
		var raws [2][]([]byte)
		for i, session := range sessions {
			holder := &native.RoleLeaseHolder{Session: session, ClientInstanceID: "process-1", HolderState: native.HolderLive}
			raws[0] = append(raws[0], leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: first + uint64(i), Holder: holder}))
			claim := native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: holder}
			if session == loneSession {
				claim = native.RoleClaimAnswer{Result: native.RoleClaimResultHeld, HolderEpoch: first + uint64(i)}
			}
			raw, err := native.EncodeRoleClaimAnswer(claim)
			if err != nil {
				t.Fatal(err)
			}
			raws[1] = append(raws[1], raw)
		}
		most, played := 4, 0
		if len(sessions) > 2 {
			most = 3
		}
		play := func(order []move, kinds [4]int) {
			h, start := loneHolder(), time.Now()
			h.s.cfg.Session, h.s.cfg.ClientInstanceID = loneSession, "process-1"
			var asked [4]*call
			top, unnamed := -1, -1
			for _, m := range order {
				lease, claims := kinds[m.call]%len(sessions), kinds[m.call]/len(sessions)
				if m.what == goesOut {
					if lease < top {
						return
					}
					c := h.newAsk(beside)
					if claims == 1 {
						c = h.newClaim(routine)
					}
					h.tries++
					c.open, c.went, c.knew = h.tries, start.Add(time.Duration(m.call)*time.Second), h.known.epoch
					asked[m.call] = c
					continue
				}
				h.claimed(false)
				h.lossBy = start
				c := asked[m.call]
				c.wish = h.wish.number
				isAnswered(h, c, c.open, raws[claims][lease], nil)
				if claims == 1 && sessions[lease] != loneSession {
					unnamed = max(unnamed, lease)
				} else {
					top = max(top, lease)
				}
			}
			if top < unnamed {
				return
			}
			played++
			want := WordLost
			if sessions[top] == loneSession {
				want = WordHeld
			}
			if h.told != want || want == WordLost && h.loser.Session != sessions[top] || (want == WordHeld) != h.hasLease() {
				t.Fatalf("the leases were of %q, and the answers to %v came in the order %v: the host last heard %q and of %s, want %q of %s", sessions, kinds, order, h.told, h.loser.Session, want, sessions[top])
			}
		}
		var goOn func(order []move, done [4]step, kinds [4]int, n int)
		goOn = func(order []move, done [4]step, kinds [4]int, n int) {
			if len(order) == 2*n {
				play(order, kinds)
				return
			}
			for c := range n {
				if done[c] == answers || done[c] == nothingYet && c > 0 && done[c-1] == nothingYet {
					continue
				}
				next := done
				next[c] = map[step]step{nothingYet: goesOut, goesOut: answers}[done[c]]
				if next[c] == answers {
					goOn(append(order[:len(order):len(order)], move{answers, c}), next, kinds, n)
					continue
				}
				for kind := range 2 * len(sessions) {
					kinds[c] = kind
					goOn(append(order[:len(order):len(order)], move{goesOut, c}), next, kinds, n)
				}
			}
		}
		for n := 1; n <= most; n++ {
			goOn(nil, [4]step{}, [4]int{}, n)
		}
		if t.Logf("%d orders of the leases of %q", played, sessions); played < 1000 {
			t.Error("these are not all")
		}
	}
}

func TestAnEpochThatIsGoneStaysGoneHoweverOldTheQuestionIs(t *testing.T) {
	t.Parallel()
	now := time.Now()
	other := &native.RoleLeaseHolder{Session: "s2", ClientInstanceID: "p2", HolderState: native.HolderLive}
	r := record{epoch: 9, holder: other, asked: now}
	if r.takes(try{knew: 9, went: now.Add(-time.Second)}, verdict{named: true}) || r.holder != other {
		t.Errorf("an older question takes the holder's name from a later one: %+v", r)
	}
	if !r.ended(9) {
		t.Error("an older question finds epoch 9 gone, and the role can still be held under it")
	}
	if r.takes(try{knew: 9, went: now.Add(time.Second)}, verdict{named: true, own: true, epoch: 9}); !r.ended(9) {
		t.Error("a later answer that names epoch 9 brings it back")
	}
}

func TestARefusalSpeaksOfTheHighestEpochThatWasKnownWhenItsClaimWent(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.s.ctx = t.Context()
	h.link, _ = loneLink(h.s)
	h.wanted, h.epoch, h.known = true, 9, record{epoch: 10, over: true, asked: now.Add(-time.Minute)}
	h.asking = h.newClaim(routine)
	h.send(h.asking, now)
	if h.lastClaim.knew != 10 || !h.known.takes(h.lastClaim, verdict{named: true}) {
		t.Errorf("the role had epoch 9 and another session has 10: the claim goes out with %d, and its refusal does not count for %+v", h.lastClaim.knew, h.known)
	}
	h.disconnected(true)
}

func TestAnAnswerThatAsksNothingOfTheLibraryStillSaysWhoHasTheRole(t *testing.T) {
	t.Parallel()
	other := &native.RoleLeaseHolder{Session: "01a2a80a-e8ad-7241-9081-1218b905bbb0", ClientInstanceID: "other", HolderState: native.HolderLive}
	mine := &native.RoleLeaseHolder{Session: loneSession, ClientInstanceID: "process-1", HolderState: native.HolderLive}
	claim := func(a native.RoleClaimAnswer) []byte {
		raw, err := native.EncodeRoleClaimAnswer(a)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	for name, run := range map[string]struct {
		held  bool
		claim bool
		raw   []byte
		want  record
	}{
		"a look that confirms the hold":       {held: true, raw: leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 9, Holder: mine}), want: record{epoch: 9, holder: mine}},
		"a look that names the next holder":   {held: true, raw: leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultLease, HolderEpoch: 10, Holder: other}), want: record{epoch: 10, over: true, holder: other}},
		"a claim that is not allowed":         {claim: true, raw: claim(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalNotAllowed}), want: record{epoch: 9}},
		"a look that is not allowed":          {raw: leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}), want: record{epoch: 9}},
		"a claim of a role that nobody wants": {claim: true, raw: claim(native.RoleClaimAnswer{Result: native.RoleClaimResultRefused, Reason: native.RoleClaimRefusalHeldByOther, Holder: other}), want: record{epoch: 9, over: true, holder: other}},
	} {
		h, now := loneHolder(), time.Now()
		h.s.cfg.Session, h.s.cfg.ClientInstanceID = loneSession, "process-1"
		h.wanted, h.held, h.epoch, h.known = run.held, run.held, 9, record{epoch: 9}
		c := h.newAsk(routine)
		if run.claim {
			c = h.newClaim(routine)
		}
		c.open, c.went, c.knew = 1, now, 9
		isAnswered(h, c, 1, run.raw, nil)
		got := h.known
		if got.asked = (time.Time{}); got.epoch != run.want.epoch || got.over != run.want.over || (got.holder == nil) != (run.want.holder == nil) || got.holder != nil && got.holder.Session != run.want.holder.Session {
			t.Errorf("after %s the library knows %+v, want %+v", name, got, run.want)
		}
	}
}
