//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestIssueSurfaceHidesUnseenIssuesUnderRLS(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.PrivateTestProject, "Secret priority ancestor", map[string]any{"priority": 1})
	blocker := rig.Issue(t, apitest.PrivateTestProject, "Secret outside blocker", nil)
	visibleBlocker := rig.Issue(t, apitest.BrokerTestProject, "Visible outside blocker", nil)
	focus := rig.Issue(t, apitest.BrokerTestProject, "Visible issue with complete fields", map[string]any{
		"parent": parent, "blocked_by": []string{blocker, visibleBlocker},
		"labels": []string{"kept"}, "due_date": "2027-01-02", "spec": "# Visible specification\n\n- [ ] Keep this task.\n",
	})
	child := rig.Issue(t, apitest.BrokerTestProject, "Visible child", map[string]any{
		"parent": focus, "blocked_by": []string{blocker, visibleBlocker},
	})
	hiddenChild := rig.Issue(t, apitest.PrivateTestProject, "Secret child title", map[string]any{"parent": focus})
	dependent := rig.Issue(t, apitest.BrokerTestProject, "Visible dependent", map[string]any{"blocked_by": []string{focus}})
	hiddenDependent := rig.Issue(t, apitest.PrivateTestProject, "Secret dependent title", map[string]any{"blocked_by": []string{focus}})
	prefixed := apitest.BrokerTestProject + "-900"
	apitest.SeedIssueWriteRowIn(t, rig.Database, apitest.PrivateTestProject, prefixed, "", "triage", "zz", new(2))
	apitest.SeedExec(t, rig.Database, "title the private ancestor", `update issues set title = 'Secret ancestor with public key prefix' where key = $1`, prefixed)
	prefixedChild := rig.Issue(t, apitest.BrokerTestProject, "Visible child of the prefixed ancestor", map[string]any{"parent": prefixed})
	apitest.SeedExec(t, rig.Database, "link external issue references", `insert into issue_external_links(issue_key,url,kind) values
		($1,'https://github.com/example/rls/issues/10','url'),
		($1,'https://github.com/example/rls/issues/11','url'),
		($2,'https://github.com/example/rls/pull/11','url')`, blocker, focus)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.SightRestricted, "restricted", apitest.BrokerTestProject)
	outside := func(path string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bob")
	}
	inside := func(path string) *httptest.ResponseRecorder {
		return rig.AsPerson(t, http.MethodGet, path, nil)
	}
	hidden := []string{parent, blocker, hiddenChild, hiddenDependent, prefixed,
		"Secret priority ancestor", "Secret outside blocker", "Secret child title", "Secret dependent title", "Secret ancestor with public key prefix"}
	concealed := func(response *httptest.ResponseRecorder) {
		t.Helper()
		apitest.RequireTaken(t, "read the visible issue surface", response, http.StatusOK)
		for _, marker := range hidden {
			if strings.Contains(response.Body.String(), marker) {
				t.Errorf("answer exposes %q: %s", marker, response.Body)
			}
		}
	}
	checkFields := func(issue model.Issue, authorized bool) {
		t.Helper()
		if issue.Key != focus || issue.Title != "Visible issue with complete fields" || issue.PrimaryArtifactID == "" ||
			!slices.Contains(issue.Labels, "kept") || issue.DueDate == nil || *issue.DueDate != "2027-01-02" ||
			issue.ResolvedPriority == nil || *issue.ResolvedPriority != 1 || issue.Priority != nil {
			t.Errorf("visible fields or inherited priority changed: %+v", issue)
		}
		want := []string{visibleBlocker}
		if authorized {
			want = append(want, blocker)
			slices.Sort(want)
			if issue.Parent == nil || *issue.Parent != parent || issue.PriorityFrom == nil || *issue.PriorityFrom != parent {
				t.Errorf("authorized ancestor fields missing: %+v", issue)
			}
		} else if issue.Parent != nil || issue.PriorityFrom != nil {
			t.Errorf("hidden ancestor identity remains: %+v", issue)
		}
		if !slices.Equal(issue.BlockedBy, want) || !slices.Equal(issue.Needs, want) {
			t.Errorf("dependency fields = %v / %v, want %v", issue.BlockedBy, issue.Needs, want)
		}
	}

	t.Run("details and relationship projections", func(t *testing.T) {
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/issues/" + focus
			if version == "v2" {
				path += "?include=blocks,children,progress,blocker_evidence"
			}
			for _, authorized := range []bool{false, true} {
				response := outside(path)
				if authorized {
					response = inside(path)
				} else {
					concealed(response)
				}
				apitest.RequireTaken(t, "read issue details", response, http.StatusOK)
				answer := apitest.DecodeBody[struct {
					core.IssueDetailForTest
					BlockerEvidence *api.IssueBlockerEvidenceForTest `json:"blocker_evidence"`
				}](t, response)
				checkFields(answer.Issue, authorized)
				wantBlocks := []string{dependent}
				wantChildren := []string{child}
				if authorized {
					wantBlocks = append(wantBlocks, hiddenDependent)
					wantChildren = append(wantChildren, hiddenChild)
					slices.Sort(wantBlocks)
					slices.Sort(wantChildren)
				}
				if !slices.Equal(answer.Blocks, wantBlocks) {
					t.Errorf("%s blocks = %v, want %v", version, answer.Blocks, wantBlocks)
				}
				var gotChildren []string
				for _, row := range answer.Children {
					gotChildren = append(gotChildren, row.Key)
					if row.Key == child && (!slices.Contains(row.Needs, visibleBlocker) || len(row.Blockers) != 1+boolInt(authorized)) {
						t.Errorf("child dependencies lost visible fields: %+v", row)
					}
				}
				if !slices.Equal(gotChildren, wantChildren) {
					t.Errorf("%s children = %v, want %v", version, gotChildren, wantChildren)
				}
				if answer.Progress.Children == nil || answer.Progress.Children.Total != len(wantChildren) {
					t.Errorf("visible child totals = %+v, want %d", answer.Progress.Children, len(wantChildren))
				}
				if version == "v2" {
					if answer.BlockerEvidence == nil {
						t.Fatalf("v2 blocker_evidence missing: %s", response.Body)
					}
					var gotDependents []string
					for _, dep := range answer.BlockerEvidence.Dependents {
						gotDependents = append(gotDependents, dep.Key)
					}
					if !slices.Equal(gotDependents, wantBlocks) {
						t.Errorf("v2 blocker_evidence dependents = %v, want %v", gotDependents, wantBlocks)
					}
				}
			}
		}
		rowRead := outside("/api/v2/issues/" + focus + "?exclude=artifacts")
		concealed(rowRead)
		checkFields(apitest.DecodeBody[model.Issue](t, rowRead), false)
		checkFields(apitest.DecodeBody[model.Issue](t, inside("/api/v2/issues/"+focus+"?exclude=artifacts")), true)
	})

	t.Run("lists totals pages and prefixed ancestor", func(t *testing.T) {
		wantPublic := []string{visibleBlocker, focus, child, dependent, prefixedChild}
		slices.Sort(wantPublic)
		for _, path := range []string{"/api/v1/issues", "/api/v2/issues", "/api/v2/projects/" + apitest.BrokerTestProject + "/issues"} {
			readPage := func(response *httptest.ResponseRecorder) ([]displaymodel.IssueSummary, int) {
				t.Helper()
				apitest.RequireTaken(t, "read the issue list", response, http.StatusOK)
				if strings.HasPrefix(path, "/api/v1/") {
					page := apitest.DecodeBody[displaymodel.IssueSummaryPage](t, response)
					return page.Issues, page.Total
				}
				page := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response)
				return page.Items, page.Total
			}
			response := outside(path + "?limit=20")
			concealed(response)
			rows, total := readPage(response)
			var keys []string
			for _, row := range rows {
				keys = append(keys, row.Key)
				if row.Key == focus && (row.Parent != nil || row.PriorityFrom != nil || row.ResolvedPriority == nil || *row.ResolvedPriority != 1 ||
					!slices.Equal(row.BlockedBy, []string{visibleBlocker}) || !slices.Equal(row.Needs, []string{visibleBlocker})) {
					t.Errorf("list projection lost priority or kept hidden identities: %+v", row)
				}
				if row.Key == prefixedChild && (row.Parent != nil || row.PriorityFrom != nil || row.ResolvedPriority == nil || *row.ResolvedPriority != 2) {
					t.Errorf("public-prefix ancestor projection = %+v", row)
				}
			}
			slices.Sort(keys)
			if total != len(wantPublic) || !slices.Equal(keys, wantPublic) {
				t.Errorf("%s keys/total = %v/%d, want %v/%d", path, keys, total, wantPublic, len(wantPublic))
			}
			var paged []string
			for offset := range len(wantPublic) + 1 {
				response := outside(fmt.Sprintf("%s?limit=1&offset=%d", path, offset))
				concealed(response)
				rows, total := readPage(response)
				wantCount := 1
				if offset == len(wantPublic) {
					wantCount = 0
				}
				if len(rows) != wantCount || total != len(wantPublic) {
					t.Errorf("%s offset %d = %d rows / total %d", path, offset, len(rows), total)
				}
				for _, row := range rows {
					paged = append(paged, row.Key)
				}
			}
			slices.Sort(paged)
			if !slices.Equal(paged, wantPublic) {
				t.Errorf("paged keys = %v, want %v", paged, wantPublic)
			}
			priorityRows, priorityTotal := readPage(outside(path + "?priority=1&limit=20"))
			if priorityTotal != 2 || len(priorityRows) != 2 {
				t.Errorf("inherited-priority filter has %d/%d rows, want focus and visible child", len(priorityRows), priorityTotal)
			}
			_, authorizedTotal := readPage(inside(path + "?limit=20"))
			wantTotal := 10
			if strings.Contains(path, "/projects/") {
				wantTotal = len(wantPublic)
			}
			if authorizedTotal != wantTotal {
				t.Errorf("authorized total = %d, want %d", authorizedTotal, wantTotal)
			}
		}
		for _, path := range []string{"/api/v1/issues?order=rank&limit=20", "/api/v2/issues?sort=rank&limit=20", "/api/v2/issues?project=" + apitest.BrokerTestProject + "&sort=rank&limit=20"} {
			concealed(outside(path))
		}
		for _, path := range []string{"/api/v1/issues?limit=20", "/api/v2/issues?limit=20"} {
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, apitest.SightRestricted)
			concealed(response)
			if strings.HasPrefix(path, "/api/v1/") {
				answer := apitest.DecodeBody[displaymodel.IssueSummaryPage](t, response)
				if answer.Total != len(wantPublic) || len(answer.Issues) != len(wantPublic) {
					t.Errorf("restricted member v1 list has hidden totals or omits visible issues: %s", response.Body)
				}
			} else {
				answer := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response)
				if answer.Total != len(wantPublic) || len(answer.Items) != len(wantPublic) {
					t.Errorf("restricted member v2 list has hidden totals or omits visible issues: %s", response.Body)
				}
			}
		}
		concealed(outside("/api/v1/issues"))
		for _, version := range []string{"v1", "v2"} {
			response := outside("/api/" + version + "/issues/" + prefixedChild)
			concealed(response)
			issue := apitest.DecodeBody[model.Issue](t, response)
			if issue.Parent != nil || issue.PriorityFrom != nil || issue.ResolvedPriority == nil || *issue.ResolvedPriority != 2 {
				t.Errorf("detail reveals public-prefix ancestor or loses its priority: %+v", issue)
			}
		}
	})

	t.Run("maps summaries and trees", func(t *testing.T) {
		for _, version := range []string{"v1", "v2"} {
			path := "/api/" + version + "/issues/" + focus + "/map"
			response := outside(path)
			concealed(response)
			answer := apitest.DecodeBody[api.IssueMapResponseForTest](t, response)
			if len(answer.Lanes) != 1 || len(answer.Lanes[0].Cards) != 1 || answer.Lanes[0].Cards[0].Key != child ||
				answer.Lanes[0].Cards[0].ResolvedPriority == nil || *answer.Lanes[0].Cards[0].ResolvedPriority != 1 || answer.Lanes[0].Cards[0].PriorityFrom != nil ||
				len(answer.Outside) != 1 || answer.Outside[0].Key != visibleBlocker || !slices.Equal(answer.Outside[0].WaitedOnBy, []string{child}) {
				t.Errorf("visible map lost card/priority/outside relationship: %s", response.Body)
			}
			allowed := inside(path)
			apitest.RequireTaken(t, "authorized map", allowed, http.StatusOK)
			for _, key := range []string{child, hiddenChild, blocker, visibleBlocker, parent} {
				if !strings.Contains(allowed.Body.String(), key) {
					t.Errorf("authorized map omits %s: %s", key, allowed.Body)
				}
			}
		}
		summary := outside("/api/v1/issues/" + focus + "/summary")
		concealed(summary)
		if read := apitest.DecodeBody[core.IssueSummaryForTest](t, summary); read.Key != focus || read.Title != "Visible issue with complete fields" || len(read.Documents) != 1 || !read.Documents[0].Primary {
			t.Errorf("visible summary incomplete: %s", summary.Body)
		}
		for _, suffix := range []string{"", "?kind=issue"} {
			response := outside("/api/v2/issues/" + focus + "/tree" + suffix)
			concealed(response)
			if !strings.Contains(response.Body.String(), focus) || suffix != "" && !strings.Contains(response.Body.String(), child) {
				t.Errorf("visible tree incomplete: %s", response.Body)
			}
			response = inside("/api/v2/issues/" + focus + "/tree" + suffix)
			apitest.RequireTaken(t, "authorized tree", response, http.StatusOK)
			if suffix != "" && !strings.Contains(response.Body.String(), hiddenChild) {
				t.Errorf("authorized child tree omits %s: %s", hiddenChild, response.Body)
			}
		}
	})

	t.Run("hidden equals missing with conditional headers", func(t *testing.T) {
		for _, shape := range []string{
			"/api/v1/issues/%s", "/api/v2/issues/%s", "/api/v1/issues/%s/map", "/api/v2/issues/%s/map",
			"/api/v1/issues/%s/summary", "/api/v2/issues/%s/tree", "/api/v2/issues/%s/tree?kind=issue",
		} {
			authorized := inside(fmt.Sprintf(shape, blocker))
			apitest.RequireTaken(t, "authorized hidden target", authorized, http.StatusOK)
			for _, validator := range []string{"", authorized.Header().Get("ETag"), `"another-reader"`} {
				read := func(key string) *httptest.ResponseRecorder {
					request := apitest.NewDispatchRequest(t, http.MethodGet, fmt.Sprintf(shape, key), nil, "bob")
					if validator != "" {
						request.Header.Set("If-None-Match", validator)
					}
					return rig.Serve(request)
				}
				hidden, missing := read(blocker), read("NONE-199999")
				if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() ||
					!apitest.SightSameHeaders(hidden.Header(), apitest.SightCall{Sent: []string{blocker}}, missing.Header(), apitest.SightCall{Sent: []string{"NONE-199999"}}) {
					t.Errorf("%s hidden = %d %s %v, missing = %d %s %v", shape, hidden.Code, hidden.Body, hidden.Header(), missing.Code, missing.Body, missing.Header())
				}
			}
		}
		for _, path := range []string{
			"/api/v1/issues/" + focus, "/api/v2/issues/" + focus,
			"/api/v1/issues/" + focus + "/map", "/api/v2/issues/" + focus + "/map",
			"/api/v1/issues", "/api/v2/issues", "/api/v2/projects/" + apitest.BrokerTestProject + "/issues",
			"/api/v2/issues/" + focus + "/tree?kind=issue",
		} {
			authorized := inside(path)
			apitest.RequireTaken(t, "authorized visible ETag read", authorized, http.StatusOK)
			authorizedTag := authorized.Header().Get("ETag")
			if authorizedTag == "" {
				continue
			}
			request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "bob")
			request.Header.Set("If-None-Match", authorizedTag)
			outsider := rig.Serve(request)
			concealed(outsider)
			outsiderTag := outsider.Header().Get("ETag")
			if outsiderTag == "" || outsiderTag == authorizedTag {
				t.Errorf("%s reused authorized ETag %q for restricted outsider answer", path, outsiderTag)
			}
			repeat := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "bob")
			repeat.Header.Set("If-None-Match", outsiderTag)
			if notModified := rig.Serve(repeat); notModified.Code != http.StatusNotModified {
				t.Errorf("%s conditional repeat answered %d, want 304", path, notModified.Code)
			}
		}
	})

	t.Run("references and authorized ambiguity", func(t *testing.T) {
		for _, ref := range []string{blocker, "example/rls#10"} {
			hidden := outside("/api/v1/issues/resolve?ref=" + url.QueryEscape(ref))
			missing := outside("/api/v1/issues/resolve?ref=example/rls%239999")
			if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() ||
				!apitest.SightSameHeaders(hidden.Header(), apitest.SightCall{Sent: []string{url.QueryEscape(ref)}}, missing.Header(), apitest.SightCall{Sent: []string{url.QueryEscape("example/rls#9999")}}) {
				t.Errorf("hidden resolution differs from missing: %d %s %v / %d %s %v", hidden.Code, hidden.Body, hidden.Header(), missing.Code, missing.Body, missing.Header())
			}
			allowed := inside("/api/v1/issues/resolve?ref=" + url.QueryEscape(ref))
			apitest.RequireTaken(t, "authorized external reference", allowed, http.StatusOK)
			if answer := apitest.DecodeBody[api.IssueRefResolvedForTest](t, allowed); answer.Key != blocker {
				t.Errorf("authorized ref resolves %q, want %q", answer.Key, blocker)
			}
			response := outside("/api/v2/issues?ref=" + url.QueryEscape(ref))
			concealed(response)
			if page := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response); len(page.Items) != 0 || page.Total != 0 {
				t.Errorf("hidden v2 ref contributes rows: %s", response.Body)
			}
		}
		mixed := outside("/api/v1/issues/resolve?ref=example/rls%2311")
		apitest.RequireTaken(t, "visible match beside hidden external match", mixed, http.StatusOK)
		if got := apitest.DecodeBody[api.IssueRefResolvedForTest](t, mixed); got.Key != focus {
			t.Errorf("mixed reference resolves %q, want %q", got.Key, focus)
		}
		ambiguous := inside("/api/v1/issues/resolve?ref=example/rls%2311")
		if ambiguous.Code != http.StatusBadRequest || !strings.Contains(ambiguous.Body.String(), blocker) || !strings.Contains(ambiguous.Body.String(), focus) {
			t.Errorf("authorized ambiguity changed: %d %s", ambiguous.Code, ambiguous.Body)
		}
		page := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, outside("/api/v2/issues?ref=example/rls%2311"))
		if page.Total != 1 || len(page.Items) != 1 || page.Items[0].Key != focus {
			t.Errorf("visible v2 ref page = %+v", page)
		}
	})
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func TestIssueProjectionPreservesTheCallersRelationshipSlices(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden blocker", nil)
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible blocker", nil)
	rig.MakePrivate(t)
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: rig.Database})
	ctx := core.WithRequestViewerForTest(api.ServerRequestContextForTest(served, t.Context()), model.BrowserActor("bob"))
	if _, err := api.ServerRequestViewerForTest(served, ctx); err != nil {
		t.Fatal(err)
	}
	dependencies := []string{hidden, visible}
	original := slices.Clone(dependencies)
	issue := model.Issue{BlockedBy: dependencies, Needs: dependencies}
	core.ProjectWrittenIssueForTest(ctx, api.ServerDepsForTest(served).Store.Pool, &issue)
	if !reflect.DeepEqual(dependencies, original) || !slices.Equal(issue.BlockedBy, []string{visible}) || !slices.Equal(issue.Needs, []string{visible}) {
		t.Errorf("projection changed shared input or retained hidden target: input=%v issue=%+v", dependencies, issue)
	}
}

