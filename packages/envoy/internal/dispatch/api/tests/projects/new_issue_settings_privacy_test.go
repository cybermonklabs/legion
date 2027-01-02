//go:build testhooks

package projects_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func closeNewIssueSettingsToRequests(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "let row security withhold the settings from requests", `alter table new_issue_settings enable row level security`)
}

func TestNewIssueSettingsNameASessionOnlyToWhoeverSeesIt(t *testing.T) {
	t.Parallel()
	const administrator = "administrator@example.com"
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Admins: []string{administrator}}), func(f *routedrives.SightFixture) {
		saved := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPut, "/api/v2/settings/new-issue",
			map[string]any{"label": "intake", "session": apitest.SightHiddenSession}, "alice")
		apitest.RequireTaken(t, "name HIDDEN's session", saved, http.StatusOK)
	})
	testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, administrator, "full", "")
	closeNewIssueSettingsToRequests(t, f.Rig.Database)
	named := core.NewIssueSettings{Label: "intake", Session: apitest.SightHiddenSession}
	withheld := core.NewIssueSettings{Label: "intake"}
	asPerson := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, login)
		}
	}
	asAgentOf := func(login string) func(string) *httptest.ResponseRecorder {
		token := testserver.PersonalTokenOwnedBy(t, f.Rig.Database, login, model.ScopePerson)
		return func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, f.Rig.Handler, http.MethodGet, path, nil, token)
		}
	}
	readers := []struct {
		name            string
		read            func(path string) *httptest.ResponseRecorder
		private, public core.NewIssueSettings
		closed          string
	}{
		{"a person on the project", asPerson(apitest.SightControl), named, named, ""},
		{"a person off the project", asPerson(apitest.SightOutsider), withheld, named, ""},
		{"an administrator off the project", asPerson(administrator), withheld, named, ""},
		{"a limited member of another project", asPerson(apitest.SightRestricted), withheld, withheld, "/api/v1/settings/new-issue"},
		{"an agent whose token does not list the project", asAgentOf(apitest.SightControl), withheld, named, ""},
	}
	paths := []string{"/api/v1/settings/new-issue", "/api/v2/settings/new-issue"}
	for _, reader := range readers {
		for _, path := range paths {
			answer := reader.read(path)
			if path == reader.closed {
				apitest.WantAccess(t, reader.name+" reads "+path, answer, http.StatusForbidden, apicode.RestrictedMember)
				continue
			}
			apitest.RequireTaken(t, reader.name+" reads "+path, answer, http.StatusOK)
			if got := apitest.DecodeBody[core.NewIssueSettings](t, answer); got != reader.private {
				t.Errorf("beside a private project %s reads %+v at %s, want %+v", reader.name, got, path, reader.private)
			}
		}
	}
	f.Rig.Served.Hooks.NewIssueOverride.Store(&named)
	if got := apitest.DecodeBody[core.NewIssueSettings](t, asPerson(apitest.SightOutsider)(paths[0])); got != withheld {
		t.Errorf("a person off the project reads %+v from one process's own setting, want %+v", got, withheld)
	}
	override := core.NewIssueSettings{Label: "override"}
	f.Rig.Served.Hooks.NewIssueOverride.Store(&override)
	if got := apitest.DecodeBody[core.NewIssueSettings](t, asPerson(apitest.SightControl)(paths[0])); got != override {
		t.Errorf("a person on the project reads %+v while one process's own setting is %+v, want that setting", got, override)
	}
	f.Rig.Served.Hooks.NewIssueOverride.Store(nil)
	f.HiddenNoLonger(t)
	for _, reader := range readers {
		want, err := json.Marshal(reader.public)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			answer := reader.read(path)
			if path == reader.closed {
				apitest.WantAccess(t, "with every project public "+reader.name+" reads "+path, answer, http.StatusForbidden, apicode.RestrictedMember)
				continue
			}
			if answer.Code != http.StatusOK || answer.Body.String() != string(want)+"\n" {
				t.Errorf("with every project public %s reads %d %q at %s, want %q", reader.name, answer.Code, answer.Body, path, want)
			}
		}
	}
}

