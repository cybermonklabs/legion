package goingplan

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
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
	if posts(tool.Class) {
		words, err := wordsOf(ctx, lookups, row.Tool, args)
		if err != nil {
			return Observation{}, err
		}
		shown := Observation{Item: words.Item, Issue: words.Issue, Fields: words.Fields}
		if words.Before == nil {
			words.Before = map[string]any{}
		}
		if shown.Before, err = json.Marshal(words.Before); err != nil {
			return Observation{}, err
		}
		return observationAfter(shown, words.After)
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
		if made["assignee"] == nil {
			made["assignee"] = lookups.Person.ID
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
			after = proposedIssueValues(issue, shown.Fields, change.body)
		}
	case goingtools.Setting:
		shown.Item = settingItem(change)
		shown.Fields, before, after = observeSetting(tool, args, change)
	case goingtools.Record:
		shown.Item, shown.Issue = change.record.ID, change.record.Issue
		shown.Fields, before, after = observeRecord(tool, args, change)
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

func observeResponse(lookups Lookups, row Row, class goingtools.WriteClass, args map[string]any, answer *Response) (Observation, error) {
	shown := row.Observation
	if shown.Item == "" {
		return Observation{}, refusal("observe the change before reading its response")
	}
	shown.Fields = observedFields(row.Tool, class, args)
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
		values["key"], values["title"], values["status"], values["assignee"] = issue.Key, issue.Title, issue.Status, issue.Assignee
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

func observedFields(tool string, class goingtools.WriteClass, args map[string]any) []string {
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

func proposedIssueValues(issue *issueSnapshot, fields []string, body map[string]any) map[string]any {
	after := pickFields(body, fields...)
	if added, ok := body["labels_add"].([]any); ok {
		labels := append([]string{}, issue.Labels...)
		for _, value := range added {
			label := value.(string)
			if !slices.Contains(labels, label) {
				labels = append(labels, label)
			}
		}
		after["labels"] = labels
	}
	if added, ok := body["needs_add"].([]string); ok {
		blockers := append([]string{}, issue.BlockedBy...)
		for _, key := range added {
			if !slices.Contains(blockers, key) {
				blockers = append(blockers, key)
			}
		}
		after["blocked_by"] = blockers
	}
	if removed, ok := body["needs_remove"].([]string); ok {
		blockers := append([]string{}, issue.BlockedBy...)
		after["blocked_by"] = slices.DeleteFunc(blockers, func(key string) bool { return slices.Contains(removed, key) })
	}
	if ids, ok := body["advances"]; ok {
		after["advances"] = map[string]any{"ids": ids}
	}
	return after
}