func TestPinnedListsLeaveOutAnIssueItsReaderMayNoLongerRead(t *testing.T) {
	t.Parallel()
	t.Run("a reader of one project", func(t *testing.T) { checkPinnedListsAfterALoss(t) })
	t.Run("a reader of several projects", func(t *testing.T) { checkPinnedListsAfterALoss(t, "UNPINNED") })
}

func checkPinnedListsAfterALoss(t *testing.T, alsoSees ...string) {
	t.Helper()
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("reviewer-session", "reviewer")
	handler, database := testserver.RouteStatusServer(t, roster)
	lost := apitest.CreateListedIssues(t, handler, "REVOKED", 1)[0]
	kept := apitest.CreateListedIssues(t, handler, "VISIBLE", 1)[0]
	for _, project := range alsoSees {
		apitest.CreateListedIssues(t, handler, project, 1)
	}
	send := func(method, path string, body any, login string, want int) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.WantStatus(t, path, apitest.DispatchRequest(t, handler, method, path, body, login), want)
	}
	for _, key := range []string{lost, kept} {
		send(http.MethodPatch, "/api/v1/issues/"+key, map[string]string{"route": "role:reviewer"}, "alice", http.StatusOK)
		send(http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]bool{"pinned": true}, "bob", http.StatusOK)
	}
	type row struct{ Key string }
	list := func(path string) (keys []string, total int) {
		t.Helper()
		answer := send(http.MethodGet, path, nil, "bob", http.StatusOK)
		var page struct {
			Issues, Items []row
			Total         int
		}
		if strings.HasPrefix(path, "/api/v1/") && !strings.Contains(path, "limit=") {
			page.Issues = apitest.DecodeBody[[]row](t, answer)
			page.Total = len(page.Issues)
		} else if err := json.Unmarshal(answer.Body.Bytes(), &page); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		for _, issue := range append(page.Issues, page.Items...) {
			keys = append(keys, issue.Key)
		}
		return keys, page.Total
	}
	lists := []struct{ pinned, order string }{
		{"/api/v1/issues?pinned=true", "order"},
		{"/api/v2/issues?pinned=true", "sort"},
	}
	for _, version := range lists {
		if keys, total := list(version.pinned); len(keys) != 2 || total != 2 || !slices.Contains(keys, lost) || !slices.Contains(keys, kept) {
			t.Fatalf("%s lists %v with total %d before the project turns private, want %s and %s", version.pinned, keys, total, lost, kept)
		}
	}
	apitest.SeedExec(t, database, "make the project private", `update projects set owner = 'alice', visibility = 'private' where key = 'REVOKED'`)
	for _, version := range lists {
		for _, check := range []struct {
			filter string
			keys   []string
			total  int
		}{
			{"", []string{kept}, 1},
			{"&limit=1", []string{kept}, 1},
			{"&limit=1&offset=1", nil, 1},
			{"&limit=1&" + version.order + "=rank", []string{kept}, 1},
			{"&limit=1&route_status=live", []string{kept}, 1},
			{"&limit=1&" + version.order + "=rank&project=REVOKED", nil, 0},
		} {
			if keys, total := list(version.pinned + check.filter); !slices.Equal(keys, check.keys) || total != check.total {
				t.Errorf("%s%s lists %v with total %d, want %v with total %d", version.pinned, check.filter, keys, total, check.keys, check.total)
			}
		}
	}
	roster.Down.Store(true)
	for _, version := range lists {
		send(http.MethodGet, version.pinned+"&route_status=live&project=VISIBLE", nil, "bob", http.StatusServiceUnavailable)
		if keys, total := list(version.pinned + "&route_status=live&project=REVOKED"); len(keys) != 0 || total != 0 {
			t.Errorf("%s lists %v with total %d for the hidden project while the listener is down, want nothing", version.pinned, keys, total)
		}
	}
}

