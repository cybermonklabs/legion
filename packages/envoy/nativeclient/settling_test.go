package nativeclient

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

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
	me, other := leaseHolder{session: "s1", process: "p1"}, leaseHolder{session: "s2", process: "p2"}
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	played := 0
	for _, times := range [][4]int{{0, 5, 2, 7}, {0, 5, 2, 11}, {0, 5, 8, 16}, {0, 5, 11, 13}, {0, 12, 2, 11}, {0, 12, 13, 23}} {
		play := func(order []move) {
			played++
			l := newLease(me.session, me.process, "", DefaultTimes())
			l.connects(start)
			l.claim(false, start)
			var epoch, last, known uint64
			var calls, named [4]uint64
			var isOwn, isFresh, isOvertaken [4]bool
			var done [4]step
			var isSettled [2]bool
			var candidates [4][2]bool
			whose := nobodys
			for i, m := range order {
				c, went := m.call, start.Add(time.Duration(times[m.call%4])*time.Second)
				if m.what != nothingYet {
					done[c] = m.what
				}
				switch {
				case m.what == nothingYet && m.call == theLeasesAreLost:
					epoch, whose = 0, nobodys
				case m.what == nothingYet && m.call == anotherTakesTheRole:
					last++
					epoch, whose = last, theirs
				case m.what == nothingYet:
					whose = nobodys
				case m.what == goesOut && c < 2:
					calls[c] = l.sent(leaseCall{verb: native.RoleCallVerbClaim, mode: native.RoleClaimModeSoft, word: 1}, 0, went)
					for look := 2; look < 4; look++ {
						isOvertaken[look] = isOvertaken[look] || done[look] != nothingYet && done[look] != answers
					}
				case m.what == goesOut:
					calls[c] = l.sent(leaseCall{verb: native.RoleCallVerbRead}, 0, went)
					for i := range isSettled {
						candidates[c][i] = done[i] != nothingYet && !isSettled[i]
					}
				case m.what == arrives:
					if whose == nobodys && c < 2 {
						last++
						epoch, whose = last, ours
					}
					if isOwn[c] = whose == ours; isOwn[c] || c >= 2 {
						named[c] = epoch
					}
				case m.what == answers:
					a := leaseAnswer{result: string(native.LeaseResultLease), epoch: named[c]}
					switch {
					case isOwn[c]:
						a.holder = me
					case whose == theirs:
						a.holder = other
					}
					switch {
					case c < 2 && isOwn[c]:
						a.result = native.RoleClaimResultHeld
					case c < 2:
						a.result, a.reason, a.holder = native.RoleClaimResultRefused, native.RoleClaimRefusalHeldByOther, other
					case named[c] == 0:
						a.result = string(native.LeaseResultNoLease)
					}
					isFresh[c] = c >= 2 && !isOvertaken[c] && isOwn[c] && named[c] > known
					l.answered(calls[c], a, went)
					if c < 2 {
						isSettled[c] = true
					} else {
						for i := range isSettled {
							isSettled[i] = isSettled[i] || done[i] != nothingYet && times[c] >= times[i]+margin
						}
					}
					known = max(known, named[c])
				}
				for look := 2; look < 4; look++ {
					if !isFresh[look] {
						continue
					}
					left, count := -1, 0
					for candidate := range isSettled {
						if done[candidate] == answers && named[candidate] == named[look] {
							count = 2
							break
						}
						if candidates[look][candidate] && done[candidate] != answers {
							left, count = candidate, count+1
						}
					}
					if count == 1 {
						isSettled[left] = true
					}
				}
				for c := range isSettled {
					try := l.tried(calls[c])
					isOut := try != nil && l.canWin(try)
					canWin := done[c] == goesOut || done[c] == arrives && isOwn[c] && named[c] == epoch && whose == ours && epoch > known
					switch {
					case canWin && !isOut:
						t.Fatalf("claim %d can still win and counts as settled after %v, sent and asked at %d", c, order[:i+1], times)
					case isOut && isSettled[c]:
						t.Fatalf("claim %d is settled and still looked for after %v, sent and asked at %d", c, order[:i+1], times)
					}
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
