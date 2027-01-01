//go:build testhooks

package issuelists_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/continuation"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/issuelistseed"
)

// TestALaterPageNeedsEveryProjectItsFirstPagesReaderSaw reads continued lists of AccessTree as one
// person signed in, who sees both projects, and then sends their links with a token of the same
// person that does not see the private one. On both routes the list is read with no filter and with
// a filter that names an issue of the private project (parent=, ancestor=), reaches its issues
// through one (advances=), or turns on whether the reader sees an issue's parent (roots=true).
// parent= is also read beside route_status=, whose keys a statement of its own keeps. Where the
// token's own list of the same query is another, the kept one would tell it of the private
// project's issues.
//
// Every later page the token asks for, of every one of these lists, answers one and the same 410
// that names no project, wherever its place lies and whatever its filters or its route: at the next
// place, at the list's last, at its end, past its end, with a filter changed, and on the other of the
// two routes. So no answer tells a list from another, nor its length. The person signed in then reads
// that same list to its end, and goes on with each list that the token began, since it sees all that
// the token saw. The token reads on a parent= list while that issue's project is public, and is
// refused alike once it turns private.
func TestALaterPageNeedsEveryProjectItsFirstPagesReaderSaw(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	listenerURL := testserver.RosterListenerURL(t, roster)
	database := storetest.Open(t)
	corpus, err := issuelistseed.Seed(t.Context(), database.Pool, issuelistseed.AccessTree)
	if err != nil {
		t.Fatalf("seed AccessTree: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		update issues set route = $1, closed_at = null, status = case when closed_at is null then status else 'todo' end
	`, "role:"+continuationLiveRole); err != nil {
		t.Fatalf("route and open each issue, since route_status= lists the open ones: %v", err)
	}
	roster.Set("ses_continuation_live", continuationLiveRole)
	apitest.SeedSession(t, database, "ses_continuation_live", corpus.PublicProject)
	handler := newContinuationRig(t, database, listenerURL).handler
	minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "a reader of the public project", "scopes": []string{model.ScopePerson}, "projects": []string{corpus.PublicProject},
	}, corpus.Member)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint %s's token for %s: status=%d body=%s", corpus.Member, corpus.PublicProject, minted.Code, minted.Body.String())
	}
	signedIn := signedInAs(handler, corpus.Member)
	narrower := bearing(handler, apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token, "192.0.2.30:40000", "continuation-test/narrower-token")

	readPage := func(t *testing.T, send pageSender, target string) (*httptest.ResponseRecorder, apitest.V2IssueListTestPage) {
		t.Helper()
		resp := send(t, target)
		if resp.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, resp.Code, resp.Body.String())
		}
		return resp, apitest.DecodeV2IssueListPage(t, resp)
	}
	publicPath := "/api/v2/projects/" + corpus.PublicProject + "/issues"
	var answer string
	requireRefusedAtEveryPlace := func(t *testing.T, next string, token continuation.Token, total int) {
		t.Helper()
		at := func(place int) string {
			return withToken(t, next, token, continuation.Token{ID: token.ID, Place: uint32(place), Expires: token.Expires})
		}
		path, query, _ := strings.Cut(next, "?")
		otherPath := publicPath
		if path == publicPath {
			otherPath = "/api/v2/issues"
		}
		for _, page := range []struct{ what, target string }{
			{"the next page", next},
			{"the last page", at(total - 1)},
			{"a page at the list's end", at(total)},
			{"a page past the list's end", at(total + 1000)},
			{"the next page with a filter changed", targetWith(t, next, "status", "done")},
			{"the next page on the other route", otherPath + "?" + query},
		} {
			later := narrower(t, page.target)
			requireListRefusal(t, page.what+" as the narrower token", later, http.StatusGone, apicode.PageTokenExpired)
			if answer == "" {
				answer = later.Body.String()
			}
			if later.Body.String() != answer || strings.Contains(answer, corpus.PrivateProject) {
				t.Errorf("%s answers %s, want what every refused page answers, %s, without %s", page.what, later.Body.String(), answer, corpus.PrivateProject)
			}
		}
	}
	for _, route := range []string{"/api/v2/issues", publicPath} {
		for _, query := range []string{
			"limit=250",
			"parent=" + corpus.HiddenMiddle + "&limit=1",
			"parent=" + corpus.HiddenMiddle + "&route_status=" + model.RouteLive + "&limit=1",
			"ancestor=" + corpus.HiddenMiddle + "&limit=20",
			"advances=access-03&limit=20",
			"roots=true&limit=1",
		} {
			t.Run(route+"?"+query, func(t *testing.T) {
				first := route + "?" + query + "&continuation=true"
				resp, page := readPage(t, signedIn, first)
				total := *page.Total
				ownIsAnother := route != publicPath || query != "limit=250"
				ownResp, own := readPage(t, narrower, first)
				if (*own.Total != total) != ownIsAnother {
					t.Fatalf("control: the narrower token's own list holds %d issues and the kept one %d, want them to differ: %t", *own.Total, total, ownIsAnother)
				}
				if len(own.Items) < *own.Total {
					ownNext, _ := apitest.NextTargetOf(t, ownResp)
					readPage(t, signedIn, ownNext)
				}
				next, token := apitest.NextTargetOf(t, resp)
				requireRefusedAtEveryPlace(t, next, token, total)

				read := pageKeys(page)
				for hasNextLink(resp) {
					target, _ := apitest.NextTargetOf(t, resp)
					resp, page = readPage(t, signedIn, target)
					read = append(read, pageKeys(page)...)
				}
				if kept := readStoredContinuation(t, database, token.ID).keptKeys(); !slices.Equal(read, kept) {
					t.Errorf("the person signed in reads %v of the list the token was refused, want the whole kept list %v", read, kept)
				}
			})
		}
	}

	for _, route := range []string{"/api/v2/issues", publicPath} {
		t.Run("the filter's project turns private after the first page of "+route, func(t *testing.T) {
			apitest.SeedExec(t, database, "make the private project public", `update projects set visibility = 'public' where key = $1`, corpus.PrivateProject)
			resp, page := readPage(t, signedIn, route+"?parent="+corpus.HiddenMiddle+"&limit=1&continuation=true")
			next, token := apitest.NextTargetOf(t, resp)
			readPage(t, narrower, next)
			apitest.SeedExec(t, database, "make it private again", `update projects set visibility = 'private' where key = $1`, corpus.PrivateProject)
			requireRefusedAtEveryPlace(t, next, token, *page.Total)
			readPage(t, signedIn, next)
		})
	}
}

// TestALaterPageWithoutItsListsFilterTellsNoLength reads each list whose filter needs the person
// scope (pinned=true, unread=true) as a person signed in, and then sends its page_token without the
// filter by a token of the same person that sees the same projects and lacks the scope. The token is
// refused the filter itself with 403, and without it every place answers one and the same 400
// PAGE_TOKEN_FILTERS, inside the list, at its end and past its end: an answer that changed at the
// end would let the token find how many issues its person pinned or has not read. The person signed
// in then reads the list to its end.
func TestALaterPageWithoutItsListsFilterTellsNoLength(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	corpus := newContinuationCorpus(t, database, issuelistseed.AccessTree)
	handler := newContinuationRig(t, database, testserver.RosterListenerURL(t, &apitest.FakeRoster{})).handler
	minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "a reader without the person scope", "scopes": []string{},
		"projects": []string{corpus.PublicProject, corpus.PrivateProject},
	}, corpus.Member)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint %s's token without the person scope: status=%d body=%s", corpus.Member, minted.Code, minted.Body.String())
	}
	signedIn := signedInAs(handler, corpus.Member)
	unscoped := bearing(handler, apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token, "192.0.2.31:40000", "continuation-test/unscoped-token")

	var answer string
	for _, path := range []string{"/api/v2/issues", "/api/v2/projects/" + corpus.PublicProject + "/issues"} {
		for _, filter := range []string{"pinned=true", "unread=true"} {
			t.Run(path+"?"+filter, func(t *testing.T) {
				requireListRefusal(t, "control: the token's own read with "+filter, unscoped(t, path+"?"+filter), http.StatusForbidden, apicode.OAuthScopeRequired)
				first := path + "?limit=250&" + filter + "&continuation=true"
				resp := signedIn(t, first)
				if resp.Code != http.StatusOK {
					t.Fatalf("the first page: status=%d body=%s", resp.Code, resp.Body.String())
				}
				total := *apitest.DecodeV2IssueListPage(t, resp).Total
				next, token := apitest.NextTargetOf(t, resp)
				requireListRefusal(t, "control: the token's later page with "+filter, unscoped(t, next), http.StatusForbidden, apicode.OAuthScopeRequired)
				for _, place := range []int{0, 1, total, total + 1} {
					at := continuation.Token{ID: token.ID, Place: uint32(place), Expires: token.Expires}
					later := unscoped(t, path+"?limit=250&page_token="+at.Encode())
					requireListRefusal(t, fmt.Sprintf("place %d of %d without %s", place, total, filter), later, http.StatusBadRequest, apicode.PageTokenFilters)
					if answer == "" {
						answer = later.Body.String()
					}
					if later.Body.String() != answer {
						t.Errorf("place %d of %d answers %s, want the one answer that every place of every list gives, %s", place, total, later.Body.String(), answer)
					}
				}
				read := walkContinuedList(t, func(t *testing.T, target string) *httptest.ResponseRecorder {
					if target == first {
						return resp
					}
					return signedIn(t, target)
				}, first, nil).keys()
				if kept := readStoredContinuation(t, database, token.ID).keptKeys(); !slices.Equal(read, kept) {
					t.Errorf("the person signed in reads %d keys of the list the token was refused, want the %d kept ones in their order", len(read), len(kept))
				}
			})
		}
	}
}
