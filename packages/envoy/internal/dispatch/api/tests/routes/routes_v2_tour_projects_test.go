//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestV2ArchitectureSyncAnswersAnAccessFailureOnTheSourcesRow holds the route map's J15: POST
// /api/v2/projects/{key}/architecture-syncs naming one source whose branch GitHub does
// not answer imports it and answers 200 with the failure on that row's last_error, where /api/v1's
// sync of that one source answers 409 SOURCE_ACCESS; a repos list naming a source the project does
// not have is 404 SOURCE_NOT_FOUND, and the named source beside it is not imported.
func TestV2ArchitectureSyncAnswersAnAccessFailureOnTheSourcesRow(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	route := tour.RequireMounted(t, http.MethodPost, "/projects/{key}/architecture-syncs")
	project, repo := tour.ArchitectureSource(t)
	alice := testserver.TourPerson("alice")
	if v1 := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/projects/"+project+"/architecture-sources/"+repo+"/sync", nil, "alice"); v1.Code != http.StatusConflict {
		t.Fatalf("/api/v1's sync of the one source answered %d %s, want its 409 SOURCE_ACCESS", v1.Code, v1.Body.String())
	}
	var lastSync *time.Time
	if err := tour.Database.Pool.QueryRow(t.Context(), `select last_sync_at from architecture_sources where project_key = $1`, project).Scan(&lastSync); err != nil {
		t.Fatalf("read the source's last sync: %v", err)
	}

	refused := tour.Send(t, route, testserver.TourRequest{
		Path: map[string]string{"key": project}, Body: map[string]any{"repos": []string{repo, "tour/no-such-source"}}, As: alice,
	}, "")
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusNotFound || code != apicode.SourceNotFound.Name() {
		t.Fatalf("a sync naming a source the project lacks answered %d %s, want 404 SOURCE_NOT_FOUND", refused.Code, refused.Body.String())
	}
	var after *time.Time
	if err := tour.Database.Pool.QueryRow(t.Context(), `select last_sync_at from architecture_sources where project_key = $1`, project).Scan(&after); err != nil {
		t.Fatalf("read the source's last sync: %v", err)
	}
	if (lastSync == nil) != (after == nil) || (lastSync != nil && !lastSync.Equal(*after)) {
		t.Fatalf("the refused sync imported the source beside the missing one: last_sync_at %v, then %v", lastSync, after)
	}

	synced := tour.Send(t, route, testserver.TourRequest{Path: map[string]string{"key": project}, Body: map[string]any{"repos": []string{repo}}, As: alice}, "")
	if synced.Code != http.StatusOK {
		t.Fatalf("the sync of the one source answered %d %s, want 200", synced.Code, synced.Body.String())
	}
	answer := apitest.DecodeBody[core.PageForTest[model.ArchitectureSource]](t, synced)
	if answer.Total != 1 || len(answer.Items) != 1 || answer.Items[0].Repo != repo || answer.Items[0].LastError == nil {
		t.Fatalf("the sync of the one source answered %s, want its one row with the branch's failure in last_error", synced.Body.String())
	}
}

// TestV2PrioritiesAtLimitZeroAnswerTheirCountsAlone: GET /api/v2/priorities?limit=0 is /api/v1's
// summary=true, the navigation rail's read: no priority, the total of the live ones, and the
// fault counts with no counts by project or priority and no rows, while include=fault_issues at
// limit 0 adds the rows and the counts by project and by priority, and a page of one answers one
// priority of the same total.
func TestV2PrioritiesAtLimitZeroAnswerTheirCountsAlone(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	route := tour.RequireMounted(t, http.MethodGet, "/priorities")
	tour.Priority(t)
	tour.Priority(t)
	read := func(query url.Values) map[string]json.RawMessage {
		t.Helper()
		response := tour.Send(t, route, testserver.TourRequest{Query: query, As: testserver.TourPerson("alice")}, "")
		if response.Code != http.StatusOK {
			t.Fatalf("GET with %v: %d %s", query, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[map[string]json.RawMessage](t, response)
	}
	members := func(raw json.RawMessage) []string {
		t.Helper()
		var object map[string]json.RawMessage
		if err := json.Unmarshal(raw, &object); err != nil {
			t.Fatalf("read a fault %s: %v", raw, err)
		}
		names := make([]string, 0, len(object))
		for name := range object {
			names = append(names, name)
		}
		slices.Sort(names)
		return names
	}
	for _, want := range []struct {
		name         string
		query        url.Values
		items, limit string
		unplaced     []string
		parked       []string
	}{
		{"the counts alone", url.Values{"limit": {"0"}}, "[]", "0", []string{"count"}, []string{"count"}},
		{"the counts and the rows", url.Values{"limit": {"0"}, "include": {"fault_issues"}}, "[]", "0",
			[]string{"by_project", "count", "issues"}, []string{"by_priority", "count", "issues"}},
		{"a page of one", url.Values{"limit": {"1"}}, "", "1", []string{"by_project", "count"}, []string{"by_priority", "count"}},
	} {
		answer := read(want.query)
		var items []displaymodel.PriorityRow
		if err := json.Unmarshal(answer["items"], &items); err != nil {
			t.Fatalf("%s: read the items %s: %v", want.name, answer["items"], err)
		}
		switch {
		case want.items == "[]" && string(answer["items"]) != "[]":
			t.Errorf("%s answered items %s, want none", want.name, answer["items"])
		case want.items == "" && len(items) != 1:
			t.Errorf("%s answered %d priorities, want one", want.name, len(items))
		}
		if string(answer["total"]) != "2" || string(answer["limit"]) != want.limit {
			t.Errorf("%s answered total %s and limit %s, want the 2 live priorities at limit %s",
				want.name, answer["total"], answer["limit"], want.limit)
		}
		if got := members(answer["work_under_no_priority"]); !slices.Equal(got, want.unplaced) {
			t.Errorf("%s: work_under_no_priority holds %v, want %v", want.name, got, want.unplaced)
		}
		if got := members(answer["priority_work_parked"]); !slices.Equal(got, want.parked) {
			t.Errorf("%s: priority_work_parked holds %v, want %v", want.name, got, want.parked)
		}
	}
}
