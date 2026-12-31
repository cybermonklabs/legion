//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveSearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
)

type searchRecordAnswer struct {
	ID             string                       `json:"id"`
	SearchedAt     time.Time                    `json:"searched_at"`
	Source         string                       `json:"source"`
	CallerKind     string                       `json:"caller_kind"`
	CallerID       string                       `json:"caller_id"`
	Client         string                       `json:"client"`
	Words          string                       `json:"words"`
	KeywordsOnly   bool                         `json:"keywords_only"`
	FallbackReason *string                      `json:"fallback_reason"`
	TotalUS        int64                        `json:"total_us"`
	EmbedUS        *int64                       `json:"embed_us"`
	LessEmbedUS    int64                        `json:"less_embed_us"`
	Status         string                       `json:"status"`
	RealCaller     bool                         `json:"real_caller"`
	Results        []map[string]json.RawMessage `json:"results"`
	OpenedHits     []map[string]json.RawMessage `json:"opened_hits"`
	Steps          []core.SearchStepForTest     `json:"steps"`
}

type searchRecordsAnswer struct {
	Items  []searchRecordAnswer `json:"items"`
	Total  *int                 `json:"total"`
	Limit  int                  `json:"limit"`
	Offset int                  `json:"offset"`
}

func readSearchRecords(t *testing.T, handler http.Handler, target, login string) searchRecordsAnswer {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s answered %d %s, want 200", target, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[searchRecordsAnswer](t, response)
}

func searchRecordIDs(answer searchRecordsAnswer) []string {
	ids := make([]string, len(answer.Items))
	for index, item := range answer.Items {
		ids[index] = item.ID
	}
	return ids
}

func searchRecordsTotal(answer searchRecordsAnswer) string {
	if answer.Total == nil {
		return "no total"
	}
	return fmt.Sprint(*answer.Total)
}

func searchRecordPosition(item searchRecordAnswer) string {
	return item.SearchedAt.UTC().Format(time.RFC3339Nano) + "," + item.ID
}

func memberNames(item map[string]json.RawMessage) []string {
	return slices.Sorted(maps.Keys(item))
}

// One route lists the records of a window, page by page from a position, each exactly once: eleven
// records, seven of them inside [from, to) - the first at from itself, two at one instant, the
// last a microsecond before to - and four outside it, one a microsecond before from and one at to.
// Read in pages of two, each page after the last item of the page before, the pages answer the
// seven in searched_at and id order, none twice, none missing and none outside, each page with the
// exact total of the window, 7, and each record with the hits alice opened from it, in the order
// she opened them. A before alone answers the page that ends at it, newest first; an after and a
// before together the records between them, oldest first; a read naming no limit takes 100. A
// position that is no time and id, and an after above the newest record, are refused, as is a
// limit past 500. No window, from alone, and a window of 24 hours and one second are each 400
// SEARCH_RECORDS_WINDOW_OVER_24_HOURS, at both paths.
func TestTheSearchRecordsRoutePagesAWindowOnce(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	createSixIssuesNaming(t, handler, "PAGE", "Quillbeacon")
	from := time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	at := func(offset time.Duration) apitest.SeededSearchRecord {
		return apitest.SeededSearchRecord{At: from.Add(offset), CallerID: "alice",
			Kinds: []string{"issue", "issue", "issue"}, Ids: []string{"PAGE-1", "PAGE-2", "PAGE-3"}}
	}
	insideRecords := []apitest.SeededSearchRecord{at(0), at(time.Hour), at(2 * time.Hour), at(2 * time.Hour), at(5 * time.Hour),
		at(12 * time.Hour), at(24*time.Hour - time.Microsecond)}
	inside := apitest.SeedSearchRecords(t, database, insideRecords...)
	outside := apitest.SeedSearchRecords(t, database, at(-time.Microsecond), at(24*time.Hour), at(-48*time.Hour), at(72*time.Hour))
	want := slices.Clone(inside)
	searchedAt := map[string]time.Time{}
	for index, id := range inside {
		searchedAt[id] = insideRecords[index].At
	}
	slices.SortFunc(want, func(left, right string) int {
		if order := searchedAt[left].Compare(searchedAt[right]); order != 0 {
			return order
		}
		return strings.Compare(left, right)
	})

	opened := map[string][]int{want[1]: {3, 1}, want[4]: {2}, outside[0]: {1}}
	for _, search := range slices.Sorted(maps.Keys(opened)) {
		for _, rank := range opened[search] {
			body := map[string]any{"kind": "issue", "id": fmt.Sprintf("PAGE-%d", rank), "rank": rank}
			if response := openHit(t, handler, "/api/v2", search, "alice", uuid.NewString(), body); response.Code != http.StatusCreated {
				t.Fatalf("alice's opened hit at rank %d of %s answered %d %s, want 201", rank, search, response.Code, response.Body.String())
			}
		}
	}

	window := func(more url.Values) string {
		query := url.Values{"from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}}
		for key, values := range more {
			query[key] = values
		}
		return "/api/v2/search-records?" + query.Encode()
	}
	var read []searchRecordAnswer
	after := ""
	for pages := 0; ; pages++ {
		if pages > len(inside) {
			t.Fatalf("the pages ran past %d without one of fewer than two records: %v", pages, searchRecordIDs(searchRecordsAnswer{Items: read}))
		}
		more := url.Values{"limit": {"2"}}
		if after != "" {
			more.Set("after", after)
		}
		page := readSearchRecords(t, handler, window(more), "bob")
		if page.Total == nil || *page.Total != len(inside) || page.Limit != 2 || page.Offset != 0 {
			t.Fatalf("the page after %q answered total %v, limit %d and offset %d, want the window's exact 7, 2 and 0", after, page.Total, page.Limit, page.Offset)
		}
		read = append(read, page.Items...)
		if len(page.Items) < 2 {
			break
		}
		after = searchRecordPosition(page.Items[len(page.Items)-1])
	}
	if got := searchRecordIDs(searchRecordsAnswer{Items: read}); !slices.Equal(got, want) {
		t.Fatalf("the pages answered %v, want the window's seven in searched_at and id order %v, none outside it (%v)", got, want, outside)
	}
	for _, item := range read {
		var ranks []int
		for _, hit := range item.OpenedHits {
			var rank int
			var openedAt time.Time
			if err := json.Unmarshal(hit["rank"], &rank); err != nil {
				t.Fatalf("the opened hit %v of %s names no rank: %v", hit, item.ID, err)
			}
			if err := json.Unmarshal(hit["opened_at"], &openedAt); err != nil || openedAt.IsZero() {
				t.Errorf("the opened hit %v of %s names no time it was opened: %v", hit, item.ID, err)
			}
			ranks = append(ranks, rank)
		}
		if item.OpenedHits == nil || !slices.Equal(ranks, opened[item.ID]) {
			t.Errorf("%s is listed with opened hits at ranks %v (%v), want %v, in the order alice opened them", item.ID, ranks, item.OpenedHits, opened[item.ID])
		}
		if len(item.Results) != 3 {
			t.Errorf("%s is listed with %d results, want its three", item.ID, len(item.Results))
		}
	}

	byID := map[string]searchRecordAnswer{}
	for _, item := range read {
		byID[item.ID] = item
	}
	position := func(index int) string { return searchRecordPosition(byID[want[index]]) }
	for _, row := range []struct {
		name  string
		query url.Values
		want  []string
	}{
		{"a before alone, the page that ends at it", url.Values{"before": {position(4)}, "limit": {"2"}}, []string{want[3], want[2]}},
		{"an after and a before, the records between them", url.Values{"after": {position(1)}, "before": {position(5)}}, want[2:5]},
		{"no position and no limit", nil, want},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := readSearchRecords(t, handler, window(row.query), "bob")
			if got := searchRecordIDs(answer); !slices.Equal(got, row.want) || answer.Total == nil || *answer.Total != len(inside) {
				t.Errorf("%v answered %v and total %s, want %v and 7", row.query, got, searchRecordsTotal(answer), row.want)
			}
			if row.query == nil && answer.Limit != 100 {
				t.Errorf("a read naming no limit answered limit %d, want 100", answer.Limit)
			}
		})
	}

	above := to.Add(72*time.Hour).Format(time.RFC3339Nano) + "," + uuid.NewString()
	for _, row := range []struct {
		name, target string
		code         apicode.Code
	}{
		{"an after that is no time and id", window(url.Values{"after": {"yesterday"}}), apicode.PositionInvalid},
		{"a before whose id is no uuid", window(url.Values{"before": {from.Format(time.RFC3339Nano) + ",PAGE-1"}}), apicode.PositionInvalid},
		{"an after above the newest record", window(url.Values{"after": {above}}), apicode.PositionInvalid},
		{"an after that is no time and id, at /api/v1", strings.Replace(window(url.Values{"after": {"yesterday"}}), "/api/v2/", "/api/v1/", 1),
			apicode.InvalidQuery},
		{"a limit past 500", window(url.Values{"limit": {"501"}}), apicode.InvalidLimit},
		{"no window", "/api/v2/search-records?limit=10", apicode.SearchRecordsWindowOver24Hours},
		{"from alone", "/api/v2/search-records?" + url.Values{"from": {from.Format(time.RFC3339Nano)}}.Encode(),
			apicode.SearchRecordsWindowOver24Hours},
		{"a window of 24 hours and one second", "/api/v2/search-records?" + url.Values{
			"from": {from.Format(time.RFC3339Nano)}, "to": {from.Add(apiMoveSearch.SearchRecordsWindowMaxForTest + time.Second).Format(time.RFC3339Nano)}}.Encode(),
			apicode.SearchRecordsWindowOver24Hours},
		{"no window, at /api/v1", "/api/v1/search-records", apicode.SearchRecordsWindowOver24Hours},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, row.target, nil, "bob")
			code, _ := testserver.RefusalOf(t, response)
			if response.Code != row.code.Status() || code != row.code.Name() {
				t.Fatalf("GET %s answered %d %s, want %d %s", row.target, response.Code, response.Body.String(), row.code.Status(), row.code.Name())
			}
		})
	}
}

