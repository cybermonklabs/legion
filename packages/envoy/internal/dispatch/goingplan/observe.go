package goingplan

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingtools"
)

// Response is the status and body returned by the write route. It is not a
// request to execute a change.
type Response struct {
	Status int
	Body   json.RawMessage
}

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

// Observe reads the proposed change through the person's lookups when answer is
// nil. Otherwise it takes the actual after value from the write's response and
// retains the preflight observation; it never reads another writer's later state.
func Observe(ctx context.Context, lookups Lookups, row Row, answer *Response) (Observation, error) {
	tool, args, err := fieldArguments(row)
	if err != nil {
		return Observation{}, err
	}
	if answer != nil {
		return observeResponse(lookups, row, tool.Class, args, answer)
	}
	change, err := prepareFieldChange(ctx, lookups, row, tool, args, true)
	if err != nil {
		return Observation{}, err
	}
	shown := Observation{Fields: observedFields(row.Tool, tool.Class, args)}
	var before, after any
	switch tool.Class {
	case goingtools.CreatePlain:
		shown.Item = change.project
		made := pickFields(change.body, "title", "parent", "blocked_by", "advances", "labels", "priority", "assignee", "components", "repo", "due_date")
		named, err := json.Marshal(made["assignee"])
		if err != nil {
			return Observation{}, err
		}
		if string(named) == "null" {
			person, err := json.Marshal(lookups.Person.ID)
			if err != nil {
				return Observation{}, err
			}
			made["assignee"] = json.RawMessage(person)
		}
		after = made
	case goingtools.Link:
		shown.Item = change.ask.ID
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
		before = followingValue(slices.ContainsFunc(*followers.Followers, func(item askFollower) bool {
			return item.SessionID == lookups.SessionID
		}))
		after = followingValue(change.route.Method == http.MethodPut)
	case goingtools.Claim, goingtools.Field:
		issue := &change.issue
		shown.Item, shown.Issue, shown.Claim = issue.Key, issue.Key, issueHolder(issue)
		if tool.Class == goingtools.Claim {
			before = shown.Claim
			if change.route.Method == http.MethodPut {
				after = lookups.Person
			}
		} else {
			before = issueValues(issue, shown.Fields)
			after, err = proposedIssueValues(issue, shown.Fields, change.body)
			if err != nil {
				return Observation{}, err
			}
		}
	}
	shown.Before, err = json.Marshal(before)
	if err != nil {
		return Observation{}, err
	}
	return observationAfter(shown, after)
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

func observeResponse(lookups Lookups, row Row, class goingtools.WriteClass, args goingtools.Arguments, answer *Response) (Observation, error) {
	shown := row.Observation
	if shown.Item == "" {
		return Observation{}, refusal("observe the change before reading its response")
	}
	shown.Fields, shown.Before = observedFields(row.Tool, class, args), inIssueFields(shown.Before)
	status := http.StatusOK
	switch {
	case class == goingtools.CreatePlain:
		status = http.StatusCreated // An existing issue is not a created dependency.
	case row.Tool == "dispatch_unfollow":
		status = http.StatusNoContent
	}
	if answer.Status != status {
		return Observation{}, fmt.Errorf("%s returned HTTP %d; expected %d", row.Tool, answer.Status, status)
	}
	if class == goingtools.Link {
		if status == http.StatusOK {
			var follower askFollower
			if err := json.Unmarshal(answer.Body, &follower); err != nil {
				return Observation{}, fmt.Errorf("decode ask follower: %w", err)
			}
			if follower.SessionID == "" || follower.SessionID != lookups.SessionID {
				return Observation{}, fmt.Errorf("follow response did not identify the bound session")
			}
		}
		return observationAfter(shown, followingValue(status == http.StatusOK))
	}
	// The v2 PATCH and claim answers embed Issue, as does the create's
	// response. The PATCH has no previous snapshot; Before stays the read.
	var issue issueSnapshot
	if err := json.Unmarshal(answer.Body, &issue); err != nil {
		return Observation{}, fmt.Errorf("decode %s response: %w", row.Tool, err)
	}
	if issue.Key == "" {
		return Observation{}, fmt.Errorf("%s response did not identify the issue", row.Tool)
	}
	if class == goingtools.CreatePlain {
		if issue.Project != shown.Item {
			return Observation{}, fmt.Errorf("create response project %q does not match %q", issue.Project, shown.Item)
		}
		shown.Item, shown.Issue, shown.Claim = issue.Key, issue.Key, issueHolder(&issue)
		values := issueValues(&issue, observedFields(issueUpdate, goingtools.Field, args))
		values.Key, values.Title, values.Status, values.Assignee = &issue.Key, &issue.Title, &issue.Status, &issue.Assignee
		return observationAfter(shown, values)
	}
	if issue.Key != shown.Item || issue.Key != shown.Issue {
		return Observation{}, fmt.Errorf("%s response issue %q does not match %q", row.Tool, issue.Key, shown.Item)
	}
	shown.Claim = issueHolder(&issue)
	if class == goingtools.Claim {
		return observationAfter(shown, shown.Claim)
	}
	return observationAfter(shown, issueValues(&issue, shown.Fields))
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

func observedFields(tool string, class goingtools.WriteClass, args goingtools.Arguments) []string {
	switch class {
	case goingtools.CreatePlain:
		return []string{"issue"}
	case goingtools.Claim:
		return []string{"claim"}
	case goingtools.Link:
		return []string{"following"}
	}
	if tool != issueUpdate {
		return []string{"blocked_by"}
	}
	var fields []string
	for argument := range args {
		field := argument
		switch argument {
		case "before", "after":
			field = "rank"
		case "labels_add":
			field = "labels"
		case "status", "title", "labels", "priority", "assignee", "route", "parent", "components",
			"repo", "due_date", "external_links", "advances", "blocked_by":
		default:
			continue
		}
		if !slices.Contains(fields, field) {
			fields = append(fields, field)
		}
	}
	slices.Sort(fields)
	return fields
}

func proposedIssueValues(issue *issueSnapshot, fields []string, body goingtools.Arguments) (goingtools.Arguments, error) {
	after := pickFields(body, fields...)
	if added, ok := goingtools.ArgumentList[string](body["labels_add"]); ok {
		labels := append([]string{}, issue.Labels...)
		for _, label := range added {
			if !slices.Contains(labels, label) {
				labels = append(labels, label)
			}
		}
		if err := after.Put("labels", labels); err != nil {
			return nil, err
		}
	}
	if added, ok := goingtools.ArgumentList[string](body["needs_add"]); ok {
		blockers := append([]string{}, issue.BlockedBy...)
		for _, key := range added {
			if !slices.Contains(blockers, key) {
				blockers = append(blockers, key)
			}
		}
		if err := after.Put("blocked_by", blockers); err != nil {
			return nil, err
		}
	}
	if removed, ok := goingtools.ArgumentList[string](body["needs_remove"]); ok {
		blockers := append([]string{}, issue.BlockedBy...)
		blockers = slices.DeleteFunc(blockers, func(key string) bool { return slices.Contains(removed, key) })
		if err := after.Put("blocked_by", blockers); err != nil {
			return nil, err
		}
	}
	if ids, ok := body["advances"]; ok {
		if err := after.Put("advances", struct {
			IDs json.RawMessage `json:"ids"`
		}{ids}); err != nil {
			return nil, err
		}
	}
	return after, nil
}
