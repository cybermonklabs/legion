package goingplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

var errFixtureDenied = errors.New("the person may read the issue but may not make this change")

// The fixture has no request sender or write capability. A returned snapshot is
// not evidence of permission for the operation that would change it.
type planFixture struct {
	denied  string
	targets []string
	claim   string
}

func (f *planFixture) Authorize(_ context.Context, change agentwire.PlanChange, _ []Row) error {
	if item := fixtureItem(change); item != "" && item == f.denied {
		return errFixtureDenied
	}
	return nil
}

func (f *planFixture) Observe(_ context.Context, change agentwire.PlanChange) (Observation, error) {
	item := fixtureItem(change)
	f.targets = append(f.targets, item)
	if strings.Contains(string(change.Arguments), `"POST"`) {
		return Observation{Item: item, After: json.RawMessage(`{"title":"New parent"}`), Keeps: goingtools.CreatePlain}, nil
	}
	return Observation{
		Item: item, Issue: item, Before: json.RawMessage(`{"parent":"DSP-9"}`),
		After: json.RawMessage(`{"parent":"$0"}`), Claim: &Holder{Kind: "user", ID: f.claim}, Keeps: goingtools.Field,
	}, nil
}

func fixtureItem(change agentwire.PlanChange) string {
	var call struct {
		Path string `json:"path"`
		Body struct {
			Project string `json:"project"`
		} `json:"body"`
	}
	if err := json.Unmarshal(change.Arguments, &call); err != nil {
		panic(err)
	}
	if call.Body.Project != "" {
		return call.Body.Project
	}
	return strings.TrimPrefix(call.Path, "/api/v2/issues/")
}

func change(tool, arguments string, needs ...int) agentwire.PlanChange {
	return agentwire.PlanChange{Tool: tool, Arguments: json.RawMessage(arguments), Needs: needs}
}

func issueCall(method, path, body string, needs ...int) agentwire.PlanChange {
	return change(agentwire.ToolDispatch, `{"method":"`+method+`","path":"`+path+`","body":`+body+`}`, needs...)
}

var (
	newParent = issueCall(http.MethodPost, "/api/v2/issues", `{"project":"DSP","title":"New parent"}`)
	underNew  = issueCall(http.MethodPatch, "/api/v2/issues/DSP-2", `{"parent":"$0"}`, 0)
)

func TestBuildPlanRows(t *testing.T) {
	t.Parallel()
	fixture := &planFixture{claim: "owner@example.test"}
	proposal := agentwire.PlanProposal{Summary: "Create a parent and move DSP-2", Changes: []agentwire.PlanChange{newParent, underNew}}
	plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, proposal, fixture)
	if err != nil {
		t.Fatal(err)
	}
	if plan.State != "waiting" || plan.Summary != proposal.Summary || len(plan.Rows) != 2 || plan.Version == "" {
		t.Fatalf("want a versioned waiting plan with two rows, got %+v", plan)
	}
	first, second := plan.Rows[0], plan.Rows[1]
	if first.Number != 0 || second.Number != 1 || first.State != "waiting" || second.State != "waiting" ||
		first.Class != goingtools.CreatePlain || second.Class != goingtools.Field ||
		len(first.Needs) != 0 || !slices.Equal(second.Needs, []int{0}) {
		t.Fatalf("want create at row 0 followed by dependent move at row 1; got %+v", plan.Rows)
	}
	if second.Item != "DSP-2" || string(second.Before) != `{"parent":"DSP-9"}` ||
		string(second.After) != `{"parent":"$0"}` || second.Claim == nil || second.Claim.ID != "owner@example.test" {
		t.Fatalf("move lost the item, values, or claim shown: %+v", second)
	}
	if !slices.Equal(fixture.targets, []string{"DSP", "DSP-2"}) {
		t.Fatalf("observed %v; want create and move in proposal order", fixture.targets)
	}
	repeat, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, proposal, &planFixture{claim: "owner@example.test"})
	if err != nil || repeat.Version != plan.Version {
		t.Fatalf("same shown rows changed version: %q, %v", repeat.Version, err)
	}
	modified, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, proposal, &planFixture{claim: "new-owner@example.test"})
	if err != nil || modified.Version == plan.Version {
		t.Fatalf("changed claim must change version: %q, %v", modified.Version, err)
	}
}

