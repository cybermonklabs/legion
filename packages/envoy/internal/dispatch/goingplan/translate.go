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
// Words resolves a text or send row the same way. SessionID is bound by the caller,
// never taken from the plan's arguments.
type Lookups struct {
	Person    Holder
	SessionID string
	Read      func(ctx context.Context, kind, reference string) (json.RawMessage, error)
	Document  func(ctx context.Context, issue, artifact string) (canonicalIssue, artifactID string, err error)
	Words     func(ctx context.Context, tool string, args map[string]any) (Words, error)
}

// Words is what a text or send row changes as the person sees it: the record it acts on, the
// issue that holds it, what the person reads before and after, and the one call that writes it.
type Words struct {
	Item   string
	Issue  string
	Fields []string
	Before any
	After  any
	Call   Call
}

// Call describes a request; Translate never sends it. A nil Body means no body.
type Call struct {
	Method string
	Path   string
	Body   json.RawMessage
}

func wordsOf(ctx context.Context, lookups Lookups, tool string, args map[string]any) (Words, error) {
	if lookups.Person.Kind != "user" || !hasText(lookups.Person.ID) || lookups.Words == nil {
		return Words{}, refusal("a plan lookup needs an authenticated person")
	}
	return lookups.Words(ctx, tool, args)
}

func posts(class goingtools.WriteClass) bool {
	return class == goingtools.Text || class == goingtools.Send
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
	if posts(tool.Class) {
		words, err := wordsOf(ctx, lookups, row.Tool, args)
		if err != nil {
			return nil, err
		}
		return []Call{words.Call}, nil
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
		case "project":
			value = change.project
		case "person":
			value = change.person
		case goingtools.CallerSession:
			value = lookups.SessionID
		default:
			value = change.path[argument]
		}
		if value == "" {
			return nil, fmt.Errorf("no value for %s in %s", placeholder, path)
		}
		path = strings.ReplaceAll(path, "{"+placeholder+"}", url.PathEscape(value))
	}
	for placeholder, value := range change.route.PathValues {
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
	if posts(tool.Class) {
		words, err := wordsOf(ctx, lookups, row.Tool, args)
		if err != nil {
			return err
		}
		if row.Item != words.Item || row.Issue != words.Issue {
			return refusal("the target does not exist or is not available to this person")
		}
		return nil
	}
	var item, issue string
	if tool.Class == goingtools.Link {
		ask, err := readPlanItem[askTarget](ctx, lookups, "ask", args["ask"].(string))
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
		switch tool.Class {
		case goingtools.CreatePlain:
			item = change.project
		case goingtools.Setting:
			item = settingItem(change)
		case goingtools.Mark:
			item, issue = markTarget(change)
		default:
			item, issue = change.issue.Key, change.issue.Key
		}
	}
	if item != row.Item || issue != row.Issue {
		return refusal("the target does not exist or is not available to this person")
	}
	return nil
}

func fieldArguments(row Row) (goingtools.Tool, map[string]any, error) {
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
		return item, fmt.Errorf("read %s %q: %w", kind, reference, err)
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
	route    goingtools.Route
	body     map[string]any
	issue    issueSnapshot
	ask      askTarget
	project  string
	person   string
	settings projectSnapshot
	member   personSnapshot
	// mark is the record a mark row acts on, and path the values its route's own placeholders
	// take beside the issue, the ask, the project and the person.
	mark     string
	path     map[string]string
	priority prioritySnapshot
	result   resultSnapshot
	session  sessionSnapshot
	decision decisionSnapshot
	message  messageSnapshot
}

func prepareFieldChange(ctx context.Context, lookups Lookups, row Row, tool goingtools.Tool, args map[string]any, preview bool) (fieldChange, error) {
	var change fieldChange
	route, _, found := routeOf(tool, args)
	if !found {
		return change, refusal("%q has no matching route", row.Tool)
	}
	change.route = route
	var err error
	switch tool.Class {
	case goingtools.CreatePlain:
		project, err := readPlanItem[struct {
			Key string `json:"key"`
		}](ctx, lookups, "project", args["project"].(string))
		if err != nil {
			return change, err
		}
		if project.Key == "" {
			return change, fmt.Errorf("project lookup %q returned no key", args["project"])
		}
		change.project = project.Key
		change.body = pickFields(args, "title", "parent", "blocked_by", "advances", "labels", "priority", "assignee", "components", "repo", "due_date", "force")
		change.body["project"] = project.Key
	case goingtools.Link:
		if !hasText(lookups.SessionID) {
			return change, refusal("following an ask needs the caller's bound session")
		}
		change.ask, err = readPlanItem[askTarget](ctx, lookups, "ask", args["ask"].(string))
		if err == nil && change.ask.ID == "" {
			err = fmt.Errorf("ask lookup %q returned no ID", args["ask"])
		}
	case goingtools.Field, goingtools.Claim:
		change.issue, err = readPlanIssue(ctx, lookups, args["issue"].(string))
		if err != nil {
			return change, err
		}
		switch {
		case row.Tool == issueUpdate:
			change.body = issueUpdateBody(args, &change.issue)
		case tool.Class == goingtools.Claim:
			change.body = map[string]any{}
		default:
			change.body = make(map[string]any, len(change.route.BodyArguments))
			for from, to := range change.route.BodyArguments {
				change.body[to] = args[from]
			}
		}
	case goingtools.Setting:
		if err := readSettingTarget(ctx, lookups, tool, args, &change); err != nil {
			return change, err
		}
	case goingtools.Mark:
		if err := readMarkTarget(ctx, lookups, tool, args, &change); err != nil {
			return change, err
		}
	default:
		return change, refusal("%q has no field translation", row.Tool)
	}
	if err != nil {
		return change, err
	}
	return change, resolveIssueArguments(ctx, lookups, row, change.body, preview)
}