func TestASaveKeepsTheNewIssueSessionItsWriterCannotSee(t *testing.T) {
	t.Parallel()
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{NewIssueLabel: "environment", NewIssueSession: apitest.SightHiddenSession}), nil)
	closeNewIssueSettingsToRequests(t, f.Rig.Database)
	const seenSession = "session-of-SEEN-0001"
	apitest.SeedExec(t, f.Rig.Database, "place another session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, seenSession, apitest.SightSeen)
	const path = "/api/v2/settings/new-issue"
	save := func(login, label, session string) string {
		t.Helper()
		answer := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPut, path, map[string]any{"label": label, "session": session}, login)
		apitest.RequireTaken(t, "save "+label+" as "+login, answer, http.StatusOK)
		return answer.Body.String()
	}
	require := func(when, login string, want core.NewIssueSettings) {
		t.Helper()
		answer := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, "read as "+login, answer, http.StatusOK)
		if got := apitest.DecodeBody[core.NewIssueSettings](t, answer); got != want {
			t.Errorf("%s: %s reads %+v, want %+v", when, login, got, want)
		}
	}
	require("with nothing stored", apitest.SightOutsider, core.NewIssueSettings{Label: "environment"})
	save(apitest.SightOutsider, "first", "")
	require("after a first save with no session", apitest.SightControl, core.NewIssueSettings{Label: "first", Session: apitest.SightHiddenSession})
	besideHidden := save(apitest.SightOutsider, "second", "")
	require("after a second save with no session", apitest.SightControl, core.NewIssueSettings{Label: "second", Session: apitest.SightHiddenSession})
	require("after a second save with no session", apitest.SightOutsider, core.NewIssueSettings{Label: "second"})
	stored := storedNewIssueSettings(t, f.Rig.Database)
	save(apitest.SightOutsider, "second", "")
	if again := storedNewIssueSettings(t, f.Rig.Database); again != stored {
		t.Errorf("an equal save beside a hidden session leaves %s, want %s as before it", again, stored)
	}
	save(apitest.SightControl, "third", "")
	require("after a save with no session by one who sees it", apitest.SightControl, core.NewIssueSettings{Label: "third"})
	if besideNone := save(apitest.SightOutsider, "second", ""); besideNone != besideHidden {
		t.Errorf("a save beside a hidden session answers %s, and one beside no session %s; want one answer", besideHidden, besideNone)
	}
	save(apitest.SightControl, "fourth", apitest.SightHiddenSession)
	save(apitest.SightOutsider, "fifth", seenSession)
	require("after another session replaced the hidden one", apitest.SightControl, core.NewIssueSettings{Label: "fifth", Session: seenSession})
	save(apitest.SightOutsider, "sixth", "")
	require("after a save with no session by one who sees the other session", apitest.SightControl, core.NewIssueSettings{Label: "sixth"})
	apitest.RequireTaken(t, "remove the stored settings", apitest.DispatchRequest(t, f.Rig.Handler, http.MethodDelete, path, nil, apitest.SightOutsider), http.StatusNoContent)
	require("after one who does not see the environment's session removed the stored settings", apitest.SightControl,
		core.NewIssueSettings{Label: "environment", Session: apitest.SightHiddenSession})
	f.HiddenNoLonger(t)
	apitest.RequireTaken(t, "clear the session with every project public", apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPut, path,
		map[string]any{"label": "public", "session": ""}, apitest.SightOutsider), http.StatusOK)
	if got := apitest.DecodeBody[core.NewIssueSettings](t, apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, apitest.SightControl)); got != (core.NewIssueSettings{Label: "public"}) {
		t.Errorf("a save with no session stored %+v with every project public, want the session cleared", got)
	}
}

func TestALimitedMemberReadsANewIssueSessionOnlyWithALoginOfItThatNamesAProjectTheySee(t *testing.T) {
	t.Parallel()
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{}), nil)
	const path, session = "/api/v2/settings/new-issue", "session-of-SEEN-0001"
	apitest.SeedExec(t, f.Rig.Database, "place the session in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, session, apitest.SightSeen)
	apitest.RequireTaken(t, "name SEEN's session", apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPut, path,
		map[string]any{"label": "intake", "session": session}, apitest.SightControl), http.StatusOK)
	require := func(when, login string, want core.NewIssueSettings) {
		t.Helper()
		answer := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, "read as "+login, answer, http.StatusOK)
		if got := apitest.DecodeBody[core.NewIssueSettings](t, answer); got != want {
			t.Errorf("%s: %s reads %+v, want %+v", when, login, got, want)
		}
	}
	named := core.NewIssueSettings{Label: "intake", Session: session}
	require("with no login of the session", apitest.SightRestricted, core.NewIssueSettings{Label: "intake"})
	require("with no login of the session", apitest.SightControl, named)
	apitest.SeedExec(t, f.Rig.Database, "use the session with a login that names SEEN",
		`insert into agent_sessions (id, person, target_project_keys) values ($1, $2, array[$3::text])`, session, apitest.SightControl, apitest.SightSeen)
	require("with a login that names SEEN", apitest.SightRestricted, named)
	require("with a login that names SEEN", apitest.SightControl, named)
}

