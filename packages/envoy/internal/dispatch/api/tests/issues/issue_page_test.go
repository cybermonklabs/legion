//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func summaryKeys(issues []displaymodel.IssueSummary) []string {
	keys := make([]string, len(issues))
	for index, issue := range issues {
		keys[index] = issue.Key
	}
	return keys
}

func listedKeys(t *testing.T, handler http.Handler, query string) []string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list ?%s: status=%d body=%s", query, response.Code, response.Body.String())
	}
	return summaryKeys(apitest.DecodeBody[[]displaymodel.IssueSummary](t, response))
}

func readPage(t *testing.T, handler http.Handler, query string) (displaymodel.IssueSummaryPage, bool) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Errorf("?%s: status=%d body=%s, want 200 with a page", query, response.Code, response.Body.String())
		return displaymodel.IssueSummaryPage{}, false
	}
	var page displaymodel.IssueSummaryPage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		var every []displaymodel.IssueSummary
		if json.Unmarshal(response.Body.Bytes(), &every) == nil {
			t.Errorf("?%s: status=200 with all %d issues as a bare list, want a page", query, len(every))
		} else {
			t.Errorf("?%s: decode page: %v; body=%s", query, err, response.Body.String())
		}
		return displaymodel.IssueSummaryPage{}, false
	}
	return page, true
}

