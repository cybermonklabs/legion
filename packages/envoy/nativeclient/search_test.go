package nativeclient

import (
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
			{"one that an answer named", 5, func(h *holder) { h.answeredEpoch = 5 }, c.other},
			{"one that an earlier look named", 5, func(h *holder) { h.looked(start.Add(-time.Minute), 5) }, c.other},
			{"a new one", 5, func(*holder) {}, c.ofOurs},
		} {
			h := loneHolder()
			seen.set(h)
			h.out = out
			if c.asked != never {
				h.looked(start.Add(c.asked), seen.epoch)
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
		"the first is settled by its age":    {func(h *holder) { h.looked(start.Add(10*time.Second), 0) }, []uint64{2}},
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
			h.looked(start.Add(6*time.Second), 7)
			run.then(h)
			if got := numbers(h.out); !slices.Equal(got, run.want) {
				t.Errorf("the claims %d can still win, want %d", got, run.want)
			}
		})
	}
	h := loneHolder()
	h.looked(start.Add(12*time.Second), 0)
	h.out = []try{{number: 1, went: start.Add(3 * time.Second)}}
	h.looked(start.Add(4*time.Second), 7)
	if len(h.out) != 1 {
		t.Error("a claim is settled by the late answer to a look that is older than another one")
	}
}

func TestAClaimIsSettledByTheSameTimeWhateverTheHostsBound(t *testing.T) {
	t.Parallel()
	h, now := loneHolder(), time.Now()
	h.s.times.End = 2 * time.Second
	h.out = []try{{number: 1, went: now}}
	if h.looked(now.Add(claimSettles-1), 0); len(h.out) != 1 {
		t.Error("a claim is settled before its time")
	}
	if h.looked(now.Add(claimSettles), 0); len(h.out) != 0 {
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
	h.answered(claim, 1, raw, nil)
	if slices.ContainsFunc(h.looks, func(look *call) bool { return look.open == 0 }) || len(h.looks) != 3 {
		t.Error("the answer to one claim ends the looks for another one")
	}

	h.answered(newer, 5, leaseRead(t, native.RoleLeaseRead{Result: native.LeaseResultUnavailable, RetryAfterMs: 60000}), nil)
	until := h.pauses[native.RoleCallVerbRead].until
	for i, answer := range []native.RoleLeaseRead{{Result: native.LeaseResultUnavailable, RetryAfterMs: 1000}, {Result: native.LeaseResultNoLease}} {
		h.answered([]*call{oldest, older}[i], uint64(3+i), leaseRead(t, answer), nil)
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