func issueUpdateBody(args map[string]any, issue *issueSnapshot) map[string]any {
	body := pickFields(args, "status", "title", "labels", "labels_add", "priority", "assignee", "route", "parent",
		"components", "advances", "advances_revision", "repo", "due_date", "expected_sequence")
	for _, name := range []string{"parent", "repo"} {
		if body[name] == "" {
			body[name] = nil
		}
	}
	if rank := pickFields(args, "before", "after"); len(rank) != 0 {
		body["rank"] = rank
	}
	if addresses, ok := args["external_links"].([]any); ok {
		links := []externalLink{}
		if len(addresses) != 0 {
			links = slices.Clone(issue.ExternalLinks)
			for _, address := range addresses {
				if !slices.ContainsFunc(links, func(link externalLink) bool { return link.URL == address }) {
					links = append(links, externalLink{URL: address.(string)})
				}
			}
			// The route replaces the full link list. Do not overwrite a change
			// made after the read, or substitute our fence for one supplied.
			if _, named := body["expected_sequence"]; !named {
				body["expected_sequence"] = issue.LastSeq
			}
		}
		body["external_links"] = links
	}
	if _, replacing := body["advances"]; replacing {
		if _, named := body["advances_revision"]; !named {
			body["advances_revision"] = issue.AdvancesRevision
		}
	}
	return body
}

func pickFields(args map[string]any, fields ...string) map[string]any {
	body := make(map[string]any, len(fields))
	for _, field := range fields {
		if value, ok := args[field]; ok {
			body[field] = value
		}
	}
	return body
}

func resolveIssueArguments(ctx context.Context, lookups Lookups, row Row, body map[string]any, preview bool) error {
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
	resolveMember := func(object map[string]any, name string, mayBeSymbolic bool) error {
		switch value := object[name].(type) {
		case string:
			key, err := resolve(value, mayBeSymbolic)
			if err != nil {
				return err
			}
			object[name] = key
		case []any:
			keys := make([]string, len(value))
			for i, reference := range value {
				key, err := resolve(reference.(string), mayBeSymbolic)
				if err != nil {
					return err
				}
				keys[i] = key
			}
			object[name] = keys
		}
		return nil
	}
	for _, name := range []string{"parent", "blocked_by", "needs_add", "needs_remove"} {
		if err := resolveMember(body, name, name != "needs_remove"); err != nil {
			return err
		}
	}
	if rank, ok := body["rank"].(map[string]any); ok {
		for _, name := range []string{"before", "after"} {
			if err := resolveMember(rank, name, true); err != nil {
				return err
			}
		}
	}
	return nil
}

func documentTarget(ctx context.Context, lookups Lookups, args map[string]any) (issue, artifact string, err error) {
	if lookups.Person.Kind != "user" || !hasText(lookups.Person.ID) || lookups.Document == nil {
		return "", "", refusal("a document lookup needs an authenticated person")
	}
	issue, _ = args["issue"].(string)
	artifact, _ = args["artifact"].(string)
	return lookups.Document(ctx, issue, artifact)
}

func translateDocument(ctx context.Context, lookups Lookups, name string, tool goingtools.Tool, args map[string]any) (Call, error) {
	issue, artifact, err := documentTarget(ctx, lookups, args)
	if err != nil {
		return Call{}, err
	}
	key, value := "id", artifact
	var body map[string]any
	if name == "dispatch_suggest" {
		key, value = "key", issue
		anchor := pickFields(args, "quote", "occurrence")
		anchor["artifact"] = artifact
		body = pickFields(args, "body")
		body["anchor"] = anchor
		body["suggestion"] = pickFields(args, "replace_with")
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
