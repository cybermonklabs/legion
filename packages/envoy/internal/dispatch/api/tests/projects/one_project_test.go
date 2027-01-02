//go:build testhooks

package projects_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/projects"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestOneProjectAnswersEachCallerInEachStateOfRowSecurity reads a public project, a private one and one that doesn't
// exist, each with everything that include adds, with row security off, off with a member limited, and on. A project that
// the caller may not see answers like the one that doesn't exist. A caller without the person scope gets no default
// assignee, and left_out names it: the list of projects refuses that caller the same member. Each row of the list holds
// what the read of its project answers the same caller, member by member. An agent of the private project, which wrote the
// public one's settings, is shown to those who see the private project alone.
func TestOneProjectAnswersEachCallerInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const (
		outsider, listed, unlisted = "erin@example.com", "carol@example.com", "dave@example.com"
		ownDaemon                  = "the private project's own daemon"
		missing                    = "NOSUCH"
		hiddenWriter               = "ses_an_agent_of_the_private_project"
		included                   = "?include=sources,labels,daemon,controller"
		controller                 = "ses_the_controller_of_"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	asks := map[string]string{}
	for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
		issue := rig.Issue(t, project, "An issue with a label", map[string]any{"labels": []string{"label-of-" + project}})
		for _, question := range []string{"Which way does the issue go?", "Who keeps the tools?"} {
			asked := rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+issue+"/asks", map[string]any{"question": question})
			apitest.RequireTaken(t, question, asked, http.StatusCreated)
			asks[project] = apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, asked).ID
		}
		const writer = `jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $3::text)`
		for _, row := range []string{
			`insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by) values ($1, 'acme/app', 'main', true, 77, ` + writer + `)`,
			`insert into spec_sources (project_key, repo, branch, enabled, created_by) values ($1, 'acme/app', 'release', true, ` + writer + `)`,
			`insert into legion_settings (project, state_url, created_by, updated_at) values ($1, 'http://daemon.example:8080', ` + writer + `, now())`,
		} {
			apitest.SeedExec(t, rig.Database, "a setting of "+project, row, project, hiddenWriter, apitest.PrivateTestProject)
		}
		apitest.SeedExec(t, rig.Database, "the controller of "+project, `
			insert into project_controllers (project_key, session, status_session, written_at, publication_revision) values ($1, $2, $2, now(), 4)
			on conflict (project_key) do update set session = excluded.session, status_session = excluded.status_session,
				written_at = excluded.written_at, publication_revision = excluded.publication_revision`, project, controller+project)
	}
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject)
	daemon.Person = apitest.UnlistedPerson
	rig.Broker.Says(ownDaemon, daemon)

	path := func(project string) string { return "/api/v2/projects/" + project + included }
	type caller struct {
		name            string
		send            func(path string) *httptest.ResponseRecorder
		public, private bool
		leftOut         []string
	}
	person := func(name, login string, public, private bool, leftOut ...string) caller {
		return caller{name, func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}, public, private, leftOut}
	}
	member := person("a member", apitest.BrokerTestPerson, true, true)
	projectsDaemon := caller{ownDaemon + ", whose person isn't on the list", func(path string) *httptest.ResponseRecorder {
		return rig.Send(t, ownDaemon, http.MethodGet, path, nil)
	}, true, true, []string{"default_assignee"}}
	full := []caller{member, person("a full member who isn't on the list", outsider, true, false), projectsDaemon}
	everyOtherMember := func(answer *httptest.ResponseRecorder) map[string]any {
		t.Helper()
		members := apitest.DecodeBody[map[string]any](t, answer)
		delete(members, "default_assignee")
		delete(members, "left_out")
		return members
	}
	limited := []caller{
		person("a limited member on the list", listed, false, true),
		person("a limited member who isn't on the list", unlisted, true, false),
	}
	requireProject := func(who, project string, as caller, answer *httptest.ResponseRecorder) {
		t.Helper()
		if answer.Code != http.StatusOK {
			t.Errorf("%s: %d %s, want 200", who, answer.Code, answer.Body)
			return
		}
		read := apitest.DecodeStrict[projects.Project](t, answer)
		if read.Key != project || read.LeftOut == nil || !slices.Equal(read.LeftOut, as.leftOut) {
			t.Errorf("%s: %s, want the key %q and the list left_out with %q", who, answer.Body, project, as.leftOut)
		}
		if whole := apitest.DecodeStrict[projects.Project](t, member.send(path(project))); read.Name == "" || !reflect.DeepEqual(read.Facts, whole.Facts) {
			t.Errorf("%s: the project's own members are %+v, want what %s reads, %+v", who, read.Facts, member.name, whole.Facts)
		}
		if shown := read.DefaultAssignee != nil; shown == slices.Contains(as.leftOut, "default_assignee") {
			t.Errorf("%s: the answer holds the default assignee: %t, and left_out is %q", who, shown, read.LeftOut)
		}
		if read.Labels == nil || !slices.Equal(*read.Labels, []string{"label-of-" + project}) {
			t.Errorf("%s: %s, want the label of the project's one issue", who, answer.Body)
		}
		if read.Sources == nil || len(*read.Sources) != 1 {
			t.Errorf("%s: %s, want the project's one source", who, answer.Body)
		} else if source := (*read.Sources)[0]; source.Repo != "acme/app" || source.Architecture == nil || source.Architecture.Branch != "main" || source.Spec == nil || source.Spec.Branch != "release" {
			t.Errorf("%s: the source %+v, want both parts of acme/app", who, source)
		}
		if read.DaemonPart == nil || read.Daemon == nil || read.Daemon.StateURL != "http://daemon.example:8080" {
			t.Errorf("%s: %s, want the project's daemon", who, answer.Body)
		}
		if held := read.ControllerPart; held == nil || held.Controller.Session == nil || *held.Controller.Session != controller+project ||
			held.Controller.StatusSession == nil || held.Controller.WrittenAt == nil || held.Controller.Revision == nil || *held.Controller.Revision != 4 {
			t.Errorf("%s: %s, want the record of the project's controller", who, answer.Body)
		}
		if names := strings.Count(answer.Body.String(), hiddenWriter); names != 3 && as.private || names != 0 && !as.private {
			t.Errorf("%s: the answer names the private project's agent %d times, and the caller sees that project: %t", who, names, as.private)
		}
	}
	requireTheListsRows := func(who string, as caller, openAsks map[string]float64) {
		t.Helper()
		for _, list := range []string{"/api/v2/projects", "/api/v2/projects?include=default_assignee"} {
			withDefault := strings.Contains(list, "default_assignee")
			answer := as.send(list)
			if withDefault && slices.Contains(as.leftOut, "default_assignee") {
				apitest.RequireRefused(t, answer, http.StatusForbidden, apicode.OAuthScopeRequired.Name())
				continue
			}
			apitest.RequireTaken(t, who+", at "+list, answer, http.StatusOK)
			rows := map[string]map[string]any{}
			for _, row := range apitest.DecodeBody[struct {
				Items []map[string]any `json:"items"`
			}](t, answer).Items {
				rows[row["key"].(string)] = row
			}
			for project, sees := range map[string]bool{apitest.BrokerTestProject: as.public, apitest.PrivateTestProject: as.private} {
				row, listed := rows[project]
				if listed != sees {
					t.Errorf("%s, at %s: the list holds %s: %t, want %t", who, list, project, listed, sees)
				}
				if !listed {
					continue
				}
				read := apitest.DecodeBody[map[string]any](t, as.send("/api/v2/projects/"+project))
				delete(read, "left_out")
				if !withDefault {
					delete(read, "default_assignee")
				}
				if !reflect.DeepEqual(read, row) || row["open_asks"] != openAsks[project] {
					t.Errorf("%s: %s reads %v, want its row at %s, with %v open asks: %v", who, project, read, list, openAsks[project], row)
				}
			}
		}
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", apitest.PrivateTestProject)
		testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		callers := full
		if state.Policies {
			callers = slices.Concat(full, limited)
		}
		state.RequireRole(t, "the project", func() {
			for _, caller := range callers {
				who := "while " + state.Name + ", " + caller.name
				gone := caller.send(path(missing))
				apitest.RequireRefused(t, gone, http.StatusNotFound, apicode.ProjectNotFound.Name())
				for project, sees := range map[string]bool{apitest.BrokerTestProject: caller.public, apitest.PrivateTestProject: caller.private} {
					answer := caller.send(path(project))
					if sees {
						requireProject(who+", at "+project, project, caller, answer)
						continue
					}
					if got := strings.ReplaceAll(answer.Body.String(), project, missing); answer.Code != gone.Code || got != gone.Body.String() {
						t.Errorf("%s, at %s: %d %s, want what a project that doesn't exist answers, %d %s", who, project, answer.Code, answer.Body, gone.Code, gone.Body)
					}
				}
			}
			for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
				whole, held := member.send(path(project)), projectsDaemon.send(path(project))
				if !reflect.DeepEqual(everyOtherMember(held), everyOtherMember(whole)) {
					t.Errorf("while %s, at %s: %s reads %s, want all that %s reads but the default assignee: %s",
						state.Name, project, projectsDaemon.name, held.Body, member.name, whole.Body)
				}
			}
		})
		for _, caller := range callers {
			requireTheListsRows("while "+state.Name+", "+caller.name, caller, map[string]float64{apitest.BrokerTestProject: 2, apitest.PrivateTestProject: 2})
		}
	})

	storetest.HideFromRequests(t, rig.Database, "asks", `id in ('`+asks[apitest.BrokerTestProject]+`', '`+asks[apitest.PrivateTestProject]+`')`)
	for _, caller := range slices.Concat(full, limited) {
		requireTheListsRows("with one of two asks hidden from the role of requests, "+caller.name, caller, map[string]float64{apitest.BrokerTestProject: 1, apitest.PrivateTestProject: 1})
	}
	for table, column := range map[string]string{
		"issues": "project_key", "architecture_sources": "project_key", "spec_sources": "project_key", "legion_settings": "project", "project_controllers": "project_key",
	} {
		storetest.HideFromRequests(t, rig.Database, table, column+` = '`+apitest.BrokerTestProject+`'`)
	}
	bare := full[0].send(path(apitest.BrokerTestProject))
	apitest.RequireTaken(t, "a member, with the rows of the included parts hidden from the role of requests", bare, http.StatusOK)
	if read := apitest.DecodeStrict[projects.Project](t, bare); len(*read.Labels) != 0 || len(*read.Sources) != 0 || read.Daemon != nil || read.Controller != (projects.Controller{}) {
		t.Errorf("the included parts are %s, want none: the route reads them in the role of requests", bare.Body)
	}
	storetest.HideFromRequests(t, rig.Database, "projects", `key = '`+apitest.BrokerTestProject+`'`)
	apitest.RequireRefused(t, full[0].send(path(apitest.BrokerTestProject)), http.StatusNotFound, apicode.ProjectNotFound.Name())
}

