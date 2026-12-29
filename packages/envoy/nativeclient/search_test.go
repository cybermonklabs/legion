package nativeclient

import (
	"testing"
	"time"
)

func TestAClaimCanWinUntilItIsSettled(t *testing.T) {
	t.Parallel()
	const settles = 10 * time.Second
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
		{"one is out for nearly the whole time", []time.Duration{0}, settles - 1, true, false},
		{"one is out for the whole time", []time.Duration{0}, settles, false, false},
		{"one is out for longer", []time.Duration{0}, time.Minute, false, false},
		{"two are out, and nobody has looked", []time.Duration{0, 5 * time.Second}, never, true, true},
		{"two are out, and the look went between them", []time.Duration{0, 5 * time.Second}, 3 * time.Second, true, true},
		{"two are out, and the look went with the second", []time.Duration{0, 5 * time.Second}, 5 * time.Second, true, true},
		{"two are out, and the look went after both", []time.Duration{0, 5 * time.Second}, 6 * time.Second, true, true},
		{"the first of two is settled by its age", []time.Duration{0, 5 * time.Second}, settles, true, false},
		{"both of two are settled by their age", []time.Duration{0, 5 * time.Second}, 15 * time.Second, false, false},
		{"the look went before the second, which is out alone", []time.Duration{0, 12 * time.Second}, 11 * time.Second, true, true},
		{"three are out, and the first is settled by its age", []time.Duration{0, 5 * time.Second, 6 * time.Second}, 11 * time.Second, true, true},
	} {
		var out []try
		for i, went := range c.out {
			out = append(out, try{number: uint64(i + 1), went: start.Add(went)})
		}
		for names, want := range map[string]bool{"no epoch of ours": c.other, "one that an answer named": c.other, "one that an earlier look named": c.other, "a new one": c.ofOurs} {
			asked, found, answered := start.Add(c.asked), look{asked: start.Add(c.asked), epoch: 5}, uint64(4)
			switch names {
			case "no epoch of ours":
				found = look{}
			case "one that an answer named":
				answered = 5
			case "one that an earlier look named":
				found.asked = start.Add(-time.Minute)
			}
			if got := len(unsettled(out, asked, settles, found, answered)) > 0; got != want {
				t.Errorf("%s, and it names %s: a claim can win %t, want %t", c.name, names, got, want)
			}
		}
	}
}
