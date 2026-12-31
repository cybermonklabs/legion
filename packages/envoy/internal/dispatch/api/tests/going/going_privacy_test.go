//go:build testhooks

package going_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestGoingRunContentIsHiddenWhenItsProjectIsHidden(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	create := func(project string) string {
		t.Helper()
		response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{
			Words: "Read the project plan", Context: &api.GoingContextInputForTest{Project: project},
		}, "", ""), "bob"))
		apitest.RequireTaken(t, "create the project run", response, http.StatusCreated)
		return apitest.DecodeBody[struct{ ID string }](t, response).ID
	}
	hidden, visible := create(apitest.PrivateTestProject), create(apitest.BrokerTestProject)
	for _, id := range []string{hidden, visible} {
		apitest.RequireTaken(t, "stop the visible run", rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPut,
			apitest.CommandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "", ""), "bob")), http.StatusOK)
	}
	rig.MakePrivate(t)
	outside := func(method, path, body, key string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return rig.Serve(apitest.WithPerson(request, "bob"))
	}
	for _, suffix := range []string{"", "/plan", "/events"} {
		private := outside(http.MethodGet, apitest.CommandBarRuns+"/"+hidden+suffix, "", "")
		missing := outside(http.MethodGet, apitest.CommandBarRuns+"/"+apitest.MissingResult+suffix, "", "")
		if private.Code != http.StatusNotFound || private.Body.String() != missing.Body.String() || private.Code != missing.Code {
			t.Errorf("%s hidden = %d %s; missing = %d %s", suffix, private.Code, private.Body, missing.Code, missing.Body)
		}
	}
	apitest.RequireTaken(t, "read the unrelated visible run", outside(http.MethodGet, apitest.CommandBarRuns+"/"+visible, "", ""), http.StatusOK)
	for index, body := range []string{`{"state":"stopped"}`, `{"state":"unknown"}`, `{`} {
		for _, keyed := range []bool{false, true} {
			key, missingKey := "", ""
			if keyed {
				key = "going-hidden-state-" + string(rune('a'+index))
				missingKey = key + "-missing"
			}
			private := outside(http.MethodPut, apitest.CommandBarRuns+"/"+hidden+"/state", body, key)
			missing := outside(http.MethodPut, apitest.CommandBarRuns+"/"+apitest.MissingResult+"/state", body, missingKey)
			if private.Code != missing.Code || private.Body.String() != missing.Body.String() {
				t.Errorf("state body %q keyed=%t: hidden = %d %s; missing = %d %s", body, keyed, private.Code, private.Body, missing.Code, missing.Body)
			}
		}
	}
	request := storetest.Request(t, rig.Database)
	for _, viewer := range []store.Viewer{
		{Person: "bob", Sees: []string{apitest.BrokerTestProject}, Open: true},
		{Person: "bob", Sees: []string{apitest.BrokerTestProject}},
		{},
	} {
		ctx := store.WithViewer(t.Context(), viewer)
		for _, table := range []struct{ name, column string }{{"going_runs", "id"}, {"going_run_events", "run_id"}} {
			var count int
			if err := request.Pool.QueryRow(ctx, `select count(*) from `+table.name+` where `+table.column+`=$1::uuid`, hidden).Scan(&count); err != nil || count != 0 {
				t.Errorf("raw %s under %+v = %d, %v; want no hidden rows", table.name, viewer, count, err)
			}
		}
	}
	var count int
	if err := request.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{apitest.BrokerTestProject}, Open: true}),
		`select count(*) from going_run_events where run_id=$1::uuid`, visible).Scan(&count); err != nil || count == 0 {
		t.Fatalf("raw public event control = %d, %v; want the stop frame", count, err)
	}
}

