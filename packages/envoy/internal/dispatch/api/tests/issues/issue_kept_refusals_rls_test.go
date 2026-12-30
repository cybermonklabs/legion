//go:build testhooks

package issues_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type keptIssueRefusal struct {
	name, method, path string
	body               map[string]any
	status             int
	code, text         string
	token              bool
}

func readKeptRefusalState(t *testing.T, database *store.Store) (issues string, events int64) {
	t.Helper()
	if err := database.Pool.QueryRow(t.Context(), `select md5(string_agg(to_jsonb(i)::text, '' order by i.key)),
		(select count(*) from events where issue_key is not null) from issues i`).Scan(&issues, &events); err != nil {
		t.Fatal(err)
	}
	return issues, events
}

func TestKeptIssueRefusalsHideTheNamesOfIssuesMadePrivate(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			database := storetest.Open(t)
			apitest.SeedIssueWriteProjects(t, database)
			for index, row := range []struct {
				key, parent string
				priority    *int
			}{
				{"PRIV-1", "", new(0)},
				{"PUB-1", "", nil},
				{"PUB-2", "", nil},
				{"PUB-3", "", nil},
				{"PRIV-3", "PUB-3", nil},
				{"PUB-4", "PRIV-3", nil},
				{"PUB-5", "PRIV-1", new(1)},
				{"PUB-6", "PUB-2", nil},
			} {
				apitest.SeedIssueWriteRow(t, database, row.key, row.parent, "triage", string(rune('A'+index)), row.priority)
			}
			apitest.SeedExec(t, database, "link the external references", `insert into issue_external_links(issue_key, url, kind) values
				('PRIV-1', 'https://github.com/example/held/issues/1', 'github_issue'),
				('PRIV-1', 'https://github.com/example/held/issues/2', 'github_issue'),
				('PUB-2', 'https://github.com/example/held/pull/2', 'url'),
				('PUB-2', 'https://tracker.example/browse/PRIV-999', 'url'),
				('PUB-2', 'https://tracker.example/ferry', 'url')`)
			mounted := testserver.NewRLSServer(t, database, true, testserver.TestServerOptions{})
			token := "Bearer " + testserver.PersonalTokenOwnedBy(t, database, "bob", model.ScopePerson)
			send := func(person string, refused keptIssueRefusal) *httptest.ResponseRecorder {
				body := maps.Clone(refused.body)
				path := "/api/" + version + "/issues" + refused.path
				request := apitest.WithPerson(apitest.BrokerRequest(t, refused.method, path, body, "", ""), person)
				if refused.token {
					body["actor"] = apitest.SessionActor()
					request = apitest.BrokerRequest(t, refused.method, path, body, token, "")
				}
				request.Header.Set(contracts.IdempotencyKeyHeader, person+"-"+strings.ReplaceAll(refused.name, " ", "-"))
				return mounted.Serve(t, request)
			}
			cycle := "ISSUE_CYCLE"
			if version == "v1" {
				cycle = "PARENT_INPUT"
			}
			withheld := []keptIssueRefusal{
				{name: "import held elsewhere", method: http.MethodPost, body: map[string]any{"project": "PUB", "external": "example/held#1"},
					status: http.StatusBadRequest, code: "EXTERNAL_PROJECT_MISMATCH",
					text: "example/held#1 is already linked to PRIV-1 of project PRIV, so it cannot be imported into project PUB"},
				{name: "import into no project", method: http.MethodPost, body: map[string]any{"project": "bad", "external": "example/held#1"},
					status: http.StatusBadRequest, code: "EXTERNAL_PROJECT_MISMATCH",
					text: "example/held#1 is already linked to PRIV-1 of project PRIV, so it cannot be imported into project bad"},
				{name: "import into a lowercase project", method: http.MethodPost, body: map[string]any{"project": "pub", "external": "example/held#1"},
					status: http.StatusBadRequest, code: "EXTERNAL_PROJECT_MISMATCH",
					text: "example/held#1 is already linked to PRIV-1 of project PRIV, so it cannot be imported into project pub"},
				{name: "import into two lines", method: http.MethodPost, body: map[string]any{"project": "PUB\nPUB", "external": "example/held#1"},
					status: http.StatusBadRequest, code: "EXTERNAL_PROJECT_MISMATCH",
					text: "example/held#1 is already linked to PRIV-1 of project PRIV, so it cannot be imported into project PUB\nPUB"},
				{name: "import into a copied ending", method: http.MethodPost, body: map[string]any{
					"project": "x is already linked to PUB-1 of project PUB, so it cannot be imported into project PUB", "external": "example/held#1"},
					status: http.StatusBadRequest, code: "EXTERNAL_PROJECT_MISMATCH",
					text: "example/held#1 is already linked to PRIV-1 of project PRIV, so it cannot be imported into project " +
						"x is already linked to PUB-1 of project PUB, so it cannot be imported into project PUB"},
				{name: "ambiguous reference", method: http.MethodPost, body: map[string]any{"project": "PUB", "external": "example/held#2"},
					status: http.StatusBadRequest, code: "AMBIGUOUS_ISSUE_REF",
					text: `external issue reference "example/held#2" is linked to multiple Dispatch issues: PRIV-1, PUB-2`},
				{name: "link taken", method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"external_links": []map[string]string{{"url": "https://github.com/example/held/issues/1"}}},
					status: http.StatusConflict, code: "EXTERNAL_LINK_TAKEN",
					text: "https://github.com/example/held/issues/1 is already linked from PRIV-1"},
				{name: "parent cycle", method: http.MethodPatch, path: "/PUB-3", body: map[string]any{"parent": "PUB-4"},
					status: http.StatusConflict, code: cycle,
					text: "would create a cycle: PUB-3 → PUB-4 → PRIV-3 → PUB-3"},
				{name: "cleared priority", method: http.MethodPatch, path: "/PUB-5", body: map[string]any{"priority": nil}, token: true,
					status: http.StatusForbidden, code: "OAUTH_SCOPE_REQUIRED",
					text: core.P0ClearRefusalForTest("PUB-5", "PRIV-1")},
			}
			missing := []keptIssueRefusal{
				{name: "missing parent", method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"parent": "PUB-999"},
					status: http.StatusBadRequest, code: "PARENT_INPUT", text: "parent issue PUB-999 not found"},
				{name: "missing blocker", method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"blocked_by": []string{"PUB-999"}},
					status: http.StatusBadRequest, code: "BLOCKED_BY_INPUT", text: "blocked_by issue PUB-999 not found"},
				{name: "link that itself reads as a key", method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"external_links": []map[string]string{{"url": "https://tracker.example/browse/PRIV-999"}}},
					status: http.StatusConflict, code: "EXTERNAL_LINK_TAKEN", text: "https://tracker.example/browse/PRIV-999 is already linked from PUB-2"},
			}
			unchanged := []keptIssueRefusal{
				{name: "readable cycle", method: http.MethodPatch, path: "/PUB-2", body: map[string]any{"parent": "PUB-6"},
					status: http.StatusConflict, code: cycle, text: "would create a cycle: PUB-2 → PUB-6 → PUB-2"},
				{name: "readable link holder", method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"external_links": []map[string]string{{"url": "https://tracker.example/ferry"}}},
					status: http.StatusConflict, code: "EXTERNAL_LINK_TAKEN", text: "https://tracker.example/ferry is already linked from PUB-2"},
			}
			first := map[string]string{}
			for _, refused := range slices.Concat(withheld, missing, unchanged) {
				for _, person := range []string{"alice", "bob"} {
					if refused.token && person == "alice" {
						continue
					}
					response := send(person, refused)
					if code, text := testserver.RefusalOf(t, response); response.Code != refused.status || code != refused.code || text != refused.text || apitest.Replayed(response) {
						t.Fatalf("%s: %s first answers %d %s; want %d %s %q", person, refused.name, response.Code, response.Body, refused.status, refused.code, refused.text)
					}
					first[person+refused.name] = response.Body.String()
				}
			}
			issues, events := readKeptRefusalState(t, database)
			apitest.TakeProjectFromTheReader(t, database, api.ServerDepsForTest(mounted.Served).Events, "PRIV")
			mounted.AwaitWork(t)
			for _, refused := range slices.Concat(withheld, unchanged) {
				if !refused.token {
					if full := send("alice", refused); full.Code != refused.status || !apitest.Replayed(full) || full.Body.String() != first["alice"+refused.name] {
						t.Errorf("%s changed for a caller who still reads every issue: %d %s", refused.name, full.Code, full.Body)
					}
				}
			}
			for _, refused := range withheld {
				testserver.RequireWithheldRefusal(t, refused.name, send("bob", refused), refused.status, refused.code, "")
			}
			for _, refused := range missing {
				for _, person := range []string{"alice", "bob"} {
					testserver.RequireWithheldRefusal(t, person+": "+refused.name, send(person, refused), refused.status, refused.code, "")
				}
			}
			for _, refused := range unchanged {
				if limited := send("bob", refused); limited.Code != refused.status || !apitest.Replayed(limited) || limited.Body.String() != first["bob"+refused.name] {
					t.Errorf("%s changed on replay: %d %s; first %s", refused.name, limited.Code, limited.Body, first["bob"+refused.name])
				}
			}
			apitest.SeedExec(t, database, "free the external reference the first create named", `delete from issue_external_links where issue_key = 'PRIV-1'`)
			if again := send("bob", withheld[0]); again.Code != http.StatusBadRequest || !apitest.Replayed(again) {
				t.Errorf("a saved refusal ran again once its reference was free: %d %s", again.Code, again.Body)
			}
			var targets [2]string
			for index, target := range []string{"PRIV-1", "PRIV-999"} {
				refused := keptIssueRefusal{name: "named " + target, method: http.MethodPatch, path: "/PUB-1", body: map[string]any{"parent": target}}
				fresh, again := send("bob", refused), send("bob", refused)
				if fresh.Code != http.StatusBadRequest || apitest.Replayed(fresh) {
					t.Errorf("a parent of %s answers %d %s; want a fresh 400", target, fresh.Code, fresh.Body)
				}
				testserver.RequireWithheldRefusal(t, "a parent of "+target, again, http.StatusBadRequest, "PARENT_INPUT", "")
				targets[index] = again.Body.String()
			}
			if targets[0] != targets[1] {
				t.Errorf("replays tell a hidden target %s from a missing one %s", targets[0], targets[1])
			}
			if issuesNow, eventsNow := readKeptRefusalState(t, database); issuesNow != issues || eventsNow != events {
				t.Error("a refusal or its replay changed an issue or appended an issue event")
			}
		})
	}
}

