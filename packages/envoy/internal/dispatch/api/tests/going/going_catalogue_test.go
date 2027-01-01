//go:build testhooks

// going_catalogue_test.go holds the catalogue to the tool specs it is built from and to the
// route table it is served beside: every row a tool names is a write of that table.
package going_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

func buildWithToolRows(t *testing.T, tool string, rows ...goingtools.Route) error {
	t.Helper()
	table := maps.Clone(goingtools.WritesV2())
	if _, held := table[tool]; held {
		t.Fatalf("%q already names rows; name a tool the catalogue does not hold", tool)
	}
	table[tool] = rows
	_, err := going.BuildGoingCatalogueWithForTest(api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})), table)
	return err
}

func TestTheCatalogueIsTheDispatchToolsThatWrite(t *testing.T) {
	t.Parallel()
	t.Run("a tool naming a read row fails the build", func(t *testing.T) {
		err := buildWithToolRows(t, "dispatch_whoami", goingtools.Route{Method: http.MethodGet, Pattern: "/api/v2/projects", Path: map[string]string{}})
		if err == nil || !strings.Contains(err.Error(), "dispatch_whoami: GET /api/v2/projects is no write of the route table") {
			t.Fatalf("the build answered %v, want the row named as no write", err)
		}
	})

	t.Run("rows named for a tool that does not exist fail the build", func(t *testing.T) {
		err := buildWithToolRows(t, "dispatch_paint_widget", goingtools.Route{Method: http.MethodPost, Pattern: "/api/v2/projects", Path: map[string]string{}})
		if err == nil || !strings.Contains(err.Error(), "dispatch_paint_widget: no dispatch tool of that name") {
			t.Fatalf("the build answered %v, want the tool name refused", err)
		}
	})

	t.Run("a placeholder no argument of the tool fills fails the build", func(t *testing.T) {
		err := buildWithToolRows(t, "dispatch_whoami", goingtools.Route{
			Method: http.MethodPut, Pattern: "/api/v2/issues/{key}/claim", Path: map[string]string{"key": "issue"},
		})
		if err == nil || !strings.Contains(err.Error(), `dispatch_whoami: {key} is bound to "issue", which is no argument of the tool`) {
			t.Fatalf("the build answered %v, want the binding refused", err)
		}
	})
}

// TestEveryGoingActionAcceptsItsExampleAndRefusesAMissingArgument: each entry's schema accepts
// the call the tool spec carries, and refuses that call with any one required argument left out.
func TestEveryGoingActionAcceptsItsExampleAndRefusesAMissingArgument(t *testing.T) {
	t.Parallel()
	for _, action := range goingCatalogueAt(t).Actions() {
		t.Run(action.Action, func(t *testing.T) {
			example, err := goingtools.DecodeArguments(action.Example)
			if err != nil {
				t.Fatalf("decode the example call: %v", err)
			}
			if refusal := core.CheckGoingArgumentsForTest(action.Request, example); refusal != "" {
				t.Fatalf("the schema refused its own example %s: %s", action.Example, refusal)
			}
			for _, field := range action.Request {
				if !field.Required {
					continue
				}
				short := maps.Clone(example)
				delete(short, field.Name)
				refusal := core.CheckGoingArgumentsForTest(action.Request, short)
				if !strings.Contains(refusal, `argument "`+field.Name+`" is required`) {
					t.Errorf("a call without %q was refused %q, want it named as required", field.Name, refusal)
				}
			}
		})
	}
}

func goingCatalogueAt(t *testing.T) core.GoingCatalogue {
	t.Helper()
	catalogue, err := api.BuildGoingCatalogueForTest(api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})))
	if err != nil {
		t.Fatalf("build the catalogue: %v", err)
	}
	return catalogue
}

