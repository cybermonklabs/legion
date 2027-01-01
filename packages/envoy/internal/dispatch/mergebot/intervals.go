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
	if b.landingClocks[repo] != nil {
		return b.intervals().Landing / 2
	}
	return b.intervals().Staging
}

func (b *Bot) stepPace() time.Duration {
	b.step.Lock()
	defer b.step.Unlock()
	if len(b.landingClocks) != 0 {
		return b.intervals().Landing
	}
	return b.intervals().Step
}
