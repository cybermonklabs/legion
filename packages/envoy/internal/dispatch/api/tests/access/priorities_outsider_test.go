//go:build testhooks

package access_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

const outsiderPriority = "outsider-priority"

func seedPriorityWork(t *testing.T, handler http.Handler, project string) (advancing []string) {
	t.Helper()
	apitest.SeedPriorityIssue(t, handler, project, project+"'s work under no priority", "in_progress", "", nil)
	for _, status := range []string{"in_progress", "backlog"} {
		advancing = append(advancing, apitest.SeedPriorityIssue(t, handler, project, project+"'s work in "+status, status, "", []string{outsiderPriority}))
	}
	return advancing
}

func seedHiddenPriorities(t *testing.T, tour *testserver.RouteTour, f *testserver.SightFixture) {
	t.Helper()
	apitest.CreateTestPriority(t, tour.Handler, map[string]any{"id": outsiderPriority, "title": "Ship the reader"}, "alice")
	seedPriorityWork(t, tour.Handler, apitest.SightHidden)
	f.WalkValues["GET /api/v1/priorities/{id}/history {id}"] = outsiderPriority
	f.WalkValues["GET /api/v2/priorities/{id}/acts {id}"] = outsiderPriority
}

// While a project is private, a full member who is not on its list reads the priorities as if its
// issues were not there: no key, title or act of theirs, and none of them in a count. What it reads
// is what a member of that project reads of the other projects alone. Once no project is private the
// two read the same.
func TestPrioritiesHoldNothingOfAProjectTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	handler := f.Rig.Handler
	apitest.CreateTestPriority(t, handler, map[string]any{"id": outsiderPriority, "title": "Ship the reader"}, "alice")
	seen, hidden := seedPriorityWork(t, handler, apitest.SightSeen), seedPriorityWork(t, handler, apitest.SightHidden)
	read := func(path, login string) string {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		if answer.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", path, login, answer.Code, answer.Body.String())
		}
		return answer.Body.String()
	}
	others := url.Values{}
	rows, err := f.Rig.Database.Pool.Query(t.Context(), `select key from projects where key <> $1`, apitest.SightHidden)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		others.Add("project", key)
	}
	if err := rows.Err(); err != nil || len(others["project"]) == 0 {
		t.Fatalf("the projects other than %s: %v, %v", apitest.SightHidden, others, err)
	}
	forms := []string{
		"/api/v1/priorities?", "/api/v1/priorities?summary=true&",
		"/api/v2/priorities?include=fault_issues&limit=50&", "/api/v2/priorities?limit=0&",
	}
	for _, form := range forms {
		outside, member, ofOthers := read(form, apitest.SightOutsider), read(form, apitest.SightControl), read(form+others.Encode(), apitest.SightControl)
		if member == ofOthers {
			t.Fatalf("GET %s: a member of %s reads the same with and without its issues, so the read shows nothing of them: %s", form, apitest.SightHidden, member)
		}
		if outside != ofOthers {
			t.Errorf("GET %s as an outsider answered\n%s\nwant what a member of %s reads of the other projects\n%s", form, outside, apitest.SightHidden, ofOthers)
		}
		if strings.Contains(outside, apitest.SightHidden) {
			t.Errorf("GET %s as an outsider names %s: %s", form, apitest.SightHidden, outside)
		}
		asked, unknown := read(form+"project="+apitest.SightHidden, apitest.SightOutsider), read(form+"project=NOSUCH", apitest.SightOutsider)
		if asked != unknown {
			t.Errorf("GET %s of %s as an outsider answered\n%s\nwant what it answers of a project that does not exist\n%s", form, apitest.SightHidden, asked, unknown)
		}
		if strings.Contains(asked, apitest.SightHidden) {
			t.Errorf("GET %s of %s as an outsider names it: %s", form, apitest.SightHidden, asked)
		}
	}

	acts := func(login string) (v1, v2 []string, total int) {
		t.Helper()
		issues := func(acts []displaymodel.PriorityAct) []string {
			var named []string
			for _, act := range acts {
				if act.Issue != "" {
					named = append(named, act.Issue)
				}
			}
			slices.Sort(named)
			return named
		}
		history := apitest.DecodeBody[[]displaymodel.PriorityAct](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/priorities/"+outsiderPriority+"/history", nil, login))
		page := apitest.DecodeBody[core.Page[displaymodel.PriorityAct]](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/priorities/"+outsiderPriority+"/acts?limit=200", nil, login))
		return issues(history), issues(page.Items), page.Total
	}
	slices.Sort(seen)
	all := slices.Sorted(slices.Values(slices.Concat(seen, hidden)))
	memberV1, memberV2, memberTotal := acts(apitest.SightControl)
	if !slices.Equal(memberV1, all) || !slices.Equal(memberV2, all) {
		t.Fatalf("the acts name %v and %v to a member of %s, want %v", memberV1, memberV2, apitest.SightHidden, all)
	}
	outsideV1, outsideV2, outsideTotal := acts(apitest.SightOutsider)
	if !slices.Equal(outsideV1, seen) || !slices.Equal(outsideV2, seen) || outsideTotal != memberTotal-len(hidden) {
		t.Errorf("the acts name %v and %v to an outsider, %d of a member's %d, want %v and %d fewer", outsideV1, outsideV2, outsideTotal, memberTotal, seen, len(hidden))
	}

	f.HiddenNoLonger(t)
	for _, path := range append(forms, "/api/v1/priorities/"+outsiderPriority+"/history", "/api/v2/priorities/"+outsiderPriority+"/acts") {
		if outside, member := read(path, apitest.SightOutsider), read(path, apitest.SightControl); outside != member {
			t.Errorf("GET %s with no project private answered an outsider\n%s\nand a member\n%s", path, outside, member)
		}
	}
}
