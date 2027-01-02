package goingplan

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var keptClasses = map[goingapi.Kept]goingtools.WriteClass{
	goingapi.KeptFields: goingtools.Field,
	goingapi.KeptClaim:  goingtools.Claim,
	goingapi.KeptMade:   goingtools.CreatePlain,
}

// Kept says whether a row is a call of a route that keeps its own change to an issue, so that the
// route's transaction records the row's landing and the issue's values before and after it.
func (r Row) Kept() bool { return IsCall(r.Tool) && r.Class != "" && r.Class != goingtools.Call }

// ClaimRestorable says whether Undo can give an issue back the claim held before a change: it
// releases a claim where nobody held one and takes it again for person, the one who undoes, and it
// never claims an issue for another.
func ClaimRestorable(held *Holder, person Holder) bool {
	return held == nil || held.Kind == "user" && model.CanonicalLogin(held.ID) == model.CanonicalLogin(person.ID)
}

var keptMembers = map[string]string{
	"status": "status", "title": "title", "labels": "labels", "labels_add": "labels", "priority": "priority",
	"assignee": "assignee", "route": "route", "parent": "parent", "components": "components", "repo": "repo",
	"due_date": "due_date", "external_links": "external_links", "advances": "advances", "rank": "rank",
	"needs": "blocked_by", "blocked_by": "blocked_by", "needs_add": "blocked_by", "needs_remove": "blocked_by",
}

var keptMadeMembers = []string{"title", "spec", "parent", "blocked_by", "advances", "labels", "priority", "assignee", "components", "repo", "due_date"}

func keptUnshown(operation goingapi.Operation, call goingapi.Call) error {
	var unshown []string
	for member := range call.Body {
		_, field := keptMembers[member]
		switch {
		case operation.Kept == goingapi.KeptFields && field:
		case operation.Kept == goingapi.KeptMade && (slices.Contains(keptMadeMembers, member) || member == goingapi.KeptMadeProject || member == "unassigned"):
		case operation.Kept == goingapi.KeptClaim && call.Method == http.MethodPut && member == "force":
		default:
			unshown = append(unshown, member)
		}
	}
	if len(unshown) == 0 {
		return nil
	}
	slices.Sort(unshown)
	return refusal("the body holds %s, which the person would not see on the change: leave %s out", strings.Join(unshown, ", "), strings.Join(unshown, ", "))
}

func keptCall(lookups Lookups, row Row) (goingapi.Call, goingapi.Operation, map[string]string, bool) {
	call, err := parseCall(row.Arguments)
	if err != nil {
		return call, goingapi.Operation{}, nil, false
	}
	operation, values, err := callOperation(lookups, call)
	return call, operation, values, err == nil && operation.Kept != ""
}

func observeKept(ctx context.Context, lookups Lookups, call goingapi.Call, operation goingapi.Operation, values map[string]string, needs []int) (Observation, error) {
	if err := keptUnshown(operation, call); err != nil {
		return Observation{}, err
	}
	shown := Observation{Undoable: true, Keeps: keptClasses[operation.Kept]}
	showValues(&shown, lookups, operation, call, values, needs)
	var before, after any
	if operation.Kept == goingapi.KeptMade {
		project, err := keptProject(ctx, lookups, call)
		if err != nil {
			return Observation{}, err
		}
		shown.Item, shown.Fields = project, []string{"issue"}
		made := pickFields(call.Body, keptMadeMembers...)
		if unassigned, _ := call.Body["unassigned"].(bool); made["assignee"] == nil && !unassigned {
			made["assignee"] = lookups.Person.ID
		}
		after = made
	} else {
		issue, err := readPlanIssue(ctx, lookups, values["key"])
		if err != nil {
			return Observation{}, err
		}
		shown.Item, shown.Issue, shown.Claim = issue.Key, issue.Key, issueHolder(&issue)
		switch {
		case operation.Kept == goingapi.KeptClaim:
			shown.Fields, before = []string{"claim"}, shown.Claim
			shown.Undoable = ClaimRestorable(shown.Claim, lookups.Person)
			if call.Method == http.MethodPut {
				after = lookups.Person
			}
		default:
			shown.Fields = keptFields(call.Body)
			before, after = issueValues(&issue, shown.Fields), keptAfter(&issue, shown.Fields, call.Body)
		}
	}
	if err := keptNamed(ctx, lookups, call.Body); err != nil {
		return Observation{}, err
	}
	var err error
	if shown.Before, err = json.Marshal(before); err != nil {
		return Observation{}, err
	}
	return observationAfter(shown, after)
}