// Each filter keeps the records it names and no other, with the exact total of those: a record of
// each caller kind, source, keyword-only or not, fallback reason and status, and clients of four
// starts. One row a filter and a value - every fallback reason and none, every status, every
// source, the caller kinds the records hold, both values of keywords_only, and clients' starts,
// among them dispatch_ and %, which keep none, since a start is compared as written and neither
// is a pattern - and one row of four filters at once. Each row's items and total are what the
// row's own predicate keeps of the seeded records, in their order.
func TestTheSearchRecordsRouteKeepsWhatEachFilterNames(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	records := []apitest.SeededSearchRecord{
		{Source: "/api/v1/search", CallerKind: "user", CallerID: "alice", Client: "Mozilla/5.0 (X11; Linux x86_64)"},
		{Source: "/api/v1/search/results", CallerKind: "token", CallerID: "alice", Client: "dispatch/1.4.0 (example-plugin)", KeywordsOnly: true},
		{Source: "/api/v2/search-results", CallerKind: "shared-token", Client: "Go-http-client/1.1", Fallback: "no_embedder"},
		{Source: "answerer", CallerKind: "user", CallerID: "bob", Client: "pi-envoy/1.4.0", Fallback: "embed_timeout", Status: "failed"},
		{Source: "/api/v1/search", CallerKind: "shared-token", Client: "dispatch-client/1.4.0", Fallback: "embed_cancelled", Status: "canceled"},
		{Source: "/api/v2/search-results", CallerKind: "broker-token", CallerID: "alice", Client: "Bun/1.3.0", Fallback: "embed_failed", Status: "timed_out"},
		{Source: "/api/v1/search/results", CallerKind: "session", CallerID: "session-0123456789abcdef", Client: "dispatch/0.0.0-dev (source)", KeywordsOnly: true, Status: "failed"},
		{Source: "/api/v1/search", CallerKind: "token", CallerID: "bob", Client: "claude-envoy/0.3.0", Fallback: "meaning_timeout"},
	}
	started := time.Now().Add(-time.Hour)
	for index := range records {
		records[index].At = started.Add(time.Duration(index) * time.Minute)
	}
	ids := apitest.SeedSearchRecords(t, database, records...)
	status := func(record apitest.SeededSearchRecord) string { return apitest.CmpOr(record.Status, "ok") }
	type row struct {
		name  string
		query url.Values
		keeps func(apitest.SeededSearchRecord) bool
	}
	rows := []row{{
		name:  "four filters at once",
		query: url.Values{"source": {"/api/v1/search"}, "status": {"ok"}, "keywords_only": {"false"}, "fallback_reason": {"none"}},
		keeps: func(record apitest.SeededSearchRecord) bool {
			return record.Source == "/api/v1/search" && status(record) == "ok" && !record.KeywordsOnly && record.Fallback == ""
		},
	}}
	for _, kind := range []string{"user", "token", "shared-token", "broker-token", "session", "anonymous"} {
		rows = append(rows, row{"caller_kind " + kind, url.Values{"caller_kind": {kind}},
			func(record apitest.SeededSearchRecord) bool { return record.CallerKind == kind }})
	}
	for _, start := range []string{"dispatch", "dispatch-", "Mozilla/", "dispatch_", "%"} {
		rows = append(rows, row{"client_prefix " + start, url.Values{"client_prefix": {start}},
			func(record apitest.SeededSearchRecord) bool { return strings.HasPrefix(record.Client, start) }})
	}
	for _, source := range []string{"/api/v1/search", "/api/v1/search/results", "/api/v2/search-results", "answerer"} {
		rows = append(rows, row{"source " + source, url.Values{"source": {source}},
			func(record apitest.SeededSearchRecord) bool { return record.Source == source }})
	}
	for _, keywordsOnly := range []bool{true, false} {
		rows = append(rows, row{fmt.Sprintf("keywords_only %t", keywordsOnly), url.Values{"keywords_only": {fmt.Sprint(keywordsOnly)}},
			func(record apitest.SeededSearchRecord) bool { return record.KeywordsOnly == keywordsOnly }})
	}
	for _, reason := range []string{"no_embedder", "embed_timeout", "embed_cancelled", "embed_failed", "meaning_timeout", "none"} {
		rows = append(rows, row{"fallback_reason " + reason, url.Values{"fallback_reason": {reason}},
			func(record apitest.SeededSearchRecord) bool {
				return record.Fallback == reason || (reason == "none" && record.Fallback == "")
			}})
	}
	for _, outcome := range []string{"ok", "failed", "timed_out", "canceled"} {
		rows = append(rows, row{"status " + outcome, url.Values{"status": {outcome}},
			func(record apitest.SeededSearchRecord) bool { return status(record) == outcome }})
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			want := []string{}
			for index, record := range records {
				if row.keeps(record) {
					want = append(want, ids[index])
				}
			}
			query := url.Values{"from": {started.Add(-time.Minute).UTC().Format(time.RFC3339Nano)}, "to": {started.Add(2 * time.Hour).UTC().Format(time.RFC3339Nano)}}
			for key, values := range row.query {
				query[key] = values
			}
			answer := readSearchRecords(t, handler, "/api/v2/search-records?"+query.Encode(), "bob")
			if got := searchRecordIDs(answer); !slices.Equal(got, want) || answer.Total == nil || *answer.Total != len(want) {
				t.Errorf("%v answered %v and total %s, want %v and %d", row.query, got, searchRecordsTotal(answer), want, len(want))
			}
		})
	}
}

