package goingplan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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

func TestE3TranslateFollowCalls(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name, tool, args, method, path, body string
	}{
		{"follow for the bound session", "dispatch_follow", `{"ask":"ab12cd34"}`,
			"PUT", "/api/v2/asks/" + e3AskID + "/followers/" + e3Session, `null`},
		{"unfollow for the bound session", "dispatch_unfollow", `{"ask":"ab12cd34"}`,
			"DELETE", "/api/v2/asks/" + e3AskID + "/followers/" + e3Session, `null`},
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
			wantRead:   `read ask "ab12cd34": the target does not exist or is not available to this person`,
			wantChange: `change 2 (dispatch_follow): read ask "ab12cd34": the target does not exist or is not available to this person`,
			safe:       true,
			refusal:    true,
		},
		{
			name:       "backend error",
			cause:      backend,
			wantRead:   `read ask "ab12cd34": issue reference not visible to the person`,
			wantChange: `change 2 (dispatch_follow): read ask "ab12cd34": issue reference not visible to the person`,
		},
		{
			name:       "upstream wrapper",
			cause:      fmt.Errorf("credential-canary: %w", refused),
			wantRead:   `read ask "ab12cd34": credential-canary: the target does not exist or is not available to this person`,
			wantChange: `change 2 (dispatch_follow): read ask "ab12cd34": credential-canary: the target does not exist or is not available to this person`,
			refusal:    true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			lookups := newE3Lookups(t, map[e3ReadKey]any{{"ask", e3AskPrefix}: tc.cause})
			calls, err := Translate(e3Context(t), lookups, e3Row("dispatch_follow", `{"ask":"ab12cd34"}`))
			if !errors.Is(err, tc.cause) || len(calls) != 0 {
				t.Fatalf("denied target yielded calls %+v and error %v; want lookup refusal and no call", calls, err)
			}
			nested := changeError(2, "dispatch_follow", err)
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