func TestIssueHistoryKeepsHiddenInheritanceUnderRLS(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.CreateTestPriority(t, rig.Handler, map[string]any{"id": "historic-goal", "title": "Historic goal", "description": "Keep inheritance."}, apitest.BrokerTestPerson)
	ancestor := rig.Issue(t, apitest.PrivateTestProject, "Private historical ancestor", map[string]any{"priority": 1, "advances": []string{"historic-goal"}})
	child := rig.Issue(t, apitest.BrokerTestProject, "Visible historical child", map[string]any{"parent": ancestor})
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	apitest.AsOfWrite(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+ancestor, map[string]any{"priority": 3}, apitest.BrokerTestPerson)
	rig.MakePrivate(t)

	for _, path := range []string{
		"/api/v1/issues/" + child,
		"/api/v1/issues?project=" + apitest.BrokerTestProject + "&priority=1",
		"/api/v1/issues?project=" + apitest.BrokerTestProject + "&advances=historic-goal",
		"/api/v1/issues?project=" + apitest.BrokerTestProject + "&order=rank",
	} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, testserver.WithAsOf(t, path, cut), nil, "bob")
		apitest.RequireTaken(t, "read hidden inheritance at the cut", response, http.StatusOK)
		if strings.Contains(response.Body.String(), ancestor) || strings.Contains(response.Body.String(), "Private historical ancestor") {
			t.Errorf("history exposes its hidden ancestor: %s", response.Body)
		}
		if !strings.Contains(response.Body.String(), child) || !strings.Contains(response.Body.String(), `"resolved_priority":1`) {
			t.Errorf("history loses the visible child's old inherited priority: %s", response.Body)
		}
	}
}

