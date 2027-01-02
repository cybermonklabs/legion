package goingplan

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
)

func carriedRow(number int, state string, change agentwire.PlanChange, before string) Row {
	return Row{Number: number, Tool: change.Tool, State: state, Arguments: change.Arguments, Needs: change.Needs,
		Observation: Observation{Item: "item", Before: json.RawMessage(before)}}
}

func stoppedPlan() Plan {
	return Plan{Run: "stopped", Number: 1, Mode: "ask", State: "approved", Summary: "Carry on with the ferry work", Rows: []Row{
		carriedRow(0, "done", issueCall(http.MethodPost, "/api/v2/issues", `{"project":"FERRY","title":"Timetable"}`), `{}`),
		carriedRow(1, "approved", issueCall(http.MethodPost, "/api/v2/issues/$0/comments", `{"body":"Sailings start at nine."}`, 0), `{}`),
		carriedRow(2, "unknown", issueCall(http.MethodPatch, "/api/v2/issues/FERRY-2", `{"title":"Harbour rota"}`), `{"title":"Rota"}`),
		carriedRow(3, "approved", issueCall(http.MethodPost, "/api/v2/issues", `{"project":"FERRY","title":"Tide chart"}`), `{}`),
		carriedRow(4, "approved", issueCall(http.MethodPatch, "/api/v2/issues/FERRY-4", `{"parent":"$3"}`, 3), `{"parent":null}`),
		carriedRow(5, "skipped", issueCall(http.MethodPatch, "/api/v2/issues/FERRY-5", `{"title":"Left out"}`), `{}`),
	}}
}

func TestCarryProposesTheApprovedRowsThatDidNotRun(t *testing.T) {
	t.Parallel()
	proposal, from, err := Carry(stoppedPlan(), map[int]string{0: "FERRY-9"})
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{2, 1, 3, 4}; !reflect.DeepEqual(from, want) {
		t.Fatalf("the carried rows came from %v, want %v: the row whose outcome is unknown first, then the approved rows in plan order", from, want)
	}
	type shown struct {
		Method, Path string
		Body         map[string]any
		Needs        []int
	}
	var got []shown
	for _, change := range proposal.Changes {
		call, err := parseCall(change.Arguments)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, shown{call.Method, call.Path, call.Body, change.Needs})
	}
	want := []shown{
		{http.MethodPatch, "/api/v2/issues/FERRY-2", map[string]any{"title": "Harbour rota"}, nil},
		{http.MethodPost, "/api/v2/issues/FERRY-9/comments", map[string]any{"body": "Sailings start at nine."}, nil},
		{http.MethodPost, "/api/v2/issues", map[string]any{"project": "FERRY", "title": "Tide chart"}, nil},
		{http.MethodPatch, "/api/v2/issues/FERRY-4", map[string]any{"parent": "$2"}, []int{2}},
	}
	if !reflect.DeepEqual(got, want) || proposal.Summary != "" {
		t.Fatalf("the carried proposal is %q %+v, want no summary, since the old one speaks of changes that ran, and %+v: a run that ran takes its record, a carried one its new place", proposal.Summary, got, want)
	}
	none := stoppedPlan()
	none.Rows = none.Rows[3:5]
	if whole, _, err := Carry(none, nil); err != nil || whole.Summary != none.Summary {
		t.Fatalf("a plan of which no change ran is carried with the summary %q (error %v), want its own %q", whole.Summary, err, none.Summary)
	}
	if _, err := proposalInputs(proposal.Changes); err != nil {
		t.Fatalf("the carried proposal is no valid proposal: %v", err)
	}
}