// A reader who may see a record reads its words, filters, caller and client, and each result and
// opened hit only where it may see it, by the node rule of the reference graph and the project rule
// both: alice's search for marrowquill, which names no project, answers an issue of SEEN, a public
// project, an issue of HIDDEN, a private project of alice's, a comment alice keeps to herself (a
// node reserved for its author), and a comment bob deletes once the search has answered; alice
// opens the two issues. Dan, a full member whom HIDDEN's access list names, so sees every project,
// reads the record with alice's words, caller and client, the two issues with their kind, id,
// address, owner and title, in the results and as opened hits, and each of the two comments by its
// rank alone, with no kind, id, address or owner. Alice, who owns HIDDEN and wrote the private
// comment, reads those three with all four, and the deleted comment by its rank alone, as everyone
// does: it is gone. The record's step that counts the graphs the search left out names, in its
// sample, only the projects its reader sees, and its count stays whole. Bob, a full member who does
// not see HIDDEN, carol, a restricted member whom SEEN's access list names, and alice's agent token
// that lists SEEN, which made none of her searches, do not read the record at all, since it names no
// project, and the page's total does not count it. Once HIDDEN is dan's, alice no longer sees every
// project and still reads the record, since she made it: the issue of SEEN and her comment in full,
// the issue of HIDDEN by its rank alone, and SEEN alone in the sample.
func TestAReaderSeesAListedRecordsWordsAndOnlyTheItemsTheyMaySee(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	const carol, dan = "carol@example.com", "dan@example.com"
	seen := apitest.CreateInteractionIssue(t, handler, "SEEN", "Marrowquill harbour wall", "Notes on the harbour wall.")
	hidden := apitest.CreateInteractionIssue(t, handler, "HIDDEN", "Marrowquill tide tables", "Notes on the tide tables.")
	private := apitest.CreateThreadComment(t, handler, seen.Key, map[string]any{"body": "A marrowquill note its author keeps to herself."}, "alice")
	deleted := apitest.CreateThreadComment(t, handler, seen.Key, map[string]any{"body": "A marrowquill remark its author deletes."}, "bob")
	testserver.AwaitBackgroundWrites(t, served)

	apitest.SeedExec(t, database, "carol, a restricted member", `insert into people (email, member_kind) values ($1, 'restricted')`, carol)
	apitest.SeedExec(t, database, "bob and dan, full members", `insert into people (email, member_kind) values ('bob', 'full'), ($1, 'full')
		on conflict (email) do update set member_kind = excluded.member_kind`, dan)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.AddPrincipal(ctx, tx, deps.Events, "SEEN", access.PrincipalPerson, carol, by); err != nil {
		t.Fatalf("name carol on SEEN's access list: %v", err)
	}
	if _, _, err := access.SetOwner(ctx, tx, deps.Events, "HIDDEN", "alice", by); err != nil {
		t.Fatalf("give HIDDEN to alice: %v", err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, deps.Events, "HIDDEN", model.ProjectPrivate, by); err != nil {
		t.Fatalf("make HIDDEN private: %v", err)
	}
	if _, _, err := access.AddPrincipal(ctx, tx, deps.Events, "HIDDEN", access.PrincipalPerson, dan, by); err != nil {
		t.Fatalf("name dan on HIDDEN's access list: %v", err)
	}
	if err := graphseedtest.SeedAuthorOnly(ctx, tx, graphstore.Node{
		Kind: graphstore.KindComment, ID: private.ID, Supertag: graphstore.KindComment,
		State: graphstore.StateLive, MadeAt: private.CreatedAt, MadeBy: by, SourceEvent: graphstore.NoEvent,
	}); err != nil {
		t.Fatalf("keep alice's comment to herself: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}

	const client = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=marrowquill", "alice", client))
	search := apitest.SearchIDOf(t, "alice's search for marrowquill", response)
	rank := map[string]int{}
	for index, hit := range apitest.DecodeBody[displaymodel.SearchResponse](t, response).Results {
		rank[hit.Kind+" "+hit.ID] = index + 1
	}
	seenHit, hiddenHit := "issue "+seen.Key, "issue "+hidden.Key
	privateHit, deletedHit := "comment "+private.ID, "comment "+deleted.ID
	for _, hit := range []string{seenHit, hiddenHit, privateHit, deletedHit} {
		if rank[hit] == 0 {
			t.Fatalf("alice's search answered %v, want %s among its hits", rank, hit)
		}
	}
	api.ServerDetachedForTest(served).Wait()
	for _, hit := range []string{hiddenHit, seenHit} {
		kind, id, _ := strings.Cut(hit, " ")
		if opened := openHit(t, handler, "/api/v2", search, "alice", uuid.NewString(), map[string]any{"kind": kind, "id": id, "rank": rank[hit]}); opened.Code != http.StatusCreated {
			t.Fatalf("alice opens %s at rank %d: %d %s", hit, rank[hit], opened.Code, opened.Body.String())
		}
	}
	if removed := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+deleted.ID, nil, "bob"); removed.Code != http.StatusOK {
		t.Fatalf("bob deletes his comment: %d %s", removed.Code, removed.Body.String())
	}
	token := apitest.MintListingToken(t, handler, "alice", "lists SEEN", []string{"SEEN"})
	asToken := func(target string) *http.Request {
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		return request
	}
	as := func(login string) func(string) *http.Request {
		return func(target string) *http.Request { return apitest.SearchAs(target, login, "") }
	}
	read := func(t *testing.T, request func(string) *http.Request) searchRecordsAnswer {
		t.Helper()
		now := time.Now().UTC()
		response := apitest.ServeSearch(handler, request("/api/v2/search-records?"+url.Values{
			"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()))
		if response.Code != http.StatusOK {
			t.Fatalf("the read answered %d %s, want 200", response.Code, response.Body.String())
		}
		return apitest.DecodeBody[searchRecordsAnswer](t, response)
	}

	apitest.SeedExec(t, database, "the graphs that alice's search left out", `update search_records set steps = steps ||
		'[{"name": "cold_dropped", "us": 0, "outcome": "timed_out", "dropped": {"count": 2, "sample": [["issue", "HIDDEN"], ["issue", "SEEN"]]}}]'
		where id = $1::uuid`, search)

	shown := []string{"id", "kind", "owner", "rank", "ref", "title"}
	openedShown := append([]string{"opened_at"}, shown...)
	slices.Sort(openedShown)
	type recordReader struct {
		name    string
		request func(string) *http.Request
		sees    []string
		leftOut [][2]string
	}
	requireRecord := func(reader recordReader) {
		t.Run(reader.name, func(t *testing.T) {
			var record *searchRecordAnswer
			answer := read(t, reader.request)
			for index := range answer.Items {
				if answer.Items[index].ID == search {
					record = &answer.Items[index]
				}
			}
			if record == nil {
				t.Fatalf("%s reads %v, want alice's search %s among them", reader.name, searchRecordIDs(answer), search)
			}
			if record.Words != "marrowquill" || record.CallerKind != "user" || record.CallerID != "alice" || record.Client != client {
				t.Errorf("%s reads the search's words, caller and client as %q, %s %q, %q; want marrowquill, user alice, %q",
					reader.name, record.Words, record.CallerKind, record.CallerID, record.Client, client)
			}
			if step := record.Steps[len(record.Steps)-1]; step.Dropped == nil || step.Dropped.Count != 2 || !slices.Equal(step.Dropped.Sample, reader.leftOut) {
				t.Errorf("%s reads the graphs left out as %+v, want a count of 2 and the sample %v", reader.name, step.Dropped, reader.leftOut)
			}
			byRank := map[int]string{}
			for hit, at := range rank {
				byRank[at] = hit
			}
			if len(record.Results) != len(rank) {
				t.Fatalf("%s reads %d results, want the search's %d", reader.name, len(record.Results), len(rank))
			}
			for index, item := range record.Results {
				requireSearchRecordItem(t, reader.name+"'s result at rank "+fmt.Sprint(index+1), item, index+1,
					byRank[index+1], slices.Contains(reader.sees, byRank[index+1]), shown, seen.Key)
			}
			if len(record.OpenedHits) != 2 {
				t.Fatalf("%s reads %d opened hits, want alice's two", reader.name, len(record.OpenedHits))
			}
			for index, hit := range []string{hiddenHit, seenHit} {
				item := record.OpenedHits[index]
				if !slices.Contains(reader.sees, hit) {
					if got := memberNames(item); !slices.Equal(got, []string{"opened_at", "rank"}) {
						t.Errorf("%s reads the opened hit %s with %v, want its rank and opened_at alone", reader.name, hit, got)
					}
					continue
				}
				requireSearchRecordItem(t, reader.name+"'s opened hit "+hit, item, rank[hit], hit, true, openedShown, seen.Key)
			}
		})
	}
	requireRecord(recordReader{dan, as(dan), []string{seenHit, hiddenHit}, [][2]string{{"issue", "HIDDEN"}, {"issue", "SEEN"}}})
	requireRecord(recordReader{"alice", as("alice"), []string{seenHit, hiddenHit, privateHit}, [][2]string{{"issue", "HIDDEN"}, {"issue", "SEEN"}}})

	for name, request := range map[string]func(string) *http.Request{
		"bob": as("bob"), carol: as(carol), "alice's token that lists SEEN": asToken,
	} {
		t.Run(name, func(t *testing.T) {
			if answer := read(t, request); len(answer.Items) != 0 || answer.Total == nil || *answer.Total != 0 {
				t.Errorf("%s reads %v and total %s, want no record and a total of 0: alice's search names no project",
					name, searchRecordIDs(answer), searchRecordsTotal(answer))
			}
		})
	}

	apitest.AccessWrite(t, database, "give HIDDEN to dan", func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(ctx, tx, deps.Events, "HIDDEN", dan, by)
		return err
	})
	requireRecord(recordReader{"alice, once HIDDEN is dan's", as("alice"), []string{seenHit, privateHit}, [][2]string{{"issue", "SEEN"}}})
}

// A record is listed, and counted, only to a reader who may see it as it may see every other
// record. One window holds four records: one whose filters name HIDDEN, a private project of
// alice's; one that names no project; one of dave, a restricted member on no project, whose filters
// name SEEN; and one of a session that acted in HIDDEN, whose filters name SEEN. Carol, a
// restricted member whom SEEN's access list names, so sees SEEN, reads none of the four, and a
// total of 0. Alice, an open member who owns HIDDEN, reads the first two with their words, and a
// total that counts every record she reads. An after at the first of the four reads for alice and
// is refused 400 POSITION_INVALID for carol, since the after check counts only what she may see.
func TestASearchRecordIsListedOnlyToAReaderWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	const carol, dave = "carol@example.com", "dave@example.com"
	apitest.CreateInteractionIssue(t, handler, "SEEN", "Lanternwick roster", "Notes on the roster.")
	apitest.CreateInteractionIssue(t, handler, "HIDDEN", "Lanternwick ledger", "Notes on the ledger.")
	apitest.SeedExec(t, database, "carol and dave, restricted members",
		`insert into people (email, member_kind) values ($1, 'restricted'), ($2, 'restricted')`, carol, dave)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.AddPrincipal(ctx, tx, deps.Events, "SEEN", access.PrincipalPerson, carol, by); err != nil {
		t.Fatalf("name carol on SEEN's access list: %v", err)
	}
	if _, _, err := access.SetOwner(ctx, tx, deps.Events, "HIDDEN", "alice", by); err != nil {
		t.Fatalf("give HIDDEN to alice: %v", err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, deps.Events, "HIDDEN", model.ProjectPrivate, by); err != nil {
		t.Fatalf("make HIDDEN private: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}
	apitest.SeedExec(t, database, "the sessions' projects filled", `insert into session_projects_filled default values`)
	apitest.SeedExec(t, database, "a session that acted in HIDDEN",
		`insert into session_projects (session_id, project_key) values ('session-in-hidden', 'HIDDEN')`)

	const ofHidden, ofNoProject = "the hidden ledger", "anything at all"
	ids := apitest.SeedSearchRecords(t, database,
		apitest.SeededSearchRecord{CallerID: "alice", Words: ofHidden, Filters: `{"projects": ["HIDDEN"], "project_count": 1}`},
		apitest.SeededSearchRecord{CallerID: "alice", Words: ofNoProject},
		apitest.SeededSearchRecord{CallerID: dave, Words: "dave on the roster", Filters: `{"projects": ["SEEN"], "project_count": 1}`},
		apitest.SeededSearchRecord{CallerKind: "session", CallerID: "session-in-hidden", Words: "a session on the roster",
			Filters: `{"projects": ["SEEN"], "project_count": 1}`},
	)
	now := time.Now().UTC()
	window := "/api/v2/search-records?" + url.Values{
		"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()

	if answer := readSearchRecords(t, handler, window, carol); len(answer.Items) != 0 || answer.Total == nil || *answer.Total != 0 {
		t.Errorf("carol reads %v and total %s, want none of the four records and a total of 0", searchRecordIDs(answer), searchRecordsTotal(answer))
	}
	answer := readSearchRecords(t, handler, window, "alice")
	words := map[string]string{}
	for _, item := range answer.Items {
		words[item.ID] = item.Words
	}
	if words[ids[0]] != ofHidden || words[ids[1]] != ofNoProject {
		t.Errorf("alice reads the words %v, want the record of HIDDEN, %q, and the record of no project, %q", words, ofHidden, ofNoProject)
	}
	if answer.Total == nil || *answer.Total != len(answer.Items) {
		t.Errorf("alice reads %d records and a total of %s, want the total to count each", len(answer.Items), searchRecordsTotal(answer))
	}

	first := oneSearchRecord(t, database, "id = $1::uuid", ids[0])
	afterFirst := window + "&" + url.Values{"after": {first.SearchedAt.UTC().Format(time.RFC3339Nano) + "," + ids[0]}}.Encode()
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, afterFirst, nil, "alice"); response.Code != http.StatusOK {
		t.Errorf("alice's read after the first record answered %d %s, want 200", response.Code, response.Body.String())
	}
	requireOpenedHitRefused(t, "carol's read after the first record", apitest.DispatchRequest(t, handler, http.MethodGet, afterFirst, nil, carol), apicode.PositionInvalid)
}

// Once a project is private, a search that names no project is listed only to the one who made it
// and to whoever sees every project, and so is a search made from a project's page, which names the
// project of a number and no project filter, since each runs over every project. Alice owns VAULT,
// a private project. Her search of every project and her search from OPEN's page are listed to her
// and to dan, a full member whom VAULT's access list names, and not to bob, a full member who does
// not see VAULT; nor is her search of OPEN made from VAULT's page, nor any other caller's search of
// every project: alice's through her token and a broker's, a session's in OPEN, the shared token's,
// an anonymous one and a service's. No item, total or word of them reaches him, at either path,
// and an after at the newest of them is refused to him. Bob reads alice's search that names OPEN
// and his own searches of every project, made at his browser, through his personal token and
// through a broker's token acting for him. Once VAULT is public, bob reads all of them.
func TestASearchOfEveryProjectIsListedOnlyToItsMakerAndToWhoeverSeesEveryProject(t *testing.T) {
	t.Parallel()
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	const dan, overEvery, fromAPage, fromVaultsPage = "dan@example.com", "brindlemarsh", "copperfrond", "fernhollow"
	apitest.CreateTestProject(t, handler, "OPEN", "VAULT")
	apitest.SeedExec(t, database, "alice, bob and dan, full members",
		`insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full'), ($1, 'full')
		on conflict (email) do update set member_kind = excluded.member_kind`, dan)
	by := model.Actor{Kind: "user", ID: "alice"}
	visibility := func(what, visibility string) {
		apitest.AccessWrite(t, database, what, func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(context.Background(), tx, deps.Events, "VAULT", visibility, by)
			return err
		})
	}
	apitest.AccessWrite(t, database, "give VAULT to alice and name dan on its access list", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(context.Background(), tx, deps.Events, "VAULT", "alice", by); err != nil {
			return err
		}
		_, _, err := access.AddPrincipal(context.Background(), tx, deps.Events, "VAULT", access.PrincipalPerson, dan, by)
		return err
	})
	visibility("make VAULT private", model.ProjectPrivate)
	apitest.SeedExec(t, database, "the sessions' projects filled", `insert into session_projects_filled default values`)
	apitest.SeedExec(t, database, "a session that acted in OPEN",
		`insert into session_projects (session_id, project_key) values ('session-in-open', 'OPEN')`)
	now := time.Now().UTC()
	hidden := apitest.SeedSearchRecords(t, database,
		apitest.SeededSearchRecord{CallerID: "alice", Words: overEvery},
		apitest.SeededSearchRecord{CallerID: "alice", Words: fromAPage, Filters: `{"number_project": "OPEN"}`},
		apitest.SeededSearchRecord{CallerID: "alice", Words: fromVaultsPage, Filters: `{"projects": ["OPEN"], "project_count": 1, "number_project": "VAULT"}`},
		apitest.SeededSearchRecord{CallerKind: "token", CallerID: "alice", Words: "alice's search through a token"},
		apitest.SeededSearchRecord{CallerKind: "broker-token", CallerID: "alice", Words: "alice's search through a broker's token"},
		apitest.SeededSearchRecord{CallerKind: "session", CallerID: "session-in-open", Words: "a session's search"},
		apitest.SeededSearchRecord{CallerKind: "shared-token", Words: "the shared token's search"},
		apitest.SeededSearchRecord{CallerKind: "anonymous", Words: "an anonymous search"},
		apitest.SeededSearchRecord{At: now.Add(30 * time.Minute), CallerKind: "service", CallerID: core.ServiceLoginPrefixForTest + "fleet", Words: "a service's search"},
	)
	ofBob := apitest.SeedSearchRecords(t, database,
		apitest.SeededSearchRecord{CallerID: "alice", Words: "a search of OPEN", Filters: `{"projects": ["OPEN"], "project_count": 1}`},
		apitest.SeededSearchRecord{CallerID: "bob", Words: "a search of every project"},
		apitest.SeededSearchRecord{CallerKind: "token", CallerID: "bob", Words: "a search of every project through a token"},
		apitest.SeededSearchRecord{CallerKind: "broker-token", CallerID: "bob", Words: "a search of every project through a broker's token"},
	)
	all := append(slices.Clone(hidden), ofBob...)
	window := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	requireRead := func(t *testing.T, path, login string, want []string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s answered %d %s, want 200", path, login, response.Code, response.Body.String())
		}
		body := response.Body.String()
		answer := apitest.DecodeBody[searchRecordsAnswer](t, response)
		got, sorted := searchRecordIDs(answer), slices.Sorted(slices.Values(want))
		slices.Sort(got)
		if !slices.Equal(got, sorted) || answer.Total == nil || *answer.Total != len(want) {
			t.Errorf("%s reads %v and a total of %s, want %v and %d", login, got, searchRecordsTotal(answer), sorted, len(want))
		}
		for index, words := range []string{overEvery, fromAPage, fromVaultsPage} {
			if !slices.Contains(want, hidden[index]) && strings.Contains(body, words) {
				t.Errorf("%s's read holds the words %q of alice's search %s, which it must not list", login, words, hidden[index])
			}
		}
	}
	newest := oneSearchRecord(t, database, "id = $1::uuid", hidden[len(hidden)-1])
	afterNewest := url.Values{"after": {newest.SearchedAt.UTC().Format(time.RFC3339Nano) + "," + hidden[len(hidden)-1]}}.Encode()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run(version, func(t *testing.T) {
			path := version + "/search-records?" + window
			requireRead(t, path, "alice", all)
			requireRead(t, path, dan, all)
			requireRead(t, path, "bob", ofBob)
			readSearchRecords(t, handler, path+"&"+afterNewest, "alice")
			code := apicode.PositionInvalid
			if version == "/api/v1" {
				code = apicode.InvalidQuery
			}
			requireOpenedHitRefused(t, "bob's read after the service's search, which he may not read",
				apitest.DispatchRequest(t, handler, http.MethodGet, path+"&"+afterNewest, nil, "bob"), code)
		})
	}
	visibility("make VAULT public", model.ProjectPublic)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		requireRead(t, version+"/search-records?"+window, "bob", all)
	}
}

// An agent is the maker only of what its own session searched, not of what another agent of the same
// person searched. Alice owns VAULT, a private project. One agent of hers
// holds a broker's token that lists OPEN and VAULT, and another one that lists OPEN alone. Each
// search is stored under alice with the session that made it. The agent that lists OPEN reads its
// own search of every project and the other's search that names OPEN, and nothing of the other's
// search of every project: no item, total or word, and an after at it is refused. The agent that
// lists both, and alice at her sign-in, read all three. No answer to any of them holds a session,
// nor does the answer to an opened hit. Once VAULT is public, both agents read all three.
func TestAnAgentReadsNoSearchOfEveryProjectThatAnotherAgentOfItsPersonMade(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "OPEN", "Brindlemarsh roster", "Notes on the roster.")
	apitest.CreateTestProject(t, rig.Handler, "VAULT")
	apitest.SeedExec(t, rig.Database, "alice, a full member",
		`insert into people (email, member_kind) values ('alice', 'full') on conflict (email) do update set member_kind = excluded.member_kind`)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "VAULT")
	const vaultSession, openSession = "ses_a1a1a1a1a1a1", "ses_b2b2b2b2b2b2"
	machine := testserver.NewBrokerCaller(t)
	ofVault := listingAgent(t, rig, machine, vaultSession, "OPEN", "VAULT")
	ofOpen := listingAgent(t, rig, machine, openSession, "OPEN")

	const overEvery = "brindlemarsh"
	own, _ := searchPageAs(t, rig, ofOpen, "/api/v1/search?q=copperfrond")
	naming, _ := searchPageAs(t, rig, ofVault, "/api/v1/search?q=fernhollow&project=OPEN")
	others, hits := searchPageAs(t, rig, ofVault, "/api/v1/search?q="+overEvery)
	for id, session := range map[string]string{own: openSession, naming: vaultSession, others: vaultSession} {
		record := oneSearchRecord(t, rig.Database, "id = $1::uuid", id)
		if record.CallerKind != accesslog.KindBrokerToken || record.CallerID != "alice" || record.ActingSession != searchorigin.SessionDigest(session) {
			t.Fatalf("the search %s is stored under %s %q with the session %q, want broker-token alice and the digest of %s",
				record.Words, record.CallerKind, record.CallerID, record.ActingSession, session)
		}
	}
	atSignIn := func(method, target string, body any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, method, target, body, "alice")
	}
	requireNoSession := func(t *testing.T, what, body string) {
		t.Helper()
		for _, held := range []string{vaultSession, openSession, searchorigin.SessionDigest(vaultSession), searchorigin.SessionDigest(openSession), "acting_session"} {
			if strings.Contains(body, held) {
				t.Errorf("%s holds %q, want no record's session in it: %s", what, held, body)
			}
		}
	}
	now := time.Now().UTC()
	window := "/search-records?" + url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	newest := oneSearchRecord(t, rig.Database, "id = $1::uuid", others)
	afterNewest := "&" + url.Values{"after": {newest.SearchedAt.UTC().Format(time.RFC3339Nano) + "," + others}}.Encode()
	all := []string{own, naming, others}
	for version, code := range map[string]apicode.Code{"/api/v1": apicode.InvalidQuery, "/api/v2": apicode.PositionInvalid} {
		t.Run(version, func(t *testing.T) {
			path := version + window
			for name, reader := range map[string]struct {
				send sendAs
				want []string
			}{
				"the agent that lists OPEN":           {ofOpen, []string{own, naming}},
				"the agent that lists OPEN and VAULT": {ofVault, all},
				"alice at her sign-in":                {atSignIn, all},
			} {
				body := requireListedRecords(t, name, reader.send, path, reader.want)
				requireNoSession(t, name+"'s list", body)
				if !slices.Contains(reader.want, others) && (strings.Contains(body, overEvery) || strings.Contains(body, others)) {
					t.Errorf("%s's list holds the words or the id of the other agent's search %s, which it must not list: %s", name, others, body)
				}
			}
			requireOpenedHitRefused(t, "the read of the agent that lists OPEN after the other's search", ofOpen(http.MethodGet, path+afterNewest, nil), code)
			readSearchRecords(t, rig.Handler, path+afterNewest, "alice")
			opened := ofVault(http.MethodPost, version+"/search-records/"+others+"/opened-hits",
				map[string]any{"kind": "issue", "id": issue.Key, "rank": rankOnPage(t, hits, "issue", issue.Key)})
			if opened.Code != http.StatusCreated {
				t.Fatalf("the agent's opened hit of its own search answered %d %s, want 201", opened.Code, opened.Body.String())
			}
			requireNoSession(t, "the answer to an opened hit", opened.Body.String())
		})
	}
	apitest.AccessWrite(t, rig.Database, "make VAULT public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, rig.Deps.Events, "VAULT", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	for _, version := range []string{"/api/v1", "/api/v2"} {
		requireListedRecords(t, "the agent that lists OPEN, once VAULT is public", ofOpen, version+window, all)
		requireListedRecords(t, "the agent that lists OPEN and VAULT, once VAULT is public", ofVault, version+window, all)
	}
}