func TestIssueAdvancesKeepHiddenInheritanceUnderRLS(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.CreateTestPriority(t, rig.Handler, map[string]any{"id": "kept-goal", "title": "Kept goal", "description": "Keep inheritance."}, apitest.BrokerTestPerson)
	ancestor := rig.Issue(t, apitest.PrivateTestProject, "Private priority origin", map[string]any{"priority": 1, "advances": []string{"kept-goal"}})
	child := rig.Issue(t, apitest.BrokerTestProject, "Visible inherited advance", map[string]any{"parent": ancestor})
	owner := rig.Issue(t, apitest.BrokerTestProject, "Visible restated advance", map[string]any{"parent": ancestor, "advances": []string{"kept-goal"}})
	rig.MakePrivate(t)
	apitest.SeedExec(t, rig.Database, "pin both visible issues", `insert into user_issue_state (login, issue_key, pinned) select 'bob', unnest($1::text[]), true`, []string{child, owner})
	want := []string{child, owner}
	slices.Sort(want)

	project := "project=" + apitest.BrokerTestProject
	read := func(path string) (keys []string, total int, after string) {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bob")
		apitest.RequireTaken(t, "list hidden inherited values", response, http.StatusOK)
		var rows []displaymodel.IssueSummary
		switch {
		case strings.HasPrefix(path, "/api/v2/"):
			page := apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response)
			rows, total = page.Items, page.Total
		case strings.Contains(path, "limit="):
			page := apitest.DecodeBody[displaymodel.IssueSummaryPage](t, response)
			rows, total, after = page.Issues, page.Total, page.NextAfter
		default:
			rows = apitest.DecodeBody[[]displaymodel.IssueSummary](t, response)
			total = len(rows)
		}
		for _, row := range rows {
			keys = append(keys, row.Key)
			if row.ResolvedPriority == nil || *row.ResolvedPriority != 1 || row.PriorityFrom != nil || row.Parent != nil {
				t.Errorf("%s disclosed source or lost priority: %+v", path, row)
			}
			if inherits := slices.Equal(row.Advances, []model.IssueAdvance{{ID: "kept-goal", Inherited: true}}); row.Key == child && inherits == strings.HasPrefix(path, "/api/v2/") {
				t.Errorf("%s child advances = %+v", path, row.Advances)
			}
		}
		if strings.Contains(response.Body.String(), ancestor) {
			t.Errorf("%s names the hidden ancestor: %s", path, response.Body)
		}
		return keys, total, after
	}
	listed := func(path string) []string {
		v2 := strings.HasPrefix(path, "/api/v2/")
		switch {
		case strings.Contains(path, "advances=none") && v2:
			return []string{child}
		case strings.Contains(path, "advances=none"):
			return nil
		case strings.Contains(path, "advances=") && v2:
			return []string{owner}
		}
		return want
	}
	paths := []string{
		"/api/v1/issues?advances=kept-goal", "/api/v1/issues?advances=kept-goal&limit=20",
		"/api/v1/issues?" + project + "&order=rank&limit=20", "/api/v2/issues?" + project + "&sort=rank&limit=20",
		"/api/v2/issues?" + project + "&sort=-rank&limit=20", "/api/v2/issues?" + project + "&sort=-status&limit=20",
	}
	for _, filter := range []string{"advances=kept-goal", "advances=any", "advances=none", "priority=1", "pinned=true", "key=" + child + "&key=" + owner, "changed_after=0"} {
		paths = append(paths, "/api/v1/issues?"+project+"&"+filter, "/api/v2/issues?"+project+"&"+filter)
	}
	for _, path := range paths {
		keys, total, _ := read(path)
		slices.Sort(keys)
		if want := listed(path); !slices.Equal(keys, want) || total != len(want) && !strings.Contains(path, "changed_after=") {
			t.Errorf("%s keys/total = %v/%d, want %v/%d", path, keys, total, want, len(want))
		}
	}
	for _, path := range []string{"/api/v1/issues?advances=kept-goal&limit=1", "/api/v2/issues?advances=kept-goal&limit=1"} {
		want := listed(path)
		for offset := range 3 {
			if keys, total, _ := read(fmt.Sprintf("%s&offset=%d", path, offset)); len(keys) != min(1, max(0, len(want)-offset)) || total != len(want) {
				t.Errorf("%s offset %d = %v of %d, want one of the %d from there", path, offset, keys, total, len(want))
			}
		}
	}
	first, _, after := read("/api/v1/issues?advances=kept-goal&limit=1")
	second, total, _ := read("/api/v1/issues?advances=kept-goal&limit=1&after=" + url.QueryEscape(after))
	keys := append(first, second...)
	slices.Sort(keys)
	if !slices.Equal(keys, want) || total != len(want) {
		t.Errorf("pages after a cursor = %v of %d, want %v of %d", keys, total, want, len(want))
	}
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/issues?"+project+"&advances=any&own=true", nil, "bob")
	apitest.RequireTaken(t, "exclude restatement below hidden origin", response, http.StatusOK)
	if rows := apitest.DecodeBody[[]displaymodel.IssueSummary](t, response); len(rows) != 0 {
		t.Errorf("restated child was treated as a new priority origin: %+v", rows)
	}
}