func TestAGoingCallTakesTheRowItsArgumentsFill(t *testing.T) {
	t.Parallel()
	catalogue := goingCatalogueAt(t)
	const ask, comment, session = "01234567-0000-4000-8000-000000000001", "01234567-0000-4000-8000-000000000002", "sess-7"
	for _, call := range []struct {
		name, action string
		arguments    map[string]any
		method, path string
		body         map[string]any
	}{
		{"an issue create", "dispatch_issue", map[string]any{"project": "INFRA", "title": "A new issue"},
			http.MethodPost, "/api/v2/issues", map[string]any{"project": "INFRA", "title": "A new issue"}},
		{"a claim", "dispatch_claim", map[string]any{"issue": "INFRA-1042"}, http.MethodPut, "/api/v2/issues/INFRA-1042/claim", map[string]any{}},
		{"a release", "dispatch_claim", map[string]any{"issue": "INFRA-1042", "release": true},
			http.MethodDelete, "/api/v2/issues/INFRA-1042/claim", map[string]any{}},
		{"a status change with include_children", "dispatch_issue_update",
			map[string]any{"issue": "INFRA-1042", "status": "in_progress", core.OptionIncludeChildrenForTest: true},
			http.MethodPatch, "/api/v2/issues/INFRA-1042", map[string]any{"status": "in_progress", core.OptionIncludeChildrenForTest: true}},
		{"a status change with unlink_children", "dispatch_issue_update",
			map[string]any{"issue": "INFRA-1042", "status": "in_progress", core.OptionUnlinkChildrenForTest: true},
			http.MethodPatch, "/api/v2/issues/INFRA-1042", map[string]any{"status": "in_progress", core.OptionUnlinkChildrenForTest: true}},
		{"a status change with no option", "dispatch_issue_update", map[string]any{"issue": "INFRA-1042", "status": "in_progress"},
			http.MethodPatch, "/api/v2/issues/INFRA-1042", map[string]any{"status": "in_progress"}},
		{"a board move", "dispatch_issue_update", map[string]any{"issue": "INFRA-1042", "before": "INFRA-7", "after": "INFRA-3"},
			http.MethodPatch, "/api/v2/issues/INFRA-1042", map[string]any{"rank": map[string]any{"before": "INFRA-7", "after": "INFRA-3"}}},
		{"a follow of an ask", "dispatch_follow", map[string]any{"ask": ask}, http.MethodPut, "/api/v2/asks/" + ask + "/followers/" + session, map[string]any{}},
		{"an unfollow of an ask", "dispatch_unfollow", map[string]any{"ask": ask}, http.MethodDelete, "/api/v2/asks/" + ask + "/followers/" + session, map[string]any{}},
		{"a follow of a comment", "dispatch_follow", map[string]any{"comment": comment}, http.MethodPut, "/api/v2/comments/" + comment + "/followers/" + session, map[string]any{}},
		{"an unfollow of a comment", "dispatch_unfollow", map[string]any{"comment": comment}, http.MethodDelete, "/api/v2/comments/" + comment + "/followers/" + session, map[string]any{}},
	} {
		t.Run(call.name, func(t *testing.T) {
			sent, err := testserver.GoingCallOf(catalogue, call.action, call.arguments, session)
			if err != nil {
				t.Fatal(err)
			}
			if sent.Route.Method != call.method || sent.Path != call.path {
				t.Fatalf("the call is %s %s, want %s %s", sent.Route.Method, sent.Path, call.method, call.path)
			}
			if !reflect.DeepEqual(sent.Body, call.body) {
				t.Fatalf("the call sends %v, want %v", sent.Body, call.body)
			}
		})
	}
	for _, refused := range []struct {
		name, action string
		arguments    map[string]any
		session      string
		reason       string
	}{
		{"a follow by no session", "dispatch_follow", map[string]any{"ask": ask}, "", "the calling session"},
		{"a follow of a comment by no session", "dispatch_follow", map[string]any{"comment": comment}, "",
			"PUT /api/v2/comments/{id}/followers/{session_id} needs comment, the calling session"},
		{"a follow of an ask and a comment", "dispatch_follow", map[string]any{"ask": ask, "comment": comment}, session, "exactly one of ask and comment"},
		{"a follow of neither", "dispatch_follow", map[string]any{}, session, "exactly one of ask and comment"},
		{"an unfollow of an ask and a comment", "dispatch_unfollow", map[string]any{"ask": ask, "comment": comment}, session, "exactly one of ask and comment"},
		{"an unfollow of neither", "dispatch_unfollow", map[string]any{}, session, "exactly one of ask and comment"},
	} {
		t.Run(refused.name, func(t *testing.T) {
			sent, err := testserver.GoingCallOf(catalogue, refused.action, refused.arguments, refused.session)
			if err == nil || !strings.Contains(err.Error(), refused.reason) {
				t.Fatalf("the call is %+v with the refusal %v, want a refusal that names %q", sent, err, refused.reason)
			}
		})
	}
	for action, wanted := range map[string]string{
		"dispatch_claim":       "DELETE /api/v2/issues/{key}/claim needs issue with release true",
		"dispatch_resolve_ask": "PUT /api/v2/asks/{id}/state needs ask with kind resolved; PUT /api/v2/asks/{id}/state needs ask with kind retracted",
	} {
		entry, _ := catalogue.Lookup(action)
		if reason := core.GoingNoRouteReason(entry); !strings.Contains(reason, wanted) {
			t.Errorf("the reason of %s is %q, want it to name the value that picks each row, %q", action, reason, wanted)
		}
	}
}

