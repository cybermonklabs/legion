//go:build testhooks

package issuelists_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
)

// TestAContinuedRouteStatusListAnswersAsThePlainOneWhileTheListenerJudgesNoRoute holds a first page
// with continuation=true and route_status to the same request without continuation=true, for each
// route status the listener has to judge, with the listener down and with it refilling. A list that
// holds no routed issue its reader may see is an empty page. A list that holds one is refused, and
// keeps no continuation.
func TestAContinuedRouteStatusListAnswersAsThePlainOneWhileTheListenerJudgesNoRoute(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	openIn := func(project string, count int) []string {
		t.Helper()
		var keys []string
		if err := database.Pool.QueryRow(ctx, `
			select array_agg(key order by number) from (
				select key, number from issues where project_key = $1 and closed_at is null order by number limit $2) i`,
			project, count).Scan(&keys); err != nil || len(keys) != count {
			t.Fatalf("read %d open issues of %s: %v (%d keys)", count, project, err, len(keys))
		}
		return keys
	}
	hidden, seen := openIn(corpus.PrivateProject, 2), openIn(corpus.PublicProject, 2)
	const hiddenLink, noLink = "example-org/roster#1", "example-org/roster#2"
	apitest.SeedExec(t, database, "leave no issue routed", `update issues set route = null`)
	apitest.SeedExec(t, database, "route one hidden issue", `update issues set route = 'role:sre' where key = $1`, hidden[0])
	apitest.SeedExec(t, database, "link a hidden issue", `
		insert into issue_external_links (issue_key, url, kind) values ($1, 'https://github.com/example-org/roster/issues/1', 'github_issue')`, hidden[0])

	roster := &apitest.FakeRoster{}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, Identity: apitest.HeaderIdentity(database), EnvoyURL: testserver.RosterListenerURL(t, roster), Clock: clocktest.Held(),
	})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = 0, 0

	answer := func(t *testing.T, target string) (string, *httptest.ResponseRecorder) {
		t.Helper()
		resp := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, corpus.Outsider)
		return fmt.Sprintf("%d Link=%q Retry-After=%q %s", resp.Code, resp.Header().Values("Link"), resp.Header().Get("Retry-After"), resp.Body), resp
	}
	kept := func(t *testing.T) (rows int) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select count(*) from issue_continuations`).Scan(&rows); err != nil {
			t.Fatalf("count the continuations: %v", err)
		}
		return rows
	}
	states := []struct {
		name string
		set  func(on bool)
		code string
	}{
		{"down", roster.Down.Store, "ENVOY_UNAVAILABLE"},
		{"refilling", roster.Refilling.Store, "ENVOY_REFILLING"},
	}
	project := "/api/v2/projects/" + corpus.PublicProject + "/issues?"
	missing := corpus.PrivateProject + "-999999"
	named := []string{
		"ref=" + hidden[0], "ref=" + hidden[1], "ref=" + url.QueryEscape(hiddenLink), "key=" + hidden[0] + "&ref=" + hidden[0],
		"ref=" + missing, "ref=" + url.QueryEscape(noLink), "key=" + missing + "&ref=" + missing, "ref=" + seen[1],
	}
	lists := []string{
		"/api/v2/issues?", project, "/api/v2/issues?key=" + seen[0] + "&key=" + seen[1] + "&", project + "ancestor=" + corpus.Root + "&",
		"/api/v2/issues?parent=" + corpus.Root + "&", "/api/v2/issues?sort=rank&",
	}
	for _, state := range states {
		for _, status := range []string{"live", "no_holder", "holder_unresponsive"} {
			t.Run(state.name+" "+status, func(t *testing.T) {
				state.set(true)
				defer state.set(false)
				routeStatus := "limit=1&route_status=" + status
				for _, issue := range named {
					target := "/api/v2/issues?" + routeStatus + "&" + issue
					plain, resp := answer(t, target)
					continued, _ := answer(t, target+"&continuation=true")
					if resp.Code != http.StatusOK || continued != plain {
						t.Errorf("%s answers\n%s\nwith continuation=true, want an empty page, as without it:\n%s", issue, continued, plain)
					}
				}
				for _, list := range lists {
					plain, resp := answer(t, list+routeStatus)
					continued, _ := answer(t, list+routeStatus+"&continuation=true")
					if resp.Code != http.StatusOK || continued != plain {
						t.Errorf("%s, which holds no routed issue, answers\n%s\nwith continuation=true, want an empty page, as without it:\n%s", list, continued, plain)
					}
				}
				if rows := kept(t); rows != 0 {
					t.Errorf("%d continuations are kept for empty pages, want none", rows)
				}
			})
		}
	}

	apitest.SeedExec(t, database, "route the readable issues", `update issues set route = 'role:sre' where key = any($1::text[])`, seen)
	for _, state := range states {
		t.Run(state.name+" with a routed issue", func(t *testing.T) {
			state.set(true)
			defer state.set(false)
			for _, list := range append([]string{"/api/v2/issues?ref=" + seen[0] + "&"}, lists...) {
				target := list + "limit=1&route_status=live"
				plain, _ := answer(t, target)
				continued, resp := answer(t, target+"&continuation=true")
				if code, _ := testserver.RefusalOf(t, resp); resp.Code != http.StatusServiceUnavailable || code != state.code || continued != plain {
					t.Errorf("%s answers\n%s\nwith continuation=true, want 503 %s, as without it:\n%s", list, continued, state.code, plain)
				}
			}
			if rows := kept(t); rows != 0 {
				t.Errorf("%d continuations are kept for refused lists, want none", rows)
			}
		})
	}
}

// TestARefOfAHiddenIssueReadsAsARefOfNothing holds ref= of an issue its reader may not read, by its
// key or by a GitHub link, with key= beside it or without, to a ref= of no issue: the same answer,
// an empty page of total 0, with and without continuation=true, from a listener that answers and
// from one that is down. Each of the two asks the listener once under route_status and never
// without it, so their time does not tell them apart. A number that links two issues, one by its
// issue address and one by its pull request address, names the readable one alone, and a reader who
// sees both projects reads each issue the ref= names.
func TestARefOfAHiddenIssueReadsAsARefOfNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(ctx, database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	openIssue := func(project string) (key string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select min(key) from issues where project_key = $1 and closed_at is null`, project).Scan(&key); err != nil {
			t.Fatalf("read an open issue of %s: %v", project, err)
		}
		return key
	}
	hidden, seen := openIssue(corpus.PrivateProject), openIssue(corpus.PublicProject)
	const live = "sre"
	apitest.SeedExec(t, database, "route both issues", `update issues set route = 'role:' || $1::text where key in ($2, $3)`, live, hidden, seen)
	apitest.SeedExec(t, database, "link one number to the hidden issue alone and one to both", `
		insert into issue_external_links (issue_key, url, kind) values
			($1, 'https://github.com/example-org/refs/issues/1', 'github_issue'),
			($1, 'https://github.com/example-org/refs/issues/2', 'github_issue'),
			($2, 'https://github.com/example-org/refs/pull/2', 'github_pr')`, hidden, seen)
	hiddenLink, bothLink, noLink := url.QueryEscape("example-org/refs#1"), url.QueryEscape("example-org/refs#2"), url.QueryEscape("example-org/refs#3")
	missing := corpus.PrivateProject + "-999999"

	roster := &apitest.FakeRoster{}
	roster.Set("ses_refs_live", live)
	apitest.SeedSession(t, database, "ses_refs_live", corpus.PublicProject)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: database, Identity: apitest.HeaderIdentity(database), EnvoyURL: testserver.RosterListenerURL(t, roster), Clock: clocktest.Held(),
	})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = 0, 0
	read := func(t *testing.T, login, query string) (resp *httptest.ResponseRecorder, lookups int32) {
		t.Helper()
		before := roster.Lookups.Load()
		resp = apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues?"+query, nil, login)
		if resp.Code != http.StatusOK || len(resp.Header().Values("Link")) > 0 {
			t.Fatalf("GET /api/v2/issues?%s as %s: status=%d Link=%q body=%s, want 200 and no link", query, login, resp.Code, resp.Header().Values("Link"), resp.Body)
		}
		return resp, roster.Lookups.Load() - before
	}

	for _, form := range []string{
		"", "&continuation=true", "&route_status=live", "&route_status=live&continuation=true",
		"&include=steps", "&include=steps&continuation=true", "&include=steps&route_status=live", "&include=steps&route_status=live&continuation=true",
		"&include=plan_facts", "&include=plan_facts&continuation=true",
	} {
		t.Run("limit=5"+form, func(t *testing.T) {
			calls := int32(0)
			if strings.Contains(form, "route_status=") {
				calls = 1
			}
			for _, pair := range []struct{ hidden, missing string }{
				{"ref=" + hidden, "ref=" + missing},
				{"ref=" + hiddenLink, "ref=" + noLink},
				{"key=" + hidden + "&ref=" + hidden, "key=" + missing + "&ref=" + missing},
				{"key=" + seen + "&ref=" + hidden, "key=" + seen + "&ref=" + missing},
			} {
				for _, down := range []bool{false, true} {
					roster.Down.Store(down)
					got, lookups := read(t, corpus.Outsider, "limit=5&"+pair.hidden+form)
					want, missed := read(t, corpus.Outsider, "limit=5&"+pair.missing+form)
					roster.Down.Store(false)
					page := apitest.DecodeV2IssueListPage(t, got)
					if len(page.Items) != 0 || page.Total == nil || *page.Total != 0 || got.Body.String() != want.Body.String() {
						t.Errorf("%s, the listener down: %t, answers\n%s\nwant an empty page of total 0, as %s answers:\n%s", pair.hidden, down, got.Body, pair.missing, want.Body)
					}
					if lookups != calls || missed != calls {
						t.Errorf("%s, the listener down: %t, asked the listener %d times and %s %d times, want %d each: a call more would tell the two apart by their time", pair.hidden, down, lookups, pair.missing, missed, calls)
					}
				}
			}
			for _, of := range []struct {
				login, ref string
				want       []string
			}{
				{corpus.Outsider, bothLink, []string{seen}},
				{corpus.Member, bothLink, slices.Sorted(slices.Values([]string{hidden, seen}))},
				{corpus.Member, hidden, []string{hidden}},
				{corpus.Member, hiddenLink, []string{hidden}},
			} {
				resp, _ := read(t, of.login, "limit=5&ref="+of.ref+form)
				page := apitest.DecodeV2IssueListPage(t, resp)
				if got := slices.Sorted(slices.Values(pageKeys(page))); !slices.Equal(got, of.want) || page.Total == nil || *page.Total != len(of.want) {
					t.Errorf("ref=%s as %s answers %v of total %v, want %v", of.ref, of.login, got, page.Total, of.want)
				}
			}
		})
	}
	t.Run("changed_after", func(t *testing.T) {
		got, _ := read(t, corpus.Outsider, "changed_after=0&ref="+hidden)
		want, _ := read(t, corpus.Outsider, "changed_after=0&ref="+missing)
		if got.Body.String() != want.Body.String() {
			t.Errorf("changed_after=0 with ref=%s answers\n%s\nwant what a ref= of no issue answers:\n%s", hidden, got.Body, want.Body)
		}
	})
}

