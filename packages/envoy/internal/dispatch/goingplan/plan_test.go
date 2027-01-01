package goingplan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

var errFixtureDenied = errors.New("the person may read the issue but may not make this change")

// The fixture has no request sender or write capability. A returned snapshot is
// not evidence of permission for the operation that would change it.
type planFixture struct {
	denied  string
	targets []string
	steps   []StatusStep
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
	switch change.Tool {
	case "dispatch_issue":
		return Observation{Item: item, After: json.RawMessage(`{"title":"New parent"}`)}, nil
	case "dispatch_issue_update":
		return Observation{
			Item: item, Issue: item, Before: json.RawMessage(`{"parent":"DSP-9"}`),
			After: json.RawMessage(`{"parent":"$0"}`), Claim: &Holder{Kind: "user", ID: f.claim},
		}, nil
	default:
		return Observation{}, fmt.Errorf("unexpected fixture tool %q", change.Tool)
	}
}

func (f *planFixture) StatusSteps(_ context.Context, options StatusOptions) ([]StatusStep, error) {
	if options.Issue != "DSP-1" || options.Status != "in_progress" || !options.IncludeChildren {
		return nil, fmt.Errorf("unexpected status options: %+v", options)
	}
	return f.steps, nil
}

func fixtureItem(change agentwire.PlanChange) string {
	var arguments struct {
		Issue   string `json:"issue"`
		Project string `json:"project"`
	}
	if err := json.Unmarshal(change.Arguments, &arguments); err != nil {
		panic(err)
	}
	if change.Tool == "dispatch_issue" {
		return arguments.Project
	}
	return arguments.Issue
}

func change(tool, arguments string, needs ...int) agentwire.PlanChange {
	return agentwire.PlanChange{Tool: tool, Arguments: json.RawMessage(arguments), Needs: needs}
}

func TestBuildPlanRows(t *testing.T) {
	t.Parallel()
	fixture := &planFixture{claim: "owner@example.test"}
	proposal := agentwire.PlanProposal{Summary: "Create a parent and move DSP-2", Changes: []agentwire.PlanChange{
		change("dispatch_issue", `{"project":"DSP","title":"New parent"}`),
		change("dispatch_issue_update", `{"issue":"DSP-2","parent":"$0"}`, 0),
	}}
	plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, proposal, fixture)
	if err != nil {
		t.Fatal(err)
	}
	if plan.State != "waiting" || plan.Summary != proposal.Summary || len(plan.Rows) != 2 || plan.Version == "" {
		t.Fatalf("want a versioned waiting plan with two rows, got %+v", plan)
	}
	first, second := plan.Rows[0], plan.Rows[1]
	if first.Number != 0 || second.Number != 1 || first.State != "waiting" || second.State != "waiting" ||
		first.Tool != "dispatch_issue" || second.Tool != "dispatch_issue_update" ||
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
	create := change("dispatch_issue", `{"project":"DSP","title":"New parent"}`)
	for _, tc := range []struct {
		name, reason string
		changes      []agentwire.PlanChange
	}{
		{"unknown tool", "not a registered write", []agentwire.PlanChange{change("dispatch_unknown", `{}`)}},
		{"public read", "not a registered write", []agentwire.PlanChange{change("dispatch_search", `{"query":"term"}`)}},
		{"unknown argument", `"actor"`, []agentwire.PlanChange{change("dispatch_issue_update", `{"issue":"DSP-2","title":"New","actor":"someone"}`)}},
		{"invalid type", `"priority"`, []agentwire.PlanChange{change("dispatch_issue_update", `{"issue":"DSP-2","priority":"low"}`)}},
		{"invalid range", `"priority"`, []agentwire.PlanChange{change("dispatch_issue_update", `{"issue":"DSP-2","priority":4}`)}},
		{"invalid combination", "labels_add", []agentwire.PlanChange{change("dispatch_issue_update", `{"issue":"DSP-2","labels":[],"labels_add":["x"]}`)}},
		{"long label", `argument "labels" item 0 must be at most 40`, []agentwire.PlanChange{change("dispatch_issue_update", `{"issue":"DSP-2","labels":["`+strings.Repeat("x", 41)+`"]}`)}},
		{"too many labels", `argument "labels" must be at most 20`, []agentwire.PlanChange{change("dispatch_issue_update", `{"issue":"DSP-2","labels":["x"`+strings.Repeat(`,"x"`, 20)+`]}`)}},
		{"CLI-only argument", "remove_external_link", []agentwire.PlanChange{change("dispatch_issue_update", `{"issue":"DSP-2","remove_external_link":"https://example.test"}`)}},
		{"initial document", `"spec"`, []agentwire.PlanChange{change("dispatch_issue", `{"project":"DSP","title":"New parent","spec":"# Initial spec"}`)}},
		{"forward need", "not an earlier change", []agentwire.PlanChange{change("dispatch_issue_update", `{"issue":"DSP-2","title":"New"}`, 1), create}},
		{"missing need", "needs", []agentwire.PlanChange{create, change("dispatch_issue_update", `{"issue":"DSP-2","parent":"$0"}`)}},
		{"wrong producer", "does not create", []agentwire.PlanChange{change("dispatch_issue_update", `{"issue":"DSP-1","title":"New"}`), change("dispatch_issue_update", `{"issue":"DSP-2","parent":"$0"}`, 0)}},
		{"new target", "target", []agentwire.PlanChange{create, change("dispatch_issue_update", `{"issue":"$0","title":"New"}`, 0)}},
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

func TestAPlanMayNotRebuildADocument(t *testing.T) {
	t.Parallel()
	build := func(member string) (Plan, *planFixture, error) {
		fixture := &planFixture{}
		plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, agentwire.PlanProposal{Changes: []agentwire.PlanChange{
			change("dispatch_doc_edit", `{"issue":"DSP-2","ops":[{"op":"insert","after":"end","markdown":"A line."}],"precondition":{"document":"sha256:1"}`+member+`}`),
		}}, fixture)
		return plan, fixture, err
	}
	for member, reason := range map[string]string{
		`,"rebuild":{}`: `unknown argument "rebuild"`, `,"rebuild":null`: `unknown argument "rebuild"`, `,"Rebuild":{"markdown":"# Notes"}`: `unknown argument "Rebuild"`,
	} {
		plan, fixture, err := build(member)
		if err == nil || !strings.Contains(err.Error(), reason) || len(plan.Rows) != 0 || len(fixture.targets) != 0 {
			t.Errorf("the edit with %s: plan %+v, observed %v, error %v; want %q before any document is read and no row to show", member, plan, fixture.targets, err, reason)
		}
	}
	if _, fixture, err := build(""); !slices.Equal(fixture.targets, []string{"DSP-2"}) {
		t.Fatalf("the edit alone observed %v, error %v; want it to reach its document, so that only the rebuild was refused", fixture.targets, err)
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
	proposal := agentwire.PlanProposal{Changes: []agentwire.PlanChange{
		change("dispatch_issue", `{"project":"DSP","title":"New parent"}`),
		change("dispatch_issue_update", `{"issue":"DSP-2","parent":"$0"}`, 0),
	}}
	plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, proposal, &planFixture{denied: "DSP-2"})
	if !errors.Is(err, errFixtureDenied) || len(plan.Rows) != 0 {
		t.Fatalf("want operation refusal and no plan despite a readable issue; got plan %+v, error %v", plan, err)
	}
	if got, want := err.Error(), "change 1 (dispatch_issue_update): the person may read the issue but may not make this change"; got != want {
		t.Fatalf("error = %q; want %q", got, want)
	}
	if errors.Unwrap(err) != errFixtureDenied {
		t.Fatalf("operation error lost its direct cause: %v", err)
	}
	if text, safe := RefusalText(err); text != "" || safe {
		t.Fatalf("backend error yielded safe refusal text (%q, %v)", text, safe)
	}
}

