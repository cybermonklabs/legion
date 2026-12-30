//go:build testhooks

package going_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type handlerDoer struct {
	handler http.Handler
	login   string
	sent    []map[string]any
}

func (d *handlerDoer) Do(request *http.Request) (*http.Response, error) {
	data, err := io.ReadAll(request.Body)
	if err != nil {
		return nil, err
	}
	var body map[string]any
	if err := json.Unmarshal(data, &body); err != nil {
		return nil, err
	}
	d.sent = append(d.sent, body)
	request.Body = io.NopCloser(bytes.NewReader(data))
	request.Header.Set("X-Dispatch-User", d.login)
	response := httptest.NewRecorder()
	d.handler.ServeHTTP(response, request)
	answer := response.Result()
	answer.Request = request
	return answer, nil
}

func TestAGoingCarryRefusesFieldsItsRouteDoesNotTake(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCarryRig(t, apitest.TwoChecks)
	routes := api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}}))
	for _, version := range []core.ApiVersionForTest{core.ApiV1ForTest, core.ApiV2ForTest} {
		catalogue, err := api.BuildGoingCatalogueForTest(routes, version)
		if err != nil {
			t.Fatal(err)
		}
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
			doer := &handlerDoer{handler: rig.Handler, login: "alice"}
			caller := core.GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
			response, err := caller.Do(t.Context(), "dispatch_result", arguments)
			if err != nil {
				t.Fatalf("v%d carry naming %s=%v: %v", version, input.name, input.value, err)
			}
			var refusal routing.ErrorBody
			if err := json.NewDecoder(response.Body).Decode(&refusal); err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusBadRequest || refusal.Code != "RESULT_INPUT" ||
				!strings.Contains(refusal.Error, input.name) {
				t.Fatalf("v%d carry naming %s=%v answered %d %+v, want 400 RESULT_INPUT naming the field",
					version, input.name, input.value, response.StatusCode, refusal)
			}
			if len(doer.sent) != 1 || doer.sent[0][input.name] != input.value {
				t.Fatalf("v%d carry naming %s sent %v, want the supplied field refused by its route", version, input.name, doer.sent)
			}
			if version == core.ApiV2ForTest {
				entry, _ := catalogue.Lookup("dispatch_result")
				steps, gaps, err := api.GoingStepsForTest(routes, entry, arguments, "")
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
				want := map[string]any{"check": "k1", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": apitest.CarryReason, input.name: input.value}
				if input.name == "role" {
					delete(want, "role")
				}
				if !reflect.DeepEqual(body, want) {
					t.Fatalf("a carry naming %s planned %v, want %v", input.name, body, want)
				}
			}
			rig.RequireNoCarryWrite(t)
		}
		for _, action := range []string{"dispatch_result", "dispatch_issue_update"} {
			doer := &countingDoer{}
			caller := core.GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
			_, err := caller.Do(t.Context(), action, map[string]any{"issue": apitest.CarryIssue, "carried_from": apitest.FormerA, "colour": "red"})
			var refused core.GoingArgumentError
			if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "colour") || len(doer.requests) != 0 {
				t.Fatalf("v%d %s naming an unknown input answered %v and sent %d requests, want its argument refused and none sent",
					version, action, err, len(doer.requests))
			}
		}
		doer := &countingDoer{}
		caller := core.GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
		_, err = caller.Do(t.Context(), "dispatch_issue_update", map[string]any{"issue": apitest.CarryIssue, "carried_from": apitest.FormerA})
		var refused core.GoingArgumentError
		if !errors.As(err, &refused) || !strings.Contains(refused.Reason, "carried_from") || len(doer.requests) != 0 {
			t.Fatalf("v%d issue update naming a carry source answered %v and sent %d requests, want its argument refused and none sent",
				version, err, len(doer.requests))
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
	catalogue, err := api.BuildGoingCatalogueForTest(routes, core.ApiV2ForTest)
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := catalogue.Lookup("dispatch_result")
	steps, gaps, err := api.GoingStepsForTest(routes, entry, map[string]any{
		"issue": apitest.CarryIssue, "check": "k1", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": apitest.CarryReason,
		"screenshots": []any{screenshot},
	}, "")
	if err != nil || len(steps) != 1 || len(gaps) != 0 {
		t.Fatalf("plan a carry: steps=%v gaps=%v error=%v", steps, gaps, err)
	}
	data, err := api.WithStepActorForTest(steps[0], map[string]any{"kind": "session", "id": apitest.CarrySession})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), api.PlannedStepRouteForTest(&steps[0]).Method, "https://dispatch.invalid"+(*api.PlannedStepPathForTest(&steps[0])), bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer agent-token")
	request.Header.Set("Content-Type", "application/json")
	doer := &handlerDoer{handler: rig.Handler}
	response, err := doer.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	var stored apitest.RecordedResult
	if err := json.NewDecoder(response.Body).Decode(&stored); err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusCreated || stored.Result.Verdict != "pass" || stored.Result.Session != apitest.CarrySession ||
		!slices.Equal(stored.Result.Screenshots, []string{screenshot}) {
		t.Fatalf("carry with actor and screenshots answered %d %+v, want a pass recorded by %s", response.StatusCode, stored, apitest.CarrySession)
	}
	want := map[string]any{
		"actor": map[string]any{"kind": "session", "id": apitest.CarrySession},
		"check": "k1", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": apitest.CarryReason, "screenshots": []any{screenshot},
	}
	if len(doer.sent) != 1 || !reflect.DeepEqual(doer.sent[0], want) {
		t.Fatalf("carry sent %v, want one request with %v", doer.sent, want)
	}
}

