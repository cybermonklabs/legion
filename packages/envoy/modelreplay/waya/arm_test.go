package waya

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type recordingArm struct {
	name    string
	actions []string
	fails   error
	carried *[]string
}

func (a recordingArm) Name() string { return a.name }

func (a recordingArm) Actions() []string { return a.actions }

func (a recordingArm) Carry(_ context.Context, step Step) error {
	*a.carried = append(*a.carried, a.name+" "+step.Action)
	return a.fails
}

func TestReplayGivesEachStepToTheArmOfItsAction(t *testing.T) {
	var carried []string
	trace := Trace{Steps: []Step{{Index: 1, Action: "publish"}, {Index: 2, Action: "handle"}, {Index: 3, Action: "publish"}}}

	err := Replay(t.Context(), trace,
		recordingArm{name: "fan-out", actions: []string{"handle", "writeRow"}, carried: &carried},
		recordingArm{name: "rig", actions: []string{"publish"}, carried: &carried})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"rig publish", "fan-out handle", "rig publish"}; !slices.Equal(carried, want) {
		t.Fatalf("the arms carried out %q, want %q", carried, want)
	}
}

func TestReplayRefusesATraceBeforeItsFirstStep(t *testing.T) {
	trace := Trace{Steps: []Step{{Index: 1, Action: "publish"}, {Index: 2, Action: "handle"}}}
	for _, tc := range []struct {
		name string
		arms map[string][]string
		want string
	}{
		{
			name: "no arm carries out a step",
			arms: map[string][]string{"rig": {"publish"}},
			want: "step 2: no arm carries out handle",
		},
		{
			name: "two arms carry out one action",
			arms: map[string][]string{"fan-out": {"handle", "publish"}, "rig": {"publish"}},
			want: "the arms fan-out and rig both carry out publish",
		},
		{
			name: "two arms carry out an action that the trace lacks",
			arms: map[string][]string{"fan-out": {"handle", "tick"}, "rig": {"publish", "tick"}},
			want: "the arms fan-out and rig both carry out tick",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var carried []string
			var arms []Arm
			for _, name := range []string{"fan-out", "rig"} {
				arms = append(arms, recordingArm{name: name, actions: tc.arms[name], carried: &carried})
			}

			err := Replay(t.Context(), trace, arms...)

			if err == nil || err.Error() != tc.want {
				t.Errorf("Replay gives %v, want %q", err, tc.want)
			}
			if len(carried) != 0 {
				t.Errorf("the arms carried out %q before the refusal", carried)
			}
		})
	}
}

func TestReplayStopsAtTheFirstStepThatFails(t *testing.T) {
	var carried []string
	differs := errors.New("the row holds 1, the model 2")
	trace := Trace{Steps: []Step{{Index: 1, Action: "publish"}, {Index: 2, Action: "writeRow"}, {Index: 3, Action: "publish"}}}

	err := Replay(t.Context(), trace,
		recordingArm{name: "rig", actions: []string{"publish"}, carried: &carried},
		recordingArm{name: "fan-out", actions: []string{"writeRow"}, fails: differs, carried: &carried})

	if !errors.Is(err, differs) || err.Error() != "step 2 (writeRow), arm fan-out: the row holds 1, the model 2" {
		t.Errorf("Replay gives %v, want the arm's error with its step and its arm", err)
	}
	if want := []string{"rig publish", "fan-out writeRow"}; !slices.Equal(carried, want) {
		t.Errorf("the arms carried out %q, want %q", carried, want)
	}
}