func TestNewIssueSettingsReachTheirRowOnlyUnderTheirOwnerRules(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	closeNewIssueSettingsToRequests(t, database)
	served := testserver.DirectServer(core.Deps{Store: storetest.Request(t, database), IssuesDeps: core.IssuesDeps{NewIssueLabel: "environment", NewIssueSession: "environment-session"}})
	request := func(method string, set core.NewIssueSettings, rules ...store.OwnerRule) *http.Request {
		t.Helper()
		ctx := core.WithHeldViewer(t.Context(), model.Viewer{Person: "alice", Open: true})
		ctx = store.WithViewer(ctx, store.Viewer{Person: "alice", Open: true})
		ctx = store.WithOwnerRules(ctx, "a route of this test", rules)
		ctx = store.WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
			var role string
			var rows int
			if err := tx.QueryRow(ctx, `select current_user::text, (select count(*) from new_issue_settings)`).Scan(&role, &rows); err != nil {
				return err
			}
			if role != store.RequestRole || rows != 0 {
				t.Errorf("the %s commits as %s and reads %d settings, want %s and none", method, role, rows, store.RequestRole)
			}
			return nil
		})
		ctx = context.WithValue(ctx, core.AdmittedCallerKeyForTest{}, core.ResolvedCaller{Actor: model.Actor{Kind: "user", ID: "alice"}, Human: true})
		sent := httptest.NewRequest(method, "/api/v2/settings/new-issue", nil).WithContext(ctx)
		label, err := json.Marshal(set.Label)
		if err != nil {
			t.Fatal(err)
		}
		session, err := json.Marshal(set.Session)
		if err != nil {
			t.Fatal(err)
		}
		decoded := &core.V2Request{BodyRead: true, Body: core.ActorInput{}}
		if method == http.MethodPut {
			decoded.Body = issues.PutNewIssueSettingsInputForTest{Label: set.Label, Session: set.Session}
			decoded.Members = map[string]json.RawMessage{"label": label, "session": session}
		}
		return requestkit.WithDecodedV2ForTest(sent, decoded)
	}
	answers := func(what string, handler http.HandlerFunc, sent *http.Request, status int) {
		t.Helper()
		answer := httptest.NewRecorder()
		handler(answer, sent)
		apitest.RequireTaken(t, what, answer, status)
	}
	stored := func() string {
		t.Helper()
		var set string
		if err := database.Pool.QueryRow(t.Context(), `select coalesce((select label || '/' || session || '/' || (updated_by->>'id')
			from new_issue_settings), 'none')`).Scan(&set); err != nil {
			t.Fatal(err)
		}
		return set
	}
	set := core.NewIssueSettings{Label: "intake", Session: "stored-session"}
	answers("save the settings", api.ServerPutNewIssueSettingsFuncForTest(served), request(http.MethodPut, set, store.OwnerWritesNewIssueSettings), http.StatusOK)
	if got := stored(); got != "intake/stored-session/alice" {
		t.Fatalf("the save stored %s", got)
	}
	if got, err := api.ServerConfiguredNewIssueForTest(served, request(http.MethodGet, core.NewIssueSettings{}, store.OwnerReadsNewIssueSettings)); err != nil || got != set {
		t.Fatalf("a request reads %+v, %v, want the stored %+v and not the environment's", got, err, set)
	}
	if got, err := api.ServerConfiguredNewIssueForTest(served, request(http.MethodGet, core.NewIssueSettings{}, store.OwnerWritesNewIssueSettings)); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("a read under the rule of the writes answers %+v, %v, want its refusal", got, err)
	}
	answers("save under the rule of the reads", api.ServerPutNewIssueSettingsFuncForTest(served),
		request(http.MethodPut, core.NewIssueSettings{Label: "refused"}, store.OwnerReadsNewIssueSettings), http.StatusInternalServerError)
	answers("remove under the rule of the reads", api.ServerDeleteNewIssueSettingsFuncForTest(served),
		request(http.MethodDelete, core.NewIssueSettings{}, store.OwnerReadsNewIssueSettings), http.StatusInternalServerError)
	if got := stored(); got != "intake/stored-session/alice" {
		t.Fatalf("the refused writes left %s", got)
	}
	answers("remove the settings", api.ServerDeleteNewIssueSettingsFuncForTest(served), request(http.MethodDelete, core.NewIssueSettings{}, store.OwnerWritesNewIssueSettings), http.StatusNoContent)
	if got := stored(); got != "none" {
		t.Fatalf("the removal left %s", got)
	}
}
