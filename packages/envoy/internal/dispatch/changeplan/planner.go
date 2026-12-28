// Package changeplan turns a person's words into the changes a command-bar plan proposes.
// Typed decisions choose the operations, the issues and every value. Code reads the issues
// and builds the rows. The writing model only words the titles of new issues.
package changeplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
)

const (
	maxChanges    = 50
	maxCandidates = 240
	batchSize     = 40
	likely        = 0.5
)

type Issue struct {
	Key       string   `json:"key"`
	Project   string   `json:"project"`
	Title     string   `json:"title"`
	Status    string   `json:"status"`
	Priority  *int     `json:"priority"`
	Labels    []string `json:"labels"`
	Parent    *string  `json:"parent"`
	BlockedBy []string `json:"blocked_by"`
	Assignee  *string  `json:"assignee"`
	DueDate   *string  `json:"due_date"`
	Claimed   bool     `json:"claimed"`
}

type Person struct {
	Email string `json:"email"`
	Name  string `json:"name"`
}

type Filter struct {
	Project  string
	Parent   string
	Statuses []string
	Labels   []string
	Open     bool
	Words    string
}

type Source interface {
	Issue(ctx context.Context, key string) (Issue, bool, error)
	Issues(ctx context.Context, filter Filter) (issues []Issue, more bool, err error)
	Text(ctx context.Context, key string) (string, error)
	People(ctx context.Context) ([]Person, error)
	Projects(ctx context.Context) ([]string, error)
	Decide(ctx context.Context, state json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error)
	Write(ctx context.Context, system, input string) (string, error)
	Note(ctx context.Context, label string) error
}

type Request struct {
	Words   string
	Earlier []string
	Issue   string
	Project string
	Person  string
	Now     time.Time
}

type Outcome struct {
	Proposal *agentwire.PlanProposal
	Question string
}

type askError struct{ question string }

func (e askError) Error() string { return e.question }

func ask(format string, args ...any) error { return askError{fmt.Sprintf(format, args...)} }

func Plan(ctx context.Context, source Source, request Request) (Outcome, error) {
	p := &planner{ctx: ctx, source: source, request: request, issues: map[string]*Issue{}}
	proposal, err := p.plan()
	var asked askError
	if errors.As(err, &asked) {
		return Outcome{Question: asked.question}, nil
	}
	if err != nil {
		return Outcome{}, err
	}
	return Outcome{Proposal: proposal}, nil
}

type planner struct {
	ctx      context.Context
	source   Source
	request  Request
	issues   map[string]*Issue
	named    []string
	projects []string
	people   []Person
	labels   []string
	targets  []string
	created  []draftIssue
	texts    map[string]string
	changes  []agentwire.PlanChange
}

func (p *planner) plan() (*agentwire.PlanProposal, error) {
	if err := p.read(); err != nil {
		return nil, err
	}
	asked, err := p.intent()
	if err != nil {
		return nil, err
	}
	if !asked.changes() {
		return nil, ask("I did not find a change in that. What do you want to change, and on which issue?")
	}
	if err := p.target(asked); err != nil {
		return nil, err
	}
	if asked.create {
		if err := p.draft(); err != nil {
			return nil, err
		}
	}
	if err := p.values(asked); err != nil {
		return nil, err
	}
	switch count := len(p.changes); {
	case count == 0 && len(p.targets) == 0:
		return nil, ask("Which issue do you mean?")
	case count == 0:
		return nil, ask("Nothing would change: %s already reads that way. What do you want instead?", joined(p.targets))
	case count > maxChanges:
		return nil, ask("That is %d changes, and one plan holds %d. Which issues come first?", count, maxChanges)
	}
	return &agentwire.PlanProposal{Summary: p.summary(), Changes: p.changes}, nil
}

func (p *planner) read() error {
	for _, key := range issueKeys(p.request.Words) {
		found, err := p.load(key)
		if err != nil {
			return err
		}
		if !found {
			return ask("I cannot find %s. Which issue do you mean?", key)
		}
		p.named = append(p.named, key)
	}
	if p.request.Issue != "" {
		if _, err := p.load(p.request.Issue); err != nil {
			return err
		}
	}
	var err error
	if p.projects, err = p.source.Projects(p.ctx); err != nil {
		return err
	}
	p.people, err = p.source.People(p.ctx)
	return err
}

func (p *planner) load(key string) (bool, error) {
	if p.issues[key] != nil {
		return true, nil
	}
	issue, found, err := p.source.Issue(p.ctx, key)
	if err != nil || !found {
		return false, err
	}
	p.issues[key] = &issue
	return true, p.source.Note(p.ctx, "Read "+key)
}

func (p *planner) decide(state map[string]any, questions map[string]agentloop.Question) (answers, error) {
	state["request"] = p.request.Words
	if len(p.request.Earlier) != 0 {
		state["earlier_requests"] = p.request.Earlier
	}
	if page := p.issues[p.request.Issue]; page != nil {
		state["this_issue"] = page
	} else if p.request.Project != "" {
		state["this_project"] = p.request.Project
	}
	raw, err := json.Marshal(state)
	if err != nil {
		return nil, err
	}
	return p.source.Decide(p.ctx, raw, questions)
}

func (p *planner) change(tool string, arguments map[string]any, needs ...int) error {
	raw, err := json.Marshal(arguments)
	if err != nil {
		return err
	}
	p.changes = append(p.changes, agentwire.PlanChange{Tool: tool, Arguments: raw, Needs: needs})
	return nil
}

func (p *planner) summary() string {
	touched := map[string]bool{}
	created := 0
	for _, change := range p.changes {
		var arguments struct {
			Issue string `json:"issue"`
		}
		_ = json.Unmarshal(change.Arguments, &arguments)
		if arguments.Issue == "" {
			created++
		} else {
			touched[arguments.Issue] = true
		}
	}
	var parts []string
	if created != 0 {
		parts = append(parts, "File "+counted(created, "issue"))
	}
	if len(touched) != 0 {
		keys := slices.Sorted(mapsKeys(touched))
		verb := "Change "
		if created != 0 {
			verb = "change "
		}
		if len(keys) > 3 {
			parts = append(parts, verb+counted(len(keys), "issue"))
		} else {
			parts = append(parts, verb+joined(keys))
		}
	}
	return strings.Join(parts, " and ")
}
