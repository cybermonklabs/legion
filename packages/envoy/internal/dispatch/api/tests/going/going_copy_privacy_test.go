//go:build testhooks

package going_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoingCopiedTitleRequiresItsRecordedSourceProjectAfterItBecomesPrivate(t *testing.T) {
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob@example.com", "full", "")
	issue := rig.Issue(t, apitest.PrivateTestProject, "The copied launch title", nil)
	server := testserver.DirectServer(rig.Deps)
	ctx := store.WithSystemWork(t.Context())
	question, err := api.ServerRecordGoingRequestForTest(server, ctx, model.Actor{Kind: "user", ID: "bob@example.com"}, apitest.BrokerTestProject, "Explain the named issue")
	if err != nil {
		t.Fatal(err)
	}
	caller := model.BrowserActor("bob@example.com")
	hits, err := api.ServerGoingNamedForTest(server, question.ID, "", caller)(ctx, []string{issue})
	if err != nil || len(hits) != 1 || hits[0].Title != "The copied launch title" {
		t.Fatalf("named title = %+v, %v; want the real source title", hits, err)
	}
	if _, err := api.AppendGoingEventForTest(ctx, rig.Database.Pool, question.ID, going.Text(hits[0].Title)); err != nil {
		t.Fatal(err)
	}
	if _, err := api.EndGoingRunForTest(ctx, rig.Database.Pool, question.ID, going.End(1, 1)); err != nil {
		t.Fatal(err)
	}
	path := "/api/v2/going-requests/" + question.ID + "/stream"
	control := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), "bob@example.com"))
	apitest.RequireTaken(t, "read the copied public title", control, http.StatusOK)
	if !strings.Contains(control.Body.String(), "The copied launch title") {
		t.Fatalf("the stream did not return the copied title: %s", control.Body)
	}
	captured := func() string {
		t.Helper()
		var held, project string
		var copied []string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select jsonb_build_object('request', to_jsonb(r), 'frames',
			(select jsonb_agg(to_jsonb(e) order by sequence) from going_events e where request_id=r.id))::text,
			project_key, copied_project_keys from going_requests r where id=$1::uuid`, question.ID).Scan(&held, &project, &copied); err != nil ||
			project != apitest.BrokerTestProject || !slices.Equal(copied, []string{apitest.PrivateTestProject}) {
			t.Fatalf("recorded title protection project=%q copied=%v error=%v", project, copied, err)
		}
		return held
	}
	snapshot := captured()
	rig.MakePrivate(t)
	if held := captured(); held != snapshot {
		t.Fatalf("making the source project private changed the recorded question or frames\nbefore: %s\nafter: %s", snapshot, held)
	}
	hidden := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), "bob@example.com"))
	missing := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, "/api/v2/going-requests/"+apitest.MissingResult+"/stream", nil, "", ""), "bob@example.com"))
	if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Fatalf("copied title after its source project becomes private = %d %s; missing = %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
	request := storetest.Request(t, rig.Database)
	var count int
	if err := request.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: "bob@example.com", Sees: []string{apitest.BrokerTestProject}, Open: true}),
		`select count(*) from going_events where request_id=$1::uuid`, question.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("raw copied frames = %d, %v; want none", count, err)
	}
	apitest.AccessWrite(t, rig.Database, "give the original asker access to the recorded source", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, "bob@example.com", model.BrowserActor(apitest.BrokerTestPerson))
		return err
	})
	allowed := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), "bob@example.com"))
	apitest.RequireTaken(t, "read the copied title with source access", allowed, http.StatusOK)
	if !strings.Contains(allowed.Body.String(), "The copied launch title") {
		t.Fatalf("the authorized stream lost the recorded title: %s", allowed.Body)
	}
	if err := request.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: "bob@example.com", Sees: []string{apitest.BrokerTestProject, apitest.PrivateTestProject}, Open: true}),
		`select count(*) from going_events where request_id=$1::uuid`, question.ID).Scan(&count); err != nil || count != 2 {
		t.Fatalf("authorized copied frames = %d, %v; want the text and end frames", count, err)
	}
}
