//go:build testhooks

package going_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
)

func TestAGoingCarryRefusesFieldsItsRouteDoesNotTake(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCarryRig(t, apitest.TwoChecks)
	routes := api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}}))
	contract := testserver.NewTourContract(t)
<<<<<<< refs/x/p316f
	for _, version := range []core.ApiVersionForTest{core.ApiV1ForTest, core.ApiV2ForTest} {
		catalogue, err := going.BuildGoingCatalogueForTest(routes, version)
=======
	catalogue := goingCatalogue(t)
	for _, input := range []struct {
		name  string
		value any
	}{
		{"project", "ACME"}, {"verdict", "fail"}, {"verdict", "pass"}, {"observed", "a new observation"},
		{"run", "go test"}, {"surface", "cli"}, {"negative_control", "a new control"}, {"role", "tester"},
		{"failed", float64(0)}, {"skipped", float64(0)}, {"excluded", float64(0)},
	} {
		arguments := map[string]any{
			"issue": apitest.CarryIssue, "check": "k1", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": apitest.CarryReason,
			input.name: input.value,
		}
		sent, err := testserver.GoingCallOf(catalogue, "dispatch_result", arguments, "")
>>>>>>> refs/x/c2real10
		if err != nil {
			t.Fatalf("carry naming %s=%v: %v", input.name, input.value, err)
		}
		if sent.Body[input.name] != input.value {
			t.Fatalf("carry naming %s sends %v, want the supplied field, which its route refuses", input.name, sent.Body)
		}
		response := apitest.DispatchRequest(t, rig.Handler, sent.Route.Method, sent.Path, sent.Body, "alice")
		refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response)
		if response.Code != http.StatusBadRequest || refusal.Code != "RESULT_INPUT" ||
			!strings.Contains(refusal.Error, input.name) {
			t.Fatalf("carry naming %s=%v answered %d %+v, want 400 RESULT_INPUT naming the field",
				input.name, input.value, response.Code, refusal)
		}
		contract.Hold(t, core.ApiRouteForTest{RouteRow: core.RouteRow{Method: sent.Route.Method, Pattern: sent.Route.Pattern}}, response)
		entry, _ := catalogue.Lookup("dispatch_result")
		steps, gaps, err := api.GoingStepsForTest(routes, entry, apitest.GoingArguments(t, arguments), "")
		if err != nil || len(steps) != 1 || (*api.PlannedStepPathForTest(&steps[0])) != "/api/v2/issues/"+apitest.CarryIssue+"/result-carries" {
			t.Fatalf("plan a carry naming %s: steps=%v error=%v", input.name, steps, err)
		}
		if len(gaps) != 1 || gaps[0].Reason != api.GapInputNotDeclaredForTest || gaps[0].Input != input.name {
			t.Fatalf("a carry naming %s has gaps %+v, want its INPUT_NOT_DECLARED gap", input.name, gaps)
		}
		var body map[string]any
		if err := json.Unmarshal((*api.PlannedStepBodyForTest(&steps[0])), &body); err != nil {
			t.Fatal(err)
		}
<<<<<<< refs/x/p316f
		for _, input := range []struct {
			name  string
			value any
		}{
			{"project", "ACME"}, {"verdict", "fail"}, {"verdict", "pass"}, {"observed", "a new observation"},
			{"run", "go test"}, {"surface", "cli"}, {"negative_control", "a new control"}, {"role", "tester"},
			{"failed", float64(0)}, {"skipped", float64(0)}, {"excluded", float64(0)},
		} {
			arguments := map[string]any{
				"issue": apitest.CarryIssue, "check": "k1", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": apitest.CarryReason,
				input.name: input.value,
			}
			sent, err := testserver.GoingCallOf(catalogue, "dispatch_result", arguments, "")
			if err != nil {
				t.Fatalf("v%d carry naming %s=%v: %v", version, input.name, input.value, err)
			}
			if sent.Body[input.name] != input.value {
				t.Fatalf("v%d carry naming %s sends %v, want the supplied field, which its route refuses", version, input.name, sent.Body)
			}
			response := apitest.DispatchRequest(t, rig.Handler, sent.Route.Method, sent.Path, sent.Body, "alice")
			refusal := apitest.DecodeBody[core.ErrorBodyForTest](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != "RESULT_INPUT" ||
				!strings.Contains(refusal.Error, input.name) {
				t.Fatalf("v%d carry naming %s=%v answered %d %+v, want 400 RESULT_INPUT naming the field",
					version, input.name, input.value, response.Code, refusal)
			}
			if version == core.ApiV2ForTest {
				contract.Hold(t, core.ApiRouteForTest{RouteRow: core.RouteRow{Method: sent.Route.Method, Pattern: sent.Route.Pattern}}, response)
				entry, _ := catalogue.Lookup("dispatch_result")
				steps, gaps, err := usecases.GoingStepsForTest(routes, entry, apitest.GoingArguments(t, arguments), "")
				if err != nil || len(steps) != 1 || (*requestkit.PlannedStepPathForTest(&steps[0])) != "/api/v2/issues/"+apitest.CarryIssue+"/result-carries" {
					t.Fatalf("plan a carry naming %s: steps=%v error=%v", input.name, steps, err)
				}
				if len(gaps) != 1 || gaps[0].Reason != requestkit.GapInputNotDeclaredForTest || gaps[0].Input != input.name {
					t.Fatalf("a carry naming %s has gaps %+v, want its INPUT_NOT_DECLARED gap", input.name, gaps)
				}
				var body map[string]any
				if err := json.Unmarshal((*requestkit.PlannedStepBodyForTest(&steps[0])), &body); err != nil {
					t.Fatal(err)
				}
				want := map[string]any{"check": "k1", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": apitest.CarryReason, input.name: input.value}
				if input.name == "role" {
					delete(want, "role")
				}
				if !reflect.DeepEqual(body, want) {
					t.Fatalf("a carry naming %s planned %v, want %v", input.name, body, want)
				}
			}
			rig.RequireNoCarryWrite(t)
=======
		want := map[string]any{"check": "k1", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": apitest.CarryReason, input.name: input.value}
		if input.name == "role" {
			delete(want, "role")
>>>>>>> refs/x/c2real10
		}
		if !reflect.DeepEqual(body, want) {
			t.Fatalf("a carry naming %s planned %v, want %v", input.name, body, want)
		}
		rig.RequireNoCarryWrite(t)
	}
	for _, refused := range []struct{ action, argument string }{
		{"dispatch_result", "colour"}, {"dispatch_issue_update", "colour"}, {"dispatch_issue_update", "carried_from"},
	} {
		entry, _ := catalogue.Lookup(refused.action)
		reason := core.CheckGoingArgumentsForTest(entry.Request, apitest.GoingArguments(t, map[string]any{"issue": apitest.CarryIssue, refused.argument: apitest.FormerA}))
		if !strings.Contains(reason, "takes no argument "+strconv.Quote(refused.argument)) {
			t.Fatalf("%s naming %s is refused %q, want it named as no argument", refused.action, refused.argument, reason)
		}
	}
}

func TestAGoingCarryPreservesActorAndScreenshots(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCarryRig(t, apitest.TwoChecks)
	rig.CarrySourceResult(t, apitest.FormerA, "pass")
	rig.WriteHead(t, apitest.MarksOwnRepo, 70, apitest.CarryIssue, apitest.PushOf(apitest.FormerA, apitest.FormerB, 10))
	screenshot := "dispatch://" + apitest.CarryIssue + "/artifact/" + apitest.UploadImage(t, rig.Handler, apitest.CarryIssue, "carry.png", "pixels").Artifact.Slug
	routes := api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}}))
