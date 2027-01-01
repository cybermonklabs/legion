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
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestV2NearCopyChecksPageAProjectsRowsWithinTheWindow holds the near-copy
// list (the plan's departure 2): GET /api/v2/projects/{key}/near-copy-checks answers the envelope
// of the project's rows alone, oldest first, from inclusive and to exclusive on created_at, paged
// by limit and offset with the total the window holds, 1,000 the default limit and the largest; a
// window whose from is not before its to is refused, and /api/v1's after cursor is no key of it.
func TestV2NearCopyChecksPageAProjectsRowsWithinTheWindow(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	route := tour.RequireMounted(t, http.MethodGet, "/projects/{key}/near-copy-checks")
	project := tour.Project(t)
	tour.NearCopyCheck(t)
	start := time.Date(2026, time.March, 1, 9, 0, 0, 0, time.UTC)
	var ids []string
	for index, title := range []string{
		"Astrolabe calibration drifts after a reseat",
		"Ledger reconciliation stalls on overnight batches",
		"Webhook retries flood the delivery queue",
	} {
		created := apitest.DispatchRequest(t, tour.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": title,
		}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create %q: %d %s", title, created.Code, created.Body.String())
		}
		var id string
		if err := tour.Database.Pool.QueryRow(t.Context(), `
			update near_copy_checks set created_at = $3
			 where project_key = $1 and issue_key = $2
			returning id::text`, project, apitest.DecodeBody[apitest.TourIssue](t, created).Key, start.Add(time.Duration(index)*time.Hour),
		).Scan(&id); err != nil {
			t.Fatalf("place the near-copy check of %q in time: %v", title, err)
		}
		ids = append(ids, id)
	}
	at := func(hours int) string { return start.Add(time.Duration(hours) * time.Hour).Format(time.RFC3339) }
	read := func(query url.Values) core.PageForTest[model.NearCopyCheck] {
		t.Helper()
		response := tour.Send(t, route, testserver.TourRequest{Path: map[string]string{"key": project}, Query: query, As: testserver.TourPerson("alice")}, "")
		if response.Code != http.StatusOK {
			t.Fatalf("GET with %v: %d %s", query, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[core.PageForTest[model.NearCopyCheck]](t, response)
	}
	for _, want := range []struct {
		name         string
		query        url.Values
		rows         []string
		total, limit int
	}{
		{"no window", nil, ids, 3, graphkit.NearCopyChecksPageMaxForTest},
		{"from the second row's instant", url.Values{"from": {at(1)}}, ids[1:], 2, graphkit.NearCopyChecksPageMaxForTest},
		{"to the third row's instant", url.Values{"to": {at(2)}}, ids[:2], 2, graphkit.NearCopyChecksPageMaxForTest},
		{"between the two", url.Values{"from": {at(1)}, "to": {at(2)}}, ids[1:2], 1, graphkit.NearCopyChecksPageMaxForTest},
		{"one row from the second", url.Values{"limit": {"1"}, "offset": {"1"}}, ids[1:2], 3, 1},
		{"past the last row", url.Values{"offset": {"3"}}, []string{}, 3, graphkit.NearCopyChecksPageMaxForTest},
	} {
		answer := read(want.query)
		got := make([]string, 0, len(answer.Items))
		for _, row := range answer.Items {
			got = append(got, row.ID)
			if row.Project != project || row.Spec != nil {
				t.Errorf("%s: row %+v is another project's or carries its spec", want.name, row)
			}
		}
		if !slices.Equal(got, want.rows) || answer.Total != want.total || answer.Limit != want.limit {
			t.Errorf("%s answered rows %v, total %d, limit %d; want %v, %d, %d",
				want.name, got, answer.Total, answer.Limit, want.rows, want.total, want.limit)
		}
	}
	for query, code := range map[string]apicode.Code{
		"limit=1001":                            apicode.InvalidLimit,
		"from=" + at(2) + "&to=" + at(1):        apicode.InvalidQuery,
		"from=" + at(1) + "&to=" + at(1):        apicode.InvalidQuery,
		"after=" + ids[0]:                       apicode.QueryKeyUnknown,
		"project=" + project + "&limit=1":       apicode.QueryKeyUnknown,
		"from=" + url.QueryEscape("2026-03-01"): apicode.InvalidQuery,
	} {
		values, err := url.ParseQuery(query)
		if err != nil {
			t.Fatal(err)
		}
		response := tour.Send(t, route, testserver.TourRequest{Path: map[string]string{"key": project}, Query: values, As: testserver.TourPerson("alice")}, "")
		if refused, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || refused != code.Name() {
			t.Errorf("GET with %s: %d %s, want 400 %s", query, response.Code, response.Body.String(), code.Name())
		}
	}
}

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

func TestExperimentProjectPathRefusalsFollowVisibility(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.SeedLegionProjects(t, handler, "SBX", "WIRHIDE")
	for _, key := range []string{"SBX", "WIRHIDE"} {
		apitest.AsOfIssue(t, handler, map[string]any{
			"project": key, "title": "An experiment route witness", "labels": []string{"experiment:vx"}, "force": true,
		})
	}
	const window = "?from=2026-12-26T00:00:00Z&to=2026-12-27T00:00:00Z"
	check := func(t *testing.T, key string, status int, code string) {
		t.Helper()
		for _, suffix := range []string{"/activity/experiments", "/activity/experiments/experiment:vx"} {
			target := "/api/v2/projects/" + key + suffix + window
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
			if response.Code != status {
				t.Errorf("GET %s = %d %s, want %d %s", target, response.Code, response.Body.String(), status, code)
				continue
			}
			if code != "" {
				refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
				if refusal.Code != code {
					t.Errorf("GET %s = %d %s, want %d %s", target, response.Code, response.Body.String(), status, code)
				}
			}
		}
	}
	t.Run("all projects are public", func(t *testing.T) {
		check(t, "SBX", http.StatusOK, "")
		check(t, "WIRHIDE", http.StatusOK, "")
		check(t, "sbx", http.StatusBadRequest, "INVALID_PROJECT")
		check(t, "NOPE", http.StatusNotFound, "PROJECT_NOT_FOUND")
	})
	testserver.MakeProjectPrivate(t, database, deps, "WIRHIDE")
	t.Run("an unrelated project is private", func(t *testing.T) {
		check(t, "SBX", http.StatusOK, "")
		check(t, "sbx", http.StatusNotFound, "PROJECT_NOT_FOUND")
		check(t, "NOPE", http.StatusNotFound, "PROJECT_NOT_FOUND")
		check(t, "WIRHIDE", http.StatusNotFound, "PROJECT_NOT_FOUND")
	})
}
