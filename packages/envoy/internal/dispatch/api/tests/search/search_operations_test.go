//go:build testhooks

package search_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchops/searches"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const internalSearchRecords = "/api/internal/search-records"

// The program's list answers each record of its window once over the pages that next names, the oldest
// search first and equal times by id, with the exact total on each page and no next on the last. A page
// holds at most 200.
func TestTheInternalListOfSearchRecordsPagesAWindowOnce(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	createSixIssuesNaming(t, handler, "PAGED", "Quillbeacon")
	from := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	at := func(offset time.Duration, caller string) apitest.SeededSearchRecord {
		return apitest.SeededSearchRecord{At: from.Add(offset), CallerID: caller, Kinds: []string{"issue"}, Ids: []string{"PAGED-1"}}
	}
	records := []apitest.SeededSearchRecord{
		at(2*time.Hour, "alice"), at(2*time.Hour, "alice"), at(2*time.Hour, "alice"), at(2*time.Hour, "bob"), at(0, "alice"), at(to.Sub(from)-time.Microsecond, "alice"),
	}
	inside := apitest.SeedSearchRecords(t, database, records...)
	apitest.SeedSearchRecords(t, database, at(-time.Microsecond, "alice"), at(to.Sub(from), "alice"))
	searchedAt := map[string]time.Time{}
	for index, id := range inside {
		searchedAt[id] = records[index].At
	}
	want := slices.SortedFunc(slices.Values(inside), func(left, right string) int {
		if order := searchedAt[left].Compare(searchedAt[right]); order != 0 {
			return order
		}
		return strings.Compare(left, right)
	})
	window := func(more url.Values) string {
		query := url.Values{"from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}}
		maps.Copy(query, more)
		return internalSearchRecords + "?" + query.Encode()
	}

	for _, limit := range []string{"1", "2", "5", "6", ""} {
		target, got, pages := window(url.Values{"limit": {limit}}), []string{}, 0
		if limit == "" {
			target = window(nil)
		}
		for target != "" {
			if pages++; pages > len(want) {
				t.Fatalf("limit %q: %d pages and a next, want the end: %v", limit, pages, got)
			}
			response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "bob")
			if response.Code != http.StatusOK {
				t.Fatalf("limit %q: GET %s answered %d %s", limit, target, response.Code, response.Body)
			}
			page := apitest.DecodeBody[dispatchwire.List[searches.SearchRecordRead]](t, response)
			if page.Total != len(want) {
				t.Errorf("limit %q, page %d: total %d, want the window's %d", limit, pages, page.Total, len(want))
			}
			for _, record := range page.Items {
				got = append(got, record.ID)
			}
			target = ""
			if page.Next != nil {
				target = *page.Next
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("limit %q: the pages answer %v, want %v", limit, got, want)
		}
	}

	first := apitest.DispatchRequest(t, handler, http.MethodGet, window(url.Values{"limit": {"2"}}), nil, "bob")
	next := apitest.DecodeBody[dispatchwire.List[searches.SearchRecordRead]](t, first).Next
	if next == nil {
		t.Fatalf("the first page of two names no next: %s", first.Body)
	}
	for _, refused := range []struct {
		name, target string
		code         apicode.Code
	}{
		{"a page past 200", window(url.Values{"limit": {"201"}}), apicode.InvalidInput},
		{"an offset", window(url.Values{"offset": {"2"}}), apicode.QueryKeyUnknown},
		{"an after", window(url.Values{"after": {from.Format(time.RFC3339Nano) + "," + want[0]}}), apicode.QueryKeyUnknown},
		{"a fallback reason that no search has", window(url.Values{"fallback_reason": {"bored"}}), apicode.InvalidInput},
		{"no window", internalSearchRecords, apicode.InvalidInput},
		{"a window past a day", internalSearchRecords + "?" + url.Values{
			"from": {from.Format(time.RFC3339Nano)}, "to": {to.Add(time.Second).Format(time.RFC3339Nano)}}.Encode(), apicode.SearchRecordsWindowOver24Hours},
		{"a place of another list", window(url.Values{"page_token": {"another"}}), apicode.PageTokenInvalid},
		{"a place under another filter", *next + "&status=ok", apicode.PageTokenFilters},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, refused.target, nil, "bob")
		if code, _ := testserver.RefusalOf(t, response); response.Code != refused.code.Status() || code != refused.code.Name() {
			t.Errorf("%s answered %d %s, want %d %s", refused.name, response.Code, response.Body, refused.code.Status(), refused.code.Name())
		}
	}
	for filter, kept := range map[string]int{"real_callers=true": len(want), "caller_kind=session": 0, "status=ok": len(want), "keywords_only=true": 0, "keywords_only=false": len(want), "client_prefix=%25": 0} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, window(nil)+"&"+filter, nil, "bob")
		if page := apitest.DecodeBody[dispatchwire.List[searches.SearchRecordRead]](t, response); response.Code != http.StatusOK || page.Total != kept || len(page.Items) != kept {
			t.Errorf("%s keeps %d of total %d (%d), want %d", filter, len(page.Items), page.Total, response.Code, kept)
		}
	}
}

// A hit is noted once at the program's address, also when two requests for it come at one time, and each
// later request answers it as it was first noted. The older address notes it again.
func TestAnOpenedHitIsNotedOnceAtTheInternalAddress(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	createSixIssuesNaming(t, handler, "NOTED", "Lanternwick")
	search, hits := searchPage(t, handler, "/api/v1/search?q=lanternwick&limit=4", 4)
	api.ServerDetachedForTest(served).Wait()
	note := func(rank int) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, handler, http.MethodPatch, internalSearchRecords+"/"+search, openedHitOf(hits[rank-1], rank), "alice", uuid.NewString())
	}
	stored := func(rank int) storedOpenedHit {
		return storedOpenedHit{Rank: rank, Kind: hits[rank-1].Kind, ItemID: hits[rank-1].ID}
	}

	first := note(2)
	if first.Code != http.StatusCreated {
		t.Fatalf("the hit answered %d %s, want 201", first.Code, first.Body)
	}
	if again := note(2); again.Code != http.StatusCreated || again.Body.String() != first.Body.String() || apitest.Replayed(again) {
		t.Errorf("the hit again under a new key answered %d %s (replayed %t), want the first answer %s, made anew", again.Code, again.Body, apitest.Replayed(again), first.Body)
	}
	requireOpenedHits(t, database, "one hit sent twice", search, stored(2))

	release := apitest.HoldLock(t, database, "select 1 from search_records where id = '"+search+"' for update")
	var together sync.WaitGroup
	answers := make([]*httptest.ResponseRecorder, 2)
	for index := range answers {
		together.Go(func() { answers[index] = note(3) })
	}
	apitest.AwaitLockWaiters(t, database, len(answers))
	release()
	together.Wait()
	if answers[0].Code != http.StatusCreated || answers[0].Body.String() != answers[1].Body.String() {
		t.Errorf("two requests for one hit at one time answered %d %s and %d %s, want one 201", answers[0].Code, answers[0].Body, answers[1].Code, answers[1].Body)
	}
	requireOpenedHits(t, database, "one hit sent twice at one time", search, stored(2), stored(3))

	for range 2 {
		if response := openHit(t, handler, search, "alice", uuid.NewString(), openedHitOf(hits[3], 4)); response.Code != http.StatusCreated {
			t.Fatalf("the hit at the older address answered %d %s, want 201", response.Code, response.Body)
		}
	}
	requireOpenedHits(t, database, "one hit sent twice at the older address", search, stored(2), stored(3), stored(4), stored(4))
}