<<<<<<< refs/x/p316f
	catalogue, err := going.BuildGoingCatalogueForTest(routes, core.ApiV2ForTest)
	if err != nil {
		t.Fatal(err)
	}
=======
	catalogue := goingCatalogue(t)
>>>>>>> refs/x/c2real10
	entry, _ := catalogue.Lookup("dispatch_result")
	steps, gaps, err := usecases.GoingStepsForTest(routes, entry, apitest.GoingArguments(t, map[string]any{
		"issue": apitest.CarryIssue, "check": "k1", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": apitest.CarryReason,
		"screenshots": []any{screenshot},
	}), "")
	if err != nil || len(steps) != 1 || len(gaps) != 0 {
		t.Fatalf("plan a carry: steps=%v gaps=%v error=%v", steps, gaps, err)
	}
	data, err := usecases.WithStepActorForTest(steps[0], apitest.GoingArguments(t, map[string]any{"kind": "session", "id": apitest.CarrySession}).JSON())
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), requestkit.PlannedStepRouteForTest(&steps[0]).Method, "https://dispatch.invalid"+(*requestkit.PlannedStepPathForTest(&steps[0])), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	rig.Handler.ServeHTTP(response, request)
	testserver.NewTourContract(t).Hold(t, *requestkit.PlannedStepRouteForTest(&steps[0]), response)
	stored := apitest.DecodeBody[issues.CheckResultRecordedForTest](t, response)
	if response.Code != http.StatusCreated || stored.Result.Verdict != "pass" || stored.Result.Session != apitest.CarrySession ||
		!slices.Equal(stored.Result.Screenshots, []string{screenshot}) {
		t.Fatalf("carry with actor and screenshots answered %d %+v, want a pass recorded by %s", response.Code, stored, apitest.CarrySession)
	}
	want := map[string]any{
		"actor": map[string]any{"kind": "session", "id": apitest.CarrySession},
		"check": "k1", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": apitest.CarryReason, "screenshots": []any{screenshot},
	}
	var sent map[string]any
	if err := json.Unmarshal(data, &sent); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sent, want) {
		t.Fatalf("carry sent %v, want %v", sent, want)
	}
}

