package goingplan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	e3IssueSlug = "acme/worker#42"
	e3AskPrefix = "ab12cd34"
	e3AskID     = "ab12cd34-a57b-4daf-9a3a-fd1db56781ca"
	e3Session   = "c7afd638-5b1b-45cb-8e76-7e4c987f4681"
)

type e3ReadKey struct{ kind, name string }

// The callback stands in for reads already scoped to the signed-in person.
// It has no way to dispatch a write or substitute a credential.
func newE3Lookups(t *testing.T, found map[e3ReadKey]any) Lookups {
	t.Helper()
	return Lookups{
		Person:    Holder{Kind: "user", ID: "owner@example.test"},
		SessionID: e3Session,
		Read: func(ctx context.Context, kind, name string) (json.RawMessage, error) {
			if ctx.Value(e3ActorKey{}) != t {
				t.Fatalf("%s lookup %q lost the caller's context", kind, name)
			}
			value, ok := found[e3ReadKey{kind, name}]
			if !ok {
				t.Fatalf("unexpected person-bound %s lookup %q", kind, name)
			}
			if denied, ok := value.(error); ok {
				return nil, denied
			}
			return e3JSON(t, value), nil
		},
	}
}

func e3JSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func e3Row(tool, arguments string, needs ...int) Row {
	return Row{Tool: tool, Class: registeredWrites[tool].Class, Arguments: json.RawMessage(arguments), Needs: needs}
}

func checkE3JSON(t *testing.T, label string, got json.RawMessage, want string) {
	t.Helper()
	if len(got) == 0 {
		got = json.RawMessage("null")
	}
	decode := func(raw []byte) map[string]any {
		var value map[string]any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&value); err != nil {
			t.Fatalf("%s: invalid JSON object: %s (%v)", label, raw, err)
		}
		return value
	}
	if !reflect.DeepEqual(decode(got), decode([]byte(want))) {
		t.Fatalf("%s = %s; want %s", label, got, want)
	}
}

