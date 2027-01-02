package changeplan

import (
	"context"
	"encoding/json"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/agentloop"
)

var standing = []string{none, nobody, unchanged, unassigned, anyone, unlisted, group, eachOne, several}

func decided(ctx context.Context, source decider, state json.RawMessage, questions map[string]agentloop.Question, beside ...string) (answers, error) {
	asked := maps.Clone(questions)
	for id, question := range asked {
		if _, long := agentloop.LongChoice(question); long {
			question.Kept = slices.Concat(standing, question.Kept)
			question.None = none
			asked[id] = question
		}
	}
	return decidedOnce(ctx, source, state, asked, beside...)
}