func TestKeptChildStatusRefusalsHideIssuesMadePrivate(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible parent", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Child that Legion runs", map[string]any{"parent": parent, "labels": []string{"legion"}})
	send := func() *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+parent+"/status-change", apitest.ScopedToken,
			map[string]any{"status": "in_progress", "include_children": true})
		request.Header.Set(contracts.IdempotencyKeyHeader, "cascade-before-the-child-is-hidden")
		return rig.Serve(request)
	}
	requireChildStatusRefusal(t, send(), "STATUS_WRITE_NOT_PERMITTED", strings.ToLower(child)+" stays triage: only a person")
	rig.MakePrivate(t)
	testserver.RequireWithheldRefusal(t, "a cascade the hidden child refused", send(), http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED", "[]")
}

func TestKeptPartlyAppliedCascadeStillListsTheIssuesItsCallerReads(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Visible parent", nil)
	sibling := rig.Issue(t, apitest.BrokerTestProject, "Visible child", map[string]any{"parent": parent})
	moved := rig.Issue(t, apitest.PrivateTestProject, "Child that moves", map[string]any{"parent": parent})
	refused := rig.Issue(t, apitest.PrivateTestProject, "Child that is refused", map[string]any{"parent": parent})
	(*api.ServerStatusChangeAfterStepForTest(rig.Served)) = func(_ context.Context, step int) {
		if step == 0 {
			apitest.SeedExec(t, rig.Database, "make the last child Legion's between two steps", `update issues set labels = '{legion}' where key = $1`, refused)
		}
	}
	send := func() *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+parent+"/status-change", apitest.ScopedToken,
			map[string]any{"status": "in_progress", "include_children": true})
		request.Header.Set(contracts.IdempotencyKeyHeader, "cascade-that-stops-partway")
		return rig.Serve(request)
	}
	visible := []string{parent + " in_progress under ", sibling + " in_progress under " + parent}
	first := send()
	requireChildStatusRefusal(t, first, "STATUS_WRITE_NOT_PERMITTED", strings.ToLower(refused)+" stays triage: only a person")
	if got, want := testserver.ChangedOf(t, first), append(slices.Clone(visible), moved+" in_progress under "+parent); !slices.Equal(got, want) {
		t.Fatalf("the refused cascade changed %v; want %v", got, want)
	}
	(*api.ServerStatusChangeAfterStepForTest(rig.Served)) = nil
	rig.MakePrivate(t)
	again := send()
	code, text := testserver.RefusalOf(t, again)
	if again.Code != http.StatusForbidden || code != "STATUS_WRITE_NOT_PERMITTED" || text != core.KeptRefusalWithheldForTest || !apitest.Replayed(again) ||
		strings.Contains(again.Body.String(), apitest.PrivateTestProject+"-") {
		t.Errorf("the replayed refusal: %d %s", again.Code, again.Body)
	}
	if got := testserver.ChangedOf(t, again); !slices.Equal(got, visible) {
		t.Errorf("the replay lists the changes %v; want %v", got, visible)
	}
}

