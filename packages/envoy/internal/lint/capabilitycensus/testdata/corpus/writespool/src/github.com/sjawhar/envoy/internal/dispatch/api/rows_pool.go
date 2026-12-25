package api

import (
	"context"
	"strings"
	"sync"
)

// judgePool judges a step of POST /api/v2/writes/pool: it gathers the step's key in a builder from
// a pool.
func (s *server) judgePool(ctx context.Context, q queryer, step ruleStep) (*ruleAtCall, error) {
	_ = gatherPooledStep(step)
	return nil, nil
}

// stepMakers are the makers of a step's builders, by the step's route.
var stepMakers = map[string]func() any{"default": func() any { return new(strings.Builder) }}

// pooledSteps keeps the builders a step's key is gathered in.
var pooledSteps sync.Pool

// useStepMaker makes pooledSteps make its builders with the maker of route, an element of a map,
// which no store the census follows names.
func useStepMaker(route string) { pooledSteps.New = stepMakers[route] }

// A Get of a pool whose New holds a func the census cannot follow: the walk cannot judge what Get
// runs where the pool keeps no value.
// corpus: writes/pool-new-unread
func gatherPooledStep(step ruleStep) string {
	builder := pooledSteps.Get().(*strings.Builder)
	builder.Reset()
	builder.WriteString(step.key)
	return builder.String()
}