// TestInheritedValuesBelowAHiddenAncestorAreWhatAMemberReads compares the lists and the map as an
// outsider with those of a member, who is sent the statements that climb every ancestor. The lists of
// /api/v2 name no goal stated above a hidden issue, so it compares the goals of /api/v1 alone.
func TestInheritedValuesBelowAHiddenAncestorAreWhatAMemberReads(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	for _, goal := range []string{"far-goal", "near-goal"} {
		apitest.CreateTestPriority(t, rig.Handler, map[string]any{"id": goal, "title": goal, "description": "Keep inheritance."}, apitest.BrokerTestPerson)
	}
	file := func(project, title string, fields map[string]any) string { return rig.Issue(t, project, title, fields) }
	hiddenTop := file(apitest.PrivateTestProject, "Violet harbour", map[string]any{"priority": 1, "advances": []string{"far-goal"}})
	hiddenParent := file(apitest.PrivateTestProject, "Violet mooring", map[string]any{"parent": hiddenTop})
	hiddenBare := file(apitest.PrivateTestProject, "Violet shoal", nil)
	below := file(apitest.BrokerTestProject, "Below a hidden parent", map[string]any{"parent": hiddenParent})
	leaf := file(apitest.BrokerTestProject, "Below a visible parent of that", map[string]any{"parent": below})
	file(apitest.BrokerTestProject, "States a goal beside it", map[string]any{"parent": hiddenParent, "advances": []string{"near-goal"}})
	file(apitest.BrokerTestProject, "States the hidden goal again", map[string]any{"parent": hiddenParent, "advances": []string{"far-goal"}})
	own := file(apitest.BrokerTestProject, "Has a priority of its own", map[string]any{"parent": hiddenParent, "priority": 2})
	file(apitest.BrokerTestProject, "Takes that priority", map[string]any{"parent": own})
	bare := file(apitest.BrokerTestProject, "Inherits no priority", map[string]any{"parent": hiddenBare})
	free := file(apitest.BrokerTestProject, "Has no parent", nil)
	visibleTop := file(apitest.BrokerTestProject, "A visible origin", map[string]any{"priority": 3, "advances": []string{"near-goal"}})
	file(apitest.BrokerTestProject, "Below the visible origin", map[string]any{"parent": visibleTop})
	closed := file(apitest.BrokerTestProject, "Closed below a hidden parent", map[string]any{"parent": hiddenParent})
	apitest.RequireTaken(t, "close it", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+closed, map[string]any{"status": "done"}), http.StatusOK)
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	apitest.AsOfWrite(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+hiddenTop, map[string]any{"priority": 0}, apitest.BrokerTestPerson)
	apitest.AsOfWrite(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+hiddenBare, map[string]any{"priority": 2}, apitest.BrokerTestPerson)
	rig.MakePrivate(t)

	read := func(path, person string) []displaymodel.IssueSummary {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, person)
		apitest.RequireTaken(t, path+" as "+person, response, http.StatusOK)
		if person == "bob" && strings.Contains(response.Body.String(), apitest.PrivateTestProject+"-") {
			t.Errorf("%s names a hidden issue: %s", path, response.Body)
		}
		switch {
		case strings.HasPrefix(path, "/api/v2/"):
			return apitest.DecodeBody[core.PageForTest[displaymodel.IssueSummary]](t, response).Items
		case strings.Contains(path, "limit="):
			return apitest.DecodeBody[displaymodel.IssueSummaryPage](t, response).Issues
		}
		return apitest.DecodeBody[[]displaymodel.IssueSummary](t, response)
	}
	values := func(path, person string) string {
		rows := read(path, person)
		lines := make([]string, 0, len(rows))
		for _, row := range rows {
			if row.PriorityFrom != nil && strings.HasPrefix(*row.PriorityFrom, apitest.PrivateTestProject) {
				row.PriorityFrom = nil
			}
			if strings.HasPrefix(path, "/api/v2/") {
				row.Advances = nil
			}
			lines = append(lines, row.Key+" "+apitest.JsonOf([]any{row.Priority, row.ResolvedPriority, row.PriorityFrom, row.Advances, row.AdvancesRevision}))
		}
		return strings.Join(lines, "\n")
	}
	keysOf := func(rows []displaymodel.IssueSummary) []string {
		var keys []string
		for _, row := range rows {
			keys = append(keys, row.Key)
		}
		slices.Sort(keys)
		return keys
	}
	const project = "?project=" + apitest.BrokerTestProject
	var paths []string
	for _, query := range []string{"", "&order=rank", "&open=true", "&priority=none", "&priority=0", "&priority=1", "&priority=2&priority=none", "&advances=far-goal", "&advances=any"} {
		paths = append(paths, "/api/v1/issues"+project+query, "/api/v1/issues"+project+query+"&limit=3&offset=1")
	}
	for _, path := range slices.Clone(paths) {
		paths = append(paths, testserver.WithAsOf(t, path, cut))
	}
	for _, query := range []string{"", "&sort=rank", "&priority=none", "&priority=0", "&limit=3&offset=1&priority=none"} {
		paths = append(paths, "/api/v2/issues"+project+query)
	}
	for _, path := range paths {
		if got, want := values(path, "bob"), values(path, apitest.BrokerTestPerson); got != want {
			t.Errorf("%s answers an outsider\n%s\nand a member\n%s", path, got, want)
		}
	}
	for path, want := range map[string][]string{
		"/api/v1/issues" + project + "&priority=none":                          {free},
		"/api/v2/issues" + project + "&priority=none":                          {free},
		testserver.WithAsOf(t, "/api/v1/issues"+project+"&priority=none", cut): {bare, free},
	} {
		if slices.Sort(want); !slices.Equal(keysOf(read(path, "bob")), want) {
			t.Errorf("%s answers %v, want %v", path, keysOf(read(path, "bob")), want)
		}
	}

	for _, version := range []string{"v1", "v2"} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/"+version+"/issues/"+below+"/map", nil, "bob")
		apitest.RequireTaken(t, "read the map below a hidden parent", response, http.StatusOK)
		if body := response.Body.String(); !strings.Contains(body, leaf) || !strings.Contains(body, `"resolved_priority":0`) || strings.Contains(body, apitest.PrivateTestProject+"-") {
			t.Errorf("the %s map loses the priority of %s from above its hidden ancestor, or names that: %s", version, leaf, body)
		}
	}
}