// TestAContinuedListAnswersItsPagesWithRoutesUnknownWhereTheRosterCannotBeRead holds the pages of a
// continued list to what a page read without continuation=true answers where the listener does not
// say which sessions hold a route: 200, each routed issue's route_status unknown, and the link of the
// next page in its place. claim=takeable, which chooses its issues by that answer, is refused at its
// first page and keeps no continuation.
func TestAContinuedListAnswersItsPagesWithRoutesUnknownWhereTheRosterCannotBeRead(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	handler, database := testserver.RouteStatusServer(t, roster)
	keys := createRoutedIssues(t, handler, "LEG", 5)
	alice := signedInAs(handler, "alice")
	for _, state := range []struct {
		name string
		set  func(on bool)
		code apicode.Code
	}{
		{"down", roster.Down.Store, apicode.EnvoyUnavailable},
		{"refilling", roster.Refilling.Store, apicode.EnvoyRefilling},
	} {
		for _, list := range []string{"/api/v2/projects/LEG/issues", "/api/v2/issues?project=LEG", "/api/v2/projects/LEG/issues?priority=none"} {
			for _, from := range []int{0, 1} {
				target := apitest.WithQuery(list, "limit=2&continuation=true")
				var read []string
				for page := range 3 {
					state.set(page >= from)
					resp := alice(t, target)
					if resp.Code != http.StatusOK {
						t.Fatalf("page %d of %s, the listener %s from page %d on, answers %d %s, want 200", page, list, state.name, from, resp.Code, resp.Body)
					}
					for _, item := range apitest.DecodeV2IssueListPage(t, resp).Items {
						read = append(read, item.Key)
						if unknown := item.RouteStatus != nil && *item.RouteStatus == model.RouteUnknown; unknown != (page >= from) {
							t.Errorf("page %d of %s, the listener %s from page %d on, gives %s the route status %v", page, list, state.name, from, item.Key, item.RouteStatus)
						}
					}
					if linked := hasNextLink(resp); linked != (page < 2) {
						t.Fatalf("page %d of %s, the listener %s from page %d on, has a next link: %t, want %t", page, list, state.name, from, linked, page < 2)
					}
					if page < 2 {
						target, _ = apitest.NextTargetOf(t, resp)
					}
				}
				if !slices.Equal(slices.Sorted(slices.Values(read)), slices.Sorted(slices.Values(keys))) {
					t.Errorf("%s, the listener %s from page %d on, walks the issues %v, want each of %v once", list, state.name, from, read, keys)
				}
			}
		}
		apitest.SeedExec(t, database, "keep no continuation", `delete from issue_continuations`)
		state.set(true)
		claimed := "/api/v2/projects/LEG/issues?claim=takeable&limit=2&continuation=true"
		requireListRefusal(t, claimed, alice(t, claimed), http.StatusServiceUnavailable, state.code)
		var kept int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from issue_continuations`).Scan(&kept); err != nil || kept != 0 {
			t.Errorf("%s with the listener %s keeps %d continuations (%v), want none", claimed, state.name, kept, err)
		}
		state.set(false)
	}
}
