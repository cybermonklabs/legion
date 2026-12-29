package goingrun

import "fmt"

// Level is what one of R10's levels sets for a run: the most model calls it makes, and the most
// output tokens and the reasoning effort of each call. A level sets no time: at every level each
// period of work lasts at most WorkPeriod.
type Level struct {
	Calls        int
	OutputTokens int
	Effort       string
}

// Levels holds each level by the name going_runs.level holds.
var Levels = map[string]Level{
	"fast":     {Calls: 6, OutputTokens: 4000, Effort: "low"},
	"standard": {Calls: 24, OutputTokens: 8000, Effort: "medium"},
	"deep":     {Calls: 80, OutputTokens: 16000, Effort: "high"},
}

// LevelOf answers the level named name, and Standard for a name that is no level, as the run's
// read does for a run saved with none.
func LevelOf(name string) Level {
	if level, ok := Levels[name]; ok {
		return level
	}
	return Levels["standard"]
}

var modelCallLimit = fmt.Sprintf(`(case r.level when 'fast' then %d when 'deep' then %d else %d end)`,
	Levels["fast"].Calls, Levels["deep"].Calls, Levels["standard"].Calls)
