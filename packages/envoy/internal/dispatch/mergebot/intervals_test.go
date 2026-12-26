package mergebot

import (
	"testing"
	"time"
)

func TestABotTakesTheDeploymentsPausesForEachIntervalItLeavesZero(t *testing.T) {
	deployment := Intervals{Step: StepInterval, Staging: StagingInterval, StagingRunGrace: 10 * time.Minute}
	if got := (&Bot{StagingConfig: StagingConfig{RunGrace: 10 * time.Minute}}).intervals(); got != deployment {
		t.Fatalf("zero Intervals = %+v, want the deployment's %+v", got, deployment)
	}
	if got := (&Bot{Intervals: FastIntervals()}).intervals(); got != FastIntervals() {
		t.Fatalf("fast Intervals = %+v, want %+v", got, FastIntervals())
	}
	partial := (&Bot{StagingConfig: StagingConfig{RunGrace: 10 * time.Minute}, Intervals: Intervals{Staging: time.Second}}).intervals()
	if want := (Intervals{Step: StepInterval, Staging: time.Second, StagingRunGrace: 10 * time.Minute}); partial != want {
		t.Fatalf("Intervals with Staging alone = %+v, want %+v", partial, want)
	}
}

func TestFastIntervalsKeepTheDeploymentsRatios(t *testing.T) {
	fast := FastIntervals()
	for _, pair := range []struct {
		name             string
		fast, deployment time.Duration
	}{
		{"Staging", fast.Staging, StagingInterval},
		{"StagingRunGrace", fast.StagingRunGrace, 10 * time.Minute},
	} {
		if pair.fast%fast.Step != 0 || pair.deployment%StepInterval != 0 || pair.fast/fast.Step != pair.deployment/StepInterval {
			t.Errorf("%s: fast %v at step %v, deployment %v at step %v: not the same ratio", pair.name, pair.fast, fast.Step, pair.deployment, StepInterval)
		}
	}
}