func TestIssueMapLinksHaveTwoVisibleEnds(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	root := rig.Issue(t, apitest.BrokerTestProject, "Public map root", nil)
	first := rig.Issue(t, apitest.BrokerTestProject, "Public first card", map[string]any{"parent": root})
	second := rig.Issue(t, apitest.BrokerTestProject, "Public second card", map[string]any{"parent": root, "blocked_by": []string{first}})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Private map card", map[string]any{"parent": root, "blocked_by": []string{first}})
	apitest.RequireTaken(t, "link a public card to the private card", rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+second,
		map[string]any{"blocked_by": []string{first, hidden}}), http.StatusOK)
	rig.MakePrivate(t)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/issues/" + root + "/map"
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bob")
		apitest.RequireTaken(t, "read public map links", response, http.StatusOK)
		answer := apitest.DecodeBody[api.IssueMapResponseForTest](t, response)
		if !slices.Equal(answer.Arrows, []api.IssueMapArrowForTest{{From: first, To: second, Links: 1}}) ||
			strings.Contains(response.Body.String(), hidden) || strings.Contains(response.Body.String(), "Private map card") {
			t.Errorf("map leaks hidden endpoint or loses visible arrow: %s", response.Body)
		}
		allowed := rig.AsPerson(t, http.MethodGet, path, nil)
		apitest.RequireTaken(t, "read authorized map links", allowed, http.StatusOK)
		if answer := apitest.DecodeBody[api.IssueMapResponseForTest](t, allowed); len(answer.Arrows) != 3 || !strings.Contains(allowed.Body.String(), hidden) {
			t.Errorf("authorized map loses cards or arrows: %s", allowed.Body)
		}
	}
}