var goingRoutesRefusingUndeclared = map[string]func(*testing.T){
	"POST /api/v2/issues/{key}/result-carries": TestAGoingCarryRefusesFieldsItsRouteDoesNotTake,
}

func TestEveryV2GoingArgumentReachesAMemberItsRouteDeclares(t *testing.T) {
	t.Parallel()
	served := api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}}))
<<<<<<< refs/x/p316f
	catalogue, err := going.BuildGoingCatalogueForTest(served, core.ApiV2ForTest)
	if err != nil {
		t.Fatal(err)
	}
=======
	catalogue := goingCatalogue(t)
>>>>>>> refs/x/c2real10
	routes := map[string]*core.ApiRouteForTest{}
	for index := range served {
		if route := &served[index]; route.Version == core.ApiV2ForTest {
			routes[route.Method+" "+route.Pattern] = route
		}
	}
	var faults []string
	for _, action := range catalogue.Actions() {
		taken := map[string]bool{}
		for _, row := range action.Routes {
			route := routes[row.Method+" "+row.Pattern]
			arguments := map[string]any{}
			for _, field := range action.Request {
				if !taken[field.Name] && (action.Action != going.GoingCLIOnlyForTest.Action || field.Name != going.GoingCLIOnlyForTest.Argument) {
					arguments[field.Name] = field.Name
				}
			}
			for _, argument := range core.GoingRoutePathForTest(&row) {
				taken[argument] = true
			}
			if set := going.GoingOneOfArgumentsForTest[action.Action]; set != nil {
				for _, argument := range set {
					if !slices.Contains(slices.Collect(maps.Values(core.GoingRoutePathForTest(&row))), argument) {
						delete(arguments, argument)
					}
				}
			}
			if route == nil || !core.ApiRouteDecodedForTest(*route) || route.Body.Kind == core.BodyUploadForTest {
				continue
			}
			encoded := going.GoingRequestBodyForTest(action, row, apitest.GoingArguments(t, arguments)).JSON()
			arm, err := usecases.V2DecoderArmOfForTest(usecases.MustV2DecoderForTest(*route), core.StepPathForTest{}, encoded)
			if err != nil {
				t.Fatalf("%s %s %s: %v", action.Action, row.Method, row.Pattern, err)
			}
			var body map[string]any
			if err := json.Unmarshal(encoded, &body); err != nil {
				t.Fatal(err)
			}
			if goingRoutesRefusingUndeclared[row.Method+" "+row.Pattern] != nil {
				continue
			}
			for _, member := range undeclaredGoingMembers(body, arm, "") {
				faults = append(faults, fmt.Sprintf("%s %s %s sends %s, which %s declares no member for", action.Action, row.Method, row.Pattern, member, arm))
			}
		}
	}
	sort.Strings(faults)
	if len(faults) > 0 {
		t.Errorf("a /api/v2 row of the going catalogue sends an argument its route's body drops:\n\t%s\n"+
			"Map each to the member its route reads (goingtools.Route.Members).", strings.Join(faults, "\n\t"))
	}
}

