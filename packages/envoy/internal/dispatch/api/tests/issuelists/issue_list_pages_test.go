//go:build testhooks

package issuelists_test

import (
	"cmp"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/issuelistseed"
	"golang.org/x/sync/errgroup"
)

// TestEveryV2IssueListTextBehindAPlaceReadsTheRestOfItsList holds the texts that read a page behind
// the place of a row to the texts of the whole list, which
// TestEveryV2IssueListAnswersOnlyTheIssuesItsReaderMayRead holds to the stored issues: for a member of
// the private project, in each order that goes up. The pages that next names hold the keys of the whole
// list in its order, and each counts the whole list. limit=0 counts it too. Each text that the builder
// writes for such a page is sent.
func TestEveryV2IssueListTextBehindAPlaceReadsTheRestOfItsList(t *testing.T) {
	t.Parallel()
	everyTextBehindAPlaceIsSent(t, readBehindAPlace(t, asMember, "status", "rank", "created", "closed_at"), "status", "rank", "created", "closed_at")
}

// TestEveryV2IssueListTextBehindAPlaceReadsTheRestOfItsListDown holds the same in each order that goes
// down.
func TestEveryV2IssueListTextBehindAPlaceReadsTheRestOfItsListDown(t *testing.T) {
	t.Parallel()
	everyTextBehindAPlaceIsSent(t, readBehindAPlace(t, asMember, "-status", "-rank", "-created", "-closed_at"), "-status", "-rank", "-created", "-closed_at")
}

// TestAnOutsidersV2IssueListBehindAPlaceIsTheRestOfTheirList holds the pages of a person who does not
// see the private project to that person's whole list.
func TestAnOutsidersV2IssueListBehindAPlaceIsTheRestOfTheirList(t *testing.T) {
	t.Parallel()
	readBehindAPlace(t, asOutsider, "status", "created", "closed_at")
}

func asMember(corpus issuelistseed.Corpus) string { return corpus.Member }

func asOutsider(corpus issuelistseed.Corpus) string { return corpus.Outsider }

type readLists struct {
	served any
	sent   *storetest.SentStatements
}

