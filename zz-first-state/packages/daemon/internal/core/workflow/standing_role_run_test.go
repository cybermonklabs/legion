package workflow

import (
	"reflect"
	"testing"
)

func atTheGateWhereAReviewerStood(standing LineStep, own ...Run) State {
	m := Task{ID: "m", At: 2, State: TaskRunning, Wait: WaitAttestation, PassedHead: "m1", JoinedHead: "m1", JoinAttempt: 2,
		PullState: PullRequestOpen, PullHead: "m1", Line: []LineStep{
			{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
			standing,
			{Phase: Retro, Role: Implementer, Claim: cImplementer},
			{Phase: Merging, Role: Merger, Claim: cMerger},
		}}
	return State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true, Tasks: []Task{m},
		PullRequest: PullRequest{State: PullRequestOpen, Head: "m1", Number: 12, Task: "m"},
		Rows:        []Row{{Task: "m", Place: 2, Role: standing.Role, Claim: standing.Claim, Verdict: VerdictPass, Commit: "m1", Completed: 200}},
		Runs: append([]Run{
			{Task: "m", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 4, Given: true, Ended: true},
			{Task: "m", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 3, Given: true, Ended: true},
		}, own...)}
}

func TestTheGateEndsTheRunOfTheStepNowAtThePlace(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		standing LineStep
		run      Run
	}{
		{"the owner's acceptance, whose run has entry 0", LineStep{Phase: Accepting, Role: Architect, Claim: owner, Owner: true},
			Run{Task: "m", Place: 2, Role: Architect, Claim: owner, Ended: true}},
		{"a tester's first entry", LineStep{Phase: Testing, Role: Tester, Claim: cTester, Attests: true},
			Run{Task: "m", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Given: true, Ended: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := atTheGateWhereAReviewerStood(c.standing, c.run)
			if c.standing.Attests {
				start.Evidence = []Attestation{{Task: "m", Attester: "m", Position: 2, Entry: 1, Attempt: 2,
					SourceHead: "m0", ReadHead: "m0", Verdict: VerdictPass}}
				held, effects := Step(start, NewSettle(300))
				if m := held.Tasks[0]; m.At != 2 || m.Wait != WaitAttestation || len(effects) != 0 {
					t.Fatalf("the earlier head's attestation leaves task %+v with effects %+v, want it held at the gate", m, effects)
				}
				start = held
				start.Evidence = []Attestation{{Task: "m", Attester: "m", Position: 2, Entry: 1, Attempt: 2,
					SourceHead: "m1", ReadHead: "m1", Verdict: VerdictPass}}
			}
			got, effects := Step(start, NewSettle(400))
			if m := got.Tasks[0]; m.At != 3 || m.State != TaskRunning || m.Wait != "" {
				t.Errorf("task m = %+v, want it running at its retro after the gate", m)
			}
			var ended []StepRecord
			for _, e := range effects {
				if e.Kind == EffectEndStep && e.Step.Task == "m" && e.Step.Place == 2 {
					ended = append(ended, e.Step)
				}
			}
			if len(ended) != 1 || ended[0].Role != c.run.Role || ended[0].Claim != c.run.Claim ||
				ended[0].Entry != c.run.Entry || ended[0].Result != ResultPassed {
				t.Errorf("ends at place 2 = %+v, want one passed end for %s entry %d", ended, c.run.Role, c.run.Entry)
			}
		})
	}
}

func TestATaskWithOnlyAnotherRolesRunStaysAtItsAttestationGate(t *testing.T) {
	t.Parallel()
	start := atTheGateWhereAReviewerStood(LineStep{Phase: Testing, Role: Tester, Claim: cTester, Attests: true})
	if run, ok := standingRun(start.Runs, start.Tasks[0], 2); ok {
		t.Fatalf("the tester has a standing run %+v, want none with only the departed reviewer's run at place 2", run)
	}
	got, effects := Step(start, NewSettle(300))
	if m := got.Tasks[0]; m.At != 2 || m.State != TaskRunning || m.Wait != WaitAttestation || len(effects) != 0 {
		t.Errorf("task m = %+v with effects %+v, want it held at place 2 with no tester's attestation", m, effects)
	}
}

