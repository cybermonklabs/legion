package mergebot

import (
	"testing"
	"time"
)

func TestABotTakesTheDeploymentsPausesForEachIntervalItLeavesZero(t *testing.T) {
	deployment := Intervals{Step: StepInterval, Staging: StagingInterval, StagingRunGrace: StagingRunGrace, IntentRunSettle: IntentRunSettle}
	if got := (&Bot{}).intervals(); got != deployment {
		t.Fatalf("zero Intervals = %+v, want the deployment's %+v", got, deployment)
	}
	if got := (&Bot{Intervals: FastIntervals()}).intervals(); got != FastIntervals() {
		t.Fatalf("fast Intervals = %+v, want %+v", got, FastIntervals())
	}
	partial := (&Bot{Intervals: Intervals{Staging: time.Second}}).intervals()
	if want := (Intervals{Step: StepInterval, Staging: time.Second, StagingRunGrace: StagingRunGrace, IntentRunSettle: IntentRunSettle}); partial != want {
		t.Fatalf("Intervals with Staging alone = %+v, want %+v", partial, want)
	}
}

// The runtime proof runs on FastIntervals, so they keep each of the deployment's pauses in the same
// proportion to the step, as the recovery and settle checks assume.
func TestFastIntervalsKeepTheDeploymentsRatios(t *testing.T) {
	fast := FastIntervals()
	for _, pair := range []struct {
		name             string
		fast, deployment time.Duration
	}{
		{"Staging", fast.Staging, StagingInterval},
		{"StagingRunGrace", fast.StagingRunGrace, StagingRunGrace},
		{"IntentRunSettle", fast.IntentRunSettle, IntentRunSettle},
	} {
		if pair.fast%fast.Step != 0 || pair.deployment%StepInterval != 0 || pair.fast/fast.Step != pair.deployment/StepInterval {
			t.Errorf("%s: fast %v at step %v, deployment %v at step %v: not the same ratio", pair.name, pair.fast, fast.Step, pair.deployment, StepInterval)
		}
	}
}
