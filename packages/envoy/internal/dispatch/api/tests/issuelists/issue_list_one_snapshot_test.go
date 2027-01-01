//go:build testhooks

package issuelists_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type commitAfterAccessRead struct {
	*storetest.CommitBetweenReads
	before atomic.Int32
}

func (c *commitAfterAccessRead) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, access.Marker+"VisibleProjectsSQL") && c.before.Add(-1) >= 0 {
		return ctx
	}
	return c.CommitBetweenReads.TraceQueryStart(ctx, conn, data)
}

const (
	theRequestsAccessRead = iota
	theSnapshotsAccessRead
)

const everyVisibleIssue, issuesOfVault = "/api/v2/issues", "/api/v2/projects/VAULT/issues"

const bobsEmail = "bob@example.com"

type oneSnapshotRig struct {
	database       *store.Store
	deps           core.Deps
	reader, writer http.Handler
	commits        *commitAfterAccessRead
	vault, open    []string
	assigned       int
}

func newOneSnapshotRig(t *testing.T, envoyURL string) *oneSnapshotRig {
	t.Helper()
	rig := &oneSnapshotRig{
		database: storetest.Open(t),
		commits:  &commitAfterAccessRead{CommitBetweenReads: storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")},
	}
	rig.reader, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, rig.database, rig.commits), EnvoyURL: envoyURL})
	rig.writer, _, rig.deps = testserver.NewTestServer(t, testserver.TestServerOptions{Store: rig.database})
	rig.vault, rig.open = createRoutedIssues(t, rig.writer, "VAULT", 3), createRoutedIssues(t, rig.writer, "OPEN", 1)
	apitest.SeedPeople(t, rig.database, "first@example.test", "second@example.test")
	rig.assignAnew(t)
	testserver.SeedMember(t, rig.database, rig.deps, bobsEmail, "full", "")
	return rig
}

func (rig *oneSnapshotRig) assignAnew(t *testing.T) {
	t.Helper()
	assignee := []string{"first@example.test", "second@example.test"}[rig.assigned%2]
	rig.assigned++
	for _, key := range slices.Concat(rig.vault, rig.open) {
		apitest.WantStatus(t, "assign "+key, apitest.DispatchRequest(t, rig.writer, http.MethodPatch, "/api/v2/issues/"+key,
			map[string]any{"assignee": assignee}, "alice"), http.StatusOK)
	}
}

func (rig *oneSnapshotRig) bob(t *testing.T, target, known string) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, bobsEmail)
	if known != "" {
		request.Header.Set("If-None-Match", known)
	}
	response := httptest.NewRecorder()
	rig.reader.ServeHTTP(response, request)
	return response
}

func (rig *oneSnapshotRig) bobWhileItCommits(t *testing.T, target, known string, after int32, commit func()) *httptest.ResponseRecorder {
	t.Helper()
	rig.commits.before.Store(after)
	rig.commits.Arm(commit)
	response := rig.bob(t, target, known)
	if !rig.commits.Fired() {
		rig.commits.Arm(nil)
		t.Fatalf("GET %s read access %d times or fewer, so nothing was committed after the read of its snapshot", target, after)
	}
	apitest.SeedExec(t, rig.database, "every project public again", `update projects set visibility = 'public' where visibility <> 'public'`)
	return response
}

func (rig *oneSnapshotRig) changeVault(t *testing.T) {
	t.Helper()
	rig.assignAnew(t)
	late := apitest.CreateIssue(t, rig.writer, map[string]any{"project": "VAULT", "title": "An issue made while the list is read", "force": true}, "alice").Key
	apitest.WantStatus(t, "put "+late+" on a route", apitest.DispatchRequest(t, rig.writer, http.MethodPatch, "/api/v2/issues/"+late,
		map[string]any{"route": "role:reviewer"}, "alice"), http.StatusOK)
	testserver.MakeMessageProjectPrivate(t, rig.deps)
}

type oneSnapshotForm struct {
	name, query      string
	atCut, later     bool
	known, listsRefs bool
	blank            bool
}

func (form oneSnapshotForm) page(t *testing.T, response *httptest.ResponseRecorder) apitest.V2IssueListTestPage {
	t.Helper()
	if form.atCut {
		return apitest.DecodeBody[apitest.V2IssueListTestPage](t, response)
	}
	return apitest.DecodeV2IssueListPage(t, response)
}