func TestBuildPlanExpandsStatusOptionsAndRenumbersNeeds(t *testing.T) {
	t.Parallel()
	fixture := &planFixture{steps: []StatusStep{
		{Issue: "DSP-1", Status: "in_progress"},
		{Issue: "DSP-3", ParentBefore: "DSP-1", Status: "in_progress"},
	}}
	proposal := agentwire.PlanProposal{Changes: []agentwire.PlanChange{
		change("dispatch_issue_update", `{"issue":"DSP-1","status":"in_progress","include_children":true}`),
		change("dispatch_issue", `{"project":"DSP","title":"New parent"}`),
		change("dispatch_issue_update", `{"issue":"DSP-2","parent":"$1"}`, 0, 1),
	}}
	plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, proposal, fixture)
	if err != nil || len(plan.Rows) != 4 {
		t.Fatalf("want four waiting rows after expansion, got %+v, %v", plan, err)
	}
	if plan.Rows[0].Item != "DSP-1" || plan.Rows[1].Item != "DSP-3" || !slices.Equal(plan.Rows[1].Needs, []int{0}) ||
		string(plan.Rows[1].Arguments) != `{"issue":"DSP-3","status":"in_progress"}` ||
		!slices.Equal(plan.Rows[3].Needs, []int{0, 1, 2}) || string(plan.Rows[3].Arguments) != `{"issue":"DSP-2","parent":"$2"}` {
		t.Fatalf("expanded rows lost order or dependency numbering: %+v", plan.Rows)
	}
}

func TestBuildPlanRejectsInvalidBackendStatusStep(t *testing.T) {
	t.Parallel()
	fixture := &planFixture{steps: []StatusStep{
		{Issue: "DSP-1", Status: "in_progress"},
		{Issue: "DSP-3", ParentBefore: "DSP-1", Status: "not_a_status"},
	}}
	proposal := agentwire.PlanProposal{Changes: []agentwire.PlanChange{
		change("dispatch_issue_update", `{"issue":"DSP-1","status":"in_progress","include_children":true}`),
	}}
	plan, err := Build(t.Context(), goingrun.Run{ID: "run", Mode: "ask"}, proposal, fixture)
	var rejected Refusal
	if err == nil || !strings.Contains(err.Error(), "invalid status step 1") || errors.As(err, &rejected) ||
		len(plan.Rows) != 0 || plan.Version != "" || len(fixture.targets) != 0 {
		t.Fatalf("want a backend error, no observations and no plan; got plan %+v, observed %v, error %v", plan, fixture.targets, err)
	}
}
