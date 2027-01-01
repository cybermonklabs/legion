package goingplan

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

func keptLookups(t *testing.T, reads *[]string) Lookups {
	t.Helper()
	operations := []goingapi.Operation{
		{Name: "PATCH /api/v2/issues/{key}", Method: http.MethodPatch, Pattern: "/api/v2/issues/{key}", Group: "issues",
			Body: json.RawMessage(`{"type":"object"}`), Kept: goingapi.KeptFields},
		{Name: "PUT /api/v2/issues/{key}/claim", Method: http.MethodPut, Pattern: "/api/v2/issues/{key}/claim", Group: "issues",
			Body: json.RawMessage(`{"type":"object"}`), BodyRequired: true, Kept: goingapi.KeptClaim},
		{Name: "POST /api/v2/issues", Method: http.MethodPost, Pattern: "/api/v2/issues", Group: "issues",
			Body: json.RawMessage(`{"type":"object"}`), Kept: goingapi.KeptMade},
		{Name: "GET /api/v2/issues/{key}", Method: http.MethodGet, Pattern: "/api/v2/issues/{key}", Group: "issues"},
	}
	catalogue, err := goingapi.New(operations, nil, nil)
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	return Lookups{
		Person: Holder{Kind: "user", ID: "alice@d.example"}, Catalogue: &catalogue,
		Get: func(_ context.Context, target string) (int, json.RawMessage, string, error) {
			*reads = append(*reads, "router "+target)
			return http.StatusOK, json.RawMessage(`{}`), "", nil
		},
		Read: func(_ context.Context, kind, ref string) (json.RawMessage, error) {
			*reads = append(*reads, kind+" "+ref)
			if kind == "project" {
				return json.RawMessage(`{"key":"DEMO"}`), nil
			}
			return json.RawMessage(`{"key":"DEMO-1","project":"DEMO","status":"todo","labels":["ui"],"blocked_by":["DEMO-3"]}`), nil
		},
	}
}

func TestAKeptIssueChangeShowsTheIssuesValuesReadThroughItsTransaction(t *testing.T) {
	t.Parallel()
	var reads []string
	lookups := keptLookups(t, &reads)
	lookups.Sights = Sights{}
	ctx := context.Background()
	row := callRow(t, 0, `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"status":"done","labels_add":["bug"],"needs_add":["DEMO-2"],"needs_remove":["DEMO-3"]}}`)
	shown, err := Observe(ctx, lookups, row)
	if err != nil {
		t.Fatalf("observe the kept change: %v", err)
	}
	var before, after map[string]any
	_ = json.Unmarshal(shown.Before, &before)
	_ = json.Unmarshal(shown.After, &after)
	if shown.Item != "DEMO-1" || shown.Issue != "DEMO-1" || shown.Keeps != goingtools.Field || !shown.Undoable ||
		!slices.Equal(shown.Fields, []string{"blocked_by", "labels", "status"}) || before["status"] != "todo" || after["status"] != "done" {
		t.Fatalf("the kept change shows %+v (before %s, after %s), want the issue's fields before and after it", shown, shown.Before, shown.After)
	}
	if got, _ := json.Marshal([]any{after["labels"], after["blocked_by"]}); string(got) != `[["ui","bug"],["DEMO-2"]]` {
		t.Errorf("the kept change shows labels and blockers after it as %s", got)
	}
	if err := CheckVisibility(ctx, lookups, Row{Tool: row.Tool, Arguments: row.Arguments, Observation: shown}); err != nil {
		t.Errorf("the kept change's issue reads as hidden: %v", err)
	}
	claim, err := Observe(ctx, lookups, callRow(t, 1, `{"method":"PUT","path":"/api/v2/issues/DEMO-1/claim","body":{}}`))
	if err != nil || claim.Keeps != goingtools.Claim || !slices.Equal(claim.Fields, []string{"claim"}) || string(claim.After) != `{"kind":"user","id":"alice@d.example"}` {
		t.Errorf("the claim shows %+v (%v), want the person claiming the issue", claim, err)
	}
	made, err := Observe(ctx, lookups, callRow(t, 2, `{"method":"POST","path":"/api/v2/issues","body":{"project":"demo","title":"New"}}`))
	if err != nil || made.Keeps != goingtools.CreatePlain || made.Item != "DEMO" {
		t.Errorf("the new issue shows %+v (%v), want its project", made, err)
	}
	if slices.ContainsFunc(reads, func(read string) bool { return read[:6] == "router" }) {
		t.Errorf("a kept change read through the router: %v", reads)
	}
	if _, err := Observe(ctx, lookups, callRow(t, 3, `{"method":"PATCH","path":"/api/v2/issues/$0","body":{"status":"done"}}`)); err == nil {
		t.Error("a kept change of an issue an earlier change makes was shown")
	}
	sights := Sights{}
	sights.See(ctx, lookups, row)
	if len(sights) != 0 {
		t.Errorf("the read ahead saw a kept change: %v", sights)
	}
}