func undeclaredGoingMembers(body map[string]any, t reflect.Type, prefix string) []string {
	fields := map[string]reflect.Type{}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Struct {
		core.EachDeclaredMember(t, func(name string, field reflect.Type) { fields[name] = field })
	}
	var undeclared []string
	for name, value := range body {
		field, declared := fields[name]
		if !declared {
			undeclared = append(undeclared, prefix+name)
			continue
		}
		if object, nested := value.(map[string]any); nested {
			undeclared = append(undeclared, undeclaredGoingMembers(object, field, prefix+name+".")...)
		}
	}
	return undeclared
}

func TestAnArgumentACallSendsNowhereIsAnInputNoStepReads(t *testing.T) {
	t.Parallel()
	routes := api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}}))
<<<<<<< refs/x/p316f
	catalogue, err := going.BuildGoingCatalogueForTest(routes, core.ApiV2ForTest)
	if err != nil {
		t.Fatal(err)
	}
=======
	catalogue := goingCatalogue(t)
>>>>>>> refs/x/c2real10
	for _, call := range []struct {
		name      string
		action    string
		arguments map[string]any
		sent      map[string]any
		gaps      []string
	}{
		{
			name:      "the issue's project",
			action:    "dispatch_comment",
			arguments: map[string]any{"issue": "DSP-1", "project": "DSP", "body": "A comment on the issue."},
			sent:      map[string]any{"body": "A comment on the issue."},
			gaps:      []string{"project"},
		},
		{
			name:      "a document with no quote",
			action:    "dispatch_comment",
			arguments: map[string]any{"issue": "DSP-1", "body": "A comment on a document.", "artifact": "plan"},
			sent:      map[string]any{"body": "A comment on a document."},
			gaps:      []string{"artifact"},
		},
		{
			name:      "a document with its quote",
			action:    "dispatch_comment",
			arguments: map[string]any{"issue": "DSP-1", "body": "A comment on a quote.", "artifact": "plan", "quote": "A sentence."},
			sent:      map[string]any{"body": "A comment on a quote.", "anchor": map[string]any{"artifact": "plan", "quote": "A sentence."}},
		},
		{
			name:      "a board move between two issues",
			action:    "dispatch_issue_update",
			arguments: map[string]any{"issue": "DSP-1", "before": "DSP-3", "after": "DSP-2"},
			sent:      map[string]any{"rank": map[string]any{"before": "DSP-3", "after": "DSP-2"}},
		},
		{
			name:      "a board move above one issue",
			action:    "dispatch_issue_update",
			arguments: map[string]any{"issue": "DSP-1", "before": "DSP-3"},
			sent:      map[string]any{"rank": map[string]any{"before": "DSP-3"}},
		},
		{
			name:      "an external link's removal, which the command makes itself",
			action:    "dispatch_issue_update",
			arguments: map[string]any{"issue": "DSP-1", "title": "A new title", "remove_external_link": "https://ci.example/run/1"},
			sent:      map[string]any{"title": "A new title"},
			gaps:      []string{"remove_external_link"},
		},
		{
			name:      "a sync of one source",
			action:    "dispatch_architecture_sync",
			arguments: map[string]any{"project": "CORE", "repo": "acme/infra"},
			sent:      map[string]any{"repos": []any{"acme/infra"}},
		},
		{
			name:      "an issue ask's document with no anchor",
			action:    "dispatch_ask",
			arguments: map[string]any{"issue": "DSP-1", "question": "Which way does it go?", "artifact": "plan"},
			sent:      map[string]any{"question": "Which way does it go?"},
			gaps:      []string{"artifact"},
		},
		{
			name:   "an issue ask's document and its anchor",
			action: "dispatch_ask",
			arguments: map[string]any{"issue": "DSP-1", "question": "Does this passage hold?", "artifact": "plan",
				"anchor": map[string]any{"artifact": "spec", "quote": "A sentence."}},
			sent: map[string]any{"question": "Does this passage hold?", "anchor": map[string]any{"artifact": "plan", "quote": "A sentence."}},
		},
		{
			name:   "an issue suggestion's nested quote and replacement",
			action: "dispatch_suggest",
			arguments: map[string]any{"issue": "DSP-1", "artifact": "plan", "quote": "A sentence.",
				"occurrence": 1, "replace_with": "A clearer sentence.", "body": "A rationale."},
			sent: map[string]any{"anchor": map[string]any{"artifact": "plan", "quote": "A sentence.", "occurrence": float64(1)},
				"suggestion": map[string]any{"replace_with": "A clearer sentence."}, "body": "A rationale."},
		},
		{
			name:   "a document suggestion's nested quote and replacement",
			action: "dispatch_suggest",
			arguments: map[string]any{"artifact": "01234567-0000-4000-8000-000000000001", "quote": "A sentence.",
				"replace_with": "A clearer sentence."},
			sent: map[string]any{"anchor": map[string]any{"artifact": "01234567-0000-4000-8000-000000000001", "quote": "A sentence."},
				"suggestion": map[string]any{"replace_with": "A clearer sentence."}},
		},
		{
			name:   "a document edit names its owner only in its path",
			action: "dispatch_doc_edit",
			arguments: map[string]any{"artifact": "01234567-0000-4000-8000-000000000001", "issue": "DSP-1", "project": "DSP",
				"ref": "dispatch://DSP-1/artifact/plan", "ops": []any{map[string]any{"op": "replace", "find": "A sentence.", "with": "A clearer sentence."}}},
			sent: map[string]any{"ops": []any{map[string]any{"op": "replace", "find": "A sentence.", "with": "A clearer sentence."}}},
			gaps: []string{"project", "ref"},
		},
	} {
		t.Run(call.name, func(t *testing.T) {
			entry, held := catalogue.Lookup(call.action)
			if !held {
				t.Fatalf("the /api/v2 catalogue holds no %s", call.action)
			}
			arguments := apitest.GoingArguments(t, call.arguments)
			given := arguments.JSON()
			steps, gaps, err := usecases.GoingStepsForTest(routes, entry, arguments, "")
			if err != nil || len(steps) != 1 {
				t.Fatalf("the check planned %d steps and %v, want one step", len(steps), err)
			}
			var planned map[string]any
			if err := json.Unmarshal(requestkit.PlannedStepBodyOfForTest(testserver.WithKnownIDs(steps[0])), &planned); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(planned, call.sent) {
				t.Errorf("the check planned the body %v, want %v", planned, call.sent)
			}
			var inputs []string
			for _, gap := range gaps {
				if gap.Reason != requestkit.GapInputNotDeclaredForTest {
					t.Errorf("the check answered the gap %+v, want only INPUT_NOT_DECLARED gaps", gap)
				}
				inputs = append(inputs, gap.Input)
			}
			if !slices.Equal(inputs, call.gaps) {
				t.Errorf("the check answered INPUT_NOT_DECLARED for %v, want %v", inputs, call.gaps)
			}
			if after := arguments.JSON(); !bytes.Equal(after, given) {
				t.Errorf("the arguments read %s after the check, want them as given, %s", after, given)
			}
		})
	}
}
