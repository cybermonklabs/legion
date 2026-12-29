package goingplan

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

// Lookups is a read-only view bound to the authenticated person by the caller.
// Read resolves references with that person's visibility and returns the canonical
// issue, project or ask record, or the ask_followers list keyed by canonical ask ID.
// SessionID is bound by the caller, never taken from the plan's arguments.
type Lookups struct {
	Person    Holder
	SessionID string
	Read      func(ctx context.Context, kind, reference string) (json.RawMessage, error)
	Document  func(ctx context.Context, issue, artifact string) (canonicalIssue, artifactID string, err error)
}

// Call describes a request; Translate never sends it. A nil Body means no body.
type Call struct {
	Method string
	Path   string
	Body   json.RawMessage
}

// Translate prepares a field-class call. The runner must substitute the keys of
// successfully created, approved dependencies before calling Translate; a raw
// symbolic reference can be shown in a plan but cannot be sent to a route.
func Translate(ctx context.Context, lookups Lookups, row Row) ([]Call, error) {
	tool, args, err := fieldArguments(row)
	if err != nil {
		return nil, err
	}
	if tool.Class == goingtools.DocumentEdit {
		call, err := translateDocument(ctx, lookups, row.Tool, tool, args)
		if err != nil {
			return nil, err
		}
		return []Call{call}, nil
	}
	change, err := prepareFieldChange(ctx, lookups, row, tool, args, false)
	if err != nil {
		return nil, err
	}
	path := change.route.Pattern
	for placeholder, argument := range change.route.Path {
		var value string
		switch argument {
		case "issue":
			value = change.issue.Key
		case "ask":
			value = change.ask.ID
		case goingtools.CallerSession:
			value = lookups.SessionID
		}
		if value == "" {
			return nil, fmt.Errorf("no value for %s in %s", placeholder, path)
		}
		path = strings.ReplaceAll(path, "{"+placeholder+"}", url.PathEscape(value))
	}
	if strings.ContainsAny(path, "{}") {
		return nil, fmt.Errorf("unbound route path %s", path)
	}
	var body json.RawMessage
	if change.body != nil {
		body, err = json.Marshal(change.body)
		if err != nil {
			return nil, err
		}
	}
	return []Call{{Method: change.route.Method, Path: path, Body: body}}, nil
}

// CheckVisibility confirms that a saved row still names visible records. It
// neither rebuilds the observation nor rechecks whether the change could run.
func CheckVisibility(ctx context.Context, lookups Lookups, row Row) error {
	tool, args, err := fieldArguments(row)
	if err != nil {
		return err
	}
	if tool.Class == goingtools.DocumentEdit {
		issue, artifact, err := documentTarget(ctx, lookups, args)
		if err != nil {
			return err
		}
		if row.Item != artifact || row.Issue != issue {
			return refusal("the target does not exist or is not available to this person")
		}
		return nil
	}
	var item, issue string
	if tool.Class == goingtools.Link {
		ask, err := readPlanItem[askTarget](ctx, lookups, "ask", args.text("ask"))
		if err != nil {
			return err
		}
		item = ask.ID
		if ask.IssueKey != nil {
			issue = *ask.IssueKey
		}
	} else {
		change, err := prepareFieldChange(ctx, lookups, row, tool, args, true)
		if err != nil {
			return err
		}
		if tool.Class == goingtools.CreatePlain {
			item = change.project
		} else {
			item, issue = change.issue.Key, change.issue.Key
		}
	}
	if item != row.Item || issue != row.Issue {
		return refusal("the target does not exist or is not available to this person")
	}
	return nil
}

func fieldArguments(row Row) (goingtools.Tool, arguments, error) {
	tool, ok := registeredWrites[row.Tool]
	if !ok || (row.Class != "" && row.Class != tool.Class) {
		return tool, nil, refusal("%q is not a write of the specified class", row.Tool)
	}
	args, err := decodeArguments(row.Arguments)
	if err != nil {
		return tool, nil, err
	}
	if err := checkArguments(tool, args); err != nil {
		return tool, nil, err
	}
	if row.Tool == issueUpdate && statusOptionsOf(args).active() {
		return tool, nil, refusal("expand status options into separate rows before translation")
	}
	return tool, args, nil
}