func TestBuildPlanRejectsInvalidDependencyOrArgument(t *testing.T) {
	t.Parallel()
	retitle := func(needs ...int) agentwire.PlanChange {
		return issueCall(http.MethodPatch, "/api/v2/issues/DSP-1", `{"title":"New"}`, needs...)
	}
	for _, tc := range []struct {
		name, reason string
		changes      []agentwire.PlanChange
	}{
		{"unknown tool", "not a registered write", []agentwire.PlanChange{change("dispatch_unknown", `{}`)}},
		{"public read", "not a registered write", []agentwire.PlanChange{change("dispatch_search", `{"query":"term"}`)}},
		{"a read", "a read is no change", []agentwire.PlanChange{change(agentwire.ToolDispatch, `{"method":"GET","path":"/api/v2/issues/DSP-1"}`)}},
		{"forward need", "not an earlier change", []agentwire.PlanChange{retitle(1), newParent}},
		{"missing need", "needs", []agentwire.PlanChange{newParent, issueCall(http.MethodPatch, "/api/v2/issues/$0", `{"title":"New"}`)}},
		{"wrong producer", "creates nothing", []agentwire.PlanChange{retitle(), underNew}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fixture := &planFixture{}
			plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, agentwire.PlanProposal{Changes: tc.changes}, fixture)
			if err == nil || !strings.Contains(err.Error(), tc.reason) || len(plan.Rows) != 0 {
				t.Fatalf("want refusal containing %q and no rows; got plan %+v, error %v", tc.reason, plan, err)
			}
			if len(fixture.targets) != 0 {
				t.Fatalf("invalid proposal reached observation: %v", fixture.targets)
			}
		})
	}
}

func TestRefusalText(t *testing.T) {
	t.Parallel()
	refused := Refusal{Reason: "not a registered write"}
	safe := changeError(0, "dispatch_unknown", refused)
	for _, tc := range []struct {
		name string
		err  error
		want string
		safe bool
	}{
		{"direct refusal", refused, "not a registered write", true},
		{"change context", safe, "change 0 (dispatch_unknown): not a registered write", true},
		{"no error", nil, "", false},
		{"backend error", errFixtureDenied, "", false},
		{"upstream wrapper", fmt.Errorf("credential-canary: %w", refused), "", false},
		{"upstream around local context", fmt.Errorf("credential-canary: %w", safe), "", false},
		{"upstream inside local context", changeError(0, "dispatch_unknown", fmt.Errorf("credential-canary: %w", refused)), "", false},
		{"joined refusal", errors.Join(refused, errFixtureDenied), "", false},
		{"joined inside local context", changeError(0, "dispatch_unknown", errors.Join(refused, errFixtureDenied)), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if text, safe := RefusalText(tc.err); text != tc.want || safe != tc.safe {
				t.Fatalf("RefusalText = (%q, %v); want (%q, %v)", text, safe, tc.want, tc.safe)
			}
		})
	}
}

func TestBuildPlanPreservesRefusalContext(t *testing.T) {
	t.Parallel()
	proposal := agentwire.PlanProposal{Changes: []agentwire.PlanChange{
		change("dispatch_unknown", `{}`),
	}}
	plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, proposal, &planFixture{})
	if err == nil || len(plan.Rows) != 0 {
		t.Fatalf("invalid proposal yielded plan %+v and error %v; want a refusal and no plan", plan, err)
	}
	const want = "change 0 (dispatch_unknown): not a registered write"
	if err.Error() != want {
		t.Fatalf("error = %q; want %q", err.Error(), want)
	}
	if text, safe := RefusalText(err); text != want || !safe {
		t.Fatalf("RefusalText = (%q, %v); want (%q, true)", text, safe, want)
	}
	var bare Refusal
	if !errors.As(err, &bare) || bare.Error() != "not a registered write" {
		t.Fatalf("bare refusal = %+v; want the authored reason without change context", bare)
	}
	if !errors.Is(err, Refusal{Reason: "not a registered write"}) {
		t.Fatalf("change context lost the refusal cause: %v", err)
	}
}