var oneSnapshotForms = []oneSnapshotForm{
	{name: "now"},
	{name: "now with the ETag of an earlier answer", known: true},
	{name: "by creation", query: "sort=created"},
	{name: "a page by offset", query: "offset=0&limit=200"},
	{name: "billing owners", query: "include=billing_owner_email"},
	{name: "every include", query: "include=steps,plan_facts,billing_owner_email"},
	{name: "by key", query: "key=VAULT-1&key=OPEN-1"},
	{name: "by key with billing owners", query: "key=VAULT-1&key=OPEN-1&include=billing_owner_email"},
	{name: "by a blank key", query: "key=%20", blank: true},
	{name: "by reference", query: "ref=VAULT-1", listsRefs: true},
	{name: "by route", query: "route_status=unknown&include=billing_owner_email"},
	{name: "by key and route", query: "key=VAULT-1&key=OPEN-1&route_status=unknown"},
	{name: "at a past time", atCut: true},
	{name: "by reference at a past time", query: "ref=VAULT-1", atCut: true, listsRefs: true},
	{name: "changed", query: "changed_after=0&include=billing_owner_email"},
	{name: "changed by route", query: "changed_after=0&route_status=unknown"},
	{name: "changed in named projects", query: "changed_after=0&project=VAULT&project=OPEN", listsRefs: true},
	{name: "continued", query: "continuation=true&include=billing_owner_email"},
	{name: "continued by route", query: "continuation=true&route_status=unknown"},
	{name: "a later page", query: "continuation=true&limit=2", later: true},
	{name: "a later page with billing owners", query: "continuation=true&limit=2&include=billing_owner_email", later: true},
}

func eachOneSnapshotForm(t *testing.T, rig *oneSnapshotRig, read func(t *testing.T, form oneSnapshotForm, list, target string)) {
	t.Helper()
	cut := apitest.DatabaseCut(t, rig.database)
	apitest.AwaitDatabasePast(t, rig.database, cut.Time())
	for _, list := range []string{everyVisibleIssue, issuesOfVault} {
		for _, form := range oneSnapshotForms {
			if form.listsRefs && list == issuesOfVault {
				continue
			}
			t.Run(list+" "+form.name, func(t *testing.T) {
				target := strings.TrimSuffix(list+"?"+form.query, "?")
				if form.atCut {
					target = testserver.WithAsOf(t, target, cut)
				}
				if form.later {
					target, _ = apitest.NextTargetOf(t, rig.bob(t, target, ""))
				}
				read(t, form, list, target)
			})
		}
	}
}

func TestTheIssueListsReadAccessInTheSnapshotOfTheirRows(t *testing.T) {
	t.Parallel()
	rig := newOneSnapshotRig(t, "")
	eachOneSnapshotForm(t, rig, func(t *testing.T, form oneSnapshotForm, list, target string) {
		known := ""
		if form.known {
			known = rig.bob(t, target, "").Header().Get("ETag")
		}
		response := rig.bobWhileItCommits(t, target, known, theRequestsAccessRead, func() { rig.changeVault(t) })
		switch {
		case list == issuesOfVault:
			requireListRefusal(t, target, response, http.StatusNotFound, apicode.ProjectNotFound)
		case form.later:
			requireListRefusal(t, target, response, http.StatusGone, apicode.PageTokenExpired)
		default:
			want := rig.open
			if form.blank || strings.Contains(form.query, "ref=") {
				want = nil
			}
			apitest.WantStatus(t, target, response, http.StatusOK)
			page := form.page(t, response)
			if keys := pageKeys(page); !slices.Equal(keys, want) {
				t.Errorf("GET %s lists %v, want %v, what its reader sees in the snapshot of the rows", target, keys, want)
			}
			if page.Total != nil && *page.Total != len(want) {
				t.Errorf("GET %s counts %d issues, want %d, what its reader sees in the snapshot of the rows", target, *page.Total, len(want))
			}
		}
	})
}

func TestTheIssueListsReadEveryRowInTheSnapshotOfTheirAccess(t *testing.T) {
	t.Parallel()
	rig := newOneSnapshotRig(t, "")
	eachOneSnapshotForm(t, rig, func(t *testing.T, form oneSnapshotForm, _, target string) {
		if form.blank {
			return
		}
		before := apitest.WantStatus(t, target, rig.bob(t, target, ""), http.StatusOK)
		if page := form.page(t, before); !slices.ContainsFunc(pageKeys(page), func(key string) bool { return strings.HasPrefix(key, "VAULT-") }) {
			t.Fatalf("GET %s lists no issue of VAULT: %s", target, before.Body.String())
		}
		known, status := "", http.StatusOK
		if form.known {
			known, status = before.Header().Get("ETag"), http.StatusNotModified
		}
		during := apitest.WantStatus(t, target, rig.bobWhileItCommits(t, target, known, theSnapshotsAccessRead, func() { rig.changeVault(t) }), status)
		if got, want := during.Header().Get("ETag"), before.Header().Get("ETag"); got != want || want == "" {
			t.Errorf("GET %s answers the ETag %s, want %s", target, got, want)
		}
		if got, want := during.Body.String(), before.Body.String(); status == http.StatusOK && got != want {
			t.Errorf("GET %s answers\n%s\nwant the rows of the snapshot that its access was read in\n%s", target, got, want)
		}
	})
}