func TestOneProjectHoldsAnIncludedPartOnlyWhereItIsAsked(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	members := func(query string) map[string]any {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/CORE"+query, nil, "alice")
		apitest.RequireTaken(t, "the project with "+query, answer, http.StatusOK)
		return apitest.DecodeBody[map[string]any](t, answer)
	}
	plain := members("")
	for _, member := range []string{"sources", "labels", "daemon", "controller"} {
		if value, held := plain[member]; held {
			t.Errorf("the project alone holds %s = %v", member, value)
		}
	}
	if list, ok := plain["left_out"].([]any); !ok || len(list) != 0 {
		t.Errorf("left_out is %v for a caller who reads every member, want an empty list", plain["left_out"])
	}
	empty := members("?include=sources,labels,daemon,controller")
	daemon, held := empty["daemon"]
	if !held || daemon != nil {
		t.Errorf("the daemon of a project that names none is %v, held: %t, want null", daemon, held)
	}
	for _, member := range []string{"sources", "labels"} {
		if list, ok := empty[member].([]any); !ok || len(list) != 0 {
			t.Errorf("%s of a project with none is %v, want an empty list", member, empty[member])
		}
	}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/CORE?include=colour", nil, "alice"), http.StatusBadRequest, apicode.InvalidInput.Name())

	atItsOwnAddress := func() any {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/CORE/controller", nil, "alice")
		apitest.RequireTaken(t, "the controller at its own address", answer, http.StatusOK)
		return apitest.DecodeBody[any](t, answer)
	}
	if want := atItsOwnAddress(); !reflect.DeepEqual(empty["controller"], want) {
		t.Errorf("the controller of a project that has none is %v, want what its own address answers, %v", empty["controller"], want)
	}
	apitest.SeedExec(t, database, "the controller of CORE", `
		insert into project_controllers (project_key, session, status_session, written_at, publication_revision)
		values ('CORE', 'ses_the_controller_of_core', 'ses_the_status_writer_of_core', now(), 7)
		on conflict (project_key) do update set session = excluded.session, status_session = excluded.status_session,
			written_at = excluded.written_at, publication_revision = excluded.publication_revision`)
	if got, want := members("?include=controller")["controller"], atItsOwnAddress(); !reflect.DeepEqual(got, want) || got.(map[string]any)["session"] != "ses_the_controller_of_core" {
		t.Errorf("the controller of a project that has one is %v, want what its own address answers, %v", got, want)
	}
}

// TestTheRoutesOfOneProjectRefuseAnUnknownQueryKey holds the routes that take the place of GET, PUT and DELETE
// /projects/{key}/legion/daemon to the refusal that those three lack.
func TestTheRoutesOfOneProjectRefuseAnUnknownQueryKey(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	for _, call := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/api/v2/projects/CORE", nil},
		{http.MethodPatch, "/api/v2/projects/CORE", map[string]any{"default_assignee": "alice"}},
		{http.MethodPut, "/api/v2/projects/CORE/sources/acme/app", map[string]any{"architecture": nil, "spec": map[string]any{"branch": "main"}}},
		{http.MethodDelete, "/api/v2/projects/CORE/sources/acme/app", nil},
	} {
		t.Run(call.method, func(t *testing.T) {
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, call.method, call.path+"?colour=blue", call.body, "alice"), http.StatusBadRequest, apicode.QueryKeyUnknown.Name())
		})
	}
}