func TestAKeptRefusalIsReplayedOnlyWhereEachIssueInItIsReadable(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible issue", nil)
	private := rig.Issue(t, apitest.PrivateTestProject, "Private issue", nil)
	viewer := model.Viewer{Sees: []string{apitest.BrokerTestProject}, Open: true, AnyPrivate: true}
	mounted := core.WithHeldViewerForTest(context.WithValue(t.Context(), core.MountKeyForTest{}, core.NewMountForTest(core.MountFieldsForTest{Route: &core.ApiRouteForTest{}})), viewer)
	statusRoute := core.WithHeldViewerForTest(context.WithValue(t.Context(), core.MountKeyForTest{}, core.NewMountForTest(core.MountFieldsForTest{Route: core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Shape: core.RouteShapeForTest{
		Refusals: []core.RouteAnswerForTest{{Status: http.StatusConflict, Body: core.StatusChangeRefusalForTest{}}},
	}}})})), viewer)
	stopped := func(ctx context.Context) context.Context {
		ctx, stop := context.WithCancel(ctx)
		stop()
		return ctx
	}
	contended := func(key string) string {
		return `{"code":"PARENT_CONTENDED","error":"` + key + ` was changed at the same time"}`
	}
	applied := func(reason string, keys ...string) string {
		entries := make([]string, len(keys))
		for index, key := range keys {
			entries[index] = `{"key":"` + key + `","status":"done","parent":null}`
		}
		return `{"code":"PARENT_CONTENDED","error":"` + reason + `","changed":[` + strings.Join(entries, ",") + `]}`
	}
	withheld := func(code string) string {
		return `{"code":"` + code + `","error":"` + core.KeptRefusalWithheldForTest + `"}`
	}
	for _, test := range []struct {
		name       string
		ctx        context.Context
		body, want string
	}{
		{"a readable issue", mounted, contended(visible), contended(visible)},
		{"no issue", mounted, `{"code":"INVALID_ISSUE","error":"title is required"}`, `{"code":"INVALID_ISSUE","error":"title is required"}`},
		{"a hidden issue", mounted, contended(private), withheld("PARENT_CONTENDED")},
		{"a missing issue", mounted, contended(apitest.BrokerTestProject + "-9999"), withheld("PARENT_CONTENDED")},
		{"a hidden issue in another member", mounted, `{"code":"SPEC_FORM","error":"1 finding","findings":[{"issue":"` + private + `"}]}`, withheld("SPEC_FORM")},
		{"a hidden issue in no JSON", mounted, private + " was refused", withheld("")},
		{"a status change that applied steps before a hidden issue refused it", statusRoute,
			applied(private+" was changed at the same time", visible, private), applied(core.KeptRefusalWithheldForTest, visible)},
		{"a status change that applied a step to a hidden issue", statusRoute,
			applied(visible+" was changed at the same time", visible, private), applied(visible+" was changed at the same time", visible)},
		{"applied steps that cannot be checked", stopped(statusRoute),
			applied(visible+" was changed at the same time", visible), applied(core.KeptRefusalWithheldForTest)},
		{"an issue that cannot be checked", stopped(mounted), contended(visible), withheld("PARENT_CONTENDED")},
	} {
		for _, status := range []int{http.StatusConflict, http.StatusNotFound} {
			got, changed, err := core.ProjectKeptIssueKeysForTest(test.ctx, rig.Database.Pool, status, []byte(test.body))
			if err != nil || string(got) != test.want || changed != (test.want != test.body) {
				t.Errorf("%s, %d: replays %s (changed %t, error %v); want %s", test.name, status, got, changed, err, test.want)
			}
		}
	}
}