// If this test fails because it is brittle, delete it.
func TestListIssuesCarriesCreatorAndCreationTime(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	keys := apitest.CreateListedIssues(t, handler, "TEST", 1)
	detail := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+keys[0], nil, "alice"))
	for _, query := range []string{"project=TEST", "project=TEST&limit=1"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?"+query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("list: status=%d body=%s", response.Code, response.Body.String())
		}
		var rows []struct {
			CreatedBy *model.Actor `json:"created_by"`
			CreatedAt time.Time    `json:"created_at"`
		}
		if strings.Contains(query, "limit=") {
			var page struct {
				Issues json.RawMessage `json:"issues"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(page.Issues, &rows); err != nil {
				t.Fatal(err)
			}
		} else if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
			t.Fatal(err)
		}
		if len(rows) != 1 {
			t.Fatalf("listed %d issues, want 1", len(rows))
		}
		if rows[0].CreatedBy == nil || detail.CreatedBy == nil || *rows[0].CreatedBy != *detail.CreatedBy {
			t.Errorf("creator = %+v, want %+v", rows[0].CreatedBy, detail.CreatedBy)
		}
		if rows[0].CreatedAt.IsZero() || !rows[0].CreatedAt.Equal(detail.CreatedAt) {
			t.Errorf("creation time = %v, want %v", rows[0].CreatedAt, detail.CreatedAt)
		}
	}
}

func TestListIssuesServesTheRequestedPage(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	keys := apitest.CreateListedIssues(t, handler, "TEST", 7)
	apitest.CreateListedIssues(t, handler, "OTHER", 2)
	for _, test := range []struct {
		query         string
		want          []string
		limit, offset int
	}{
		{"project=TEST&limit=3", keys[0:3], 3, 0},
		{"project=TEST&limit=3&offset=3", keys[3:6], 3, 3},
		{"project=TEST&limit=3&offset=6", keys[6:7], 3, 6},
		{"project=TEST&offset=5", keys[5:7], 50, 5},
		{"project=TEST&limit=250", keys, 250, 0},
		{"project=TEST&limit=3&offset=7", []string{}, 3, 7},
		{"project=TEST&limit=3&offset=900", []string{}, 3, 900},
	} {
		page, ok := readPage(t, handler, test.query)
		if !ok {
			continue
		}
		if got := summaryKeys(page.Issues); !slices.Equal(got, test.want) || page.Total != len(keys) ||
			page.Limit != test.limit || page.Offset != test.offset {
			t.Errorf("?%s: page %v total %d limit %d offset %d, want %v total %d limit %d offset %d",
				test.query, got, page.Total, page.Limit, page.Offset, test.want, len(keys), test.limit, test.offset)
		}
	}
	for _, key := range keys[1:3] {
		if response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]bool{"pinned": true}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("pin %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
	if page, ok := readPage(t, handler, "pinned=true&limit=1&offset=1"); ok &&
		(!slices.Equal(summaryKeys(page.Issues), keys[2:3]) || page.Total != 2) {
		t.Errorf("pinned page = %v total %d, want [%s] total 2", summaryKeys(page.Issues), page.Total, keys[2])
	}
}

func TestListIssuePagesCoverAFilteredListingOnce(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	handler, database := testserver.RouteStatusServer(t, roster)
	keys := apitest.CreateListedIssues(t, handler, "TEST", 10)
	for index, key := range keys {
		patch := map[string]any{}
		if index%3 != 2 {
			patch["labels"] = []string{"frontend"}
		}
		if index%2 == 0 {
			patch["route"] = "role:reviewer"
		}
		if len(patch) == 0 {
			continue
		}
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, patch, "alice"); response.Code != http.StatusOK {
			t.Fatalf("patch %s: status=%d body=%s", key, response.Code, response.Body.String())
		}
	}
	roster.Set("reviewer-session", "reviewer")
	if _, err := database.Pool.Exec(context.Background(),
		"update issues set rank = 'U', created_at = '2026-09-30T12:00:00Z' where project_key = 'TEST'"); err != nil {
		t.Fatalf("tie every issue's rank and creation time: %v", err)
	}

	for _, filter := range []string{"project=TEST&label=frontend", "project=TEST&route_status=live", "project=TEST"} {
		whole := listedKeys(t, handler, filter)
		if len(whole) < 5 {
			t.Fatalf("?%s lists %v, want a listing long enough to page", filter, whole)
		}
		for _, limit := range []int{1, 2, 3, len(whole), len(whole) + 1} {
			walked := []string{}
			for offset := 0; ; offset += limit {
				query := filter + "&limit=" + strconv.Itoa(limit) + "&offset=" + strconv.Itoa(offset)
				page, ok := readPage(t, handler, query)
				if !ok {
					break
				}
				if page.Total != len(whole) {
					t.Errorf("?%s: total %d, want %d", query, page.Total, len(whole))
				}
				walked = append(walked, summaryKeys(page.Issues)...)
				if len(page.Issues) < limit {
					break
				}
			}
			if !slices.Equal(walked, whole) {
				t.Errorf("?%s pages of %d walk %v, want each of %v once, in order", filter, limit, walked, whole)
			}
		}
	}
}

func TestListIssuesOrdersTiesByKeyAmongOtherIssues(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	tied := []string{}
	for _, project := range []string{"ALPHA", "BRAVO", "CHARLIE", "DELTA", "ECHO", "FOXTROT", "GOLF", "HOTEL", "INDIA", "JULIET", "KILO", "LIMA"} {
		tied = append(tied, apitest.CreateListedIssues(t, handler, project, 4)[0])
	}
	for index := len(tied) - 1; index >= 0; index-- {
		if _, err := database.Pool.Exec(context.Background(),
			"update issues set created_at = '2026-09-30T12:00:00Z' where key = $1", tied[index]); err != nil {
			t.Fatalf("tie %s: %v", tied[index], err)
		}
	}
	listed := listedKeys(t, handler, "")
	got := slices.DeleteFunc(slices.Clone(listed), func(key string) bool { return !slices.Contains(tied, key) })
	want := slices.Clone(tied)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the tied first issues list as %v among %d issues, want key order %v", got, len(listed), want)
	}
}

func TestListIssuesWithoutPagingAnswersEveryIssue(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	test := apitest.CreateListedIssues(t, handler, "TEST", 3)
	other := apitest.CreateListedIssues(t, handler, "OTHER", 1)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST", nil, "alice")
	if response.Code != http.StatusOK || !strings.HasPrefix(response.Body.String(), "[") {
		t.Fatalf("?project=TEST: status=%d body=%.120s, want a bare array", response.Code, response.Body.String())
	}
	if got := summaryKeys(apitest.DecodeBody[[]displaymodel.IssueSummary](t, response)); !slices.Equal(got, test) {
		t.Fatalf("?project=TEST lists %v, want every TEST issue %v", got, test)
	}
	if got := listedKeys(t, handler, ""); len(got) != len(test)+len(other) {
		t.Fatalf("unfiltered listing = %v, want all %d issues", got, len(test)+len(other))
	}
}

func TestListIssuesFiltersByRepeatedProject(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	first := apitest.CreateListedIssues(t, handler, "FIRST", 2)
	second := apitest.CreateListedIssues(t, handler, "SECOND", 1)
	apitest.CreateListedIssues(t, handler, "OTHER", 1)
	both := append(slices.Clone(first), second...)
	slices.Sort(both)

	for _, row := range []struct {
		query string
		want  []string
	}{
		{"project=FIRST&open=true", first},
		{"project=SECOND&open=true", second},
		{"project=FIRST&project=FIRST&open=true", first},
		{"project=FIRST&project=SECOND&open=true", both},
		{"project=SECOND&project=FIRST&open=true", both},
	} {
		got := listedKeys(t, handler, row.query)
		slices.Sort(got)
		if !slices.Equal(got, row.want) {
			t.Errorf("?%s lists %v, want %v", row.query, got, row.want)
		}
		page, ok := readPage(t, handler, row.query+"&limit=1")
		if ok && (page.Total != len(row.want) || len(page.Issues) != 1 || !slices.Contains(row.want, page.Issues[0].Key)) {
			t.Errorf("?%s&limit=1 lists %v with total %d, want one of %v and total %d",
				row.query, summaryKeys(page.Issues), page.Total, row.want, len(row.want))
		}
	}
}

func TestListIssuesRepeatedProjectsWithRankAndHistory(t *testing.T) {
	t.Parallel()
	handler, database, settle := newIssueAtCutServer(t)
	first := apitest.CreateListedIssues(t, handler, "FIRST", 1)[0]
	second := apitest.CreateListedIssues(t, handler, "SECOND", 1)[0]
	apitest.CreateListedIssues(t, handler, "OTHER", 1)
	settle()
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	later := apitest.AsOfIssue(t, handler, map[string]any{"project": "SECOND", "title": "Written after the cut"}).Key
	settle()

	for _, check := range []struct {
		projectQuery string
		present      []string
		history      []string
	}{
		{"project=&project=FIRST", []string{first}, []string{first}},
		{"project=SECOND&project=&project=FIRST", []string{first, second, later}, []string{first, second}},
	} {
		for _, order := range []string{"", "&order=rank"} {
			current := check.projectQuery + order
			historical := strings.TrimPrefix(testserver.WithAsOf(t, "/api/v1/issues?"+current, cut), "/api/v1/issues?")
			for _, query := range []struct {
				address string
				keys    []string
			}{
				{current, check.present},
				{historical, check.history},
			} {
				found := listedKeys(t, handler, query.address)
				slices.Sort(found)
				if !slices.Equal(found, query.keys) {
					t.Errorf("?%s lists %v, want %v", query.address, found, query.keys)
				}
				page, ok := readPage(t, handler, query.address+"&limit=1&offset=1")
				if ok && (page.Total != len(query.keys) || len(page.Issues) != min(1, len(query.keys)-1)) {
					t.Errorf("?%s page contains %v with total %d, want offset 1 of %v", query.address, summaryKeys(page.Issues), page.Total, query.keys)
				}
			}
		}
	}
}

func TestListIssuesFiltersStillApplyBesidePaging(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	handler, database := testserver.RouteStatusServer(t, roster)
	test := apitest.CreateListedIssues(t, handler, "TEST", 4)
	other := apitest.CreateListedIssues(t, handler, "OTHER", 1)
	parent, child, labelled, routed := test[0], test[1], test[2], test[3]
	for key, patch := range map[string]map[string]any{
		parent:   {"status": "todo", "priority": 0},
		child:    {"parent": parent, "priority": 2},
		labelled: {"labels": []string{"frontend"}},
		routed:   {"route": "role:reviewer"},
	} {
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, patch, "alice"); response.Code != http.StatusOK {
			t.Fatalf("patch %s %v: status=%d body=%s", key, patch, response.Code, response.Body.String())
		}
	}
	roster.Set("reviewer-session", "reviewer")
	watermark := time.Date(2026, time.September, 30, 12, 0, 0, 0, time.UTC)
	for _, key := range test {
		updated := watermark.Add(-time.Hour)
		if key == labelled {
			updated = watermark
		}
		if _, err := database.Pool.Exec(context.Background(), "update issues set updated_at = $2 where key = $1", key, updated); err != nil {
			t.Fatalf("set %s updated_at: %v", key, err)
		}
	}
	for key, closedAt := range map[string]time.Time{child: watermark.Add(-24 * time.Hour), labelled: watermark} {
		if _, err := database.Pool.Exec(context.Background(),
			"update issues set status = 'done', closed_at = $2 where key = $1", key, closedAt); err != nil {
			t.Fatalf("close %s at %s: %v", key, closedAt, err)
		}
	}

	for _, filter := range []struct {
		query string
		want  []string
	}{
		{"project=OTHER", other},
		{"project=TEST&status=todo", []string{parent}},
		{"project=TEST&parent=" + parent, []string{child}},
		{"project=TEST&label=frontend", []string{labelled}},
		{"project=TEST&priority=2", []string{child}},
		{"project=TEST&updated_since=" + url.QueryEscape(watermark.Format(time.RFC3339)), []string{labelled}},
		{"project=TEST&closed_since=" + url.QueryEscape(watermark.Format(time.RFC3339)), []string{labelled}},
		{"project=TEST&closed_before=" + url.QueryEscape(watermark.Format(time.RFC3339)), []string{child}},
		{"project=TEST&route_status=live", []string{routed}},
	} {
		if got := listedKeys(t, handler, filter.query); !slices.Equal(got, filter.want) {
			t.Errorf("?%s lists %v, want %v", filter.query, got, filter.want)
		}
		if page, ok := readPage(t, handler, filter.query+"&limit=1"); ok &&
			(!slices.Equal(summaryKeys(page.Issues), filter.want) || page.Total != len(filter.want)) {
			t.Errorf("?%s&limit=1 pages %v total %d, want %v total %d", filter.query, summaryKeys(page.Issues), page.Total, filter.want, len(filter.want))
		}
	}
}

func TestListIssuesRefusesAPageItCannotServe(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateListedIssues(t, handler, "TEST", 2)
	for _, test := range []struct{ query, parameter string }{
		{"limit=0", "limit"},
		{"limit=251", "limit"},
		{"limit=-1", "limit"},
		{"limit=x", "limit"},
		{"limit=1.5", "limit"},
		{"limit=", "limit"},
		{"limit=1&limit=2", "limit"},
		{"offset=-1", "offset"},
		{"offset=x", "offset"},
		{"offset=", "offset"},
		{"limit=1&offset=1&offset=2", "offset"},
		{"cursor=abc", "cursor"},
		{"limit=5&cursor=abc", "cursor"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=TEST&"+test.query, nil, "alice")
		if response.Code != http.StatusBadRequest {
			t.Errorf("?%s: status=%d body=%.120s, want 400 INVALID_QUERY naming %s", test.query, response.Code, response.Body.String(), test.parameter)
			continue
		}
		body := apitest.DecodeBody[struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}](t, response)
		if body.Code != "INVALID_QUERY" || !strings.HasPrefix(body.Error, test.parameter+" ") {
			t.Errorf("?%s: refusal %+v, want INVALID_QUERY naming %s", test.query, body, test.parameter)
		}
	}
}

func TestListIssuesFindsGitHubLinksRegardlessOfCase(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	keys := apitest.CreateListedIssues(t, handler, "TEST", 2)
	const mixedCaseURL = "https://github.com/Acme/Widgets/pull/141"
	for i, linkURL := range []string{"https://github.com/acme/widgets/pull/140", mixedCaseURL} {
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+keys[i], map[string]any{
			"external_links": []map[string]string{{"url": linkURL}},
		}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("link %s: status=%d body=%s", keys[i], response.Code, response.Body.String())
		}
	}

	for _, tc := range []struct {
		name     string
		ref      string
		wantKeys []string
	}{
		{name: "lowercase_stored_link", ref: "acme/widgets#140", wantKeys: keys[:1]},
		{name: "absent_link", ref: "acme/widgets#142"},
		{name: "mixed_case_stored_link_lowercase_ref", ref: "acme/widgets#141", wantKeys: keys[1:]},
		{name: "mixed_case_stored_link_mixed_case_ref", ref: "Acme/Widgets#141", wantKeys: keys[1:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?ref="+url.QueryEscape(tc.ref), nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("ref %q: status=%d body=%s", tc.ref, response.Code, response.Body.String())
			}
			result := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response)
			gotKeys := summaryKeys(result.Items)
			if result.Total != len(tc.wantKeys) || !slices.Equal(gotKeys, tc.wantKeys) {
				t.Errorf("ref %q: total=%d keys=%v, want total=%d keys=%v", tc.ref, result.Total, gotKeys, len(tc.wantKeys), tc.wantKeys)
			}
		})
	}

	links := apitest.ReadTestIssue(t, handler, keys[1]).ExternalLinks
	if len(links) != 1 || links[0].URL != mixedCaseURL {
		t.Fatalf("stored links: got %#v, want %q", links, mixedCaseURL)
	}
}