func TestTheIssueListsReadPrioritiesByTheAccessOfTheirSnapshot(t *testing.T) {
	t.Parallel()
	const goal = "goal-of-the-company"
	rig := newOneSnapshotRig(t, "")
	apitest.CreateTestPriority(t, rig.writer, map[string]any{"id": goal, "title": "The title of the goal"}, "alice")
	apitest.WantStatus(t, "put the open issue under the goal", apitest.DispatchRequest(t, rig.writer, http.MethodPatch, "/api/v2/issues/"+rig.open[0],
		map[string]any{"advances": []string{goal}}, "alice"), http.StatusOK)
	testserver.SeedMember(t, rig.database, rig.deps, bobsEmail, "full", "OPEN")
	member := func(kind string) {
		apitest.SeedExec(t, rig.database, "make the reader a member of the kind "+kind, `update people set member_kind = $1 where email = $2`, kind, bobsEmail)
	}
	for _, list := range []string{everyVisibleIssue + "?project=OPEN", "/api/v2/projects/OPEN/issues"} {
		for _, query := range []string{"", "sort=created&", "key=OPEN-1&", "changed_after=0&", "continuation=true&"} {
			for filter, want := range map[string]struct{ full, limited []string }{goal: {full: rig.open}, "none": {limited: rig.open}} {
				target := apitest.WithQuery(list, query+"advances="+filter)
				t.Run(target, func(t *testing.T) {
					keys := func(response *httptest.ResponseRecorder) []string {
						return pageKeys(apitest.DecodeV2IssueListPage(t, apitest.WantStatus(t, target, response, http.StatusOK)))
					}
					if got := keys(rig.bob(t, target, "")); !slices.Equal(got, want.full) {
						t.Fatalf("GET %s lists %v to a full member, want %v", target, got, want.full)
					}
					response := rig.bobWhileItCommits(t, target, "", theRequestsAccessRead, func() { member("restricted") })
					member("full")
					if got := keys(response); !slices.Equal(got, want.limited) || strings.Contains(response.Body.String(), goal) {
						t.Errorf("GET %s lists %v, want %v and no priority, what a limited member sees in the snapshot of the rows: %s", target, got, want.limited, response.Body.String())
					}
				})
			}
		}
	}
}

func TestTheIssueListsJudgeRoutesByTheAccessOfTheirSnapshot(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	rig := newOneSnapshotRig(t, newFakeListenerServer(t, roster))
	roster.Set("ses_vault_keeper", "keeper")
	apitest.SeedSession(t, rig.database, "ses_vault_keeper", "VAULT")
	apitest.SeedExec(t, rig.database, "the keeper's route on each issue", `update issues set route = 'role:keeper'`)
	for _, list := range []string{everyVisibleIssue + "?project=OPEN", "/api/v2/projects/OPEN/issues"} {
		for _, query := range []string{
			"route_status=", "sort=created&route_status=", "key=OPEN-1&route_status=", "changed_after=0&route_status=",
			"continuation=true&route_status=", "claim=takeable&route_status=",
			"claim=takeable", "claim=takeable&key=OPEN-1", "claim=takeable&changed_after=0", "claim=takeable&continuation=true",
		} {
			t.Run(list+" "+query, func(t *testing.T) {
				states := []string{model.RouteLive, model.RouteNoHolder}
				if !strings.HasSuffix(query, "route_status=") {
					states = []string{""}
				}
				for _, state := range states {
					target := apitest.WithQuery(list, query+state)
					if state != model.RouteNoHolder {
						control := apitest.DecodeV2IssueListPage(t, apitest.WantStatus(t, target, rig.bob(t, target, ""), http.StatusOK))
						if len(control.Items) != 1 || control.Items[0].RouteHolder == nil {
							t.Fatalf("GET %s lists %+v, want the issue with the session that holds its route", target, control.Items)
						}
					}
					response := rig.bobWhileItCommits(t, target, "", theRequestsAccessRead, func() { testserver.MakeMessageProjectPrivate(t, rig.deps) })
					page := apitest.DecodeV2IssueListPage(t, apitest.WantStatus(t, target, response, http.StatusOK))
					if state == model.RouteLive {
						if len(page.Items) != 0 {
							t.Errorf("GET %s lists %v, want no issue: its reader sees no holder in the snapshot of the rows", target, pageKeys(page))
						}
						continue
					}
					if len(page.Items) != 1 || page.Items[0].RouteHolder != nil || page.Items[0].RouteStatus == nil || *page.Items[0].RouteStatus != model.RouteNoHolder {
						t.Errorf("GET %s answers %s, want the issue with no holder, as its reader sees it in the snapshot of the rows", target, response.Body.String())
					}
				}
			})
		}
	}
}
