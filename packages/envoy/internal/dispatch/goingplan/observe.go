package goingplan

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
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

// Observe reads the proposed change through the person's lookups. It never sends the change.
func Observe(ctx context.Context, lookups Lookups, row Row) (Observation, error) {
	if !IsCall(row.Tool) {
		return Observation{}, boundRowRefusal(row)
	}
	return observeCall(ctx, lookups, row)
}

func boundRowRefusal(row Row) error {
	return refusal("%s is no write the command bar makes: a plan row calls the dispatch tool", row.Tool)
}

// FilterRelationships limits displayed values, never the arguments used by Translate.
func (shown *Observation) FilterRelationships(ctx context.Context, visible func(context.Context, []string) (map[string]bool, error)) error {
	if !slices.ContainsFunc(shown.Fields, func(field string) bool {
		return field == "issue" || field == "parent" || IssueField(field) == blockersField || field == "priority" || field == "rank"
	}) {
		return nil
	}
	type projection struct {
		body                 map[string]json.RawMessage
		parent, priorityFrom string
		blockers             [len(blockersWords)][]string
		neighbours           map[string]*string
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
		for w, word := range blockersWords {
			if raw, ok := p.body[word]; ok {
				if err := json.Unmarshal(raw, &p.blockers[w]); err != nil {
					return err
				}
			}
		}
		if raw := p.body["rank"]; bytes.HasPrefix(raw, []byte("{")) {
			if err := json.Unmarshal(raw, &p.neighbours); err != nil {
				return err
			}
		}
		linked := []string{p.parent, p.priorityFrom}
		for _, key := range p.neighbours {
			if key != nil {
				linked = append(linked, *key)
			}
		}
		for _, key := range linked {
			if _, symbolic := issueRef(key); key != "" && !symbolic {
				keys = append(keys, key)
			}
		}
		for _, key := range slices.Concat(p.blockers[:]...) {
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
		for w, word := range blockersWords {
			kept := slices.DeleteFunc(p.blockers[w], hidden)
			switch {
			case len(kept) != len(p.blockers[w]):
				p.body[word], err = json.Marshal(kept)
				if err != nil {
					return err
				}
				changed = true
			case string(p.body[word]) == "null":
				p.body[word] = json.RawMessage("[]")
				changed = true
			}
		}
		for side, key := range p.neighbours {
			if key == nil || !hidden(*key) {
				continue
			}
			p.neighbours[side] = nil
			p.body["rank"], err = json.Marshal(p.neighbours)
			if err != nil {
				return err
			}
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

// WithholdAdvances empties the strategic priorities in the shown values, as a limited member reads them. Values that hold none keep their bytes.
func (shown *Observation) WithholdAdvances() error {
	if !slices.Contains(shown.Fields, "advances") && !slices.Contains(shown.Fields, "issue") {
		return nil
	}
	for _, value := range [...]*json.RawMessage{&shown.Before, &shown.After} {
		var body map[string]json.RawMessage
		if err := json.Unmarshal(*value, &body); err != nil {
			return err
		}
		held, named := body["advances"]
		none := json.RawMessage(`{"ids":[],"revision":0}`)
		if bytes.HasPrefix(held, []byte("[")) {
			none = json.RawMessage(`[]`)
		}
		if !named || SameValue(held, none) {
			continue
		}
		body["advances"] = none
		emptied, err := json.Marshal(body)
		if err != nil {
			return err
		}
		*value = emptied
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
