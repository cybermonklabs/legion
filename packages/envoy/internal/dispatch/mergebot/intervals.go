package mergebot

import "time"

// A deployment's pauses, which a Bot with zero Intervals takes.
const (
	// StepInterval is the bot's tick between window evaluations, and the tree step's claim: it
	// keeps the one-minute polling granularity the tree check's ten-minute CI start grace needs.
	StepInterval    = time.Minute
	StagingInterval = 2 * time.Minute
	StagingRunGrace = 10 * time.Minute
)

// Intervals are a Bot's pauses, each zero for the deployment's constant above: Step, its tick and
// the tree step's claim; Staging, the staging step's claim; and StagingRunGrace, the start grace
// of a staging's and a tree check's push. They are a value of the Bot, not of the build, so a test
// process's shorter pauses change no package's compiled API and every package that imports this
// one compiles the same for both.
type Intervals struct {
	Step, Staging, StagingRunGrace time.Duration
}

// FastIntervals keep the deployment's ratios on seconds, for whole-process tests whose holds, red
// verdicts, tree checks and recoveries need repeated polls (cmd/dispatch's
// DISPATCH_TEST_MERGE_BOT_FAST).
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