func readPlanItem[T any](ctx context.Context, lookups Lookups, kind, reference string) (T, error) {
	var item T
	if lookups.Person.Kind != "user" || !hasText(lookups.Person.ID) || lookups.Read == nil {
		return item, refusal("a plan lookup needs an authenticated person")
	}
	raw, err := lookups.Read(ctx, kind, reference)
	if err != nil {
		return item, &refusalContext{prefix: fmt.Sprintf("read %s %q: ", kind, reference), err: err}
	}
	if err := json.Unmarshal(raw, &item); err != nil {
		return item, fmt.Errorf("decode %s %q: %w", kind, reference, err)
	}
	return item, nil
}

func readPlanIssue(ctx context.Context, lookups Lookups, reference string) (issueSnapshot, error) {
	if _, symbolic := issueRef(reference); symbolic {
		return issueSnapshot{}, refusal("a change's target cannot name a new issue")
	}
	issue, err := readPlanItem[issueSnapshot](ctx, lookups, "issue", reference)
	if err == nil && issue.Key == "" {
		err = fmt.Errorf("issue lookup %q returned no key", reference)
	}
	return issue, err
}

type fieldChange struct {
	route   goingtools.Route
	body    arguments
	issue   issueSnapshot
	ask     askTarget
	project string
}

func prepareFieldChange(ctx context.Context, lookups Lookups, row Row, tool goingtools.Tool, args arguments, preview bool) (fieldChange, error) {
	var change fieldChange
	for _, route := range tool.Routes {
		if route.WhenArgument == "" || args.matches(route.WhenArgument, route.WhenValue) {
			change.route = route
			break
		}
	}
	if change.route.Method == "" {
		return change, refusal("%q has no matching route", row.Tool)
	}
	var err error
	switch tool.Class {
	case goingtools.CreatePlain:
		project, err := readPlanItem[struct {
			Key string `json:"key"`
		}](ctx, lookups, "project", args.text("project"))
		if err != nil {
			return change, err
		}
		if project.Key == "" {
			return change, fmt.Errorf("project lookup %q returned no key", args.text("project"))
		}
		change.project = project.Key
		change.body = pickFields(args, "title", "parent", "blocked_by", "advances", "labels", "priority", "assignee", "components", "repo", "due_date", "force")
		change.body["project"] = argumentString(project.Key)
	case goingtools.Link:
		if !hasText(lookups.SessionID) {
			return change, refusal("following an ask needs the caller's bound session")
		}
		change.ask, err = readPlanItem[askTarget](ctx, lookups, "ask", args.text("ask"))
		if err == nil && change.ask.ID == "" {
			err = fmt.Errorf("ask lookup %q returned no ID", args.text("ask"))
		}
	case goingtools.Field, goingtools.Claim:
		change.issue, err = readPlanIssue(ctx, lookups, args.text("issue"))
		if err != nil {
			return change, err
		}
		switch {
		case row.Tool == issueUpdate:
			change.body, err = issueUpdateBody(args, &change.issue)
		case tool.Class == goingtools.Claim:
			change.body = arguments{}
		default:
			change.body = make(arguments, len(change.route.BodyArguments))
			for from, to := range change.route.BodyArguments {
				change.body[to] = args[from]
			}
		}
	default:
		return change, refusal("%q has no field translation", row.Tool)
	}
	if err != nil {
		return change, err
	}
	return change, resolveIssueArguments(ctx, lookups, row, change.body, preview)
}