func TestCarryLeavesOutOnlyTheRowsThatNeedARecordAFailedRowDidNotMake(t *testing.T) {
	t.Parallel()
	failed := stoppedPlan()
	failed.Rows[0].State = "failed"
	failed.Rows = append(failed.Rows, carriedRow(6, "approved", issueCall(http.MethodPatch, "/api/v2/issues/FERRY-6", `{"title":"After the note"}`, 1), `{}`))
	proposal, from, err := Carry(failed, nil)
	if err != nil {
		t.Fatalf("a plan with a failed row that made no record carries nothing: %v; want the rows that do not need that record", err)
	}
	if want := []int{2, 3, 4}; !reflect.DeepEqual(from, want) || len(proposal.Changes) != len(want) {
		t.Fatalf("the carried rows came from %v (%d changes), want %v: the comment on the failed row's issue and the row that needs the comment are left out, the rest carried", from, len(proposal.Changes), want)
	}
	if _, err := proposalInputs(proposal.Changes); err != nil {
		t.Fatalf("the carried proposal is no valid proposal: %v", err)
	}
}

func TestCarryLeavesOutARowThatNeedsAFailedOrSkippedRowWithoutNamingItsRecord(t *testing.T) {
	t.Parallel()
	failed := stoppedPlan()
	failed.Rows[0].State = "failed"
	failed.Rows = append(failed.Rows,
		carriedRow(6, "approved", issueCall(http.MethodPatch, "/api/v2/issues/FERRY-6", `{"title":"After the timetable"}`, 0), `{}`),
		carriedRow(7, "approved", issueCall(http.MethodPatch, "/api/v2/issues/FERRY-7", `{"title":"After the left out one"}`, 5), `{}`))
	_, from, err := Carry(failed, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []int{2, 3, 4}; !reflect.DeepEqual(from, want) {
		t.Fatalf("the carried rows came from %v, want %v: a change that needs a failed or skipped change is not carried, also where it names no record of that change, and the changes that need neither are", from, want)
	}
}

func TestCarryCarriesNothingWhereNoApprovedRowIsLeft(t *testing.T) {
	t.Parallel()
	done := stoppedPlan()
	for i := range done.Rows {
		done.Rows[i].State = "done"
	}
	waiting := stoppedPlan()
	waiting.State = "waiting"
	for name, plan := range map[string]Plan{"all ran": done, "never approved": waiting} {
		if proposal, from, err := Carry(plan, map[int]string{0: "FERRY-9"}); err != nil || len(from) != 0 || len(proposal.Changes) != 0 {
			t.Errorf("%s: carried %v %+v (%v), want nothing", name, from, proposal.Changes, err)
		}
	}
}

func TestMarkCarriedSaysWhatBecameOfEachRow(t *testing.T) {
	t.Parallel()
	plan := stoppedPlan()
	proposal, from, err := Carry(plan, map[int]string{0: "FERRY-9"})
	if err != nil {
		t.Fatal(err)
	}
	built := Plan{Run: "next", State: "waiting", Summary: proposal.Summary}
	for at, change := range proposal.Changes {
		before := plan.Rows[from[at]].Before
		if from[at] == 2 {
			before = json.RawMessage(`{"title":"Harbour rota board"}`)
		}
		built.Rows = append(built.Rows, Row{Number: at, Tool: change.Tool, State: "waiting", Arguments: change.Arguments, Needs: change.Needs,
			Observation: Observation{Item: "item", Before: before}})
	}
	if built.Version, err = Version(built); err != nil {
		t.Fatal(err)
	}
	first := built.Version
	if err := MarkCarried(nil, &built, plan, from, nil, nil); err != nil {
		t.Fatal(err)
	}
	type mark struct{ unknown, changed bool }
	var got []mark
	for _, row := range built.Rows {
		got = append(got, mark{row.OutcomeUnknown, row.ChangedSinceApproval})
	}
	if want := []mark{{true, true}, {false, false}, {false, false}, {false, false}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the carried rows are marked %+v, want %+v", got, want)
	}
	if built.Version == first || built.Version == "" {
		t.Fatalf("the marked plan kept the version %q of the unmarked one", built.Version)
	}
}
