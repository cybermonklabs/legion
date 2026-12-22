package independent

import (
	"slices"
	"testing"
	"time"
)

// From the daemon API's claim-words entry a claim's state is one of four words, never `working`,
// and the intake records whether it is in a turn under `in_turn.<role>`. The reading holds a role
// in a turn where its newest in_turn mark is true, and, of a daemon before the entry, where its
// newest claim mark is `working`. The implementer works from hour 0 under a daemon before the
// entry, which is upgraded at hour 1 while the turn goes on, and the turn ends at hour 2; the
// reviewer is `running` out of a turn throughout. So the implementer is in a turn at hours 0 and 1
// and not at 2, the reviewer at none, and the in_turn mark of hour 2 is a cut of its own.
func TestARoleIsInATurnByItsInTurnAndByAnOlderDaemonsWorking(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	hour := func(n int) time.Time { return start.Add(time.Duration(n) * time.Hour) }
	held := &issue{key: "INFRA-1", observed: map[string][]mark{
		fieldClaimPrefix + "implementer":  {{at: hour(0), value: `"working"`}, {at: hour(1), value: `"running"`}},
		fieldInTurnPrefix + "implementer": {{at: hour(1), value: `true`}, {at: hour(2), value: `false`}},
		fieldClaimPrefix + "reviewer":     {{at: hour(0), value: `"running"`}},
		fieldInTurnPrefix + "reviewer":    {{at: hour(0), value: `false`}},
	}}
	for n, want := range []bool{true, true, false} {
		seen := held.sightingAt(hour(n))
		if seen.working["implementer"] != want || seen.working["reviewer"] {
			t.Errorf("at hour %d the roles in a turn are %v, want the implementer %t and the reviewer in none", n, seen.working, want)
		}
	}
	if cuts := held.cuts(); !slices.ContainsFunc(cuts, func(at time.Time) bool { return at.Equal(hour(2)) }) {
		t.Errorf("the cuts %v hold no hour 2, the moment the implementer's in_turn alone moved", cuts)
	}
	stretches := (&reading{population: &population{issues: map[string]*issue{"INFRA-1": held}, window: Window{To: hour(4)}}}).turnStretches("INFRA-1")
	if len(stretches) != 1 || !stretches[0].from.Equal(hour(0)) || !stretches[0].to.Equal(hour(2)) {
		t.Errorf("the turn stretches are %v, want hour 0 to hour 2 alone", stretches)
	}
}
