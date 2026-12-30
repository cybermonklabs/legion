package goingplan

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

// These projections describe the fields consumed from Dispatch route JSON.
// The tests encode the server's actual response types rather than these projections.
type issueSnapshot struct {
	Key              string          `json:"key"`
	Project          string          `json:"project"`
	Title            string          `json:"title"`
	Status           string          `json:"status"`
	Priority         *int            `json:"priority"`
	ResolvedPriority *int            `json:"resolved_priority"`
	PriorityFrom     *string         `json:"priority_from"`
	Rank             string          `json:"rank"`
	Labels           []string        `json:"labels"`
	Parent           *string         `json:"parent"`
	BlockedBy        []string        `json:"blocked_by"`
	Assignee         *string         `json:"assignee"`
	Components       json.RawMessage `json:"components"`
	Route            *string         `json:"route"`
	Repo             *string         `json:"repo"`
	DueDate          *string         `json:"due_date"`
	LastSeq          int64           `json:"last_seq"`
	AdvancesRevision int64           `json:"advances_revision"`
	ExternalLinks    []externalLink  `json:"external_links"`
	Advances         []struct {
		ID        string `json:"id"`
		Inherited bool   `json:"inherited"`
	} `json:"advances"`
	Claim *struct {
		Actor Holder `json:"actor"`
	} `json:"claim"`
}

type externalLink struct {
	URL  string `json:"url"`
	Kind string `json:"kind,omitempty"`
}

type askTarget struct {
	ID       string  `json:"id"`
	IssueKey *string `json:"issue_key"`
}

type askFollower struct {
	SessionID string `json:"session_id"`
}

// Observe reads the proposed change through the person's lookups. It never sends the change.
func Observe(ctx context.Context, lookups Lookups, row Row) (Observation, error) {
	if IsCall(row.Tool) {
		return observeCall(ctx, lookups, row)
	}
	tool, args, err := fieldArguments(row)
	if err != nil {
		return Observation{}, err
	}
	change, err := prepareFieldChange(ctx, lookups, row, tool, args)
	if err != nil {
		return Observation{}, err
	}
	shown := Observation{Item: change.ask.ID, Fields: []string{"following"}, Undoable: tool.Undo != goingtools.NotUndone}
	if change.ask.IssueKey != nil {
		shown.Issue = *change.ask.IssueKey
	}
	followers, err := readPlanItem[struct {
		Followers *[]askFollower `json:"followers"`
	}](ctx, lookups, "ask_followers", change.ask.ID)
	if err != nil {
		return Observation{}, err
	}
	if followers.Followers == nil {
		return Observation{}, fmt.Errorf("ask %s's read did not return its followers", change.ask.ID)
	}
	shown.Before, err = json.Marshal(followingValue(slices.ContainsFunc(*followers.Followers, func(item askFollower) bool {
		return item.SessionID == lookups.SessionID
	})))
	if err != nil {
		return Observation{}, err
	}
	return observationAfter(shown, followingValue(change.route.Method == http.MethodPut))
}

// FilterRelationships limits displayed values, never the arguments used by Translate.
func (shown *Observation) FilterRelationships(ctx context.Context, visible func(context.Context, []string) (map[string]bool, error)) error {
	if !slices.ContainsFunc(shown.Fields, func(field string) bool {
		return field == "issue" || field == "parent" || field == "blocked_by" || field == "priority"
	}) {
		return nil
	}
	type projection struct {
		body                 map[string]json.RawMessage
		parent, priorityFrom string
		blockers             []string
	}
	values := [...]*json.RawMessage{&shown.Before, &shown.After}
	var projections [len(values)]projection
	var keys []string
	for i, value := range values {
		p := &projections[i]
		if err := json.Unmarshal(*value, &p.body); err != nil {
			return err
		}
		if raw, ok := p.body["parent"]; ok {
			if err := json.Unmarshal(raw, &p.parent); err != nil {
				return err
			}
		}
		if raw, ok := p.body["priority_from"]; ok {
			if err := json.Unmarshal(raw, &p.priorityFrom); err != nil {
				return err
			}
		}
		if raw, ok := p.body["blocked_by"]; ok {
			if err := json.Unmarshal(raw, &p.blockers); err != nil {
				return err
			}
		}
		for _, key := range []string{p.parent, p.priorityFrom} {
			if _, symbolic := issueRef(key); key != "" && !symbolic {
				keys = append(keys, key)
			}
		}
		for _, key := range p.blockers {
			if _, symbolic := issueRef(key); !symbolic {
				keys = append(keys, key)
			}
		}
	}
	var allowed map[string]bool
	var err error
	if len(keys) != 0 {
		allowed, err = visible(ctx, keys)
		if err != nil {
			return err
		}
	}
	hidden := func(key string) bool {
		_, symbolic := issueRef(key)
		return key != "" && !symbolic && !allowed[key]
	}
	for i, p := range projections {
		changed := false
		if hidden(p.parent) {
			p.body["parent"] = json.RawMessage("null")
			changed = true
		}
		if hidden(p.priorityFrom) {
			p.body["priority_from"] = json.RawMessage("null")
			p.body["resolved_priority"] = p.body["priority"]
			changed = true
		}
		kept := slices.DeleteFunc(p.blockers, hidden)
		switch {
		case len(kept) != len(p.blockers):
			p.body["blocked_by"], err = json.Marshal(kept)
			if err != nil {
				return err
			}
			changed = true
		case string(p.body["blocked_by"]) == "null":
			p.body["blocked_by"] = json.RawMessage("[]")
			changed = true
		}
		if changed {
			*values[i], err = json.Marshal(p.body)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func observationAfter(shown Observation, value any) (Observation, error) {
	after, err := json.Marshal(value)
	if err != nil {
		return Observation{}, err
	}
	shown.After = after
	return shown, nil
}

func issueHolder(issue *issueSnapshot) *Holder {
	if issue.Claim == nil {
		return nil
	}
	return &issue.Claim.Actor
}

func followingValue(following bool) map[string]bool {
	return map[string]bool{"following": following}
}

func issueValues(issue *issueSnapshot, fields []string) map[string]any {
	values := make(map[string]any, len(fields))
	for _, field := range fields {
		switch field {
		case "title":
			values[field] = issue.Title
		case "status":
			values[field] = issue.Status
		case "priority":
			values[field] = issue.Priority
			values["resolved_priority"], values["priority_from"] = issue.ResolvedPriority, issue.PriorityFrom
		case "labels":
			values[field] = issue.Labels
		case "assignee":
			values[field] = issue.Assignee
		case "route":
			values[field] = issue.Route
		case "parent":
			values[field] = issue.Parent
		case "blocked_by":
			values[field] = issue.BlockedBy
		case "components":
			values[field] = issue.Components
		case "repo":
			values[field] = issue.Repo
		case "due_date":
			values[field] = issue.DueDate
		case "external_links":
			values[field] = issue.ExternalLinks
		case "rank":
			values[field] = issue.Rank
		case "advances":
			ids := make([]string, 0, len(issue.Advances))
			for _, advance := range issue.Advances {
				if !advance.Inherited {
					ids = append(ids, advance.ID)
				}
			}
			values[field] = map[string]any{"ids": ids, "revision": issue.AdvancesRevision}
		}
	}
	return values
}