// TestAGoingResultCallNamingAProjectFillsNoRoute: dispatch_result's project form is a CI job's
// write with its own results token, which no session holds, so the catalogue gives it no row: a
// call that names project and no issue fills no row of dispatch_result, and the reason names what
// the issue row needs.
func TestAGoingResultCallNamingAProjectFillsNoRoute(t *testing.T) {
	t.Parallel()
	entry, held := goingCatalogueAt(t).Lookup("dispatch_result")
	if !held {
		t.Fatal("the catalogue holds no dispatch_result")
	}
	if route, _, chosen := core.ChooseGoingRouteForTest(entry, apitest.GoingArguments(t, map[string]any{
		"project": "ACME", "check": "p-1", "verdict": "pass",
		"commit": "1111111111111111111111111111111111111111",
	}), ""); chosen {
		t.Fatalf("the project form takes %s %s, want no row", route.Method, route.Pattern)
	}
	reason := core.GoingNoRouteReason(entry)
	if !strings.Contains(reason, "POST /api/v2/issues/{key}/results needs issue") {
		t.Fatalf("the reason is %q, want what the issue row needs named", reason)
	}
	if strings.Contains(reason, "<nil>") || !strings.Contains(reason, "POST /api/v2/issues/{key}/result-carries needs issue with carried_from") {
		t.Errorf("the reason is %q, want the carry row named as needing issue with carried_from", reason)
	}
}

func TestAGoingCarryUsesOnlyTheDedicatedRoute(t *testing.T) {
	t.Parallel()
	catalogue := goingCatalogueAt(t)
	for _, screenshots := range []bool{false, true} {
		arguments := map[string]any{
			"issue": "ACME-1", "check": "k1", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": "the tests still pass",
		}
		wantBody := map[string]any{
			"check": "k1", "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": "the tests still pass",
		}
		if screenshots {
			arguments["screenshots"] = []any{"dispatch://ACME-1/artifact/carry-png"}
			wantBody["screenshots"] = []any{"dispatch://ACME-1/artifact/carry-png"}
		}
		sent, err := testserver.GoingCallOf(catalogue, "dispatch_result", arguments, "")
		if err != nil {
			t.Fatalf("carry with screenshots=%v: %v", screenshots, err)
		}
		want := "/api/v2/issues/ACME-1/result-carries"
		if sent.Route.Method != http.MethodPost || sent.Path != want {
			t.Fatalf("carry is %s %s, want POST %s", sent.Route.Method, sent.Path, want)
		}
		if !reflect.DeepEqual(sent.Body, wantBody) {
			t.Fatalf("carry sends %v, want %v", sent.Body, wantBody)
		}
	}
	sent, err := testserver.GoingCallOf(catalogue, "dispatch_result", map[string]any{
		"retract": "01234567-0000-4000-8000-000000000001", "issue": "ACME-1", "carried_from": apitest.FormerA, "reason": "the result was wrong",
	}, "")
	if err != nil {
		t.Fatalf("retract naming a carry source: %v", err)
	}
	want := "/api/v2/results/01234567-0000-4000-8000-000000000001/state"
	if sent.Route.Method != http.MethodPut || sent.Path != want {
		t.Fatalf("retract is %s %s, want PUT %s", sent.Route.Method, sent.Path, want)
	}
	if !reflect.DeepEqual(sent.Body, map[string]any{"state": "retracted", "reason": "the result was wrong"}) {
		t.Fatalf("retract sends %v, want only its state and reason", sent.Body)
	}
}

func TestAGoingCallSendsTheDeleteCountOnlyAsTheWritesOwn(t *testing.T) {
	t.Parallel()
	catalogue := goingCatalogueAt(t)
	edit := func(precondition map[string]any, count any) map[string]any {
		arguments := map[string]any{"issue": "DSP-1", "artifact": "spec",
			"ops": []any{map[string]any{"op": "delete_column", "block": "table-123", "index": 1}}, "precondition": precondition}
		if count != nil {
			arguments["delete_count"] = count
		}
		return arguments
	}
	guard := func() map[string]any {
		return map[string]any{"blocks": []any{map[string]any{"id": "table-123", "token": "sha256:current-table-token"}}}
	}
	sent, err := testserver.GoingCallOf(catalogue, "dispatch_doc_edit", edit(guard(), 2), "")
	if err != nil {
		t.Fatalf("a call naming the count in the body: %v", err)
	}
	if count := sent.Body["delete_count"]; count != float64(2) {
		t.Errorf("the write's delete_count is %v, want 2", count)
	}
	for _, args := range []map[string]any{
		edit(func() map[string]any { g := guard(); g["delete_count"] = 2; return g }(), nil),
		edit(func() map[string]any { g := guard(); g["delete_count"] = 2; return g }(), 2),
	} {
		if _, err := testserver.GoingCallOf(catalogue, "dispatch_doc_edit", args, ""); err == nil || !strings.Contains(err.Error(), `takes no argument "delete_count"`) {
			t.Fatalf("a call naming a count inside its precondition is refused %v, want its delete_count named as no argument", err)
		}
	}
}

