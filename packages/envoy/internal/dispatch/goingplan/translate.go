package goingplan

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

// Lookups is a read-only view bound to the authenticated person by the caller.
// Read resolves references with that person's visibility and returns the canonical
// issue, project or ask record, or the ask_followers list keyed by canonical ask ID.
// SessionID is bound by the caller, never taken from the plan's arguments. Catalogue is the
// server's catalogue of the operations a dispatch call may name, and Get reads one path of it as
// the person, through the server's own router, and answers the status, the body and the ETag.
type Lookups struct {
	Person    Holder
	SessionID string
	Read      func(ctx context.Context, kind, reference string) (json.RawMessage, error)
	Document  func(ctx context.Context, issue, artifact string) (canonicalIssue, artifactID string, err error)
	Catalogue *goingapi.Catalogue
	Get       func(ctx context.Context, target string) (int, json.RawMessage, string, error)
	Sights    Sights
}

// Call describes a request; Translate never sends it. A nil Body means no body. Keyed says the
// route keeps its answer under an Idempotency-Key, so the request may be sent again under the key
// it was first sent with. IfMatch is the ETag the request sends as If-Match, where its route takes
// one.
type Call struct {
	Method  string
	Path    string
	Body    json.RawMessage
	Keyed   bool
	IfMatch string
}

// Translate prepares a field-class call. The runner must substitute the keys of
// successfully created, approved dependencies before calling Translate; a raw
// symbolic reference can be shown in a plan but cannot be sent to a route.
func Translate(ctx context.Context, lookups Lookups, row Row) ([]Call, error) {
	if IsCall(row.Tool) {
		call, err := translateCall(lookups, row)
		if err != nil {
			return nil, err
		}
		return []Call{call}, nil
	}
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
	change, err := prepareFieldChange(ctx, lookups, row, tool, args)
	if err != nil {
		return nil, err
	}
	path := change.route.Pattern
	for placeholder, argument := range change.route.Path {
		var value string
		switch argument {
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
	return []Call{{Method: change.route.Method, Path: path}}, nil
}

// CheckVisibility confirms that a saved row still names visible records. It
// neither rebuilds the observation nor rechecks whether the change could run.
func CheckVisibility(ctx context.Context, lookups Lookups, row Row) error {
	if IsCall(row.Tool) {
		return checkCallVisibility(ctx, lookups, row)
	}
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
	change, err := prepareFieldChange(ctx, lookups, row, tool, args)
	if err != nil {
		return err
	}
	issue := ""
	if change.ask.IssueKey != nil {
		issue = *change.ask.IssueKey
	}
	if change.ask.ID != row.Item || issue != row.Issue {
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
	route goingtools.Route
	ask   askTarget
}

func prepareFieldChange(ctx context.Context, lookups Lookups, row Row, tool goingtools.Tool, args map[string]any) (fieldChange, error) {
	var change fieldChange
	if tool.Class != goingtools.Link || len(tool.Routes) == 0 {
		return change, refusal("%q has no field translation", row.Tool)
	}
	change.route = tool.Routes[0]
	if !hasText(lookups.SessionID) {
		return change, refusal("following an ask needs the caller's bound session")
	}
	var err error
	change.ask, err = readPlanItem[askTarget](ctx, lookups, "ask", args["ask"].(string))
	if err == nil && change.ask.ID == "" {
		err = fmt.Errorf("ask lookup %q returned no ID", args["ask"])
	}
	return change, err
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