func TestTheCountOfChildrenLeavesOutAHiddenChild(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "A visible parent", nil)
	visible := rig.Issue(t, apitest.BrokerTestProject, "Its visible child", map[string]any{"parent": parent})
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Its hidden child", map[string]any{"parent": parent})
	finish := func(key string) {
		t.Helper()
		apitest.RequireTaken(t, "finish "+key, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}), http.StatusOK)
	}
	type counted struct {
		Key      string              `json:"key"`
		Progress model.IssueProgress `json:"progress"`
	}
	type answer struct {
		counted
		Issues []counted `json:"issues"`
		Items  []counted `json:"items"`
	}
	requireCounts := func(outsider, member model.ProgressCount, paths ...string) {
		t.Helper()
		for _, path := range paths {
			for person, want := range map[string]model.ProgressCount{"bob": outsider, apitest.BrokerTestPerson: member} {
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, person)
				apitest.RequireTaken(t, path, response, http.StatusOK)
				var read answer
				if strings.HasPrefix(response.Body.String(), "[") {
					read.Items = apitest.DecodeBody[[]counted](t, response)
				} else {
					read = apitest.DecodeBody[answer](t, response)
				}
				issues := slices.Concat(read.Issues, read.Items, []counted{read.counted})
				at := slices.IndexFunc(issues, func(issue counted) bool { return issue.Key == parent })
				if at < 0 {
					t.Fatalf("%s as %s answers no %s: %s", path, person, parent, response.Body)
				}
				if got := issues[at].Progress.Children; got == nil || *got != want {
					t.Errorf("%s as %s counts the children %s, want %s", path, person, apitest.JsonOf(got), apitest.JsonOf(want))
				}
			}
		}
	}
	finish(hidden)
	cut := "as_of=" + url.QueryEscape(apitest.DatabaseCut(t, rig.Database).String())
	rig.MakePrivate(t)
	const one, list = "/api/v1/issues/", "/api/v1/issues"
	requireCounts(model.ProgressCount{Done: 0, Total: 1}, model.ProgressCount{Done: 1, Total: 2}, one+parent, list, "/api/v2/issues/"+parent+"?include=progress", "/api/v2/issues")
	finish(visible)
	requireCounts(model.ProgressCount{Done: 1, Total: 1}, model.ProgressCount{Done: 2, Total: 2}, one+parent, list)
	requireCounts(model.ProgressCount{Done: 0, Total: 1}, model.ProgressCount{Done: 1, Total: 2}, one+parent+"?"+cut, list+"?"+cut, list+"?limit=10&"+cut)
}