var goingRoutesRefusingUndeclared = map[string]func(*testing.T){
	"POST /api/v2/issues/{key}/result-carries": TestAGoingCarryRefusesFieldsItsRouteDoesNotTake,
}

func TestEveryV2GoingArgumentReachesAMemberItsRouteDeclares(t *testing.T) {
	t.Parallel()
	served := api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}}))
	catalogue, err := api.BuildGoingCatalogueForTest(served, core.ApiV2ForTest)
	if err != nil {
		t.Fatal(err)
	}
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
				if !taken[field.Name] && (action.Action != core.GoingCLIOnlyForTest.Action || field.Name != core.GoingCLIOnlyForTest.Argument) {
					arguments[field.Name] = field.Name
				}
			}
			for _, argument := range core.GoingRoutePathForTest(&row) {
				taken[argument] = true
			}
			if set := core.GoingOneOfArgumentsForTest[action.Action]; set != nil {
				for _, argument := range set {
					if !slices.Contains(slices.Collect(maps.Values(core.GoingRoutePathForTest(&row))), argument) {
						delete(arguments, argument)
					}
				}
			}
			if route == nil || !core.ApiRouteDecodedForTest(*route) || route.Body.Kind == routing.BodyUpload {
				continue
			}
			encoded, err := json.Marshal(core.GoingRequestBodyForTest(action, row, arguments, core.ApiV2ForTest))
			if err != nil {
				t.Fatal(err)
			}
			arm, err := api.V2DecoderArmOfForTest(api.MustV2DecoderForTest(*route), core.StepPathForTest{}, encoded)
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
		core.CollectDeclaredMembersForTest(t, func(name string, field reflect.Type) { fields[name] = field })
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
	catalogue, err := api.BuildGoingCatalogueForTest(routes, core.ApiV2ForTest)
	if err != nil {
		t.Fatal(err)
	}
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
			given, err := json.Marshal(call.arguments)
			if err != nil {
				t.Fatal(err)
			}
			doer := &countingDoer{}
			caller := core.GoingCaller{Catalogue: catalogue, BaseURL: "https://dispatch.invalid", Doer: doer}
			if _, err := caller.Do(context.Background(), call.action, call.arguments); err != nil {
				t.Fatalf("perform %s: %v", call.action, err)
			}
			if len(doer.requests) != 1 {
				t.Fatalf("the caller sent %d requests, want one", len(doer.requests))
			}
			var sent map[string]any
			if err := json.NewDecoder(doer.requests[0].Body).Decode(&sent); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(sent, call.sent) {
				t.Errorf("the call sent %v, want %v", sent, call.sent)
			}
			steps, gaps, err := api.GoingStepsForTest(routes, entry, call.arguments, "")
			if err != nil || len(steps) != 1 {
				t.Fatalf("the check planned %d steps and %v, want one step", len(steps), err)
			}
			var planned map[string]any
			if err := json.Unmarshal(api.PlannedStepBodyOfForTest(testserver.WithKnownIDs(steps[0])), &planned); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(planned, sent) {
				t.Errorf("the check planned the body %v, and the call sent %v", planned, sent)
			}
			var inputs []string
			for _, gap := range gaps {
				if gap.Reason != api.GapInputNotDeclaredForTest {
					t.Errorf("the check answered the gap %+v, want only INPUT_NOT_DECLARED gaps", gap)
				}
				inputs = append(inputs, gap.Input)
			}
			if !slices.Equal(inputs, call.gaps) {
				t.Errorf("the check answered INPUT_NOT_DECLARED for %v, want %v", inputs, call.gaps)
			}
			if after, err := json.Marshal(call.arguments); err != nil || !bytes.Equal(after, given) {
				t.Errorf("the arguments read %s after the call and the check (%v), want them as given, %s", after, err, given)
			}
		})
	}
}
