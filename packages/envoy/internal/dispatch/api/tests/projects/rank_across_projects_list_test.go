//go:build testhooks

package projects_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func crossRankListed(t *testing.T, response *httptest.ResponseRecorder) ([]displaymodel.IssueSummary, int) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("list: %d %s", response.Code, response.Body)
	}
	var page struct {
		Items  []displaymodel.IssueSummary `json:"items"`
		Issues []displaymodel.IssueSummary `json:"issues"`
		Total  int                         `json:"total"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		var rows []displaymodel.IssueSummary
		if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode list: %v: %s", err, response.Body)
		}
		return rows, len(rows)
	}
	if page.Items != nil {
		return page.Items, page.Total
	}
	if page.Issues == nil {
		t.Fatalf("the answer holds no list of issues: %s", response.Body)
	}
	return page.Issues, page.Total
}

func testCrossRankUpdatedSince(t *testing.T) {
	r := testserver.NewCrossRankRig(t, nil)
	a, b, c := r.Issue("AA", "M", 1), r.Issue("BB", "M", 2), r.Issue("CC", "M", 3)
	moved := r.Issue("PP", "z", 4)
	before := r.Snapshot()
	holder := r.HoldOwners(b)
	ctx, cancel := crossRankContext(t)
	defer cancel()
	answer := r.Send(ctx, "equal run after an incremental read", http.MethodPatch, "/api/v1/issues/"+moved, apitest.CrossRankPlace(a, b))
	r.AwaitBehind(holder, "equal run after an incremental read", answer)
	var cut time.Time
	if err := r.Db.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&cut); err != nil {
		t.Fatal(err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	requireCrossRank(t, "equal run after an incremental read", answer, http.StatusOK)
	for _, route := range []struct{ path, parameter string }{
		{"/api/v1/issues?order=rank", "updated_since"},
		{"/api/v2/issues?sort=rank", "updated_from"},
	} {
		target := route.path + "&" + route.parameter + "=" + cut.UTC().Format(time.RFC3339Nano)
		rows, _ := crossRankListed(t, apitest.DispatchRequest(t, r.H, http.MethodGet, target, nil, "alice"))
		if got, want := crossRankRowKeys(rows), []string{moved, b, c}; !slices.Equal(got, want) {
			t.Fatalf("%s lists %v, want each rank changed after the read %v", target, got, want)
		}
	}
	r.KeepsOthers(before, moved)
	r.Events(before, moved)
}

func crossRankRowKeys(rows []displaymodel.IssueSummary) []string {
	keys := make([]string, len(rows))
	for i, row := range rows {
		keys[i] = row.Key
	}
	return keys
}

func oneOrder(rows []displaymodel.IssueSummary) []displaymodel.IssueSummary {
	sorted := slices.Clone(rows)
	slices.SortStableFunc(sorted, func(a, b displaymodel.IssueSummary) int {
		if order := strings.Compare(a.Rank, b.Rank); order != 0 {
			return order
		}
		if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(a.Key, b.Key)
	})
	return sorted
}

func crossRankPages(t *testing.T, h http.Handler, target string) []displaymodel.IssueSummary {
	t.Helper()
	var joined []displaymodel.IssueSummary
	for offset := 0; ; offset += 2 {
		separator := "?"
		if strings.Contains(target, "?") {
			separator = "&"
		}
		rows, total := crossRankListed(t, apitest.DispatchRequest(t, h, http.MethodGet, target+separator+"limit=2&offset="+strconv.Itoa(offset), nil, "alice"))
		joined = append(joined, rows...)
		if offset+2 >= total {
			if len(joined) != total {
				t.Fatalf("%s: joined %d rows of a total of %d", target, len(joined), total)
			}
			return joined
		}
	}
}

func testCrossRankLists(t *testing.T) {
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	r := &apitest.CrossRankRig{T: t, H: handler, Db: database, Projects: map[string]bool{}}
	parent := r.Issue("AA", "C", 1)
	if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+parent, map[string]any{"title": "Parent of the list"}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("fixture %s: %d %s", parent, response.Code, response.Body)
	}
	apitest.CreateTestPriority(t, handler, map[string]any{"id": "rank-list-goal", "title": "Rank list goal"}, "alice")
	type listed struct {
		key, project, status, label string
		priority, advances, pinned  bool
	}
	var parentStatus string
	if err := database.Pool.QueryRow(context.Background(), `select status from issues where key = $1`, parent).Scan(&parentStatus); err != nil {
		t.Fatal(err)
	}
	fixture := []listed{{key: parent, project: "AA", status: parentStatus}}
	var keys []string
	for i, row := range []struct {
		project, rank, status, label string
	}{
		{"AA", "M", "todo", "red"}, {"BB", "M", "in_progress", ""}, {"CC", "M", "todo", "red"},
		{"BB", "D", "backlog", "red"}, {"AA", "D", "todo", ""}, {"CC", "T", "in_progress", "red"},
		{"BB", "T", "todo", ""}, {"AA", "X", "backlog", "red"}, {"CC", "B", "todo", ""},
		{"BB", "K", "done", ""}, {"CC", "K", "done", "red"},
	} {
		key := r.Issue(row.project, row.rank, 10+i)
		fields := map[string]any{"status": row.status, "parent": parent}
		if row.label != "" {
			fields["labels"] = []string{row.label}
		}
		if i%3 == 0 {
			fields["priority"] = 1
		}
		if i%2 == 0 {
			fields["advances"] = []string{"rank-list-goal"}
		}
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, fields, "alice"); response.Code != http.StatusOK {
			t.Fatalf("fixture %s: %d %s", key, response.Code, response.Body)
		}
		if i%4 == 0 {
			if pinned := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]bool{"pinned": true}, "alice"); pinned.Code != http.StatusOK {
				t.Fatalf("pin %s: %d %s", key, pinned.Code, pinned.Body)
			}
		}
		keys = append(keys, key)
		fixture = append(fixture, listed{key, row.project, row.status, row.label, i%3 == 0, i%2 == 0, i%4 == 0})
	}
	closedWindow := url.QueryEscape("2026-01-01T00:00:00Z")
	takes := func(filter string, issue listed) bool {
		switch {
		case filter == "":
			return true
		case filter == "status=todo":
			return issue.status == "todo"
		case filter == "status=todo&status=backlog":
			return issue.status == "todo" || issue.status == "backlog"
		case filter == "project=AA":
			return issue.project == "AA"
		case filter == "project=AA&project=CC":
			return issue.project == "AA" || issue.project == "CC"
		case filter == "label=red":
			return issue.label == "red"
		case filter == "parent="+parent:
			return issue.key != parent
		case filter == "open=true":
			return issue.status != "done"
		case filter == "status=in_progress&label=red":
			return issue.status == "in_progress" && issue.label == "red"
		case filter == "priority=1":
			return issue.priority
		case filter == "advances=rank-list-goal", filter == "advances=rank-list-goal&own=true":
			return issue.advances
		case filter == "pinned=true":
			return issue.pinned
		case strings.HasPrefix(filter, "closed_"):
			return issue.status == "done"
		}
		t.Fatalf("no expected membership for filter %q", filter)
		return false
	}
	for _, version := range []string{"v1", "v2"} {
		orderKey, projectFilter := "order", "project=AA"
		if version == "v2" {
			orderKey = "sort"
		}
		closed := "closed_since=" + closedWindow
		if version == "v2" {
			closed = "closed_from=" + closedWindow
		}
		filters := []string{"", "status=todo", "status=todo&status=backlog", projectFilter, "label=red", "parent=" + parent,
			"open=true", "status=in_progress&label=red", "priority=1", "advances=rank-list-goal", "advances=rank-list-goal&own=true",
			"pinned=true", closed}
		if version == "v2" {
			filters = append(filters, "project=AA&project=CC")
		}
		for _, filter := range filters {
			base := "/api/" + version + "/issues"
			if filter != "" {
				base += "?" + filter
			}
			all := crossRankPages(t, handler, base)
			var want []string
			for _, card := range r.Snapshot().Cards {
				if at := slices.IndexFunc(fixture, func(issue listed) bool { return issue.key == card.Key }); at >= 0 && takes(filter, fixture[at]) {
					want = append(want, card.Key)
				}
			}
			if len(want) == 0 {
				t.Fatalf("%s %q: the fixture holds no issue the filter takes, so the row could not fail", version, filter)
			}
			separator := "?"
			if filter != "" {
				separator = "&"
			}
			if got := crossRankRowKeys(crossRankPages(t, handler, base+separator+orderKey+"=rank")); !slices.Equal(got, want) {
				t.Fatalf("%s %q in the order rank: %v, want %v", version, filter, got, want)
			}
			if version == "v2" {
				got := crossRankRowKeys(crossRankPages(t, handler, base+separator+"sort=-rank"))
				slices.Reverse(want)
				if !slices.Equal(got, want) {
					t.Fatalf("v2 %q sort=-rank: %v, want %v", filter, got, want)
				}
				status := crossRankRowKeys(crossRankPages(t, handler, base))
				reverse := crossRankRowKeys(crossRankPages(t, handler, base+separator+"sort=-status"))
				slices.Reverse(reverse)
				if !slices.Equal(status, reverse) {
					t.Fatalf("v2 %q sort=-status is not the reverse of the default: %v, %v", filter, reverse, status)
				}
			}
			if got, want := crossRankRowKeys(all), crossRankRowKeys(statusFirst(all)); !slices.Equal(got, want) {
				t.Fatalf("%s %q default order: %v, want status first %v", version, filter, got, want)
			}
		}
		empty, total := crossRankListed(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/issues?"+orderKey+"=rank&limit=5&offset=500", nil, "alice"))
		if len(empty) != 0 || total != len(keys)+1 {
			t.Fatalf("%s empty page: %d rows of %d", version, len(empty), total)
		}
		whole := crossRankRowKeys(crossRankPages(t, handler, "/api/"+version+"/issues?"+orderKey+"=rank"))
		offsetOnly, offsetTotal := crossRankListed(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/issues?"+orderKey+"=rank&offset=3", nil, "alice"))
		if got := crossRankRowKeys(offsetOnly); !slices.Equal(got, whole[3:]) || offsetTotal != len(whole) {
			t.Fatalf("%s offset=3 alone: %v of %d, want %v of %d", version, got, offsetTotal, whole[3:], len(whole))
		}
	}
	if refused := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?sort=rank&as_of=2026-01-01T00:00:00Z", nil, "alice"); refused.Code != http.StatusBadRequest {
		t.Fatalf("v2 as_of: %d %s, want 400", refused.Code, refused.Body)
	} else if code, _ := testserver.RefusalOf(t, refused); code != "QUERY_KEY_UNKNOWN" {
		t.Fatalf("v2 as_of: %s, want QUERY_KEY_UNKNOWN", refused.Body)
	}
	if refused := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?order=priority", nil, "alice"); refused.Code != http.StatusBadRequest {
		t.Fatalf("v1 order=priority: %d %s, want 400", refused.Code, refused.Body)
	}
	settle()
	atCut := crossRankRowKeys(crossRankPages(t, handler, "/api/v1/issues?order=rank"))
	var cut time.Time
	if err := database.Pool.QueryRow(context.Background(), `select now()`).Scan(&cut); err != nil {
		t.Fatal(err)
	}
	apitest.AwaitGoClockPast(t, "the cut's read", cut)
	r.Move(keys[len(keys)-1], keys[0], "")
	settle()
	if got := crossRankRowKeys(crossRankPages(t, handler, testserver.WithAsOfValue(t, "/api/v1/issues?order=rank", cut.UTC().Format(time.RFC3339Nano)))); !slices.Equal(got, atCut) {
		t.Fatalf("v1 order rank at the cut: %v, want %v", got, atCut)
	}
	if now := crossRankRowKeys(crossRankPages(t, handler, "/api/v1/issues?order=rank")); slices.Equal(now, atCut) {
		t.Fatalf("the move changed no order of the present: %v", now)
	}
}

func statusFirst(rows []displaymodel.IssueSummary) []displaymodel.IssueSummary {
	sorted := oneOrder(rows)
	slices.SortStableFunc(sorted, func(a, b displaymodel.IssueSummary) int {
		return slices.Index(model.IssueStatuses, a.Status) - slices.Index(model.IssueStatuses, b.Status)
	})
	return sorted
}
