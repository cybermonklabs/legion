package mergebot

import "time"

const (
	StepInterval    = time.Minute
	StagingInterval = 2 * time.Minute
	LandingInterval = 30 * time.Second
	StagingRunGrace = 10 * time.Minute
)

type Intervals struct {
	Step, Staging, Landing, StagingRunGrace time.Duration
}

func (b *Bot) intervals() Intervals {
	i := b.Intervals
	for _, d := range []struct {
		value    *time.Duration
		fallback time.Duration
	}{{&i.Step, StepInterval}, {&i.Staging, StagingInterval}, {&i.Landing, LandingInterval}, {&i.StagingRunGrace, StagingRunGrace}} {
		if *d.value <= 0 {
			*d.value = d.fallback
		}
	}
	return i
}

func (b *Bot) stagingPace(repo string) time.Duration {
	if b.landingClocks[repo] != nil || b.sweepMissed[repo] {
		return b.intervals().Landing / 2
	}
	return b.intervals().Staging
}

// stepPace is the landing's pace while a repository whose mode stages or lands holds a landing clock,
// or while the start sweep of a repository in land or drain found the window's lease held
// (noteSweepLease). Step takes no staging step of a repository whose mode is off or print, so no
// step would end its clock: stepPace drops it, and drops a sweep's miss where the mode no longer
// sweeps.
func (b *Bot) stepPace() time.Duration {
	b.step.Lock()
	defer b.step.Unlock()
	for repo := range b.landingClocks {
		if mode := b.Modes.Of(repo); mode != ModeStage && !finishesLanding(mode) {
			delete(b.landingClocks, repo)
		}
	}
	for repo := range b.sweepMissed {
		if !finishesLanding(b.Modes.Of(repo)) {
			delete(b.sweepMissed, repo)
		}
	}
	if len(b.landingClocks) != 0 || len(b.sweepMissed) != 0 {
		return b.intervals().Landing
	}
	return b.intervals().Step
}