func TestAReadOfThePastHidesAnIssueItsReaderDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	const hiddenTitle = "Held back from the outsider"
	visible := rig.Issue(t, apitest.BrokerTestProject, "Open to everyone", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, hiddenTitle, nil)
	apitest.RequireTaken(t, "link "+hidden, rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+hidden, map[string]any{
		"external_links": []map[string]string{{"url": "https://github.com/example/past/issues/10"}},
	}), http.StatusOK)
	cut := "as_of=" + url.QueryEscape(apitest.DatabaseCut(t, rig.Database).String())
	rig.MakePrivate(t)
	read := func(path, person string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, person)
	}
	for _, path := range []string{"/api/v1/issues?" + cut, "/api/v1/issues?limit=10&" + cut} {
		member, outsider := read(path, apitest.BrokerTestPerson), read(path, "bob")
		apitest.RequireTaken(t, path+" as a member", member, http.StatusOK)
		apitest.RequireTaken(t, path+" as an outsider", outsider, http.StatusOK)
		for _, name := range []string{visible, hidden, hiddenTitle} {
			if !strings.Contains(member.Body.String(), name) {
				t.Errorf("%s as a member names no %q: %s", path, name, member.Body)
			}
			if got, want := strings.Contains(outsider.Body.String(), name), name == visible; got != want {
				t.Errorf("%s as an outsider names %q: %t, want %t: %s", path, name, got, want, outsider.Body)
			}
		}
	}
	const resolve = "/api/v1/issues/resolve?"
	for ref, absent := range map[string]string{hidden: apitest.PrivateTestProject + "-9999", "example/past#10": "example/past#9999"} {
		at := func(ref, person string) *httptest.ResponseRecorder {
			return read(resolve+"ref="+url.QueryEscape(ref)+"&"+cut, person)
		}
		member := at(ref, apitest.BrokerTestPerson)
		apitest.RequireTaken(t, "resolve "+ref+" as a member", member, http.StatusOK)
		if got := apitest.DecodeBody[api.IssueRefResolvedForTest](t, member).Key; got != hidden {
			t.Errorf("%s resolves to %q for a member, want %q", ref, got, hidden)
		}
		unseen, missing := at(ref, "bob"), at(absent, "bob")
		if unseen.Code != http.StatusNotFound || unseen.Code != missing.Code || unseen.Body.String() != missing.Body.String() {
			t.Errorf("%s answers an outsider %d %s, want what the missing %s answers: %d %s", ref, unseen.Code, unseen.Body, absent, missing.Code, missing.Body)
		}
	}
}
