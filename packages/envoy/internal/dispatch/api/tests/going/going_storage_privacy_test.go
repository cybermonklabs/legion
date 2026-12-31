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

func TestShortCardSourceRowsKeepDeniedInputsForWithdrawal(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	testserver.SetVaultVisibility(t, f, model.ProjectPublic)
	private := strings.TrimPrefix(f.Items["VAULT"][0], "issue ")
	public := strings.TrimPrefix(f.Items["OPEN"][0], "issue ")
	ctx := store.WithSystemWork(t.Context())
	question, err := api.ServerRecordGoingRequestForTest(f.Served, ctx, model.Actor{Kind: "user", ID: "bob"}, "", "Explain both inputs")
	if err != nil {
		t.Fatal(err)
	}
	if err := api.ServerRecordGoingSourcesForTest(f.Served, ctx, question.ID, []going.Hit{{Kind: "issue", ID: private}, {Kind: "issue", ID: public}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, event := range []going.Event{going.Text("both source words"), going.End(3, 0)} {
		if _, err := api.AppendGoingEventForTest(ctx, f.Database.Pool, question.ID, event); err != nil {
			t.Fatal(err)
		}
	}
	reader := model.BrowserActor("bob")
	stream := func(id string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v2/going-requests/"+id+"/stream", nil, "bob")
	}
	admitted := stream(question.ID)
	apitest.WantStatus(t, "read the run while both inputs are public", admitted, http.StatusOK)
	if !strings.Contains(admitted.Body.String(), "both source words") {
		t.Fatalf("the run answers %s, want its words", admitted.Body)
	}
	testserver.SetVaultVisibility(t, f, model.ProjectPrivate)
	apitest.WantStatus(t, "deny the original source", apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/issues/"+private, nil, "bob"), http.StatusNotFound)
	request := f.Served.RequestContext(core.WithRequestViewer(t.Context(), reader))
	viewer, err := f.Served.RequestViewer(request)
	if err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, f.Database)
	var sources int
	if err := requests.Pool.QueryRow(store.WithViewer(t.Context(), store.Viewer{Person: viewer.Person, Sees: viewer.Sees, Open: viewer.Open}),
		`select count(*) from going_request_sources where request_id = $1::uuid`, question.ID).Scan(&sources); err != nil || sources != 1 {
		t.Fatalf("request-readable source evidence = %d (%v), want only the public input", sources, err)
	}
	if err := f.Database.Pool.QueryRow(ctx, `select count(*) from going_request_sources where request_id = $1::uuid`,
		question.ID).Scan(&sources); err != nil || sources != 2 {
		t.Fatalf("retained original evidence = %d (%v), want both inputs", sources, err)
	}
	hidden, missing := stream(question.ID), stream("99000000-0000-4000-8000-000000000001")
	if missing.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
		t.Errorf("the run answers %d %s once an input is private; a missing run answers %d %s", hidden.Code, hidden.Body, missing.Code, missing.Body)
	}
}
