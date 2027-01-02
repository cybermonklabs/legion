package goingplan

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

// Lookups is a read-only view bound to the authenticated person by the caller.
// Read resolves references with that person's visibility and returns the canonical issue, project
// or check result record ("result", what a route's Lookup names). Catalogue is the server's
// catalogue of the operations a dispatch call may name, and Get reads one path of it as the person,
// through the server's own router, and answers the status, the body and the ETag. Was, where set,
// reads as the person what a call row shows as
// Observation.Was, once the call's target was read; it answers nil where it has nothing to show.
// Sights never ask it, so an approval reads no more than the target's record. ListOf, ReadList and
// FindListed page a list and read it through read: they are question.ListOf, question.ReadList and
// question.FindListed, which the caller gives, so that this package does not import the planner.
// Lists, where set, keeps each list read once for the pass over a plan it belongs to; nil reads each
// list anew.
type Lookups struct {
	Person    Holder
	Read      func(ctx context.Context, kind, reference string) (json.RawMessage, error)
	Catalogue *goingapi.Catalogue
	Get       func(ctx context.Context, target string) (int, json.RawMessage, string, error)
	Was       func(ctx context.Context, call goingapi.Call) json.RawMessage
	Sights    Sights

	ListOf     func(list goingapi.Operation, path string, values url.Values) goingapi.PagedList[map[string]any]
	ReadList   func(ctx context.Context, read func(ctx context.Context, path string, into any) (bool, error), list goingapi.PagedList[map[string]any]) ([]map[string]any, bool, error)
	FindListed func(ctx context.Context, read func(ctx context.Context, path string, into any) (bool, error), list goingapi.PagedList[map[string]any], id string) (map[string]any, bool, bool, error)
	Lists      *ListReads
}

// Call describes a request; Translate never sends it. A nil Body means no body. Keyed says the
// route keeps its answer under an Idempotency-Key, so the request may be sent again under the key
// it was first sent with. IfMatch is the ETag the request sends as If-Match, where its route takes
// one. Outside says its route acts outside the database before its transaction commits
// (goingapi.Declared).
type Call struct {
	Method  string
	Path    string
	Body    json.RawMessage
	Keyed   bool
	IfMatch string
	Outside bool
}

// Translate prepares a row's call. The runner must substitute the keys of successfully created,
// approved dependencies before calling Translate; a raw symbolic reference can be shown in a plan
// but cannot be sent to a route.
func Translate(ctx context.Context, lookups Lookups, row Row) ([]Call, error) {
	if !IsCall(row.Tool) {
		return nil, boundRowRefusal(row)
	}
	call, err := translateCall(lookups, row)
	if err != nil {
		return nil, err
	}
	return []Call{call}, nil
}

// CheckVisibility confirms that a saved row still names visible records. It
// neither rebuilds the observation nor rechecks whether the change could run.
func CheckVisibility(ctx context.Context, lookups Lookups, row Row) error {
	if err := CheckWrite(row); err != nil {
		return err
	}
	return checkCallVisibility(ctx, lookups, row)
}

// CheckWrite refuses row, naming its write, when it calls no tool the command bar makes.
func CheckWrite(row Row) error {
	if !IsCall(row.Tool) {
		return boundRowRefusal(row)
	}
	return nil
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

func pickFields(args map[string]any, fields ...string) map[string]any {
	body := make(map[string]any, len(fields))
	for _, field := range fields {
		if value, ok := args[field]; ok {
			body[field] = value
		}
	}
	return body
}