// The session of a search of every project is the one its record names, or its caller where the
// caller is a session, and a record that names none, as each record from before the column does, is
// no agent's own. While alice sees every project she reads each of these records at
// her sign-in, and so does her agent that lists every project. Her agent that lists OPEN reads only
// what its own session searched, whatever credential of hers that session sent. Her personal token
// that lists OPEN has no session, so it reads none. A service's token reads what its own session
// searched, and nothing another session of the same service did. Once dan has a private project of
// his own, neither alice nor the first agent sees every project: alice still reads each search made
// under her name, with or without a session, and the agent only its own session's.
func TestASearchOfEveryProjectIsAnAgentsOwnOnlyByItsSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	const dan = "dan@example.com"
	apitest.CreateTestProject(t, rig.Handler, "OPEN", "VAULT", "DANS")
	apitest.SeedExec(t, rig.Database, "alice and dan, full members",
		`insert into people (email, member_kind) values ('alice', 'full'), ($1, 'full') on conflict (email) do update set member_kind = excluded.member_kind`, dan)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "VAULT")
	const vaultSession, openSession, serviceSession, otherOfService = "ses_a1a1a1a1a1a1", "ses_b2b2b2b2b2b2", "ses_c3c3c3c3c3c3", "ses_d4d4d4d4d4d4"
	apitest.SeedExec(t, rig.Database, "the sessions' projects filled", `insert into session_projects_filled default values`)
	apitest.SeedExec(t, rig.Database, "both agents' sessions acted in OPEN",
		`insert into session_projects (session_id, project_key) values ($1, 'OPEN'), ($2, 'OPEN')`, vaultSession, openSession)
	service := core.ServiceLoginPrefixForTest + apitest.BrokerTestJob
	records := []struct {
		what   string
		record apitest.SeededSearchRecord
	}{
		{"alice's at a browser", apitest.SeededSearchRecord{CallerID: "alice"}},
		{"a personal token's, no session stored", apitest.SeededSearchRecord{CallerKind: "token", CallerID: "alice"}},
		{"a broker token's, no session stored", apitest.SeededSearchRecord{CallerKind: "broker-token", CallerID: "alice"}},
		{"the first agent's session's", apitest.SeededSearchRecord{CallerKind: "session", CallerID: vaultSession}},
		{"the first agent's broker token's", apitest.SeededSearchRecord{CallerKind: "broker-token", CallerID: "alice", ActingSession: vaultSession}},
		{"the second agent's session's", apitest.SeededSearchRecord{CallerKind: "session", CallerID: openSession}},
		{"the second agent's broker token's", apitest.SeededSearchRecord{CallerKind: "broker-token", CallerID: "alice", ActingSession: openSession}},
		{"the second agent's personal token's", apitest.SeededSearchRecord{CallerKind: "token", CallerID: "alice", ActingSession: openSession}},
		{"the service's", apitest.SeededSearchRecord{CallerKind: "broker-token", CallerID: service, ActingSession: serviceSession}},
		{"another session of the service's", apitest.SeededSearchRecord{CallerKind: "broker-token", CallerID: service, ActingSession: otherOfService}},
	}
	seeded := make([]apitest.SeededSearchRecord, len(records))
	for index, row := range records {
		seeded[index] = row.record
		seeded[index].Words = row.what
	}
	ids := apitest.SeedSearchRecords(t, rig.Database, seeded...)
	idsOf := func(places ...int) []string {
		want := make([]string, len(places))
		for index, place := range places {
			want[index] = ids[place]
		}
		return want
	}

	machine := testserver.NewBrokerCaller(t)
	ofVault := listingAgent(t, rig, machine, vaultSession, "OPEN", "VAULT")
	ofOpen := listingAgent(t, rig, machine, openSession, "OPEN")
	ofService := apitest.LiveJobNamedToken(machine.Jkt)
	ofService.Session, ofService.Projects = serviceSession, []string{"OPEN"}
	rig.Broker.Says("a-token-of-the-service", ofService)
	personal := apitest.MintListingToken(t, rig.Handler, "alice", "lists OPEN", []string{"OPEN"})
	throughPersonal := func(method, target string, _ any) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, target, nil)
		request.Header.Set("Authorization", "Bearer "+personal)
		return apitest.ServeSearch(rig.Handler, request)
	}
	atSignIn := func(method, target string, body any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, method, target, body, "alice")
	}
	now := time.Now().UTC()
	window := "/search-records?" + url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	requireEach := func(when string, ofAlice, ofFirst []string) {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			t.Run(version+", "+when, func(t *testing.T) {
				requireListedRecords(t, "alice at her sign-in", atSignIn, version+window, ofAlice)
				requireListedRecords(t, "her agent that lists OPEN and VAULT", ofVault, version+window, ofFirst)
				requireListedRecords(t, "her agent that lists OPEN", ofOpen, version+window, idsOf(5, 6, 7))
				requireListedRecords(t, "her personal token that lists OPEN", throughPersonal, version+window, nil)
				requireListedRecords(t, "the service's token that lists OPEN", holderOf(t, rig, machine, "a-token-of-the-service"), version+window, idsOf(8))
			})
		}
	}
	requireEach("while alice sees every project", ids, ids)
	apitest.AccessWrite(t, rig.Database, "give DANS to dan and make it private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: dan}
		if _, _, err := access.SetOwner(context.Background(), tx, rig.Deps.Events, "DANS", dan, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(context.Background(), tx, rig.Deps.Events, "DANS", model.ProjectPrivate, by)
		return err
	})
	requireEach("while dan's project is hidden from alice", idsOf(0, 1, 2, 4, 6, 7), idsOf(3, 4))
}

