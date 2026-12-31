//go:build testhooks

package going_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoingQuestionAndFramesKeepTheirProject(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	ctx := store.WithSystemWork(t.Context())
	question, err := api.ServerRecordGoingRequestForTest(testserver.DirectServer(rig.Deps), ctx, model.Actor{Kind: "user", ID: "bob"}, apitest.PrivateTestProject, "The private launch plan")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := api.AppendGoingEventForTest(ctx, rig.Database.Pool, question.ID, going.Text("Keep the launch private")); err != nil {
		t.Fatal(err)
	}
	if _, err := api.EndGoingRunForTest(ctx, rig.Database.Pool, question.ID, going.End(1, 1)); err != nil {
		t.Fatal(err)
	}
	stream := func(id string) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, "/api/v2/going-requests/"+id+"/stream", nil, "", ""), "bob"))
	}
	visible := stream(question.ID)
	apitest.RequireTaken(t, "read the visible question's frames", visible, http.StatusOK)
	if !strings.Contains(visible.Body.String(), "Keep the launch private") {
		t.Fatalf("visible stream lacks its text: %s", visible.Body)
	}
	rig.MakePrivate(t)
	hidden, missing := stream(question.ID), stream(apitest.MissingResult)
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Errorf("hidden = %d %s; missing = %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
	requests := storetest.Request(t, rig.Database)
	for _, table := range []struct{ name, column string }{{"going_requests", "id"}, {"going_events", "request_id"}} {
		var count int
		if err := requests.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: "bob", Sees: []string{apitest.BrokerTestProject}, Open: true}),
			`select count(*) from `+table.name+` where `+table.column+`=$1::uuid`, question.ID).Scan(&count); err != nil || count != 0 {
			t.Errorf("raw %s returned %d, %v; want no hidden rows", table.name, count, err)
		}
	}
}

// TestAShortAnswerStoresTheProjectOfItsNode: the row and the graph name one project for a question, and none where the
// project is hidden from the person who asks. The answer still searches the project that they asked about.
func TestAShortAnswerStoresTheProjectOfItsNode(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	rig.MakePrivate(t)
	for _, asker := range []struct{ login, access, stored string }{
		{"bob@example.com", apitest.PrivateTestProject, apitest.PrivateTestProject},
		{"carol@example.com", "", ""},
	} {
		testserver.SeedMember(t, rig.Database, rig.Deps, asker.login, "full", asker.access)
		person := model.BrowserActor(asker.login)
		ctx := rig.Served.RequestContext(core.WithRequestViewer(t.Context(), person))
		question, err := api.ServerRecordGoingRequestForTest(rig.Served, ctx, person.Recorded(), apitest.PrivateTestProject, "Where do the herons nest?")
		if err != nil {
			t.Fatalf("%s asks: %v", asker.login, err)
		}
		var row, node string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select r.project, coalesce(n.project_key, '') from going_requests r
			join graph_nodes n on n.kind = 'interaction' and n.id = r.id::text where r.id = $1`, question.ID).Scan(&row, &node); err != nil {
			t.Fatal(err)
		}
		if row != asker.stored || node != asker.stored || question.Project != apitest.PrivateTestProject {
			t.Errorf("%s asks in %s: the row names %q, the node %q and the search %q, want %q in both and the search as asked",
				asker.login, apitest.PrivateTestProject, row, node, question.Project, asker.stored)
		}
	}
}