func readBehindAPlace(t *testing.T, reader func(issuelistseed.Corpus) string, orders ...string) readLists {
	t.Helper()
	roster := &apitest.FakeRoster{}
	listenerURL := newFakeListenerServer(t, roster)
	database, corpus := openSeededCorpus(t, issuelistseed.TinyAccessTree)
	sent := &storetest.SentStatements{}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: storetest.SentStore(t, database, sent), EnvoyURL: listenerURL})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(rig.Served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(rig.Served))) = 0, 0
	apitest.SeedExec(t, database, "a route on each open issue", `update issues set route = 'role:pages-live' where closed_at is null`)
	login := reader(corpus)
	apitest.SeedExec(t, database, "a pin of "+login+" on each issue", `
		insert into user_issue_state (login, issue_key, pinned) select $1, key, true from issues
		on conflict (login, issue_key) do update set pinned = true`, login)
	roster.Set("ses_pages_live", "pages-live")
	apitest.SeedSession(t, database, "ses_pages_live", corpus.PublicProject)

	issues := apitest.LoadStoredIssues(t, database)
	seedPlansOf(t, database, slices.Collect(maps.Keys(issues)))
	named := url.Values{}
	for _, project := range []string{corpus.PublicProject, corpus.PrivateProject} {
		found := 0
		for _, key := range slices.Sorted(maps.Keys(oracleSubtree(issues, corpus.Root))) {
			if issues[key].Project == project && found < 3 {
				named.Add("key", key)
				found++
			}
		}
		if found < 2 {
			t.Fatalf("the corpus holds %d issues of %s under %s, want two at least", found, project, corpus.Root)
		}
	}
	keys, under := named.Encode(), "ancestor="+corpus.Root
	both := url.Values{"project": {corpus.PublicProject, corpus.PrivateProject}}.Encode()
	everyPriority := "priority=0&priority=1&priority=2&priority=3"

	var targets []string
	for _, scope := range []string{"", both, "project=" + corpus.PrivateProject, "project=" + corpus.PublicProject} {
		for _, filter := range []string{"", "open=true", "pinned=true", "claim=unclaimed", "route_status=live", everyPriority} {
			targets = append(targets, strings.Trim(scope+"&"+filter, "&"))
		}
	}
	for _, set := range []string{keys, under, under + "&" + keys} {
		targets = append(targets, set, set+"&pinned=true", set+"&route_status=live")
	}
	targets = append(targets, "planned_or_rated=true", "planned_or_rated=true&route_status=live", "planned_or_rated=true&pinned=true&"+under+"&"+keys)
	for _, drops := range []bool{false, true} {
		(*api.ServerPrioritySideForTest(rig.Served)) = core.PrioritySideKeepForTest
		if drops {
			(*api.ServerPrioritySideForTest(rig.Served)) = core.PrioritySideDropForTest
		}
		t.Run("priorities dropped "+strconv.FormatBool(drops), func(t *testing.T) {
			var readers errgroup.Group
			readers.SetLimit(8)
			for _, filters := range targets {
				if drops && !strings.Contains(filters, everyPriority) {
					continue
				}
				readers.Go(func() error {
					t.Run(cmp.Or(filters, "every issue"), func(t *testing.T) {
						send := func(target string) *httptest.ResponseRecorder {
							return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, login)
						}
						for index, sort := range orders {
							target := apitest.WithQuery("/api/v2/issues", strings.Trim(filters+"&sort="+sort, "&"))
							whole, total := apitest.FetchAllV2IssuePages(t, send, target, 250)
							want := make([]string, len(whole))
							for index, item := range whole {
								want[index] = item.Key
							}
							limit := min(max((total+1)/2, 1), 250)
							if got := apitest.FollowV2IssuePages(t, send, apitest.WithQuery(target, "limit="+strconv.Itoa(limit)), total); !slices.Equal(got, want) {
								t.Errorf("%s as %s: the pages at limit %d hold %v, want %v", target, login, limit, got, want)
							}
							if index > 0 {
								continue
							}
							if none := apitest.DecodeV2IssueListPage(t, send(apitest.WithQuery(target, "limit=0"))); len(none.Items) != 0 || none.Next != nil || none.Limit != 0 || none.Total == nil || *none.Total != total {
								t.Errorf("%s as %s at limit=0 answers %+v, want the total %d alone", target, login, none, total)
							}
						}
					})
					return nil
				})
			}
			_ = readers.Wait()
		})
	}

	return readLists{served: rig.Served, sent: sent}
}

func everyTextBehindAPlaceIsSent(t *testing.T, read readLists, orders ...string) {
	t.Helper()
	ran := map[string]bool{}
	for _, statement := range read.sent.Statements() {
		ran[statement.SQL] = true
	}
	behind := 0
	for name, text := range apitest.BuiltV2IssueListTexts(read.served) {
		whole, isBehind := strings.CutSuffix(name, "_behind")
		if !isBehind || !slices.Contains(orders, orderOfText(whole)) {
			continue
		}
		behind++
		if !ran[text] {
			t.Errorf("no page sent the text %s", name)
		}
	}
	if behind == 0 {
		t.Errorf("the builder names no text that reads behind a place in the orders %v", orders)
	}
}

func orderOfText(name string) string {
	for suffix, order := range map[string]string{"rank": "rank", "created": "created", "status": "status", "closed": "closed_at"} {
		if strings.HasSuffix(name, "_"+suffix+"_desc") {
			return "-" + order
		}
		if strings.HasSuffix(name, "_"+suffix) {
			return order
		}
	}
	return "status"
}