func TestAKeptIssueChangeIsRefusedWhereAnIssueItNamesIsHidden(t *testing.T) {
	t.Parallel()
	var reads []string
	lookups := keptLookups(t, &reads)
	read := lookups.Read
	lookups.Read = func(ctx context.Context, kind, ref string) (json.RawMessage, error) {
		if ref == "VAULT-1" {
			return nil, refusal("the target does not exist or is not available to this person")
		}
		return read(ctx, kind, ref)
	}
	ctx := context.Background()
	for _, body := range []string{`{"parent":"VAULT-1"}`, `{"needs_add":["DEMO-2","VAULT-1"]}`, `{"needs_remove":["VAULT-1"]}`, `{"rank":{"before":"VAULT-1"}}`} {
		row := callRow(t, 0, `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":`+body+`}`)
		if _, err := Observe(ctx, lookups, row); err == nil {
			t.Errorf("a change naming a hidden issue in %s was shown", body)
		}
		shown, err := Observe(ctx, keptLookups(t, &reads), row)
		if err != nil {
			t.Fatalf("observe %s while every issue reads: %v", body, err)
		}
		row.Observation = shown
		if err := CheckVisibility(ctx, lookups, row); err == nil {
			t.Errorf("a shown change whose issue in %s became hidden still reads as visible", body)
		}
	}
	if _, err := Observe(ctx, lookups, callRow(t, 1, `{"method":"POST","path":"/api/v2/issues","body":{"project":"demo","title":"New","parent":"VAULT-1"}}`)); err == nil {
		t.Error("a new issue under a hidden parent was shown")
	}
	underNew := callRow(t, 2, `{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"parent":"$0"}}`)
	underNew.Needs = []int{0}
	if _, err := Observe(ctx, lookups, underNew); err != nil {
		t.Errorf("a change naming the issue an earlier change makes was refused: %v", err)
	}
}

func TestACallWhoseRouteNeedsABodySendsAnEmptyObjectWhereItHoldsNone(t *testing.T) {
	t.Parallel()
	var reads []string
	calls, err := Translate(context.Background(), keptLookups(t, &reads), callRow(t, 0, `{"method":"PUT","path":"/api/v2/issues/DEMO-1/claim"}`))
	if err != nil || len(calls) != 1 || string(calls[0].Body) != "{}" {
		t.Fatalf("the claim translates to %+v (%v), want it sent with an empty object", calls, err)
	}
}

func TestAPlannedIssueShowsItsNamedAssignee(t *testing.T) {
	t.Parallel()
	for body, want := range map[string]string{
		`{"project":"demo","title":"New","assignee":"other@d.example"}`: `{"assignee":"other@d.example","title":"New"}`,
		`{"project":"demo","title":"New"}`:                              `{"assignee":"alice@d.example","title":"New"}`,
	} {
		var reads []string
		made, err := Observe(context.Background(), keptLookups(t, &reads), callRow(t, 0, `{"method":"POST","path":"/api/v2/issues","body":`+body+`}`))
		if err != nil || string(made.After) != want {
			t.Errorf("the new issue of %s shows %s (%v), want %s", body, made.After, err, want)
		}
	}
}

func TestIssueValuesKeepSelectedEmptyFields(t *testing.T) {
	t.Parallel()
	shown := issueValues(&issueSnapshot{}, []string{"title", "labels", "priority", "advances", "rank"})
	if shown.Title == nil || shown.Parent != nil {
		t.Fatalf("selected title or omitted parent lost its presence: %+v", shown)
	}
	got, err := json.Marshal(shown)
	if err != nil || string(got) != `{"advances":{"ids":[],"revision":0},"labels":null,"priority":null,"priority_from":null,"rank":"","resolved_priority":null,"title":""}` {
		t.Fatalf("selected empty fields = %s (%v)", got, err)
	}
}

func TestAKeptChangeRefusesABodyMemberItsRowDoesNotShow(t *testing.T) {
	t.Parallel()
	var reads []string
	lookups := keptLookups(t, &reads)
	lookups.Sights = Sights{}
	ctx := context.Background()
	for _, arguments := range []string{
		`{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"title":"New title","design_gates":[]}}`,
		`{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"status":"done","include_children":true}}`,
		`{"method":"PUT","path":"/api/v2/issues/DEMO-1/claim","body":{"actor":{"kind":"session","id":"s-1"}}}`,
		`{"method":"POST","path":"/api/v2/issues","body":{"project":"demo","title":"New","force":true}}`,
	} {
		if _, err := Observe(ctx, lookups, callRow(t, 0, arguments)); err == nil || !strings.Contains(err.Error(), "would not see") {
			t.Errorf("%s was shown (%v), want it refused for the member the person would not see", arguments, err)
		}
	}
	for _, arguments := range []string{
		`{"method":"PATCH","path":"/api/v2/issues/DEMO-1","body":{"title":"New title","labels_add":["bug"],"needs_remove":["DEMO-3"]}}`,
		`{"method":"PUT","path":"/api/v2/issues/DEMO-1/claim","body":{"force":true}}`,
	} {
		if _, err := Observe(ctx, lookups, callRow(t, 0, arguments)); err != nil {
			t.Errorf("%s was refused: %v", arguments, err)
		}
	}
	made, err := Observe(ctx, lookups, callRow(t, 0, `{"method":"POST","path":"/api/v2/issues","body":{"project":"demo","title":"New","unassigned":true}}`))
	if err != nil {
		t.Fatalf("an unassigned new issue was refused: %v", err)
	}
	var after map[string]any
	if json.Unmarshal(made.After, &after) != nil || after["assignee"] != nil {
		t.Errorf("an unassigned new issue shows %s, want no assignee", made.After)
	}
	specified, err := Observe(ctx, lookups, callRow(t, 0, `{"method":"POST","path":"/api/v2/issues","body":{"project":"demo","title":"New","spec":"Words the row shows."}}`))
	if err != nil || !strings.Contains(string(specified.After), `"spec":"Words the row shows."`) {
		t.Errorf("a new issue with a spec shows %s (%v), want the spec on its row", specified.After, err)
	}
}
