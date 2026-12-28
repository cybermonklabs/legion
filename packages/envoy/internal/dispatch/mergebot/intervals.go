package mergebot

import "time"

const (
	StepInterval    = time.Minute
	StagingInterval = 2 * time.Minute
	StagingRunGrace = 10 * time.Minute
)

type Intervals struct {
	Step, Staging, StagingRunGrace time.Duration
}

func FastIntervals() Intervals {
	return Intervals{Step: time.Second, Staging: 2 * time.Second, StagingRunGrace: 10 * time.Second}
}

func (b *Bot) intervals() Intervals {
	i := b.Intervals
	for _, d := range []struct {
		value    *time.Duration
		fallback time.Duration
	}{{&i.Step, StepInterval}, {&i.Staging, StagingInterval}, {&i.StagingRunGrace, StagingRunGrace}} {
		if *d.value <= 0 {
			*d.value = d.fallback
		}
	}
	return i
}
