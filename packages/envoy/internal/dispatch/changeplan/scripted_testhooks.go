//go:build testhooks

package changeplan

import (
	"context"
	"encoding/json"
	"maps"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
)

type scripted struct {
	issues  map[string]Issue
	yes     map[string]bool
	choices map[string]string
	titles  string
	listed  []Issue
	labels  []string
	scores  map[string]float64
	notes   *[]string
	steps   *[]string
	total   int
	calls   *int
	unsure  map[string]bool
	leans   map[string]bool
	text    string
	wrote   *string
	under   map[string][]Issue
	people  []Person
	shares  map[string]float64
	reads   map[string]string
	odds    map[string]map[string]float64
	mute    map[string]bool
}

func (s scripted) Issue(_ context.Context, key string) (Issue, bool, error) {
	issue, found := s.issues[key]
	return issue, found, nil
}

func (s scripted) Issues(_ context.Context, filter Filter) ([]Issue, int, error) {
	if filter.Parent != "" && s.under != nil {
		return slices.Clone(s.under[filter.Parent]), len(s.under[filter.Parent]), nil
	}
	return slices.Clone(s.listed), max(s.total, len(s.listed)), nil
}
func (s scripted) Labels(context.Context, string) ([]string, error)          { return s.labels, nil }
func (s scripted) Closest(context.Context, string, string) ([]string, error) { return nil, nil }
func (s scripted) Text(context.Context, string) (string, error)              { return s.text, nil }
func (s scripted) People(context.Context) ([]Person, bool, error)            { return s.people, true, nil }
func (s scripted) Projects(context.Context) ([]string, bool, error) {
	return []string{"DEMO", "OPS"}, true, nil
}
func (s scripted) Write(_ context.Context, _, input string) (string, error) {
	if s.wrote != nil {
		*s.wrote = input
	}
	return s.titles, nil
}
func (s scripted) Read(_ context.Context, path string, _ url.Values) (json.RawMessage, bool, error) {
	raw, found := s.reads[path]
	return json.RawMessage(raw), found, nil
}
func (s scripted) Starts(_ context.Context, label string) error {
	if s.steps != nil {
		*s.steps = append(*s.steps, "started "+label)
	}
	return nil
}
func (s scripted) Note(_ context.Context, label string) error {
	if s.notes != nil {
		*s.notes = append(*s.notes, label)
	}
	if s.steps != nil {
		*s.steps = append(*s.steps, "ended "+label)
	}
	return nil
}
func (s scripted) Decide(_ context.Context, _ json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
	found := map[string]agentloop.Decision{}
	if s.calls != nil {
		*s.calls++
	}
	for id, question := range questions {
		if s.mute[id] {
			continue
		}
		decision := agentloop.Decision{Choice: s.choices[id], Confidence: 1}
		var offered map[string]string
		if question.Type == "choice" {
			_ = json.Unmarshal(question.Criteria, &offered)
		}
		if odds, set := s.odds[id]; set {
			decision.Probabilities = map[string]float64{}
			for option, p := range odds {
				if _, held := offered[option]; held || offered == nil {
					decision.Probabilities[option] = p
				}
			}
			for option, p := range decision.Probabilities {
				if p > decision.Probabilities[decision.Choice] {
					decision.Choice = option
				}
			}
		}
		if question.Type == "choice" && decision.Choice == "" && offered != nil {
			decision.Choice = slices.Sorted(maps.Keys(offered))[0]
			for _, silent := range []string{unchanged, none, nobody, anyone, "open"} {
				if _, held := offered[silent]; held {
					decision.Choice = silent
					break
				}
			}
		}
		if s.unsure[id] {
			decision.Confidence = 0.4
		} else if s.leans[id] {
			decision.Confidence = 0.8
		}
		if share, set := s.shares[id]; set {
			decision.Confidence = share
		}
		if s.yes[id] || strings.HasPrefix(id, fitsOf) {
			decision.Noul = 1
		}
		if score, scored := s.scores[id]; scored {
			decision.Noul = score
		}
		found[id] = decision
	}
	return found, nil
}

func shownCall(t *testing.T, change agentwire.PlanChange) string {
	t.Helper()
	var call struct {
		Method string          `json:"method"`
		Path   string          `json:"path"`
		Body   json.RawMessage `json:"body"`
	}
	if change.Tool != agentwire.ToolDispatch || json.Unmarshal(change.Arguments, &call) != nil {
		t.Fatalf("the plan holds %s %s, want a call of the dispatch tool", change.Tool, change.Arguments)
	}
	target := strings.TrimPrefix(strings.TrimPrefix(call.Path, "/api/v2/"), "issues/")
	if call.Body == nil {
		return call.Method + " " + target
	}
	return call.Method + " " + target + " " + string(call.Body)
}
