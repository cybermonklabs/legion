//go:build testhooks

package mergebot

import (
	"testing"
	"time"
)

func TestABotTakesTheDeploymentsPausesForEachIntervalItLeavesZero(t *testing.T) {
	deployment := Intervals{Step: StepInterval, Staging: StagingInterval, Landing: LandingInterval, StagingRunGrace: StagingRunGrace}
	if got := (&Bot{}).intervals(); got != deployment {
		t.Fatalf("zero Intervals = %+v, want the deployment's %+v", got, deployment)
	}
	if got := (&Bot{Intervals: FastIntervals()}).intervals(); got != FastIntervals() {
		t.Fatalf("fast Intervals = %+v, want %+v", got, FastIntervals())
	}
	partial := (&Bot{Intervals: Intervals{Staging: time.Second}}).intervals()
	if want := (Intervals{Step: StepInterval, Staging: time.Second, Landing: LandingInterval, StagingRunGrace: StagingRunGrace}); partial != want {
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
		{"StagingRunGrace", fast.StagingRunGrace, StagingRunGrace},
	} {
		if pair.fast%fast.Step != 0 || pair.deployment%StepInterval != 0 || pair.fast/fast.Step != pair.deployment/StepInterval {
			t.Errorf("%s: fast %v at step %v, deployment %v at step %v: not the same ratio", pair.name, pair.fast, fast.Step, pair.deployment, StepInterval)
		}
	}
}

// A landing's clock keeps the bot at the landing's pace only while the repository's mode stages or
// lands. Step takes no staging step of a repository whose mode is off or print, so once the mode
// changes to one of them no later step ends the clock.
func TestTheLandingPaceEndsWhenTheModeNoLongerLands(t *testing.T) {
	for _, row := range []struct {
		mode string
		want time.Duration
	}{{ModeOff, StepInterval}, {ModePrint, StepInterval}, {ModeLand, LandingInterval}, {ModeDrain, LandingInterval}} {
		b := &Bot{Modes: Modes{"acme/widgets": row.mode}, landingClocks: map[string]*landingClock{"acme/widgets": {}}}
		if got := b.stepPace(); got != row.want {
			t.Errorf("mode %s with a landing clock: step pace %v, want %v", row.mode, got, row.want)
		}
	}
}