func TestBuildPlanRequiresOperationPermission(t *testing.T) {
	t.Parallel()
	proposal := agentwire.PlanProposal{Changes: []agentwire.PlanChange{newParent, underNew}}
	plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, proposal, &planFixture{denied: "DSP-2"})
	if !errors.Is(err, errFixtureDenied) || len(plan.Rows) != 0 {
		t.Fatalf("want operation refusal and no plan despite a readable issue; got plan %+v, error %v", plan, err)
	}
	if got, want := err.Error(), "change 1 (dispatch): the person may read the issue but may not make this change"; got != want {
		t.Fatalf("error = %q; want %q", got, want)
	}
	if errors.Unwrap(err) != errFixtureDenied {
		t.Fatalf("operation error lost its direct cause: %v", err)
	}
	if text, safe := RefusalText(err); text != "" || safe {
		t.Fatalf("backend error yielded safe refusal text (%q, %v)", text, safe)
	}
}

func TestANewIssueTitledLikeAReferenceIsPlannedAndFiledWithThatTitle(t *testing.T) {
	t.Parallel()
	titled := issueCall(http.MethodPost, "/api/v2/issues", `{"project":"DSP","title":"$5"}`)
	plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, agentwire.PlanProposal{Changes: []agentwire.PlanChange{newParent, titled}}, &planFixture{})
	if err != nil || len(plan.Rows) != 2 {
		t.Fatalf("a new issue titled $5 was refused: %v", err)
	}
	filed, err := ResolveCreates(plan.Rows[1], map[int]string{0: "DSP-9"})
	if err != nil || !SameValue(filed.Arguments, titled.Arguments) {
		t.Fatalf("the new issue titled $5 is filed as %s (%v), want its title as it stands", filed.Arguments, err)
	}
	world := newCallWorld(t)
	said := callRow(t, 1, `{"method":"POST","path":"/api/v2/issues/DEMO-1/comments","body":{"body":"$0"}}`)
	calls, err := Translate(t.Context(), world.lookups(), said)
	if err != nil || len(calls) != 1 || !SameValue(calls[0].Body, json.RawMessage(`{"body":"$0"}`)) {
		t.Errorf("a comment whose words are $0 sends %+v (%v), want its words as they stand", calls, err)
	}
}

// TestASubIssueTitledLikeItsNewParentKeepsItsTitle: a plan files a parent, then an issue under it
// whose title is exactly "$0". The title names nothing: the sub-issue's row shows the title $0, and
// the approval files the sub-issue under the parent's key with the title $0.
func TestASubIssueTitledLikeItsNewParentKeepsItsTitle(t *testing.T) {
	t.Parallel()
	parent := issueCall(http.MethodPost, "/api/v2/issues", `{"project":"DEMO","title":"Parent"}`)
	child := issueCall(http.MethodPost, "/api/v2/issues", `{"parent":"$0","project":"DEMO","title":"$0"}`, 0)
	plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, agentwire.PlanProposal{Changes: []agentwire.PlanChange{parent, child}}, &planFixture{})
	if err != nil || len(plan.Rows) != 2 {
		t.Fatalf("a sub-issue titled $0 under a new parent was refused: %v", err)
	}
	var reads []string
	shown, err := Observe(t.Context(), keptLookups(t, &reads), plan.Rows[1])
	if err != nil || !strings.Contains(shown.Says, "title $0") {
		t.Errorf("the sub-issue's row says %q (%v), want the title $0", shown.Says, err)
	}
	filed, err := ResolveCreates(plan.Rows[1], map[int]string{0: "DEMO-9"})
	if want := json.RawMessage(`{"method":"POST","path":"/api/v2/issues","body":{"parent":"DEMO-9","project":"DEMO","title":"$0"}}`); err != nil || !SameValue(filed.Arguments, want) {
		t.Fatalf("the sub-issue is filed as %s (%v), want %s", filed.Arguments, err, want)
	}
}