func seedIssuePages(t *testing.T) func(target string) *httptest.ResponseRecorder {
	t.Helper()
	handler := testserver.NewTestHandler(t)
	apitest.CreateTestProject(t, handler, "PAGE")
	create := func(title string, parent any) string {
		t.Helper()
		return apitest.CreateIssue(t, handler, map[string]any{"project": "PAGE", "title": title, "parent": parent, "force": true}, "alice").Key
	}
	for index, parent := range []any{nil, "PAGE-1", "PAGE-1", "PAGE-1", nil, "PAGE-5", "PAGE-5"} {
		if key, want := create("Page row "+strconv.Itoa(index+1), parent), "PAGE-"+strconv.Itoa(index+1); key != want {
			t.Fatalf("the fixture's issue is %s, want %s", key, want)
		}
	}
	return func(target string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	}
}

func issuePage(t *testing.T, send func(string) *httptest.ResponseRecorder, target string, keys ...string) apitest.V2IssueListTestPage {
	t.Helper()
	response := send(target)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	page := apitest.DecodeV2IssueListPage(t, response)
	got := make([]string, len(page.Items))
	for index, item := range page.Items {
		got[index] = item.Key
	}
	if !slices.Equal(got, keys) {
		t.Fatalf("GET %s lists %v, want %v", target, got, keys)
	}
	return page
}

func nextOf(t *testing.T, page apitest.V2IssueListTestPage) string {
	t.Helper()
	if page.Next == nil {
		t.Fatalf("the page names no next one: %+v", page)
	}
	return *page.Next
}

// TestAnIssueListsPageTokenFitsItsOwnQueryAlone holds the token of one issue list's page to the
// filters, the order and the path that made it. It fits another limit.
func TestAnIssueListsPageTokenFitsItsOwnQueryAlone(t *testing.T) {
	t.Parallel()
	send := seedIssuePages(t)
	next := nextOf(t, issuePage(t, send, "/api/v2/issues?parent=PAGE-1&sort=created&limit=1", "PAGE-2"))
	if last := issuePage(t, send, strings.Replace(next, "limit=1", "limit=5", 1), "PAGE-3", "PAGE-4"); last.Next != nil || last.Limit != 5 {
		t.Errorf("the last page names the next page %v at limit %d, want none at 5", last.Next, last.Limit)
	}
	ranked := nextOf(t, issuePage(t, send, "/api/v2/issues?parent=PAGE-1&sort=delivery_rank&limit=1", "PAGE-2"))
	kept := nextOf(t, issuePage(t, send, "/api/v2/issues?parent=PAGE-1&sort=created&limit=1&continuation=true", "PAGE-2"))
	for target, want := range map[string]apicode.Code{
		strings.Replace(next, "parent=PAGE-1", "parent=PAGE-5", 1): apicode.PageTokenFilters,
		next + "&status=todo":                                                      apicode.PageTokenFilters,
		next + "&planned_or_rated=true":                                            apicode.PageTokenFilters,
		next + "&continuation=true":                                                apicode.PageTokenFilters,
		strings.Replace(next, "sort=created", "sort=-created", 1):                  apicode.PageTokenFilters,
		strings.Replace(next, "sort=created", "sort=rank", 1):                      apicode.PageTokenFilters,
		strings.Replace(next, "sort=created", "sort=delivery_rank", 1):             apicode.PageTokenFilters,
		strings.Replace(ranked, "sort=delivery_rank", "sort=-delivery_rank", 1):    apicode.PageTokenFilters,
		strings.Replace(ranked, "sort=delivery_rank", "sort=rank", 1):              apicode.PageTokenFilters,
		strings.Replace(kept, "sort=created", "sort=delivery_rank", 1):             apicode.PageTokenFilters,
		strings.Replace(next, "/api/v2/issues", "/api/v2/projects/PAGE/issues", 1): apicode.PageTokenInvalid,
		next + "x":         apicode.PageTokenInvalid,
		next + "&offset=0": apicode.PageTokenOffset,
	} {
		apitest.RequireRefused(t, send(target), http.StatusBadRequest, want.Name())
	}
}