func TestAGoingRelationOutsideBothEdgeFamiliesFails(t *testing.T) {
	t.Parallel()
	families := going.EdgeFamiliesForTest()
	if slices.Contains(families, "reminds_of") {
		t.Fatal("reminds_of is a relation one of the edge families declares; pick a name neither has")
	}

	err := buildWithToolRows(t, "dispatch_whoami", goingtools.Route{
		Method: http.MethodPost, Pattern: "/api/v2/projects", Path: map[string]string{},
		Relations: []string{"mentions", "reminds_of"},
	})
	if err == nil || !strings.Contains(err.Error(), `relation "reminds_of" is neither a structural edge kind`) {
		t.Fatalf("the build answered %v, want the relation in neither family named", err)
	}
	if strings.Contains(err.Error(), `relation "mentions"`) {
		t.Fatalf("the build refused a relation one family declares: %v", err)
	}
}

// TestGoingIssueUpdateKeepsTheCloseRefusal: a going close of an issue is one PATCH of its status
// to done at its route, and the write a command run makes of that call
// (ServeGoingWrite) answers each close refusal with the route's own status, code and words, and
// returns that code, which the command run decides by.
func TestGoingIssueUpdateKeepsTheCloseRefusal(t *testing.T) {
	t.Parallel()
	sent, err := testserver.GoingCallOf(goingCatalogueAt(t), "dispatch_issue_update", map[string]any{"issue": "TEST-1", "status": "done"}, "")
	if err != nil {
		t.Fatal(err)
	}
	want := "/api/v2/issues/TEST-1"
	if sent.Route.Method != http.MethodPatch || sent.Path != want || !reflect.DeepEqual(sent.Body, map[string]any{"status": "done"}) {
		t.Fatalf("the close is %s %s %v, want PATCH %s with only status done", sent.Route.Method, sent.Path, sent.Body, want)
	}
	body, err := json.Marshal(sent.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, refusal := range []struct {
		code apicode.Code
		text string
	}{
		{apicode.IssueChecksNotPassing, "The release check failed."},
		{apicode.IssueCloseBasisChanged, "Save the links first."},
		{apicode.IssueChecksUnreadable, "Dispatch could not read the release check."},
		{apicode.IssueChecksChanged, "The release check changed; retry the close."},
	} {
		t.Run(refusal.code.Name(), func(t *testing.T) {
			refused := core.ErrorBodyForTest{Code: refusal.code.Name(), Error: refusal.text}
			var writes []map[string]any
			refusing := http.NewServeMux()
			refusing.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				written := map[string]any{}
				if err := json.NewDecoder(r.Body).Decode(&written); err != nil {
					t.Errorf("read the close's body: %v", err)
				}
				if r.Method != http.MethodPatch || r.URL.Path != want {
					t.Errorf("the close sent %s %s, want PATCH %s", r.Method, r.URL.Path, want)
				}
				writes = append(writes, written)
				core.WriteErrorForTest(w, r, refusal.code, refusal.text)
			})
			server := &core.Server{}
			server.GoingWrites = refusing
			answer, code, busy := server.ServeGoingWrite(t.Context(), core.ResolvedCaller{}, goingplan.Call{Method: sent.Route.Method, Path: sent.Path, Body: body}, nil)
			if len(writes) != 1 || !reflect.DeepEqual(writes[0], map[string]any{"status": "done"}) {
				t.Fatalf("the close wrote %v, want one write of only status done", writes)
			}
			var got core.ErrorBodyForTest
			if err := json.Unmarshal(answer.Body, &got); err != nil {
				t.Fatalf("the answer %d %s: %v", answer.Status, answer.Body, err)
			}
			if busy != 0 || answer.Cut || answer.Status != refusal.code.Status() || got != refused || code != refusal.code {
				t.Fatalf("the answer is %d %+v with code %s (cut %v, wait %v), want %d %+v with code %s, whole with no wait",
					answer.Status, got, code.Name(), answer.Cut, busy, refusal.code.Status(), refused, refusal.code.Name())
			}
		})
	}
}