func TestAStatusConflictNamesNoIssueItsReaderMayNotSee(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible issue", nil)
	private := rig.Issue(t, apitest.PrivateTestProject, "Private issue", nil)
	mounted := context.WithValue(t.Context(), core.MountKeyForTest{}, core.NewMountForTest(core.MountFieldsForTest{Route: core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Shape: core.RouteShapeForTest{
		Refusals: []core.RouteAnswerForTest{{Status: http.StatusConflict, Body: core.StatusChangeConflictForTest{}}},
	}}})}))
	refuse := func(viewer model.Viewer, unlisted string) string {
		t.Helper()
		conflict := core.NewParentStatusConflictForTest(core.ParentStatusConflictFieldsForTest{Issues: []core.ParentStatusConflictIssueForTest{
			*core.NewParentStatusConflictIssueForTest(core.ParentStatusConflictIssueFieldsForTest{Key: visible, Title: "Visible issue", Status: "todo", Relation: "child", Of: visible, Reason: "is open"}),
			*core.NewParentStatusConflictIssueForTest(core.ParentStatusConflictIssueFieldsForTest{Key: unlisted, Title: "Title of " + unlisted, Status: "todo", Relation: "child", Of: visible, Reason: "is open"}),
		}})
		request := httptest.NewRequest(http.MethodPost, "/api/v1/issues/"+visible+"/status-change", nil)
		response := httptest.NewRecorder()
		api.ServerWriteStatusChangeRefusalForTest(rig.Served, response, request.WithContext(core.WithHeldViewerForTest(rig.Served.RequestContext(mounted), viewer)), conflict, nil)
		apitest.RequireTaken(t, "a conflict that names "+unlisted, response, http.StatusConflict)
		return response.Body.String()
	}
	outsider := model.Viewer{Sees: []string{apitest.BrokerTestProject}, Open: true, AnyPrivate: true}
	member := model.Viewer{Sees: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}, Open: true, AnyPrivate: true}
	hidden, missing := refuse(outsider, private), refuse(outsider, apitest.PrivateTestProject+"-9999")
	if hidden != missing || strings.Contains(hidden, private) || !strings.Contains(hidden, visible) {
		t.Errorf("an outsider's conflict that names %s is %s, want %s alone and what a missing issue gives: %s", private, hidden, visible, missing)
	}
	open := refuse(model.Viewer{Open: true}, private)
	if seen := refuse(member, private); seen != open || !strings.Contains(open, private) || !strings.Contains(open, visible) {
		t.Errorf("a member's conflict is %s, want both issues and the bytes of one with every project public: %s", seen, open)
	}
}