func TestE3TranslateFieldCalls(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, tool, args, method, path, body string
	}{
		{"update fields and preserve fences", "dispatch_issue_update",
			`{"issue":"acme/worker#42","status":"testing","title":"Revised title","labels_add":["urgent"],"assignee":null,"priority":null,"route":"role:reviewer","repo":"","due_date":null,"components":{"mode":"explicit","ids":["worker"]},"advances":["delivery"],"expected_sequence":9007199254740993,"advances_revision":81}`,
			"PATCH", "/api/v2/issues/DSP-17",
			`{"status":"testing","title":"Revised title","labels_add":["urgent"],"assignee":null,"priority":null,"route":"role:reviewer","repo":null,"due_date":null,"components":{"ids":["worker"],"mode":"explicit"},"advances":["delivery"],"expected_sequence":9007199254740993,"advances_revision":81}`},
		{"move child", "dispatch_issue_update", `{"issue":"DSP-17","parent":"DSP-8","expected_sequence":72}`,
			"PATCH", "/api/v2/issues/DSP-17", `{"parent":"DSP-8","expected_sequence":72}`},
		{"unlink parent", "dispatch_issue_update", `{"issue":"DSP-17","parent":null}`,
			"PATCH", "/api/v2/issues/DSP-17", `{"parent":null}`},
		{"move between rank neighbours", "dispatch_issue_update", `{"issue":"DSP-17","before":"DSP-8","after":"DSP-7"}`,
			"PATCH", "/api/v2/issues/DSP-17", `{"rank":{"after":"DSP-7","before":"DSP-8"}}`},
		{"merge external links without losing their metadata", "dispatch_issue_update",
			`{"issue":"acme/worker#42","external_links":["https://example.test/held","https://example.test/new"],"expected_sequence":72}`,
			"PATCH", "/api/v2/issues/DSP-17", `{"expected_sequence":72,"external_links":[{"kind":"pull_request","url":"https://example.test/held"},{"url":"https://example.test/new"}]}`},
		{"fence a link merge on the snapshot it replaces", "dispatch_issue_update",
			`{"issue":"acme/worker#42","external_links":["https://example.test/new"]}`,
			"PATCH", "/api/v2/issues/DSP-17", `{"expected_sequence":73,"external_links":[{"kind":"pull_request","url":"https://example.test/held"},{"url":"https://example.test/new"}]}`},
		{"fence the replacement of own advances", "dispatch_issue_update",
			`{"issue":"DSP-17","advances":["delivery"]}`,
			"PATCH", "/api/v2/issues/DSP-17", `{"advances":["delivery"],"advances_revision":81}`},
		{"clear external links and labels", "dispatch_issue_update", `{"issue":"DSP-17","external_links":[],"labels":[],"expected_sequence":72}`,
			"PATCH", "/api/v2/issues/DSP-17", `{"expected_sequence":72,"external_links":[],"labels":[]}`},
		{"add named blocker without replacing the list", "dispatch_issue_blocker_add", `{"issue":"DSP-17","blocked_by":["DSP-8"]}`,
			"PATCH", "/api/v2/issues/DSP-17", `{"needs_add":["DSP-8"]}`},
		{"remove named blocker without replacing the list", "dispatch_issue_blocker_remove", `{"issue":"DSP-17","blocked_by":["DSP-8"]}`,
			"PATCH", "/api/v2/issues/DSP-17", `{"needs_remove":["DSP-8"]}`},
		{"add a blocker kept as needs", "dispatch_issue_blocker_add", `{"issue":"DSP-17","needs":["DSP-8"]}`,
			"PATCH", "/api/v2/issues/DSP-17", `{"needs_add":["DSP-8"]}`},
		{"remove a blocker kept as needs", "dispatch_issue_blocker_remove", `{"issue":"DSP-17","needs":["DSP-8"]}`,
			"PATCH", "/api/v2/issues/DSP-17", `{"needs_remove":["DSP-8"]}`},
		{"create an issue whose blockers are kept as needs", "dispatch_issue", `{"project":"DSP","title":"New parent","needs":["DSP-7"]}`,
			"POST", "/api/v2/issues", `{"project":"DSP","title":"New parent","blocked_by":["DSP-7"]}`},
		{"claim as the person", "dispatch_claim", `{"issue":"acme/worker#42"}`,
			"PUT", "/api/v2/issues/DSP-17/claim", `{}`},
		{"release as the person", "dispatch_claim", `{"issue":"acme/worker#42","release":true}`,
			"DELETE", "/api/v2/issues/DSP-17/claim", `{}`},
		{"follow for the bound session", "dispatch_follow", `{"ask":"ab12cd34"}`,
			"PUT", "/api/v2/asks/" + e3AskID + "/followers/" + e3Session, `null`},
		{"unfollow for the bound session", "dispatch_unfollow", `{"ask":"ab12cd34"}`,
			"DELETE", "/api/v2/asks/" + e3AskID + "/followers/" + e3Session, `null`},
		{"create plain issue with initial metadata", "dispatch_issue",
			`{"project":"DSP","title":"New parent","parent":"DSP-8","blocked_by":["DSP-7"],"advances":["delivery"],"labels":["worker"],"priority":2,"assignee":"owner@example.test","repo":"acme/worker","due_date":"2027-01-08"}`,
			"POST", "/api/v2/issues", `{"project":"DSP","title":"New parent","parent":"DSP-8","blocked_by":["DSP-7"],"advances":["delivery"],"labels":["worker"],"priority":2,"assignee":"owner@example.test","repo":"acme/worker","due_date":"2027-01-08"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls, err := Translate(e3Context(t), newE3Lookups(t, e3ReadFixtures()), e3Row(tc.tool, tc.args))
			if err != nil {
				t.Fatal(err)
			}
			if len(calls) != 1 || calls[0].Method != tc.method || calls[0].Path != tc.path {
				t.Fatalf("calls = %+v; want one %s %s", calls, tc.method, tc.path)
			}
			checkE3JSON(t, "body", calls[0].Body, tc.body)
		})
	}
}

type e3ActorKey struct{}

func e3Context(t *testing.T) context.Context {
	return context.WithValue(t.Context(), e3ActorKey{}, t)
}

func e3ReadFixtures() map[e3ReadKey]any {
	issue := model.Issue{
		Key: "DSP-17", Number: 17, Project: "DSP", Title: "Original title", Status: "todo", Rank: "h",
		LastSeq: 73, Labels: []string{"kept"}, Parent: new("DSP-4"), BlockedBy: []string{"DSP-5"},
		PriorityFrom: new("DSP-4"), ResolvedPriority: new(2), AdvancesRevision: 81,
		Advances:      []model.IssueAdvance{{ID: "cleanup"}, {ID: "inherited", Inherited: true}},
		ExternalLinks: []model.ExternalLink{{URL: "https://example.test/held", Kind: "pull_request"}},
	}
	// The repo slug plus pull-request number is an existing issue reference.
	// Its native key deliberately differs from the PR number and repo name.
	return map[e3ReadKey]any{
		{"issue", e3IssueSlug}: issue,
		{"issue", "DSP-17"}:    issue,
		{"issue", "DSP-8"}:     model.Issue{Key: "DSP-8", Number: 8, Project: "DSP", Title: "Parent", Status: "todo"},
		{"issue", "DSP-7"}:     model.Issue{Key: "DSP-7", Number: 7, Project: "DSP", Title: "Neighbour", Status: "todo"},
		{"project", "DSP"}:     model.Project{Key: "DSP", Name: "Dispatch"},
		{"ask", e3AskPrefix}:   model.Ask{ID: e3AskID, IssueKey: new("DSP-17"), Question: "Proceed?", State: "open"},
		{"ask", e3AskID}:       model.Ask{ID: e3AskID, IssueKey: new("DSP-17"), Question: "Proceed?", State: "open"},
	}
}

func TestE3TranslateDoesNotBypassPersonLookup(t *testing.T) {
	t.Parallel()
	refused := Refusal{Reason: "the target does not exist or is not available to this person"}
	backend := errors.New("issue reference not visible to the person")
	for _, tc := range []struct {
		name, wantRead, wantChange string
		cause                      error
		safe, refusal              bool
	}{
		{
			name:       "authored refusal",
			cause:      refused,
			wantRead:   `read issue "acme/worker#42": the target does not exist or is not available to this person`,
			wantChange: `change 2 (dispatch_claim): read issue "acme/worker#42": the target does not exist or is not available to this person`,
			safe:       true,
			refusal:    true,
		},
		{
			name:       "backend error",
			cause:      backend,
			wantRead:   `read issue "acme/worker#42": issue reference not visible to the person`,
			wantChange: `change 2 (dispatch_claim): read issue "acme/worker#42": issue reference not visible to the person`,
		},
		{
			name:       "upstream wrapper",
			cause:      fmt.Errorf("credential-canary: %w", refused),
			wantRead:   `read issue "acme/worker#42": credential-canary: the target does not exist or is not available to this person`,
			wantChange: `change 2 (dispatch_claim): read issue "acme/worker#42": credential-canary: the target does not exist or is not available to this person`,
			refusal:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lookups := newE3Lookups(t, map[e3ReadKey]any{{"issue", e3IssueSlug}: tc.cause})
			calls, err := Translate(e3Context(t), lookups, e3Row("dispatch_claim", `{"issue":"acme/worker#42"}`))
			if !errors.Is(err, tc.cause) || len(calls) != 0 {
				t.Fatalf("denied target yielded calls %+v and error %v; want lookup refusal and no call", calls, err)
			}
			nested := changeError(2, "dispatch_claim", err)
			if err.Error() != tc.wantRead || nested.Error() != tc.wantChange {
				t.Fatalf("read/change errors = %q / %q; want %q / %q", err.Error(), nested.Error(), tc.wantRead, tc.wantChange)
			}
			if errors.Unwrap(err) != tc.cause || errors.Unwrap(nested) != err || !errors.Is(nested, tc.cause) {
				t.Fatalf("read/change errors lost their causes: %v / %v", err, nested)
			}
			for _, checked := range []struct {
				err  error
				want string
			}{{err, tc.wantRead}, {nested, tc.wantChange}} {
				want := ""
				if tc.safe {
					want = checked.want
				}
				if text, safe := RefusalText(checked.err); text != want || safe != tc.safe {
					t.Fatalf("RefusalText = (%q, %v); want (%q, %v)", text, safe, want, tc.safe)
				}
				var bare Refusal
				if found := errors.As(checked.err, &bare); found != tc.refusal || (found && bare.Reason != "the target does not exist or is not available to this person") {
					t.Fatalf("bare refusal = %+v; want found=%v with the authored reason", bare, tc.refusal)
				}
			}
		})
	}
}

func TestE3TranslateDoesNotBypassRelationLookup(t *testing.T) {
	t.Parallel()
	denied := errors.New("parent not visible to the person")
	found := e3ReadFixtures()
	found[e3ReadKey{"issue", "acme/other#1"}] = denied
	row := e3Row("dispatch_issue_update", `{"issue":"DSP-17","parent":"acme/other#1"}`)
	calls, err := Translate(e3Context(t), newE3Lookups(t, found), row)
	if !errors.Is(err, denied) || len(calls) != 0 {
		t.Fatalf("denied parent yielded calls %+v and error %v; want lookup refusal and no call", calls, err)
	}
}

func TestE3TranslateDoesNotFollowWithoutBoundSession(t *testing.T) {
	t.Parallel()
	lookups := newE3Lookups(t, nil)
	lookups.SessionID = ""
	row := e3Row("dispatch_follow", `{"ask":"ab12cd34"}`)
	calls, err := Translate(e3Context(t), lookups, row)
	if err == nil || len(calls) != 0 {
		t.Fatalf("unbound session yielded calls %+v and error %v; want refusal and no call", calls, err)
	}
}

func TestE3SymbolicCreateDependencyStaysUnresolved(t *testing.T) {
	t.Parallel()
	proposal := agentwire.PlanProposal{Changes: []agentwire.PlanChange{
		change("dispatch_issue", `{"project":"DSP","title":"New parent"}`),
		change("dispatch_issue_update", `{"issue":"DSP-2","parent":"$0"}`, 0),
	}}
	plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "do"}, proposal, &planFixture{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Rows) != 2 || !slices.Equal(plan.Rows[1].Needs, []int{0}) {
		t.Fatalf("want an actual E2 create dependency, got %+v", plan.Rows)
	}
	lookups := newE3Lookups(t, map[e3ReadKey]any{
		{"issue", "DSP-2"}: model.Issue{Key: "DSP-2", Parent: new("DSP-9"), Status: "todo"},
	})
	row := plan.Rows[1]
	shown, err := Observe(e3Context(t), lookups, row, nil)
	if err != nil {
		t.Fatal(err)
	}
	checkE3JSON(t, "before", shown.Before, `{"parent":"DSP-9"}`)
	checkE3JSON(t, "after", shown.After, `{"parent":"$0"}`)
	calls, err := Translate(e3Context(t), lookups, row)
	if err == nil || len(calls) != 0 {
		t.Fatalf("unresolved create dependency produced calls %+v or no refusal: %v", calls, err)
	}
	if _, err := ResolveCreates(row, map[int]string{}); err == nil {
		t.Fatal("a row whose required create made no issue resolved")
	} else if _, safe := RefusalText(err); !safe {
		t.Fatalf("a row whose required create made no issue answered %v, want a Refusal of Dispatch's own words", err)
	}
}
