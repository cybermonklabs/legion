package changeplan

import (
	"context"
	"encoding/json"
	"errors"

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

// ReadWants reads what request asks Dispatch to write, with the one typed decision that Plan makes
// first, and reads nothing else.
func ReadWants(ctx context.Context, decide Decide, request Request) (Wants, error) {
	p := &planner{ctx: ctx, source: decideOnly{decide}, request: request, typed: request.Words, said: request.Words,
		issues: map[string]*Issue{}}
	asked, err := p.intent()
	if err != nil {
		return Wants{}, err
	}
	return Wants{Create: asked.create, Change: len(asked.fields) != 0 || asked.beyond}, nil
}

var errOnlyDecides = errors.New("changeplan: reading what a request wants makes no read")

type decideOnly struct{ decide Decide }

func (d decideOnly) Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	return d.decide(ctx, state, questions)
}

func (decideOnly) Issue(context.Context, string) (Issue, bool, error) {
	return Issue{}, false, errOnlyDecides
}
func (decideOnly) Issues(context.Context, Filter) ([]Issue, int, error) {
	return nil, 0, errOnlyDecides
}
func (decideOnly) Labels(context.Context, string) ([]string, error) { return nil, errOnlyDecides }
func (decideOnly) Closest(context.Context, string, string) ([]string, error) {
	return nil, errOnlyDecides
}
func (decideOnly) Text(context.Context, string) (string, error)          { return "", errOnlyDecides }
func (decideOnly) People(context.Context) ([]Person, error)              { return nil, errOnlyDecides }
func (decideOnly) Projects(context.Context) ([]string, error)            { return nil, errOnlyDecides }
func (decideOnly) Write(context.Context, string, string) (string, error) { return "", errOnlyDecides }
func (decideOnly) Note(context.Context, string) error                    { return errOnlyDecides }
