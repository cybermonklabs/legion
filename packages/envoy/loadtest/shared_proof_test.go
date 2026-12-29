package main

import (
	"slices"
	"testing"
	"time"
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
	if code != exitFailed || !slices.Contains(named, measureSharedProof) {
		t.Fatalf("short spike exits %d naming %v, want failed shared proof", code, named)
	}
}

func TestSharedRunSlowStampedACKCannotPassTheRequiredGate(t *testing.T) {
	t.Parallel()
	for _, milliseconds := range []float64{1000, 1001, 30000} {
		p := attributionPass{Events: 230, AckBatches: 1, CommitToLastAckMS: &milliseconds}
		line := attributionAckLine(attributionPassesRecord{AckLines: 1}, &p)
		gate := sharedProofMeasures(judgeInput{SharedProof: true}, []measure{line})[0]
		if milliseconds > 1000 && gate.State != measureFail {
			t.Fatalf("stamped last ACK at %g ms qualified: %+v", milliseconds, gate)
		}
		if milliseconds == 1000 && gate.State == measureFail {
			t.Fatalf("exactly 1 s failed the ACK bound: %+v", gate)
		}
	}
}

func TestSharedRunZeroOwnerACKCannotPassTheRequiredGate(t *testing.T) {
	t.Parallel()
	m := diagnostic("outbox.destination.owner_topic.publish_round_trip.count", 0, unitCount)
	if got := sharedProofMeasures(judgeInput{SharedProof: true}, []measure{m})[0]; got.State != measureFail {
		t.Fatalf("zero owner-topic acknowledgements qualified: %+v", got)
	}
}

func TestSharedRunLoadRTTOutsideTheMeasuredWindowStaysUnmeasured(t *testing.T) {
	t.Parallel()
	in := judgeInput{SharedProof: true, Measured: reportWindow{From: winStart, To: winStart.Add(time.Minute)},
		NATSRTT: []natsRTTRecord{{Phase: "load", At: winStart.Add(-time.Second)}}}
	m := sharedProofMeasures(in, nil)[0]
	if m.State != measureUnmeasured || m.Value != nil {
		t.Fatalf("idle RTT probe qualified as under-load: %+v", m)
	}
}