// TestAnIssueListPagedByOffsetNamesItsNextPageByPlace holds a reader that still sends offset: its page
// is the one it was, and next goes on behind the page's last issue, without the offset.
func TestAnIssueListPagedByOffsetNamesItsNextPageByPlace(t *testing.T) {
	t.Parallel()
	send := seedIssuePages(t)
	response := send("/api/v2/issues?parent=PAGE-1&sort=created&limit=1&offset=1")
	if link := response.Header().Get("Link"); link != "" {
		t.Errorf("the page carries the Link %q of a continued list", link)
	}
	page := issuePage(t, send, "/api/v2/issues?parent=PAGE-1&sort=created&limit=1&offset=1", "PAGE-3")
	next := nextOf(t, page)
	if page.Offset != 1 || strings.Contains(next, "offset=") {
		t.Errorf("the page at offset 1 answers offset %d and names %s, want its own offset, and none in next", page.Offset, next)
	}
	if last := issuePage(t, send, next, "PAGE-4"); last.Next != nil || last.Offset != 0 || last.Total == nil || *last.Total != 3 {
		t.Errorf("the page behind PAGE-3 is %+v, want the last of 3 at offset 0", last)
	}
}

// TestLimitZeroIsRefusedWhereAnIssueListsPageIsNoPlace holds limit=0 to the lists that it counts: the
// changes after an event have no total, and a continued list keeps the keys behind a page that it answers.
func TestLimitZeroIsRefusedWhereAnIssueListsPageIsNoPlace(t *testing.T) {
	t.Parallel()
	send := seedIssuePages(t)
	kept := nextOf(t, issuePage(t, send, "/api/v2/issues?parent=PAGE-1&sort=created&limit=1&continuation=true", "PAGE-2"))
	issuePage(t, send, kept, "PAGE-3")
	for _, target := range []string{
		"/api/v2/issues?changed_after=0&limit=0", "/api/v2/issues?continuation=true&limit=0", strings.Replace(kept, "limit=1", "limit=0", 1),
	} {
		apitest.RequireRefused(t, send(target), http.StatusBadRequest, apicode.InvalidLimit.Name())
	}
}

// TestTheChangesOfAnIssueListAreReadByItsNextPages holds next on a page read with changed_after: it
// names the cursor that the page states while more issues changed after it, and is null once the page
// states that none did.
func TestTheChangesOfAnIssueListAreReadByItsNextPages(t *testing.T) {
	t.Parallel()
	send := seedIssuePages(t)
	read := map[string]int{}
	target := "/api/v2/issues?changed_after=0&limit=2"
	for pages := 0; ; pages++ {
		if pages > 8 {
			t.Fatalf("the changes of 7 issues at limit 2 have no last page: %v", read)
		}
		page := decodeChangedAfterPage(t, send(target))
		for _, item := range page.Items {
			read[item.Key]++
		}
		if (page.Next == nil) != page.ChangedComplete {
			t.Fatalf("GET %s: changed_complete is %t, and next is %v", target, page.ChangedComplete, page.Next)
		}
		if page.Next == nil {
			break
		}
		next, err := url.Parse(*page.Next)
		if err != nil {
			t.Fatal(err)
		}
		if cursor := next.Query().Get("changed_after"); cursor != strconv.FormatInt(page.ChangedThrough, 10) {
			t.Errorf("GET %s: next is %s, want the page's changed_through %d", target, *page.Next, page.ChangedThrough)
		}
		target = *page.Next
	}
	for number := 1; number <= 7; number++ {
		if key := "PAGE-" + strconv.Itoa(number); read[key] != 1 {
			t.Errorf("the pages list %s %d times, want once: %v", key, read[key], read)
		}
	}
}