func TestGoingInputsKeepHiddenAndMissingAnswersAtTheSameValidationOrder(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.PrivateTestProject, "Private going input", nil)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	readCreated := func(path, id, namedProject, nodeProject string) {
		t.Helper()
		var storedProject, storedNodeProject string
		table, project := "going_requests", "project"
		if path == apitest.CommandBarRuns {
			table, project = "going_runs", "coalesce(context->>'project', '')"
		}
		if err := rig.Database.Pool.QueryRow(t.Context(), `select `+project+` from `+table+` where id=$1::uuid`, id).Scan(&storedProject); err != nil || storedProject != namedProject {
			t.Fatalf("%s retained project=%q error=%v, want %q", path, storedProject, err, namedProject)
		}
		if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(project_key, '') from graph_nodes where kind='interaction' and id=$1`, id).Scan(&storedNodeProject); err != nil || storedNodeProject != nodeProject {
			t.Fatalf("%s interaction project=%q error=%v, want %q", path, storedNodeProject, err, nodeProject)
		}
		streamPath := path + "/" + id + "/stream"
		if path == apitest.CommandBarRuns {
			apitest.RequireTaken(t, "read the run with its retained context",
				rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path+"/"+id, nil, "", ""), "bob")), http.StatusOK)
			apitest.RequireTaken(t, "stop the context-marked run",
				rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPut, path+"/"+id+"/state", map[string]string{"state": "stopped"}, "", ""), "bob")), http.StatusOK)
			streamPath = path + "/" + id + "/events"
		} else {
			testwait.Returns(t, "the source-free short card to store its terminal frame", rig.Served.Detached.Wait)
		}
		stream := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, streamPath, nil, "", ""), "bob"))
		apitest.RequireTaken(t, "read the context-marked stream", stream, http.StatusOK)
		if !strings.Contains(stream.Body.String(), "event: ") {
			t.Fatalf("%s returned no stored frame: %s", streamPath, stream.Body)
		}
		node := apitest.ReferencesAt(t, rig.Handler, "from", "dispatch://interaction/"+id, "bob")
		apitest.RequireTaken(t, "read the context-marked interaction node", node, http.StatusOK)
		if read := apitest.DecodeBody[model.GraphReferences](t, node); read.Node.ID != id || read.Node.Project != nodeProject {
			t.Fatalf("%s node=%+v, want interaction %s in project %q", path, read.Node, id, nodeProject)
		}
	}
	for _, path := range []string{"/api/v2/going-requests", apitest.CommandBarRuns} {
		var input any = map[string]string{"words": "Read a nonexistent project with all projects public", "project": apitest.MissingProject}
		if path == apitest.CommandBarRuns {
			input = api.GoingRunInputForTest{Words: "Read a nonexistent project with all projects public", Context: &api.GoingContextInputForTest{Project: apitest.MissingProject}}
		}
		response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, input, "", ""), "bob"))
		apitest.RequireTaken(t, "retain all-public missing-project creation", response, http.StatusCreated)
		readCreated(path, apitest.DecodeBody[struct{ ID string }](t, response).ID, apitest.MissingProject, apitest.MissingProject)
	}
	created := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{
		Words: "Private predecessor", Context: &api.GoingContextInputForTest{Project: apitest.PrivateTestProject},
	}, "", ""), "bob"))
	apitest.RequireTaken(t, "create the predecessor while visible", created, http.StatusCreated)
	run := apitest.DecodeBody[struct{ ID string }](t, created).ID
	rig.MakePrivate(t)
	for _, path := range []string{"/api/v2/going-requests", apitest.CommandBarRuns} {
		for _, invalid := range []bool{false, true} {
			for _, keyed := range []bool{false, true} {
				words := "Read this project"
				if invalid {
					words = ""
				}
				pairs := [][2]any{{map[string]any{"words": words, "project": apitest.PrivateTestProject}, map[string]any{"words": words, "project": apitest.MissingProject}}}
				if path == apitest.CommandBarRuns {
					pairs = [][2]any{
						{api.GoingRunInputForTest{Words: words, Context: &api.GoingContextInputForTest{Project: apitest.PrivateTestProject}}, api.GoingRunInputForTest{Words: words, Context: &api.GoingContextInputForTest{Project: apitest.MissingProject}}},
						{api.GoingRunInputForTest{Words: words, Context: &api.GoingContextInputForTest{Issue: issue}}, api.GoingRunInputForTest{Words: words, Context: &api.GoingContextInputForTest{Issue: apitest.MissingIssue}}},
						{api.GoingRunInputForTest{Words: words, Continues: run}, api.GoingRunInputForTest{Words: words, Continues: apitest.MissingResult}},
					}
				}
				for pairIndex, pair := range pairs {
					send := func(body any, side string) *httptest.ResponseRecorder {
						request := apitest.BrokerRequest(t, http.MethodPost, path, body, "", "")
						if keyed {
							request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("going-input-%s-%t-%d-%s", strings.TrimPrefix(path, "/api/v2/"), invalid, pairIndex, side))
						}
						return rig.Serve(apitest.WithPerson(request, "bob"))
					}
					hidden, missing := send(pair[0], "hidden"), send(pair[1], "missing")
					if hidden.Code != missing.Code {
						t.Fatalf("%s invalid=%t keyed=%t: hidden = %d %s; missing = %d %s", path, invalid, keyed, hidden.Code, hidden.Body, missing.Code, missing.Body)
					}
					if !invalid && pairIndex == 0 {
						apitest.RequireTaken(t, "create with a hidden project hint", hidden, http.StatusCreated)
						apitest.RequireTaken(t, "create with a missing project hint", missing, http.StatusCreated)
					}
					if missing.Code == http.StatusCreated {
						for index, response := range []*httptest.ResponseRecorder{hidden, missing} {
							namedProject := ""
							if pairIndex == 0 {
								namedProject = []string{apitest.PrivateTestProject, apitest.MissingProject}[index]
							}
							id := apitest.DecodeBody[struct{ ID string }](t, response).ID
							readCreated(path, id, namedProject, "")
							if path == "/api/v2/going-requests" {
								answer := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path+"/"+id+"/stream", nil, "", ""), "bob"))
								want := fmt.Sprintf("id: 1\nevent: %s\ndata: {\"code\":\"%s\"}\n\n", contracts.GoingEventError, contracts.GoingErrorNoModelConfigured)
								if answer.Code != http.StatusOK || answer.Body.String() != want {
									t.Fatalf("stream of the unresolved question = %d %s, want 200 and %q", answer.Code, answer.Body, want)
								}
							}
						}
					} else if hidden.Body.String() != missing.Body.String() {
						t.Errorf("%s invalid=%t keyed=%t: hidden = %d %s; missing = %d %s", path, invalid, keyed, hidden.Code, hidden.Body, missing.Code, missing.Body)
					}
				}
			}
		}
	}
	response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{
		Words: "Read my public project", Context: &api.GoingContextInputForTest{Project: apitest.BrokerTestProject},
	}, "", ""), "bob"))
	apitest.RequireTaken(t, "create in the visible project beside the hidden one", response, http.StatusCreated)
	readCreated(apitest.CommandBarRuns, apitest.DecodeBody[struct{ ID string }](t, response).ID, apitest.BrokerTestProject, apitest.BrokerTestProject)
	response = rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, "/api/v2/going-requests",
		map[string]string{"words": "Read my public project", "project": apitest.BrokerTestProject}, "", ""), "bob"))
	apitest.RequireTaken(t, "create the visible short card beside the hidden project", response, http.StatusCreated)
	readCreated("/api/v2/going-requests", apitest.DecodeBody[struct{ ID string }](t, response).ID, apitest.BrokerTestProject, apitest.BrokerTestProject)
}
