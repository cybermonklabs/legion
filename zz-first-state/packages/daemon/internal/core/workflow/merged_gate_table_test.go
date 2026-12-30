package workflow

import (
	"reflect"
	"testing"
)

var ownHeadReadStep = []LineStep{{Phase: Implementing, Role: Implementer, Claim: "impl", Implements: true}}

func ownHeadReadA() Task {
	return Task{ID: "a", Line: ownHeadReadStep, At: 1, State: TaskDone, PassedHead: "head-a"}
}

func ownHeadMergeLine() []LineStep {
	return []LineStep{ownHeadReadStep[0], {Phase: Merging, Role: Merger, Claim: "merger"}}
}

func mergedGateM(inputs []Input, pull string) Task {
	return Task{ID: "m", At: 1, State: TaskRunning, Wait: WaitAttestation, Needs: []string{"a"}, PassedHead: "h",
		JoinedHead: "h", JoinedInputs: inputs, PullState: pull, PullHead: "h",
		PullRepo: "o/r", PullNumber: 7, Line: ownHeadMergeLine()}
}

func mergedGateShut(pull string) State {
	s := mergedGateAt(nil, pull, mergedGatePull(pull))
	s.Tasks = append(s.Tasks, Task{ID: "o", Line: ownHeadReadStep, At: 1, State: TaskRunning})
	return s
}

func mergedGatePull(pull string) PullRequest {
	return PullRequest{State: pull, Head: "h", Repo: "o/r", Number: 7, Task: "m"}
}

func mergedGateAt(inputs []Input, pull string, issuePull PullRequest) State {
	return State{Attests: true, Issue: "L-1", Generation: 1, Owner: "arch",
		Tasks:       []Task{ownHeadReadA(), mergedGateM(inputs, pull)},
		PullRequest: issuePull,
		Rows:        []Row{{Task: "m", Place: 1, Role: Implementer, Completed: 1, Commit: "h"}},
		Runs:        []Run{{Task: "m", Place: 1, Role: Implementer, Claim: "impl-m", Entry: 1, Given: true}},
	}
}

func TestMergedGateTable(t *testing.T) {
	t.Parallel()
	merged := mergedGatePull(PullRequestMerged)
	for _, c := range []struct {
		name  string
		start State
		task  int
		want  Task
		kinds []EffectKind
		also  func(t *testing.T, effects []Effect)
	}{
		{name: "merged_moves", start: mergedGateAt(nil, PullRequestMerged, merged), task: 1,
			want:  Task{State: TaskVerifying, At: 2},
			kinds: []EffectKind{EffectNotice, EffectTakeMerge, EffectEndStep},
			also: func(t *testing.T, effects []Effect) {
				if e := effects[1]; e.Merge.Number != 7 || e.Step.Task != "m" || e.Step.Place != 2 {
					t.Errorf("take_merge names #%d, task %s at %d; want #7, m at 2", e.Merge.Number, e.Step.Task, e.Step.Place)
				}
			}},
		{name: "merged_with_open_sibling", start: mergedGateShut(PullRequestMerged), task: 1,
			want: Task{State: TaskDone, At: 2}, kinds: []EffectKind{EffectNotice, EffectTakeMerge, EffectEndStep}},
		{name: "unloaded_takes_merge", start: mergedGateAt(nil, PullRequestMerged, PullRequest{}),
			task: 1, want: Task{State: TaskVerifying, At: 2},
			kinds: []EffectKind{EffectNotice, EffectTakeMerge, EffectEndStep},
			also: func(t *testing.T, effects []Effect) {
				if e := effects[1]; e.Merge != (PullRequestKey{Repo: "o/r", Number: 7}) || e.Step.Task != "m" || e.Step.Place != 2 {
					t.Errorf("take_merge names %v, task %s at %d; want o/r#7, m at 2", e.Merge, e.Step.Task, e.Step.Place)
				}
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			got, effects := Step(c.start, NewSettle(100))
			task := got.Tasks[c.task]
			if task.State != c.want.State || task.At != c.want.At || task.Pass != c.want.Pass || task.Wait != c.want.Wait {
				t.Errorf("task %s after the settle: state %s, at %d, pass %d, wait %q; want %s, %d, %d, %q",
					task.ID, task.State, task.At, task.Pass, task.Wait, c.want.State, c.want.At, c.want.Pass, c.want.Wait)
			}
			if kinds := effectKindsOf(effects); !reflect.DeepEqual(kinds, c.kinds) {
				t.Fatalf("the settle emitted %v, want %v", kinds, c.kinds)
			}
			if c.also != nil {
				c.also(t, effects)
			}
		})
	}
}