func TestAnAttesterThatNeverRanStartsWhateverRanAtItsPlaceBefore(t *testing.T) {
	t.Parallel()
	start := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true,
		Tasks: []Task{
			{ID: "a", Line: implementing(cImplA), At: 1, State: TaskDone, PassedHead: "a1", JoinedHead: "a1",
				JoinedInputs: []Input{{Key: "head:a", Head: "a1"}}},
			{ID: "c", Line: []LineStep{{Phase: Testing, Role: Tester, Claim: cTester, Attests: true}}, At: 1, State: TaskRunning,
				Wait: WaitAttestation, Needs: []string{"a"}},
		},
		Runs: []Run{
			{Task: "a", Place: 1, Role: Implementer, Claim: cImplA, Entry: 1, Given: true},
			{Task: "c", Place: 1, Role: Reviewer, Claim: cReviewer, Entry: 3, Given: true, Ended: true},
		}}
	got, effects := Step(start, NewSettle(300))
	started := 0
	for _, e := range effects {
		if e.Kind == EffectStartCarriedTask && e.CarriedTask == "c" {
			started++
		}
	}
	if c := got.Tasks[1]; started != 1 || c.Wait != "" || c.JoinAttempt != 1 {
		t.Errorf("task c = %+v with %d starts (effects %+v); want its tester started once, since only a reviewer ran at its place", c, started, effects)
	}
}

func TestAnInputsHeadIsToldToTheWorkerOfTheStandingStep(t *testing.T) {
	t.Parallel()
	attested := Task{ID: "k", State: TaskDone, At: 1, Needs: []string{"a"}, Line: []LineStep{{Phase: Testing, Role: Tester, Claim: "LEG-7/k", Attests: true}}}
	reviewed := Run{Task: "m", Place: 2, Role: Reviewer, Claim: cReviewer, Entry: 3, Given: true, Ended: true}
	implemented := Run{Task: "m", Place: 1, Role: Implementer, Claim: cImplementer, Entry: 1, Given: true, Ended: true}
	for _, c := range []struct {
		name string
		wait string
		runs []Run
		want Run
	}{
		{"the tester at the place", "", []Run{implemented, reviewed, {Task: "m", Place: 2, Role: Tester, Claim: cTester, Entry: 1, Given: true}},
			Run{Claim: cTester, Role: Tester}},
		{"the implementer before it, while the tester waits for its agent", WaitAgent, []Run{implemented, reviewed},
			Run{Claim: cImplementer, Role: Implementer}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			start := State{Issue: issueKey, Tree: treeKey, Generation: 3, Owner: owner, Attests: true, Runs: c.runs,
				Tasks: []Task{
					{ID: "a", Line: implementing(cImplA), At: 1, State: TaskDone, PassedHead: "a1"},
					attested,
					{ID: "m", At: 2, State: TaskRunning, Wait: c.wait, Needs: []string{"a"}, Line: []LineStep{
						{Phase: Implementing, Role: Implementer, Claim: cImplementer, Implements: true},
						{Phase: Testing, Role: Tester, Claim: cTester},
					}},
				},
				Evidence: []Attestation{{Task: "a", Attester: "k", Position: 1, Entry: 1, SourceHead: "a1", ReadHead: "k1", Verdict: VerdictPass}}}
			_, effects := Step(start, NewSettle(300))
			var told []Run
			for _, e := range effects {
				if e.Kind == EffectTell && e.Tell.Task == "m" {
					told = append(told, Run{Claim: e.Tell.Claim, Role: e.Tell.Role})
				}
			}
			if !reflect.DeepEqual(told, []Run{c.want}) {
				t.Errorf("the attested head of task a is told to %+v; want %+v alone, and not the reviewer that stood at place 2 before", told, c.want)
			}
		})
	}
}