func issueUpdateBody(args arguments, issue *issueSnapshot) (arguments, error) {
	body := pickFields(args, "status", "title", "labels", "labels_add", "priority", "assignee", "route", "parent",
		"components", "advances", "advances_revision", "repo", "due_date", "expected_sequence")
	for _, name := range []string{"parent", "repo"} {
		if string(body[name]) == `""` {
			body[name] = json.RawMessage("null")
		}
	}
	if rank := pickFields(args, "before", "after"); len(rank) != 0 {
		if err := body.put("rank", rank); err != nil {
			return nil, err
		}
	}
	if addresses, ok := args.texts("external_links"); ok {
		links := []externalLink{}
		if len(addresses) != 0 {
			links = slices.Clone(issue.ExternalLinks)
			for _, address := range addresses {
				if !slices.ContainsFunc(links, func(link externalLink) bool { return link.URL == address }) {
					links = append(links, externalLink{URL: address})
				}
			}
			if _, named := body["expected_sequence"]; !named {
				body["expected_sequence"] = argumentInteger(issue.LastSeq)
			}
		}
		if err := body.put("external_links", links); err != nil {
			return nil, err
		}
	}
	if _, replacing := body["advances"]; replacing {
		if _, named := body["advances_revision"]; !named {
			body["advances_revision"] = argumentInteger(issue.AdvancesRevision)
		}
	}
	return body, nil
}

func pickFields(args arguments, fields ...string) arguments {
	body := make(arguments, len(fields))
	for _, field := range fields {
		if value, ok := args[field]; ok {
			body[field] = value
		}
	}
	return body
}

func resolveIssueArguments(ctx context.Context, lookups Lookups, row Row, body arguments, preview bool) error {
	resolve := func(reference string, mayBeSymbolic bool) (string, error) {
		if index, symbolic := issueRef(reference); symbolic {
			if preview && mayBeSymbolic && index >= 0 && slices.Contains(row.Needs, index) {
				return reference, nil
			}
			return "", refusal("unresolved new issue %q", reference)
		}
		issue, err := readPlanIssue(ctx, lookups, reference)
		return issue.Key, err
	}
	resolveMember := func(object arguments, name string, mayBeSymbolic bool) error {
		raw := object[name]
		if len(raw) == 0 {
			return nil
		}
		switch raw[0] {
		case '"':
			key, err := resolve(object.text(name), mayBeSymbolic)
			if err != nil {
				return err
			}
			object[name] = argumentString(key)
		case '[':
			keys, _ := object.texts(name)
			for i, reference := range keys {
				key, err := resolve(reference, mayBeSymbolic)
				if err != nil {
					return err
				}
				keys[i] = key
			}
			return object.put(name, keys)
		}
		return nil
	}
	for _, name := range []string{"parent", "blocked_by", "needs_add", "needs_remove"} {
		if err := resolveMember(body, name, name != "needs_remove"); err != nil {
			return err
		}
	}
	if rank, ok := argumentObject(body["rank"]); ok {
		for _, name := range []string{"before", "after"} {
			if err := resolveMember(rank, name, true); err != nil {
				return err
			}
		}
		return body.put("rank", rank)
	}
	return nil
}

func documentTarget(ctx context.Context, lookups Lookups, args arguments) (issue, artifact string, err error) {
	if lookups.Person.Kind != "user" || !hasText(lookups.Person.ID) || lookups.Document == nil {
		return "", "", refusal("a document lookup needs an authenticated person")
	}
	issue = args.text("issue")
	artifact = args.text("artifact")
	return lookups.Document(ctx, issue, artifact)
}

func translateDocument(ctx context.Context, lookups Lookups, name string, tool goingtools.Tool, args arguments) (Call, error) {
	issue, artifact, err := documentTarget(ctx, lookups, args)
	if err != nil {
		return Call{}, err
	}
	key, value := "id", artifact
	var body arguments
	if name == "dispatch_suggest" {
		key, value = "key", issue
		anchor := pickFields(args, "quote", "occurrence")
		anchor["artifact"] = argumentString(artifact)
		body = pickFields(args, "body")
		if err := body.put("anchor", anchor); err != nil {
			return Call{}, err
		}
		if err := body.put("suggestion", pickFields(args, "replace_with")); err != nil {
			return Call{}, err
		}
	} else {
		body = pickFields(args, "ops", "precondition", "summary")
	}
	for _, route := range tool.Routes {
		if route.Path[key] == "" {
			continue
		}
		payload, err := json.Marshal(body)
		return Call{Method: route.Method, Path: strings.ReplaceAll(route.Pattern, "{"+key+"}", url.PathEscape(value)), Body: payload}, err
	}
	return Call{}, refusal("%q has no installed route for this document", name)
}
