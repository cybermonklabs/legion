package independent

import (
	"slices"
	"testing"
	"time"
)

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

func TestAWithdrawalStartsAnotherWaitForTheOriginalAsker(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC)
	at := func(n int) time.Time { return start.Add(time.Duration(n) * time.Minute) }
	p := &population{window: Window{To: at(5)}}
	p.takeAskTurns([]eventRow{
		{key: "INFRA-2", ask: "question", kind: "ask.opened", actorKind: "session", session: "asker", at: at(0)},
		{key: "INFRA-2", ask: "question", kind: "ask.answered", actorKind: "user", session: "alice", at: at(1)},
		{key: "INFRA-2", ask: "question", kind: "ask.opened", actorKind: "user", session: "alice", withdrawn: true, at: at(2)},
		{key: "INFRA-2", ask: "question", kind: "ask.answered", actorKind: "user", session: "alice", at: at(3)},
		{key: "INFRA-2", ask: "question", kind: "ask.opened", actorKind: "user", session: "alice", at: at(4)},
	}, map[string]string{"asker": "Legion implementer · INFRA-1"})
	want := []askTurn{
		{on: "INFRA-2", by: "INFRA-1", stretch: span{from: at(0), to: at(1)}},
		{on: "INFRA-2", by: "INFRA-1", stretch: span{from: at(2), to: at(3)}},
	}
	if !slices.Equal(p.asks, want) {
		t.Errorf("the ask's waits are %+v, want %+v", p.asks, want)
	}
}
