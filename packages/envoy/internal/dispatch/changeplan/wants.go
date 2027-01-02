package changeplan

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/agentloop"
)

// Decide asks the typed decision model questions about state.
type Decide func(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error)

// Wants is what a request asks Dispatch to write, read with the questions of the operations that
// Plan asks first. Create says it asks for one or more new issues. Change says it asks to change
// existing issues, their links or claims, or to write beside them, such as a comment or a message.
type Wants struct {
	Create bool
	Change bool
}

func wantsPlanner(request Request) *planner {
	return &planner{request: request, typed: request.Words, said: request.Words, issues: map[string]*Issue{}}
}

func wantsOf(asked intent) Wants {
	return Wants{Create: asked.create, Change: len(asked.fields) != 0 || asked.beyond}
}
