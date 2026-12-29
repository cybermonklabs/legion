package main

import (
	"slices"
	"testing"
)

func TestSharedRunRequiredProofCannotPassWhenEvidenceIsAbsent(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		in := judgeInput{SharedProof: enabled}
		measures := sharedProofMeasures(in, nil)
		code, _ := reportExit(measures)
		if enabled && code != exitUnmeasured {
			t.Fatalf("required absent proof exits %d, want unmeasured", code)
		}
		if !enabled && len(measures) != 0 {
			t.Fatalf("default run acquired a proof gate: %+v", measures)
		}
	}
}

func TestSharedRunRequiredProofNamesItsFailedControl(t *testing.T) {
	t.Parallel()
	proof := []measure{{ID: measureAchievedSpike, State: measureFail}, {ID: measureAchievedOwner, State: measurePass}}
	measures := sharedProofMeasures(judgeInput{SharedProof: true}, proof)
	code, named := reportExit(measures)
	if code != exitFail || !slices.Contains(named, measureSharedProof) {
		t.Fatalf("short spike exits %d naming %v, want failed shared proof", code, named)
	}
}
