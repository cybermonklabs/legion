package goingrun

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Level is what one of R10's levels sets for a run: the most model calls it makes, and the most
// output tokens and the reasoning effort of each call. A level sets no time: a run has no time
// limit.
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

// ReadLevel answers the name of the level run id was asked at, and standard for a run saved with
// none. LevelOf reads its bounds.
func ReadLevel(ctx context.Context, q store.Queryer, id string) (string, error) {
	var name string
	err := q.QueryRow(ctx, `select coalesce(level, 'standard') from going_runs where id = $1::uuid`, id).Scan(&name)
	return name, err
}
