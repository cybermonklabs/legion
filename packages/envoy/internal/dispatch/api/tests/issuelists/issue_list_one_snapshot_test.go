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
	if strings.Contains(data.SQL, accessRead) && c.before.Add(-1) >= 0 {
		return ctx
	}
	return c.CommitBetweenReads.TraceQueryStart(ctx, conn, data)
}

const accessRead, checkInFilterRead = access.Marker + "VisibleProjectsSQL", "from check_ins ci where ci.session_id = $1"

const (
	theRequestsAccessRead = iota
	theSnapshotsAccessRead
)

const everyVisibleIssue, issuesOfVault = "/api/v2/issues", "/api/v2/projects/VAULT/issues"

const bobsEmail = "bob@example.com"

const checkedSession, otherSession = "ses_checked", "ses_other"

type oneSnapshotRig struct {
	database       *store.Store
	deps           core.Deps
	reader, writer http.Handler
	commits        *commitAfterAccessRead
	vault, open    []string
	assigned       int
}

func newOneSnapshotRig(t *testing.T, envoyURL, commitsBehind string) *oneSnapshotRig {
	t.Helper()
	rig := &oneSnapshotRig{
		database: storetest.Open(t),
		commits:  &commitAfterAccessRead{CommitBetweenReads: storetest.NewCommitBetweenReads(commitsBehind)},
	}
	rig.reader, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, rig.database, rig.commits), EnvoyURL: envoyURL})
	rig.writer, _, rig.deps = testserver.NewTestServer(t, testserver.TestServerOptions{Store: rig.database})
	rig.vault, rig.open = createRoutedIssues(t, rig.writer, "VAULT", 3), createRoutedIssues(t, rig.writer, "OPEN", 1)
	apitest.SeedPeople(t, rig.database, "first@example.test", "second@example.test")
	rig.assignAnew(t)
	for _, key := range slices.Concat(rig.vault, rig.open) {
		apitest.CreateThreadComment(t, rig.writer, key, map[string]any{"body": "Report here."}, "alice")
	}
	apitest.SeedExec(t, rig.database, "a check-in on each issue", `insert into check_ins
		(issue_key, thread_id, owner_login, session_id, prompt, interval_hours, state, anchor_at, created_at, updated_at)
		select issue_key, id, 'alice', $1, 'Report here.', 2, 'active', now(), now(), now() from comments`, checkedSession)
	rig.moveOneCheckIn(t, otherSession)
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

func (rig *oneSnapshotRig) moveOneCheckIn(t *testing.T, session string) {
	t.Helper()
	apitest.SeedExec(t, rig.database, "move a check-in of VAULT to "+session, `update check_ins set session_id = $2 where issue_key = $1`, rig.vault[1], session)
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
		t.Fatalf("GET %s read access %d times or fewer, or sent no read that the commit stands behind, so nothing was committed after the read of its snapshot", target, after)
	}
	apitest.SeedExec(t, rig.database, "every project public again", `update projects set visibility = 'public' where visibility <> 'public'`)
	rig.moveOneCheckIn(t, otherSession)
	return response
}