func keptNamed(ctx context.Context, lookups Lookups, body map[string]any) error {
	var keys []string
	name := func(value any) {
		if key, ok := value.(string); ok {
			keys = append(keys, key)
		}
		list, _ := value.([]any)
		for _, item := range list {
			if key, ok := item.(string); ok {
				keys = append(keys, key)
			}
		}
	}
	for member, field := range keptMembers {
		if field == "parent" || field == "blocked_by" {
			name(body[member])
		}
	}
	if rank, ok := body["rank"].(map[string]any); ok {
		name(rank["before"])
		name(rank["after"])
	}
	slices.Sort(keys)
	for _, key := range slices.Compact(keys) {
		if _, made := issueRef(key); made {
			continue
		}
		if _, err := readPlanIssue(ctx, lookups, key); err != nil {
			return err
		}
	}
	return nil
}

func keptProject(ctx context.Context, lookups Lookups, call goingapi.Call) (string, error) {
	named, _ := call.Body[goingapi.KeptMadeProject].(string)
	if !hasText(named) {
		return "", refusal("a new issue names its project")
	}
	project, err := readPlanItem[struct {
		Key string `json:"key"`
	}](ctx, lookups, "project", named)
	if err != nil {
		return "", err
	}
	if project.Key == "" {
		return "", refusal("the project %q is not available to this person", named)
	}
	return project.Key, nil
}

func keptVisible(ctx context.Context, lookups Lookups, row Row, call goingapi.Call, operation goingapi.Operation, values map[string]string) error {
	if err := keptUnshown(operation, call); err != nil {
		return err
	}
	item, issue := "", ""
	if operation.Kept == goingapi.KeptMade {
		project, err := keptProject(ctx, lookups, call)
		if err != nil {
			return err
		}
		item = project
	} else {
		read, err := readPlanIssue(ctx, lookups, values["key"])
		if err != nil {
			return err
		}
		item, issue = read.Key, read.Key
	}
	if item != row.Item || issue != row.Issue {
		return refusal("the target does not exist or is not available to this person")
	}
	return keptNamed(ctx, lookups, call.Body)
}

func keptFields(body map[string]any) []string {
	var fields []string
	for member := range body {
		if field, kept := keptMembers[member]; kept && !slices.Contains(fields, field) {
			fields = append(fields, field)
		}
	}
	slices.Sort(fields)
	return fields
}

func keptAfter(issue *issueSnapshot, fields []string, body map[string]any) map[string]any {
	after := pickFields(body, fields...)
	keys := func(value any) []string {
		var out []string
		list, _ := value.([]any)
		for _, item := range list {
			if key, ok := item.(string); ok {
				out = append(out, key)
			}
		}
		return out
	}
	if added := keys(body["labels_add"]); added != nil {
		labels := append([]string{}, issue.Labels...)
		for _, label := range added {
			if !slices.Contains(labels, label) {
				labels = append(labels, label)
			}
		}
		after["labels"] = labels
	}
	if needs, named := body["needs"]; named && needs != nil {
		after["blocked_by"] = needs
	}
	if _, named := body["needs_add"]; named {
		blockers := append([]string{}, issue.BlockedBy...)
		for _, key := range keys(body["needs_add"]) {
			if !slices.Contains(blockers, key) {
				blockers = append(blockers, key)
			}
		}
		after["blocked_by"] = blockers
	}
	if _, named := body["needs_remove"]; named {
		removed := keys(body["needs_remove"])
		blockers := append([]string{}, issue.BlockedBy...)
		if listed, ok := after["blocked_by"].([]string); ok {
			blockers = listed
		}
		after["blocked_by"] = slices.DeleteFunc(blockers, func(key string) bool { return slices.Contains(removed, key) })
	}
	if ids, ok := body["advances"]; ok {
		after["advances"] = map[string]any{"ids": ids}
	}
	return after
}