func TestKeptCascadeCloseRefusalHidesAChildMadePrivateAndItsChecks(t *testing.T) {
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{ParentStatusRuleProjects: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}})
			parent := rig.Issue(t, apitest.BrokerTestProject, "Visible parent", nil)
			child := rig.Issue(t, apitest.PrivateTestProject, "Child with a failing check", map[string]any{"parent": parent})
			apitest.CloseCheckDocument(t, rig.Handler, child, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
			apitest.CloseCheckStoredMerge(t, rig.Database, child)
			send := func() *httptest.ResponseRecorder {
				method, path := http.MethodPost, "/api/v1/issues/"+parent+"/status-change"
				if version == "v2" {
					method, path = http.MethodPatch, "/api/v2/issues/"+parent
				}
				request := rig.Caller.Presenting(t, method, path, apitest.ScopedToken, map[string]any{"status": "done", "include_children": true})
				request.Header.Set(contracts.IdempotencyKeyHeader, "close-before-the-child-is-hidden")
				return rig.Serve(request)
			}
			first := send()
			apitest.CloseCheckRefusal(t, first, http.StatusConflict, apitest.CloseCheckNotPassing, "k1 (no, no_result)", "dispatch results --issue "+child)
			rig.MakePrivate(t)
			testserver.RequireWithheldRefusal(t, "a close the hidden child's check refused", send(), http.StatusConflict, apitest.CloseCheckNotPassing, "[]")
		})
	}
}