// Only a person at their own sign-in is the maker of what each of their agents searched. Alice owns
// VAULT, the one private project. Three agents of hers hold a broker's token each: one lists VAULT,
// one OPEN and one no project. Each searches every project, and so does her personal token, which
// lists no project and names no session. The agent that lists none and the one that lists OPEN each
// find their own search alone, and the personal token finds none, its own among them. The agent
// that lists VAULT sees every project, so it finds all, and so does alice at her sign-in. The total
// counts what the reader finds, and no answer holds a session. Once VAULT is public, each finds all.
func TestOnlyAPersonAtTheirOwnSignInFindsWhatTheirAgentsSearchedInEveryProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	apitest.CreateTestProject(t, rig.Handler, "OPEN", "VAULT")
	apitest.SeedExec(t, rig.Database, "alice, a full member",
		`insert into people (email, member_kind) values ('alice', 'full') on conflict (email) do update set member_kind = excluded.member_kind`)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "VAULT")
	const ofVault, ofOpen, ofNone = "ses_a1a1a1a1a1a1", "ses_b2b2b2b2b2b2", "ses_c3c3c3c3c3c3"
	machine := testserver.NewBrokerCaller(t)
	personal := testserver.PersonalTokenHolding(t, rig.Database)
	readers := []struct {
		what string
		send sendAs
	}{
		{"the agent whose token lists no project", listingAgent(t, rig, machine, ofNone)},
		{"the personal token that lists no project", func(method, target string, _ any) *httptest.ResponseRecorder {
			request := httptest.NewRequest(method, target, nil)
			request.Header.Set("Authorization", "Bearer "+personal)
			return apitest.ServeSearch(rig.Handler, request)
		}},
		{"the agent whose token lists OPEN", listingAgent(t, rig, machine, ofOpen, "OPEN")},
		{"the agent whose token lists VAULT", listingAgent(t, rig, machine, ofVault, "VAULT")},
		{"alice at her sign-in", func(method, target string, body any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, method, target, body, "alice")
		}},
	}
	all := make([]string, 4)
	for index, words := range []string{"fernhollow", "lanternwick", "copperfrond", "brindlemarsh"} {
		all[index], _ = searchPageAs(t, rig, readers[index].send, "/api/v1/search?q="+words)
	}
	now := time.Now().UTC()
	window := "/search-records?" + url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	requireEach := func(when string, finds [][]string) {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			for index, reader := range readers {
				what := version + ", " + when + ": " + reader.what
				body := requireListedRecords(t, what, reader.send, version+window, finds[index])
				for _, held := range []string{ofVault, ofOpen, ofNone, searchorigin.SessionDigest(ofVault), searchorigin.SessionDigest(ofOpen), searchorigin.SessionDigest(ofNone), "acting_session"} {
					if strings.Contains(body, held) {
						t.Errorf("%s: the answer holds %q, want no record's session in it: %s", what, held, body)
					}
				}
			}
		}
	}
	requireEach("while VAULT is private", [][]string{all[:1], nil, all[2:3], all, all})
	apitest.AccessWrite(t, rig.Database, "make VAULT public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, rig.Deps.Events, "VAULT", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	requireEach("once VAULT is public", [][]string{all, all, all, all, all})
}