func (rig *oneSnapshotRig) changeVault(t *testing.T) {
	t.Helper()
	rig.assignAnew(t)
	rig.moveOneCheckIn(t, checkedSession)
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
	{name: "by check-in", query: "check_in=" + checkedSession},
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
	rig := newOneSnapshotRig(t, "", accessRead)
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
	rig := newOneSnapshotRig(t, "", accessRead)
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

func TestTheIssueListsReadTheCheckInFilterInTheSnapshotOfTheirRows(t *testing.T) {
	t.Parallel()
	rig := newOneSnapshotRig(t, "", checkInFilterRead)
	for _, list := range []string{everyVisibleIssue, issuesOfVault} {
		target := list + "?check_in=" + checkedSession
		before := apitest.WantStatus(t, target, rig.bob(t, target, ""), http.StatusOK)
		if keys := pageKeys(apitest.DecodeV2IssueListPage(t, before)); !slices.Contains(keys, rig.vault[0]) || slices.Contains(keys, rig.vault[1]) {
			t.Fatalf("GET %s lists %v, want %s and not %s", target, keys, rig.vault[0], rig.vault[1])
		}
		during := rig.bobWhileItCommits(t, target, "", theRequestsAccessRead, func() { rig.changeVault(t) })
		if during.Code != http.StatusOK || during.Body.String() != before.Body.String() {
			t.Errorf("GET %s answers %d\n%s\nwant the rows of the snapshot that its check-ins were read in\n%s", target, during.Code, during.Body, before.Body)
		}
	}
}

func TestTheIssueListsReadPrioritiesByTheAccessOfTheirSnapshot(t *testing.T) {
	t.Parallel()
	const goal = "goal-of-the-company"
	rig := newOneSnapshotRig(t, "", accessRead)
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
	const keeper, planner = "ses_vault_keeper", "ses_open_planner"
	roster := &apitest.FakeRoster{}
	rig := newOneSnapshotRig(t, newFakeListenerServer(t, roster), accessRead)
	roster.Set(keeper, "keeper")
	apitest.SeedSession(t, rig.database, keeper, "VAULT")
	roster.Set(planner, "legion-vault-planner")
	apitest.SeedSession(t, rig.database, planner, "OPEN")
	openLists := []string{everyVisibleIssue + "?project=OPEN", "/api/v2/projects/OPEN/issues"}
	for _, route := range []string{"role:keeper", "role:legion-vault-planner"} {
		apitest.SeedExec(t, rig.database, "the route "+route+" on each issue", `update issues set route = $1`, route)
		for _, list := range openLists {
			for _, query := range []string{
				"route_status=", "sort=created&route_status=", "key=OPEN-1&route_status=", "changed_after=0&route_status=",
				"continuation=true&route_status=", "claim=takeable&route_status=",
				"claim=takeable", "claim=takeable&key=OPEN-1", "claim=takeable&changed_after=0", "claim=takeable&continuation=true",
			} {
				t.Run(list+" "+query+" "+route, func(t *testing.T) {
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

	apitest.CreateListedIssues(t, rig.writer, "DEEP", 1)
	apitest.CreateIssue(t, rig.writer, map[string]any{"project": "OPEN", "title": "A second open issue", "force": true}, "alice")
	apitest.SeedExec(t, rig.database, "the keeper's route and claim on each open issue", `update issues
		set route = 'role:keeper', claimed_by = jsonb_build_object('kind', 'session', 'id', $1::text), claimed_at = now() where project_key = 'OPEN'`, keeper)
	apitest.SeedExec(t, rig.database, "the reader's pins", `insert into user_issue_state (login, issue_key, pinned)
		select $1, key, true from issues where project_key = 'OPEN' on conflict (login, issue_key) do update set pinned = true`, model.CanonicalLogin(bobsEmail))
	holders := func(t *testing.T, target string, response *httptest.ResponseRecorder) []string {
		t.Helper()
		page := apitest.DecodeV2IssueListPage(t, apitest.WantStatus(t, target, response, http.StatusOK))
		if len(page.Items) == 0 {
			t.Fatalf("GET %s lists no issue", target)
		}
		var named []string
		for _, item := range page.Items {
			route, claim := "nobody", "no state"
			if item.RouteHolder != nil {
				route = *item.RouteHolder
			}
			if item.ClaimLiveness != nil && item.ClaimLiveness.HolderState != nil {
				claim = *item.ClaimLiveness.HolderState
			}
			named = append(named, "route "+route+", claim "+claim)
		}
		return slices.Compact(named)
	}
	const laterPage = "continuation=true&limit=1"
	shown, hidden := []string{"route " + keeper + ", claim live"}, []string{"route nobody, claim " + model.ClaimHolderUnknown}
	for _, list := range openLists {
		for _, query := range []string{
			"", "sort=created", "offset=0&limit=200", "include=steps,plan_facts", "pinned=true", "key=OPEN-1", "ref=OPEN-1",
			"check_in=" + checkedSession, "changed_after=0", "continuation=true", laterPage,
		} {
			if list != openLists[0] && strings.HasPrefix(query, "ref=") {
				continue
			}
			t.Run(list+" holders "+query, func(t *testing.T) {
				for _, commit := range []struct {
					when  string
					after int32
					want  []string
				}{
					{"before the snapshot", theRequestsAccessRead, hidden},
					{"after the snapshot's read of access", theSnapshotsAccessRead, shown},
				} {
					testserver.MakeProjectPrivate(t, rig.database, rig.deps, "DEEP")
					target := apitest.WithQuery(list, query)
					if query == laterPage {
						target, _ = apitest.NextTargetOf(t, rig.bob(t, target, ""))
					}
					if got := holders(t, target, rig.bob(t, target, "")); !slices.Equal(got, shown) {
						t.Fatalf("GET %s shows %q, want %q", target, got, shown)
					}
					response := rig.bobWhileItCommits(t, target, "", commit.after, func() {
						apitest.SeedExec(t, rig.database, "the keeper works in DEEP", `insert into session_projects (session_id, project_key) values ($1, 'DEEP')`, keeper)
					})
					apitest.SeedExec(t, rig.database, "the keeper no longer works in DEEP", `delete from session_projects where session_id = $1 and project_key = 'DEEP'`, keeper)
					if got := holders(t, target, response); !slices.Equal(got, commit.want) {
						t.Errorf("GET %s, the keeper placed in DEEP %s, shows %q, want %q", target, commit.when, got, commit.want)
					}
				}
			})
		}
	}
}

func TestTheIssueListsPickTakeableClaimsByTheAccessOfTheirSnapshot(t *testing.T) {
	t.Parallel()
	const agent = "ses_named_by_the_reader"
	roster := &apitest.FakeRoster{}
	rig := newOneSnapshotRig(t, newFakeListenerServer(t, roster), accessRead)
	roster.Set(agent, "named")
	apitest.SeedSession(t, rig.database, agent, "OPEN")
	apitest.SeedExec(t, rig.database, "only the reader's token names the agent", `update agent_sessions set person = $2 where id = $1`, agent, model.CanonicalLogin(bobsEmail))
	apitest.SeedExec(t, rig.database, "the agent claims each open issue", `update issues
		set claimed_by = jsonb_build_object('kind', 'session', 'id', $1::text), claimed_at = now() where project_key = 'OPEN'`, agent)
	testserver.SeedMember(t, rig.database, rig.deps, bobsEmail, "full", "OPEN")
	member := func(kind string) {
		apitest.SeedExec(t, rig.database, "make the reader a member of the kind "+kind, `update people set member_kind = $1 where email = $2`, kind, bobsEmail)
	}
	for _, list := range []string{everyVisibleIssue + "?project=OPEN", "/api/v2/projects/OPEN/issues"} {
		for _, query := range []string{"", "sort=created&", "key=OPEN-1&", "changed_after=0&", "continuation=true&"} {
			target := apitest.WithQuery(list, query+"claim=takeable")
			t.Run(target, func(t *testing.T) {
				if got := pageKeys(apitest.DecodeV2IssueListPage(t, apitest.WantStatus(t, target, rig.bob(t, target, ""), http.StatusOK))); len(got) != 0 {
					t.Fatalf("GET %s lists %v to a full member, want nothing: a live agent holds each claim", target, got)
				}
				response := rig.bobWhileItCommits(t, target, "", theRequestsAccessRead, func() { member("restricted") })
				member("full")
				if got := pageKeys(apitest.DecodeV2IssueListPage(t, apitest.WantStatus(t, target, response, http.StatusOK))); !slices.Equal(got, rig.open) {
					t.Errorf("GET %s lists %v, want %v, whose claims a limited member can take in the snapshot of the rows: %s", target, got, rig.open, response.Body.String())
				}
			})
		}
	}
}
