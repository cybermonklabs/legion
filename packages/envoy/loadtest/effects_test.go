package main

import "testing"

// effectsState is the state of the measure id in evaluateEffects(input), and its value (0 for an
// unmeasured measure, which carries none).
func effectsState(t *testing.T, input effectsInput, id string) (measureState, float64) {
	t.Helper()
	for _, m := range evaluateEffects(input) {
		if m.ID == id {
			v := 0.0
			if m.Value != nil {
				v = *m.Value
			}
			return m.State, v
		}
	}
	t.Fatalf("no measure %s in the effects report", id)
	return "", 0
}

// cleanEffects is a run with no fault, which each test perturbs in one place so that only the one
// measure it is about changes.
func cleanEffects() effectsInput {
	return effectsInput{
		Writes: []effectsWrite{
			{Kind: "issue", Ref: "ACME-11", Project: "ACME", DBCount: 1},
			{Kind: "comment", Ref: "c-1", Project: "ACME", DBCount: 1},
		},
		Numbers: []effectsNumber{{"ACME", 11}, {"ACME", 12}, {"BET", 5}},
		Links:   []effectsLink{{"ACME", "ACME-11", "ACME", "ACME-12"}},
		Subscribers: []effectsSubscriber{{
			Name: "s1",
			Owed: map[string][]int64{"ACME": {1, 2, 3}},
			Got:  map[string][]int64{"ACME": {1, 2, 3}},
		}},
	}
}

// A clean run passes every effects measure.
func TestEffectsCleanRunPassesEveryMeasure(t *testing.T) {
	t.Parallel()
	for _, id := range []string{measureEffectsLost, measureEffectsDoubled, measureEffectsGaps,
		measureEffectsCycles, measureEffectsOrder, measureEffectsMissed} {
		if state, v := effectsState(t, cleanEffects(), id); state != measurePass || v != 0 {
			t.Errorf("%s is %s at %g on a clean run, want a pass at 0", id, state, v)
		}
	}
}

func TestEffectsFindALostWrite(t *testing.T) {
	t.Parallel()
	input := cleanEffects()
	input.Writes[0].DBCount = 0 // the acknowledged write is in no row of the database
	if state, v := effectsState(t, input, measureEffectsLost); state != measureFail || v != 1 {
		t.Errorf("effects.lost is %s at %g, want a fail at 1", state, v)
	}
	if state, _ := effectsState(t, input, measureEffectsDoubled); state != measurePass {
		t.Errorf("a lost write is not a doubled write: effects.doubled is %s", state)
	}
}

func TestEffectsFindADoubledWrite(t *testing.T) {
	t.Parallel()
	input := cleanEffects()
	input.Writes[1].DBCount = 2 // the acknowledged write is in two rows of the database
	if state, v := effectsState(t, input, measureEffectsDoubled); state != measureFail || v != 1 {
		t.Errorf("effects.doubled is %s at %g, want a fail at 1", state, v)
	}
	if state, _ := effectsState(t, input, measureEffectsLost); state != measurePass {
		t.Errorf("a doubled write is not a lost write: effects.lost is %s", state)
	}
}

func TestEffectsFindAGapInNumbers(t *testing.T) {
	t.Parallel()
	input := cleanEffects()
	input.Numbers = []effectsNumber{{"ACME", 11}, {"ACME", 13}} // 12 is missing in ACME
	if state, v := effectsState(t, input, measureEffectsGaps); state != measureFail || v != 1 {
		t.Errorf("effects.number_gaps is %s at %g, want a fail at 1", state, v)
	}
}

func TestEffectsFindACrossProjectCycle(t *testing.T) {
	t.Parallel()
	input := cleanEffects()
	// ACME-11 is blocked by BET-5 and BET-5 by ACME-11: a cycle across two projects.
	input.Links = []effectsLink{
		{"ACME", "ACME-11", "BET", "BET-5"},
		{"BET", "BET-5", "ACME", "ACME-11"},
	}
	if state, v := effectsState(t, input, measureEffectsCycles); state != measureFail || v != 1 {
		t.Errorf("effects.cross_project_cycles is %s at %g, want a fail at 1", state, v)
	}
	// A cycle inside one project is no cross-project cycle.
	input.Links = []effectsLink{
		{"ACME", "ACME-11", "ACME", "ACME-12"},
		{"ACME", "ACME-12", "ACME", "ACME-11"},
	}
	if state, _ := effectsState(t, input, measureEffectsCycles); state != measurePass {
		t.Errorf("a cycle inside one project is no cross-project cycle: effects.cross_project_cycles is %s", state)
	}
}

func TestEffectsFindAnOutOfOrderFrame(t *testing.T) {
	t.Parallel()
	input := cleanEffects()
	input.Subscribers[0].Got["ACME"] = []int64{1, 3, 2} // the owner's events out of order
	if state, v := effectsState(t, input, measureEffectsOrder); state != measureFail || v != 1 {
		t.Errorf("effects.out_of_order is %s at %g, want a fail at 1", state, v)
	}
	if state, _ := effectsState(t, input, measureEffectsMissed); state != measurePass {
		t.Errorf("an out-of-order frame is not a missed frame: effects.missed_frames is %s", state)
	}
}

func TestEffectsFindAMissedFrame(t *testing.T) {
	t.Parallel()
	input := cleanEffects()
	input.Subscribers[0].Got["ACME"] = []int64{1, 3} // seq 2 was owed and not got
	if state, v := effectsState(t, input, measureEffectsMissed); state != measureFail || v != 1 {
		t.Errorf("effects.missed_frames is %s at %g, want a fail at 1", state, v)
	}
}

// A gated measure the run has no evidence to judge is unmeasured, not a pass: a check that cannot
// fail is no check. Seen failing first: today each of these gives a pass at 0.
func TestEffectsWithNoEvidenceAreUnmeasured(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		id    string
		strip func(*effectsInput)
	}{
		{"no issue created", measureEffectsGaps, func(in *effectsInput) { in.Numbers = nil }},
		{"no blocked_by link", measureEffectsCycles, func(in *effectsInput) { in.Links = nil }},
		{"no frame owed (out of order)", measureEffectsOrder, func(in *effectsInput) { in.Subscribers = nil }},
		{"no frame owed (missed)", measureEffectsMissed, func(in *effectsInput) { in.Subscribers = nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			input := cleanEffects()
			c.strip(&input)
			if state, _ := effectsState(t, input, c.id); state != measureUnmeasured {
				t.Errorf("%s with %s is %s, want unmeasured", c.id, c.name, state)
			}
		})
	}
	// lost and doubled are still judged from the acknowledged writes a clean run holds.
	input := cleanEffects()
	input.Numbers, input.Links, input.Subscribers = nil, nil, nil
	for _, id := range []string{measureEffectsLost, measureEffectsDoubled} {
		if state, v := effectsState(t, input, id); state != measurePass || v != 0 {
			t.Errorf("%s is %s at %g, want a pass at 0 from the clean writes", id, state, v)
		}
	}
}