func TestADelegatedTokensSearchIsTheSessionsItActsForNotTheDaemons(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDelegationAPIRig(t)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, ciphertest.DelegationProject, "Quillmarsh survey", "Notes on the survey.")
	apitest.CreateInteractionIssue(t, rig.Handler, "VAULT", "Vault roster", "Notes on the roster.")
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "VAULT")
	fixture, subject := rig.BrokerFixture, rig.BrokerFixture.Subject
	ordinary := ciphertest.TokenForm(t, fixture.Broker.URL, subject.Key,
		ciphertest.PodExchangeForm(fixture.Broker.MintSubjectToken(t, subject.Account, subject.PodUID), subject.Session))
	if ordinary.Status != http.StatusOK || ordinary.AccessToken == "" {
		t.Fatalf("the session's own pod token = %d %s, want 200 and an access token", ordinary.Status, ordinary.Body)
	}
	delegated := holderOf(t, rig.BrokerTokenRig, rig.Caller, rig.Token)
	session := holderOf(t, rig.BrokerTokenRig, testserver.DelegationCaller(t, subject.Key), ordinary.AccessToken)
	daemon := holderOf(t, rig.BrokerTokenRig, rig.Caller, fixture.Daemon.AccessToken)
	search, page := searchPageAs(t, rig.BrokerTokenRig, delegated, "/api/v1/search?q=quillmarsh")
	rank := rankOnPage(t, page, "issue", issue.Key)
	var maker *string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select acting_session_digest from search_records where id = $1::uuid`, search).Scan(&maker); err != nil {
		t.Fatalf("read the search's record: %v", err)
	}
	if maker == nil || *maker != searchorigin.SessionDigest(rig.Subject) {
		stored := "no session"
		if maker != nil {
			stored = fmt.Sprintf("the session %q", *maker)
		}
		t.Errorf("the delegated token's search holds %s, want the digest of the session it acts for, %q, not the daemon's", stored, rig.Subject)
	}
	now := time.Now().UTC()
	window := "/search-records?" + url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	requireEach := func(when string, daemonFinds []string) {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			requireListedRecords(t, version+", "+when+": the delegated token", delegated, version+window, []string{search})
			requireListedRecords(t, version+", "+when+": the session's own token", session, version+window, []string{search})
			requireListedRecords(t, version+", "+when+": the daemon's own token", daemon, version+window, daemonFinds)
		}
	}
	requireEach("while VAULT is private", nil)
	requireAnsweredAsNoRecord(t, rig.BrokerTokenRig, daemon, "while VAULT is private, the daemon's own token", search, "issue", issue.Key, rank)
	requireOpenedBy(t, "while VAULT is private, the session's own token", session, search, "issue", issue.Key, rank)
	apitest.AccessWrite(t, rig.Database, "make VAULT public", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(context.Background(), tx, rig.Deps.Events, "VAULT", model.ProjectPublic, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	requireEach("once VAULT is public", []string{search})
}

// A record holds the session that searched as a digest of its whole id, so two sessions whose ids
// differ only in their last byte never read each other's searches of every project, and neither does
// the session whose id is their first 256 bytes, which is what the access log keeps of them. Alice
// owns VAULT, the one private project, and three agents of hers list OPEN: two whose session ids have
// 300 bytes and differ in the last, and one whose id is their first 256. Each searches every project
// and finds its own search alone. A record that an earlier release stored holds a session's id in
// its own column, which no rule reads: it is no session's own, also where that id is the digest of a
// reader's session, and alice at her sign-in finds every record.
func TestTwoSessionsWhoseIdsBeginAlikeStayStrangers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	apitest.CreateTestProject(t, rig.Handler, "OPEN", "VAULT")
	apitest.SeedExec(t, rig.Database, "alice, a full member",
		`insert into people (email, member_kind) values ('alice', 'full') on conflict (email) do update set member_kind = excluded.member_kind`)
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "VAULT")
	beginning := "ses_333" + strings.Repeat("k", 249)
	machine := testserver.NewBrokerCaller(t)
	agents := []struct {
		session string
		send    sendAs
		words   string
	}{
		{beginning + strings.Repeat("k", 43) + "1", nil, "fernhollow"},
		{beginning + strings.Repeat("k", 43) + "2", nil, "lanternwick"},
		{beginning, nil, "copperfrond"},
	}
	searched := make([]string, len(agents))
	for index := range agents {
		digest := searchorigin.SessionDigest(agents[index].session)
		if !strings.Contains(digest, "-") || !strings.Contains(digest, "_") {
			t.Fatalf("the digest %q of the session of %d bytes lacks a - or a _, so the rule's SQL spelling of them goes unread", digest, len(agents[index].session))
		}
		agents[index].send = listingAgent(t, rig, machine, agents[index].session, "OPEN")
		searched[index], _ = searchPageAs(t, rig, agents[index].send, "/api/v1/search?q="+agents[index].words)
		var stored, plain *string
		if err := rig.Database.Pool.QueryRow(context.Background(), `select acting_session_digest, acting_session from search_records where id = $1::uuid`, searched[index]).Scan(&stored, &plain); err != nil {
			t.Fatalf("read the record of the search by the session of %d bytes: %v", len(agents[index].session), err)
		}
		if stored == nil || *stored != digest || plain != nil {
			t.Errorf("the record of the search by the session of %d bytes holds the digest %v and the id %v, want the digest %q and no id", len(agents[index].session), stored, plain, digest)
		}
	}
	earlier := apitest.SeedSearchRecords(t, rig.Database,
		apitest.SeededSearchRecord{CallerKind: "broker-token", CallerID: "alice", Words: "an earlier record of the second session"},
		apitest.SeededSearchRecord{CallerKind: "broker-token", CallerID: "alice", Words: "an earlier record of the session of the beginning"},
		apitest.SeededSearchRecord{CallerKind: "broker-token", CallerID: "alice", Words: "an earlier record of a session named as the digest of the beginning"})
	for index, session := range []string{agents[1].session, beginning, searchorigin.SessionDigest(beginning)} {
		apitest.SeedExec(t, rig.Database, "an earlier release's record holds the session's id",
			`update search_records set acting_session = $1 where id = $2::uuid`, session, earlier[index])
	}
	now := time.Now().UTC()
	window := "/search-records?" + url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for index, agent := range agents {
			requireListedRecords(t, fmt.Sprintf("%s: the session of %d bytes that searched %s", version, len(agent.session), agent.words), agent.send, version+window, searched[index:index+1])
		}
		requireListedRecords(t, version+": alice at her sign-in", func(method, target string, body any) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, method, target, body, "alice")
		}, version+window, append(slices.Clone(searched), earlier...))
	}
}

func listingAgent(t *testing.T, rig *testserver.BrokerTokenRig, machine *testserver.BrokerCaller, session string, projects ...string) sendAs {
	t.Helper()
	answer := apitest.PersonScopedTokenAnswer(machine.Jkt)
	answer.Session, answer.Projects = session, projects
	rig.Broker.Says("a-token-of-"+session, answer)
	return holderOf(t, rig, machine, "a-token-of-"+session)
}

func requireListedRecords(t *testing.T, what string, send sendAs, path string, want []string) string {
	t.Helper()
	response := send(http.MethodGet, path, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("%s: GET %s answered %d %s, want 200", what, path, response.Code, response.Body.String())
	}
	body := response.Body.String()
	answer := apitest.DecodeBody[searchRecordsAnswer](t, response)
	wordsOf := map[string]string{}
	for _, item := range answer.Items {
		wordsOf[item.ID] = item.Words
	}
	for _, id := range want {
		if _, listed := wordsOf[id]; !listed {
			t.Errorf("%s: the list leaves out the record %s, want it listed", what, id)
		}
		delete(wordsOf, id)
	}
	for id, words := range wordsOf {
		t.Errorf("%s: the list holds the record %s of the search %q, want it left out", what, id, words)
	}
	if answer.Total == nil || *answer.Total != len(want) {
		t.Errorf("%s: the list's total is %s, want %d", what, searchRecordsTotal(answer), len(want))
	}
	return body
}

// A direct key read is recorded with the projects its key can name counted beside those the search
// named, and is listed to a reader who may see one of the key's projects and from whom none of them
// is hidden, the searcher among them: OPEN21 can name OPEN-21, of a project all see, and OPEN2-1, a
// private issue. OPEN31 can name no project that is hidden, since OPEN3 does not exist. Alice sees
// every project, erin no private one, gus SECRET alone of the private ones, and iris SECRET until
// she has searched. A search that names no project is listed only to its searcher and to alice,
// since a project is hidden from each of the others. A server that knows only the count must not
// list a record of a key that is hidden from erin: while two builds run side by side it reads the
// records that the other one stores.
func TestASearchRecordOfAnIssueKeyIsListedOnlyToAReaderWhoMaySeeItsProject(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	const erin, gus, iris = "erin@example.com", "gus@example.com", "iris@example.com"
	for _, project := range []string{"OPEN", "OPEN2", "SECRET", "VAULT2"} {
		apitest.CreateInteractionIssue(t, handler, project, "Lanternwick roster", "Notes on the roster.")
	}
	apitest.SeedExec(t, database, "alice, erin, gus and iris, full members",
		`insert into people (email, member_kind) values ('alice', 'full'), ($1, 'full'), ($2, 'full'), ($3, 'full')
		on conflict (email) do update set member_kind = excluded.member_kind`, erin, gus, iris)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: "alice"}
	for _, project := range []string{"OPEN2", "SECRET", "VAULT2"} {
		if _, _, err := access.SetOwner(ctx, tx, deps.Events, project, "alice", by); err != nil {
			t.Fatalf("give %s to alice: %v", project, err)
		}
		if _, _, err := access.SetVisibility(ctx, tx, deps.Events, project, model.ProjectPrivate, by); err != nil {
			t.Fatalf("make %s private: %v", project, err)
		}
	}
	for _, person := range []string{gus, iris} {
		if _, _, err := access.AddPrincipal(ctx, tx, deps.Events, "SECRET", access.PrincipalPerson, person, by); err != nil {
			t.Fatalf("name %s on SECRET's access list: %v", person, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}

	searches := []struct {
		words, login, project string
		direct                bool
		count                 int
		hidden                string
	}{
		{words: "OPEN-1", login: "alice", direct: true, count: 1},
		{words: "open-999", login: "alice", direct: true, count: 1},
		{words: "OPEN1", login: "alice", direct: true, count: 1},
		{words: "OPEN21", login: "alice", direct: true, count: 2, hidden: "OPEN2"},
		{words: "OPEN21", login: erin, direct: true, count: 2, hidden: "OPEN2"},
		{words: "OPEN31", login: "alice", direct: true, count: 2},
		{words: "OPEN31", login: erin, direct: true, count: 2},
		{words: "OPEN-1", login: "alice", project: "OPEN", direct: true, count: 1},
		{words: "OPEN21", login: "alice", project: "OPEN", direct: true, count: 2, hidden: "OPEN2"},
		{words: "NOPE-999", login: "alice"},
		{words: "1", login: "alice"},
		{words: "999", login: "alice"},
		{words: "SECRET-999", login: erin},
		{words: "SECRET-1", login: "alice", direct: true, count: 1, hidden: "SECRET"},
		{words: "SECRET-1", login: iris, direct: true, count: 1, hidden: "SECRET"},
		{words: "SECRET-999", login: "alice", direct: true, count: 1, hidden: "SECRET"},
		{words: "secret-1", login: "alice", direct: true, count: 1, hidden: "SECRET"},
		{words: "secret-999", login: "alice", direct: true, count: 1, hidden: "SECRET"},
		{words: "SECRET 1", login: "alice", direct: true, count: 1, hidden: "SECRET"},
		{words: "SECRET 999", login: "alice", direct: true, count: 1, hidden: "SECRET"},
		{words: "SECRET1", login: "alice", direct: true, count: 1, hidden: "SECRET"},
		{words: "SECRET999", login: "alice", direct: true, count: 3, hidden: "SECRET"},
		{words: "SECRET-1", login: "alice", project: "OPEN", direct: true, count: 2, hidden: "SECRET"},
		{words: "SECRET-1", login: "alice", project: "SECRET", direct: true, count: 1, hidden: "SECRET"},
		{words: "VAULT21", login: "alice", direct: true, count: 2, hidden: "VAULT2"},
		{words: "VAULT2999", login: "alice", direct: true, count: 4, hidden: "VAULT2"},
	}
	var all, ofErin, ofGus, ofIris []string
	words := map[string]string{}
	for _, search := range searches {
		query := url.Values{"q": {search.words}, "kind": {"issue"}}
		what := search.login + ": " + search.words
		if search.project != "" {
			query.Set("project", search.project)
			what += " in " + search.project
		}
		id := apitest.SearchIDOf(t, search.login+"'s search of issues for "+search.words,
			apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?"+query.Encode(), search.login, "")))
		all, words[id] = append(all, id), what
		listed := func(reader string) bool { return search.project != "" || search.login == reader }
		if search.hidden == "" && listed(erin) {
			ofErin = append(ofErin, id)
		}
		if (search.hidden == "" || search.hidden == "SECRET") && listed(gus) {
			ofGus = append(ofGus, id)
		}
		if search.hidden == "" && listed(iris) {
			ofIris = append(ofIris, id)
		}
	}
	api.ServerDetachedForTest(served).Wait()
	apitest.AccessWrite(t, database, "take iris off SECRET's access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(ctx, tx, deps.Events, "SECRET", access.PrincipalPerson, iris, by)
		return err
	})
	for index, search := range searches {
		record := oneSearchRecord(t, database, "id = $1::uuid", all[index])
		if (record.Shape == core.SearchShapeIssueKey) != search.direct {
			t.Fatalf("%s's search of issues for %s has the shape %s, want the direct key read: %t", search.login, search.words, record.Shape, search.direct)
		}
		if record.Filters.ProjectCount != search.count {
			t.Errorf("the record of the search %q counts %d projects, want %d", words[all[index]], record.Filters.ProjectCount, search.count)
		}
		if record.Filters.ProjectCount <= len(record.Filters.Projects) && search.hidden != "" && search.project != search.hidden {
			t.Errorf("a server that knows only the count lists the record of the search %q to erin, who may not see %s", words[all[index]], search.hidden)
		}
	}

	now := time.Now().UTC()
	window := "/api/v2/search-records?" + url.Values{
		"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	for _, reader := range []struct {
		login string
		want  []string
	}{{"alice", all}, {erin, ofErin}, {gus, ofGus}, {iris, ofIris}} {
		answer := readSearchRecords(t, handler, window, reader.login)
		read := searchRecordIDs(answer)
		for _, id := range all {
			if got, want := slices.Contains(read, id), slices.Contains(reader.want, id); got != want {
				t.Errorf("%s reads the record of the search %q: %t, want %t", reader.login, words[id], got, want)
			}
		}
		if answer.Total == nil || *answer.Total != len(reader.want) {
			t.Errorf("%s reads a total of %s, want %d", reader.login, searchRecordsTotal(answer), len(reader.want))
		}
	}

	newest := oneSearchRecord(t, database, "id = $1::uuid", all[len(all)-1])
	afterNewest := window + "&" + url.Values{"after": {newest.SearchedAt.UTC().Format(time.RFC3339Nano) + "," + all[len(all)-1]}}.Encode()
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, afterNewest, nil, "alice"); response.Code != http.StatusOK {
		t.Errorf("alice's read after the newest record answered %d %s, want 200", response.Code, response.Body.String())
	}
	requireOpenedHitRefused(t, "erin's read after the newest record, one of a key of VAULT2",
		apitest.DispatchRequest(t, handler, http.MethodGet, afterNewest, nil, erin), apicode.PositionInvalid)
}

// A person's session and personal token can see fewer projects than the person: alice searches
// OPEN21 at a browser and finds OPEN2-1, an issue of her private project, so the record is listed
// to her, and to her session and her token that list OPEN2, which see every project, and to no
// credential of hers that does not list it. Neither the session nor the token made the search.
func TestAPersonsRecordOfAKeySearchIsListedToTheirCredentialsThatSeeTheKeysProjects(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	for _, project := range []string{"OPEN", "OPEN2"} {
		apitest.CreateInteractionIssue(t, rig.Handler, project, "Lanternwick roster", "Notes on the roster.")
	}
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, "OPEN2")
	id := apitest.SearchIDOf(t, "alice's search of issues for OPEN21",
		apitest.ServeSearch(rig.Handler, apitest.SearchAs("/api/v1/search?q=OPEN21&kind=issue", "alice", "")))
	api.ServerDetachedForTest(rig.Served).Wait()
	record := oneSearchRecord(t, rig.Database, "id = $1::uuid", id)
	if record.Shape != core.SearchShapeIssueKey || record.Total == nil {
		t.Fatalf("alice's search for OPEN21 is recorded with the shape %s and the total %v, want a direct key read with a total", record.Shape, record.Total)
	}
	if *record.Total != 1 {
		t.Fatalf("alice's search for OPEN21 found %d issues, want OPEN2-1 alone", *record.Total)
	}

	now := time.Now().UTC()
	window := "/api/v2/search-records?" + url.Values{
		"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()
	machine := testserver.NewBrokerCaller(t)
	asSession := func(token string, projects ...string) *http.Request {
		credential := apitest.PersonScopedTokenAnswer(machine.Jkt)
		credential.Person, credential.Projects = "alice", projects
		rig.Broker.Says(token, credential)
		return machine.Presenting(t, http.MethodGet, window, token, nil)
	}
	asToken := func(projects ...string) *http.Request {
		token := apitest.MintListingToken(t, rig.Handler, "alice", "lists "+strings.Join(projects, " and "), projects)
		request := httptest.NewRequest(http.MethodGet, window, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		return request
	}
	for _, reader := range []struct {
		name    string
		request *http.Request
		want    bool
	}{
		{"alice at a browser", apitest.SearchAs(window, "alice", ""), true},
		{"her session that lists OPEN and OPEN2", asSession("lists-both", "OPEN", "OPEN2"), true},
		{"her session that lists OPEN", asSession("lists-open", "OPEN"), false},
		{"her token that lists OPEN and OPEN2", asToken("OPEN", "OPEN2"), true},
		{"her token that lists OPEN", asToken("OPEN"), false},
	} {
		response := apitest.ServeSearch(rig.Handler, reader.request)
		if response.Code != http.StatusOK {
			t.Fatalf("the read of %s answered %d %s, want 200", reader.name, response.Code, response.Body.String())
		}
		answer := apitest.DecodeBody[searchRecordsAnswer](t, response)
		if got := slices.Contains(searchRecordIDs(answer), id); got != reader.want {
			t.Errorf("%s reads alice's record of OPEN21: %t, want %t", reader.name, got, reader.want)
		}
	}
}

func TestASearchRecordsRuleReadsTheProjectsOfAKeyAsTheSearchDoes(t *testing.T) {
	t.Parallel()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	for _, text := range []string{
		"SECRET-999", "secret-999", "SECRET 999", "SECRET - 9", "SECRET\t-9", "SECRET999", "SECRET2999", "SECRET20", "AB12", "A12",
		"INFRA-0042", "INFRA-0", "ABCDEFGHIJ-1", "ABCDEFGHIJ123456789", "ABCDEFGHIJK-1", "INFRA-1234567890", "INFRA-1042.",
		"999", "A-1", "utf-8", "words of INFRA-1", `"INFRA-1"`,
	} {
		want := []string{}
		keys, _ := core.SearchKeyFormsForTest(text)
		for _, key := range keys {
			project, _, _ := strings.Cut(key, "-")
			want = append(want, project)
		}
		var got []string
		if err := database.Pool.QueryRow(t.Context(), `select array(`+core.SearchKeyProjectsSQL("$1::text")+`)`, text).Scan(&got); err != nil {
			t.Fatalf("read the projects of %q: %v", text, err)
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("the records' rule reads the projects %q in %q, want the search's %q", got, text, want)
		}
	}
}

// A search's record is held to every project the search named, though it keeps only the first
// ten of them. Alice searches through GET /api/v2/search-results naming the ten projects ROSTER0
// to ROSTER9 and then VAULT, a private project of hers; she searches the ten ROSTER projects
// alone, a record that keeps every project it names; and she searches VAULT alone.
// She searches both sets of projects for the issue key ROSTER0-1 too, a direct key read.
// Erin, an open member who sees every ROSTER project and not VAULT, reads the two searches of the
// ten alone and a total of 2. Replaying the recorded searches as Frank's own tests the same
// project filter for a restricted member listed on the ROSTER projects but not VAULT.
func TestASearchRecordOfMoreProjectsThanItKeepsIsHeldToEveryProjectItNamed(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	const erin, frank = "erin@example.com", "frank@example.com"
	var rosters []string
	for index := range 10 {
		rosters = append(rosters, fmt.Sprintf("ROSTER%d", index))
	}
	for _, key := range append(slices.Clone(rosters), "VAULT") {
		created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key + " project"}, "alice")
		if created.Code != http.StatusCreated {
			t.Fatalf("create the project %s: status=%d body=%s", key, created.Code, created.Body.String())
		}
	}
	apitest.SeedExec(t, database, "alice and erin, full members, and frank, a restricted member",
		`insert into people (email, member_kind) values ('alice', 'full'), ($1, 'full'), ($2, 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`, erin, frank)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: "alice"}
	if _, _, err := access.SetOwner(ctx, tx, deps.Events, "VAULT", "alice", by); err != nil {
		t.Fatalf("give VAULT to alice: %v", err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, deps.Events, "VAULT", model.ProjectPrivate, by); err != nil {
		t.Fatalf("make VAULT private: %v", err)
	}
	for _, key := range rosters {
		if _, _, err := access.AddPrincipal(ctx, tx, deps.Events, key, access.PrincipalPerson, frank, by); err != nil {
			t.Fatalf("name frank on %s's access list: %v", key, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}

	named := url.Values{"q": {"vaultkeeper"}, "project": append(slices.Clone(rosters), "VAULT")}
	ofEleven := apitest.SearchIDOf(t, "alice's search of the ten ROSTER projects and VAULT",
		apitest.ServeSearch(handler, apitest.SearchAs("/api/v2/search-results?"+named.Encode(), "alice", "")))
	ten := url.Values{"q": {"vaultkeeper"}, "project": rosters}
	ofTen := apitest.SearchIDOf(t, "alice's search of the ten ROSTER projects",
		apitest.ServeSearch(handler, apitest.SearchAs("/api/v2/search-results?"+ten.Encode(), "alice", "")))
	ofVault := apitest.SearchIDOf(t, "alice's search of VAULT", apitest.ServeSearch(handler, apitest.SearchAs("/api/v2/search-results?q=vaultkeeper&project=VAULT", "alice", "")))
	keyOf := func(what string, projects []string) string {
		query := url.Values{"q": {"ROSTER0-1"}, "kind": {"issue"}, "project": projects}
		return apitest.SearchIDOf(t, "alice's search of "+what+" for ROSTER0-1",
			apitest.ServeSearch(handler, apitest.SearchAs("/api/v2/search-results?"+query.Encode(), "alice", "")))
	}
	keyOfEleven, keyOfTen := keyOf("eleven projects", named["project"]), keyOf("the ten ROSTER projects", rosters)
	api.ServerDetachedForTest(served).Wait()
	for _, id := range []string{keyOfEleven, keyOfTen} {
		if record := oneSearchRecord(t, database, "id = $1::uuid", id); record.Shape != core.SearchShapeIssueKey {
			t.Fatalf("the search for ROSTER0-1 has the shape %s, want %s", record.Shape, core.SearchShapeIssueKey)
		}
	}
	now := time.Now().UTC()
	window := "/api/v2/search-records?" + url.Values{
		"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()

	if answer := readSearchRecords(t, handler, window, erin); !slices.Equal(searchRecordIDs(answer), []string{ofTen, keyOfTen}) ||
		answer.Total == nil || *answer.Total != 2 {
		t.Errorf("erin reads %v and a total of %s, want the searches of the ten ROSTER projects (%s, and %s for a key) alone and a total of 2, not those of eleven projects (%s, and %s for a key) nor the search of VAULT (%s)",
			searchRecordIDs(answer), searchRecordsTotal(answer), ofTen, keyOfTen, ofEleven, keyOfEleven, ofVault)
	}
	all := []string{ofEleven, ofTen, ofVault, keyOfEleven, keyOfTen}
	if read := searchRecordIDs(readSearchRecords(t, handler, window, "alice")); !slices.Equal(read, all) {
		t.Errorf("alice reads %v, want her searches of eleven projects, of the ten ROSTER projects and of VAULT, and those of eleven and of ten projects for a key: %v", read, all)
	}
	apitest.SeedExec(t, database, "record the same completed searches as frank's", `
		update search_records set caller_id = $1 where id::text = any($2)
	`, frank, all)
	if answer := readSearchRecords(t, handler, window, frank); !slices.Equal(searchRecordIDs(answer), []string{ofTen, keyOfTen}) ||
		answer.Total == nil || *answer.Total != 2 {
		t.Errorf("frank reads %v and a total of %s, want his searches of the ten ROSTER projects (%s, and %s for a key) alone and a total of 2",
			searchRecordIDs(answer), searchRecordsTotal(answer), ofTen, keyOfTen)
	}
}

// A record's caller is the person its credential acts for, whatever the credential: a search made
// through a person's own agent token names that person as its caller id, as the request's line
// does (caller kind token), just as the person's search at a browser does (caller kind user). Dave,
// a restricted member whom only DAVE's access list names, searches ROSTER both ways; his token lists
// DAVE, as a restricted member's token lists the projects it works in. Carol, a restricted member
// whom ROSTER's access list names, shares no project with dave and may not see him, so she reads
// neither record and a total of 0; alice, an open member, reads both.
func TestASearchRecordOfAPersonsAgentTokenIsHeldToThePersonRule(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	const carol, dave = "carol@example.com", "dave@example.com"
	apitest.CreateInteractionIssue(t, handler, "ROSTER", "Fennelgate roster", "Notes on the roster.")
	apitest.CreateTestProject(t, handler, "DAVE")
	apitest.SeedExec(t, database, "carol and dave, restricted members",
		`insert into people (email, member_kind) values ($1, 'restricted'), ($2, 'restricted')`, carol, dave)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, listed := range []struct{ project, person string }{{"ROSTER", carol}, {"DAVE", dave}} {
		if _, _, err := access.AddPrincipal(ctx, tx, deps.Events, listed.project, access.PrincipalPerson, listed.person, model.Actor{Kind: "user", ID: "alice"}); err != nil {
			t.Fatalf("name %s on %s's access list: %v", listed.person, listed.project, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}
	minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "dave's agent", "projects": []string{"DAVE"}}, dave)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint dave's token listing DAVE: status=%d body=%s", minted.Code, minted.Body.String())
	}
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted)

	const target = "/api/v1/search?q=fennelgate&project=ROSTER"
	atBrowser := apitest.SearchIDOf(t, "dave's search at his browser", apitest.ServeSearch(handler, apitest.SearchAs(target, dave, "")))
	throughToken := httptest.NewRequest(http.MethodGet, target, nil)
	throughToken.Header.Set("Authorization", "Bearer "+token.Token)
	ofToken := apitest.SearchIDOf(t, "dave's search through his agent token", apitest.ServeSearch(handler, throughToken))
	api.ServerDetachedForTest(served).Wait()
	if record := oneSearchRecord(t, database, "id = $1::uuid", ofToken); record.CallerKind != accesslog.KindToken || record.CallerID != dave {
		t.Fatalf("dave's search through his agent token is recorded as caller %s %q, want %s %q", record.CallerKind, record.CallerID, accesslog.KindToken, dave)
	}
	now := time.Now().UTC()
	window := "/api/v2/search-records?" + url.Values{
		"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()

	if answer := readSearchRecords(t, handler, window, carol); len(answer.Items) != 0 || answer.Total == nil || *answer.Total != 0 {
		t.Errorf("carol reads %v and a total of %s, want neither dave's search at his browser (%s) nor his search through his agent token (%s), and a total of 0",
			searchRecordIDs(answer), searchRecordsTotal(answer), atBrowser, ofToken)
	}
	if read := searchRecordIDs(readSearchRecords(t, handler, window, "alice")); !slices.Contains(read, atBrowser) || !slices.Contains(read, ofToken) {
		t.Errorf("alice reads %v, want dave's two searches (%s and %s)", read, atBrowser, ofToken)
	}
}

// A broker-issued token's search names the person it acts for, or its service. An open
// member reads both records; a restricted member reads neither another person's record
// nor a service's record, even when the member is listed on the searched project.
func TestASearchRecordOfABrokerTokenIsHeldToThePersonRuleOfWhomItActsFor(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	ctx := context.Background()
	const carol, dave = "carol@example.com", "dave@example.com"
	apitest.CreateInteractionIssue(t, rig.Handler, "ROSTER", "Fennelgate roster", "Notes on the roster.")
	apitest.SeedExec(t, rig.Database, "carol and dave, restricted members",
		`insert into people (email, member_kind) values ($1, 'restricted'), ($2, 'restricted')`, carol, dave)
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access writes: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, _, err := access.AddPrincipal(ctx, tx, rig.Deps.Events, "ROSTER", access.PrincipalPerson, carol, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatalf("name carol on ROSTER's access list: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access writes: %v", err)
	}
	davesMachine, fleet := testserver.NewBrokerCaller(t), testserver.NewBrokerCaller(t)
	actsForDave := apitest.PersonScopedTokenAnswer(davesMachine.Jkt)
	actsForDave.Person = dave
	const davesToken, fleetsToken = "a-token-the-broker-issued-acting-for-dave", "a-token-the-broker-issued-for-a-fleet"
	rig.Broker.Says(davesToken, actsForDave)
	rig.Broker.Says(fleetsToken, apitest.ServiceOnlyToken(fleet.Jkt))

	const target = "/api/v1/search?q=fennelgate&project=ROSTER"
	ofDave := apitest.SearchIDOf(t, "dave's search through a broker token", apitest.ServeSearch(rig.Handler, davesMachine.Presenting(t, http.MethodGet, target, davesToken, nil)))
	ofFleet := apitest.SearchIDOf(t, "the fleet's search through its service token", apitest.ServeSearch(rig.Handler, fleet.Presenting(t, http.MethodGet, target, fleetsToken, nil)))
	api.ServerDetachedForTest(rig.Served).Wait()
	for id, want := range map[string]string{ofDave: dave, ofFleet: core.ServiceLoginPrefixForTest + apitest.BrokerTestService} {
		if record := oneSearchRecord(t, rig.Database, "id = $1::uuid", id); record.CallerKind != accesslog.KindBrokerToken || record.CallerID != want {
			t.Fatalf("search %s is recorded as caller %s %q, want %s %q", id, record.CallerKind, record.CallerID, accesslog.KindBrokerToken, want)
		}
	}
	now := time.Now().UTC()
	window := "/api/v2/search-records?" + url.Values{
		"from": {now.Add(-time.Hour).Format(time.RFC3339Nano)}, "to": {now.Add(time.Hour).Format(time.RFC3339Nano)}}.Encode()

	if answer := readSearchRecords(t, rig.Handler, window, carol); len(answer.Items) != 0 ||
		answer.Total == nil || *answer.Total != 0 {
		t.Errorf("carol reads %v and a total of %s, want neither the fleet's search (%s) nor dave's (%s), and a total of 0",
			searchRecordIDs(answer), searchRecordsTotal(answer), ofFleet, ofDave)
	}
	if read := searchRecordIDs(readSearchRecords(t, rig.Handler, window, "alice")); !slices.Contains(read, ofDave) || !slices.Contains(read, ofFleet) {
		t.Errorf("alice reads %v, want dave's search (%s) and the fleet's (%s)", read, ofDave, ofFleet)
	}
}

func requireSearchRecordItem(t *testing.T, what string, item map[string]json.RawMessage, rank int, hit string, visible bool, shown []string, seenIssue string) {
	t.Helper()
	var gotRank int
	if err := json.Unmarshal(item["rank"], &gotRank); err != nil || gotRank != rank {
		t.Errorf("%s names rank %s, want %d", what, item["rank"], rank)
	}
	if !visible {
		if got := memberNames(item); !slices.Equal(got, []string{"rank"}) {
			t.Errorf("%s (%s) is listed with %v, want its rank alone, with no kind, id, address or owner", what, hit, got)
		}
		return
	}
	if got := memberNames(item); !slices.Equal(got, shown) {
		t.Errorf("%s (%s) is listed with %v, want %v", what, hit, got, shown)
	}
	var shownItem struct {
		Kind  string `json:"kind"`
		ID    string `json:"id"`
		Ref   string `json:"ref"`
		Title string `json:"title"`
		Owner struct {
			Project  string  `json:"project"`
			IssueKey *string `json:"issue_key"`
		} `json:"owner"`
	}
	encoded, _ := json.Marshal(item)
	if err := json.Unmarshal(encoded, &shownItem); err != nil {
		t.Fatalf("decode %s: %v", what, err)
	}
	kind, id, _ := strings.Cut(hit, " ")
	project, _, _ := strings.Cut(id, "-")
	if shownItem.Kind != kind || shownItem.ID != id || !strings.HasPrefix(shownItem.Ref, "dispatch://") || shownItem.Title == "" ||
		shownItem.Owner.IssueKey == nil || shownItem.Owner.Project == "" {
		t.Errorf("%s names %+v, want %s %s with a dispatch:// address, a title and an owning project and issue", what, shownItem, kind, id)
	}
	if kind == "issue" && (shownItem.Ref != "dispatch://"+id || shownItem.Owner.Project != project || *shownItem.Owner.IssueKey != id) {
		t.Errorf("%s names %+v, want the address dispatch://%s and the owner %s, %s", what, shownItem, id, project, id)
	}
	if id == seenIssue && shownItem.Title != "Marrowquill harbour wall" {
		t.Errorf("%s is titled %q, want the issue's own title", what, shownItem.Title)
	}
}

// The route reads no record for a request that names no caller: GET /api/v1/search-records and
// its /api/v2 path, with no credential and with a bearer that is nobody's, are each 401 and
// answer no record's words.
func TestTheSearchRecordsRouteRefusesNoCredential(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.SeedSearchRecords(t, database, apitest.SeededSearchRecord{CallerID: "alice"})
	for _, path := range []string{"/api/v1/search-records", "/api/v2/search-records"} {
		for name, bearer := range map[string]string{"no credential": "", "a bearer that is nobody's": "a-token-nobody-holds"} {
			t.Run(path+", "+name, func(t *testing.T) {
				request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "")
				if bearer != "" {
					request.Header.Set("Authorization", "Bearer "+bearer)
				}
				response := apitest.ServeSearch(handler, request)
				if response.Code != http.StatusUnauthorized || strings.Contains(response.Body.String(), "seeded words") {
					t.Fatalf("GET %s with %s answered %d %s, want 401 and no record", path, name, response.Code, response.Body.String())
				}
			})
		}
	}
}
