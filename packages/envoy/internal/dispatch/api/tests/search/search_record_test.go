//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveSearch "github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func directSearchOrigin() searchorigin.Origin {
	return searchorigin.FromRoute(httptest.NewRequest(http.MethodGet, searchorigin.V1Search.String(), nil), searchorigin.V1Search)
}

func oneSearchRecord(t *testing.T, database *store.Store, where string, args ...any) testserver.StoredSearchRecord {
	t.Helper()
	records := testserver.SearchRecordsWhere(t, database, where, args...)
	if len(records) != 1 {
		t.Fatalf("the search records where %s %v are %d, want one: %+v", where, args, len(records), records)
	}
	return records[0]
}

// A wait for all of the server's background work would also wait for each search still running,
// since a search holds a place there from its start for the record it stores at its end.
func awaitSearchRecord(t *testing.T, database *store.Store, what, id string) testserver.StoredSearchRecord {
	t.Helper()
	return testwait.Until(t, what+"'s own search record (the records of its id)", func() ([]testserver.StoredSearchRecord, bool) {
		records := testserver.SearchRecordsWhere(t, database, "id = $1::uuid", id)
		return records, len(records) == 1
	})[0]
}

func searchStepNames(steps []searchkit.SearchStepForTest) []string {
	names := make([]string, 0, len(steps))
	for _, step := range steps {
		names = append(names, step.Name)
	}
	return names
}

func requireStepsWithinTotal(t *testing.T, what string, record testserver.StoredSearchRecord) {
	t.Helper()
	var sum int64
	reads := 0
	for _, step := range record.Steps {
		if step.US < 0 {
			t.Errorf("%s: the step %s took %d us", what, step.Name, step.US)
		}
		if step.Name == searchkit.SearchStepBM25ReadForTest {
			reads++
			if reads > 1 {
				continue
			}
		}
		if step.Name == searchkit.SearchStepEmbedForTest {
			if step.US > record.TotalUS {
				t.Errorf("%s: the embedding took %d us, past the search's total_us %d", what, step.US, record.TotalUS)
			}
			continue
		}
		if strings.HasPrefix(step.Name, "statement_") {
			continue
		}
		sum += step.US
	}
	if sum > record.TotalUS {
		t.Errorf("%s: the steps %+v take %d us, past the search's total_us %d", what, record.Steps, sum, record.TotalUS)
	}
}

func requireSearchRecordFields(t *testing.T, what string, got, want testserver.StoredSearchRecord, before, after time.Time) {
	t.Helper()
	wrong := func(field string, gotValue, wantValue any) {
		t.Helper()
		t.Errorf("%s: the record's %s is %#v, want %#v", what, field, gotValue, wantValue)
	}
	if got.Words != want.Words {
		wrong("words", got.Words, want.Words)
	}
	if got.WordsCut != want.WordsCut {
		wrong("words_cut", got.WordsCut, want.WordsCut)
	}
	gotFilters, err := json.Marshal(got.Filters)
	if err != nil {
		t.Fatalf("%s: encode the record's filters: %v", what, err)
	}
	wantFilters, err := json.Marshal(want.Filters)
	if err != nil {
		t.Fatalf("%s: encode the filters wanted: %v", what, err)
	}
	if string(gotFilters) != string(wantFilters) {
		wrong("filters", string(gotFilters), string(wantFilters))
	}
	if got.KeywordsOnly != want.KeywordsOnly {
		wrong("keywords_only", got.KeywordsOnly, want.KeywordsOnly)
	}
	if got.Source != want.Source {
		wrong("source", got.Source, want.Source)
	}
	if got.CallerKind != want.CallerKind {
		wrong("caller_kind", got.CallerKind, want.CallerKind)
	}
	if kept := accesslog.ClipID(want.CallerID); got.CallerID != kept {
		wrong("caller_id", got.CallerID, kept)
	}
	if got.ActingSession != want.ActingSession {
		wrong("acting_session", got.ActingSession, want.ActingSession)
	}
	if kept := accesslog.ClipShown(want.Client); got.Client != kept {
		wrong("client", got.Client, kept)
	}
	if !slices.Equal(got.ResultKinds, want.ResultKinds) {
		wrong("result_kinds", got.ResultKinds, want.ResultKinds)
	}
	if !slices.Equal(got.ResultIDs, want.ResultIDs) {
		wrong("result_ids", got.ResultIDs, want.ResultIDs)
	}
	if got.Offset != want.Offset {
		wrong("page_offset", got.Offset, want.Offset)
	}
	if got.Limit != want.Limit {
		wrong("page_limit", got.Limit, want.Limit)
	}
	if got.SearchedAt.Before(before.Add(-time.Second)) || got.SearchedAt.After(after.Add(time.Second)) {
		t.Errorf("%s: the record's searched_at is %s, want between the request's start %s and its answer %s, with a second of slack each side",
			what, got.SearchedAt, before, after)
	}
}

func alicesRecord(route searchorigin.Route, agent, words string) testserver.StoredSearchRecord {
	return testserver.StoredSearchRecord{Source: route.String(), CallerKind: accesslog.KindUser, CallerID: "alice", Client: agent,
		Words: words, Limit: searchkit.SearchDefaultLimitForTest}
}

func answeredResults(t *testing.T, target string, response *httptest.ResponseRecorder) (kinds, ids []string) {
	t.Helper()
	if response.Code != http.StatusOK {
		return nil, nil
	}
	var results []displaymodel.SearchResult
	if strings.HasPrefix(target, searchorigin.V2SearchResults.String()) {
		results = apitest.DecodeBody[apiMoveSearch.SearchResultsV2ForTest](t, response).Items
	} else {
		results = apitest.DecodeBody[displaymodel.SearchResponse](t, response).Results
	}
	for _, result := range results {
		kinds, ids = append(kinds, result.Kind), append(ids, result.ID)
	}
	return kinds, ids
}

func askAs(t *testing.T, handler http.Handler, path, login, agent string, body any) {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodPost, path, body, login)
	if agent != "" {
		request.Header.Set("User-Agent", agent)
	}
	if response := apitest.ServeSearch(handler, request); response.Code != http.StatusCreated {
		t.Fatalf("ask through %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
}

func newHeldDeadline() *apitest.HeldDeadline {
	return &apitest.HeldDeadline{Passed: make(chan struct{})}
}

type scriptedEmbedder struct {
	queries map[string]func(ctx context.Context) ([][]float32, error)
}

func (e *scriptedEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	if answer, scripted := e.queries[texts[0]]; inputType == embed.InputQuery && len(texts) == 1 && scripted {
		return answer(ctx)
	}
	vectors := make([][]float32, len(texts))
	for index := range texts {
		vectors[index] = apitest.DefaultVector()
	}
	return vectors, nil
}

// Identity and Limits are fakeEmbedder's.
func (e *scriptedEmbedder) Identity() string     { return embed.BedrockModel }
func (e *scriptedEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

var (
	embeddingAnswers = func(context.Context) ([][]float32, error) { return [][]float32{apitest.QueryVector()}, nil }
	embeddingFails   = func(context.Context) ([][]float32, error) {
		return nil, errors.New("the model service refused the query")
	}
	embeddingHangs = func(ctx context.Context) ([][]float32, error) { <-ctx.Done(); return nil, ctx.Err() }
)

func embeddingSignals(entered chan<- struct{}) func(context.Context) ([][]float32, error) {
	return func(ctx context.Context) ([][]float32, error) {
		select {
		case entered <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}
}

func renameMessages(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `alter table messages rename to messages_taken_away`); err != nil {
		t.Fatalf("take messages away: %v", err)
	}
}

var searchEntryPoints = map[string][]string{
	"searchAnswer": {searchorigin.V1Search.String(), searchorigin.V1SearchResults.String(), searchorigin.V2SearchResults.String()},
	"goingSearch":  {searchorigin.AnswererSource},
}

// Each search runSearch handles stores exactly one record, whatever its entry point: a search of
// each route searchAnswer serves stores one, under that route's source and the id its answer
// carries, and an answer run's goingSearch stores one for each search the run makes, source
// answerer - three for a run whose answerer searches three times.
// If this test fails because it is brittle, delete it.
func TestEverySearchEntryPointWritesOneRecord(t *testing.T) {
	t.Parallel()
	const question, asker = "when do the pelicans arrive?", "Mozilla/5.0 (X11; Linux x86_64)"
	answerer := &testserver.ScriptedAnswerer{Searches: map[string][]string{question: {"pelican", "migration", "spring arrival"}}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: answerer})
	testserver.SeedGoingProject(t, handler, "ENTRY")
	route := func(through searchorigin.Route, agent string) func(*testing.T) []testserver.StoredSearchRecord {
		return func(t *testing.T) []testserver.StoredSearchRecord {
			target := through.String() + "?q=pelican"
			response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", agent))
			want := alicesRecord(through, agent, "pelican")
			want.ID = apitest.SearchIDOf(t, target, response)
			want.ResultKinds, want.ResultIDs = answeredResults(t, target, response)
			return []testserver.StoredSearchRecord{want}
		}
	}
	drives := map[string]func(*testing.T) []testserver.StoredSearchRecord{
		searchorigin.V1Search.String():        route(searchorigin.V1Search, "dispatch/1.4.0 (entry-v1-search)"),
		searchorigin.V1SearchResults.String(): route(searchorigin.V1SearchResults, "pi-envoy/1.4.0 (entry-v1-search-results)"),
		searchorigin.V2SearchResults.String(): route(searchorigin.V2SearchResults, "codex-envoy/1.4.0 (entry-v2-search-results)"),
		searchorigin.AnswererSource: func(t *testing.T) []testserver.StoredSearchRecord {
			askAs(t, handler, "/api/v2/going-requests", "alice", asker, map[string]any{"words": question, "project": "ENTRY"})
			api.ServerDetachedForTest(served).Wait()
			var wants []testserver.StoredSearchRecord
			for _, words := range answerer.Searches[question] {
				wants = append(wants, answerer.WantRecord("alice", asker, "ENTRY", words))
			}
			return wants
		},
	}
	searches := 0
	for _, function := range slices.Sorted(maps.Keys(searchEntryPoints)) {
		for _, source := range searchEntryPoints[function] {
			t.Run(function+" from "+source, func(t *testing.T) {
				drive, driven := drives[source]
				if !driven {
					t.Fatalf("the test drives no search of %s, which %s serves", source, function)
				}
				api.ServerDetachedForTest(served).Wait()
				before := testserver.SearchRecordsWhere(t, database, "source = $1", source)
				started := time.Now()
				wants := drive(t)
				api.ServerDetachedForTest(served).Wait()
				ended := time.Now()
				after := testserver.SearchRecordsWhere(t, database, "source = $1", source)
				searches += len(wants)
				if stored := len(after) - len(before); stored != len(wants) {
					t.Fatalf("%d searches from %s stored %d records, want one each: %+v", len(wants), source, stored, after[len(before):])
				}
				fresh := after[len(before):]
				for _, want := range wants {
					found := slices.IndexFunc(fresh, func(record testserver.StoredSearchRecord) bool {
						if want.ID != "" {
							return record.ID == want.ID
						}
						return record.Words == want.Words
					})
					if found < 0 {
						t.Errorf("no record of %s is the search of %q (search_id %q)", source, want.Words, want.ID)
						continue
					}
					requireSearchRecordFields(t, fmt.Sprintf("the search of %q from %s", want.Words, source), fresh[found], want, started, ended)
				}
			})
		}
	}
	if all := testserver.SearchRecordsWhere(t, database, "true"); len(all) != searches {
		t.Fatalf("%d searches stored %d records in all, want one each", searches, len(all))
	}
}

var _ func(*api.ServerForTest, context.Context, searchorigin.Origin, searchkit.SearchParametersForTest) (displaymodel.SearchResponse, error) = api.ServerRunSearchForTest

// The zero origin names no source, and runSearch refuses it before any statement, storing no
// record: called directly, and through a route whose request carries the zero origin as a run's
// answerer origin (searchorigin.WithAnswerer), which the route then answers as a failure.
func TestRunSearchRefusesTheZeroOriginAndStoresNoRecord(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, handler, "ZERO", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	response, err := api.ServerRunSearchForTest(served, context.Background(), searchorigin.Origin{}, *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: "lighthouse", Limit: searchkit.SearchDefaultLimitForTest}))
	if !errors.Is(err, searchkit.ErrSearchWithoutOriginForTest) || response.Results != nil {
		t.Fatalf("runSearch of the zero origin answered %+v, %v, want nothing and errSearchWithoutOrigin", response, err)
	}
	request := apitest.SearchAs("/api/v1/search?q=lighthouse", "alice", "Bun/1.3.0")
	request = request.WithContext(searchorigin.WithAnswerer(request.Context(), searchorigin.Origin{}))
	if refused := apitest.ServeSearch(handler, request); refused.Code != http.StatusInternalServerError {
		t.Fatalf("a route search carrying the zero origin answered %d %s, want 500", refused.Code, refused.Body.String())
	}
	api.ServerDetachedForTest(served).Wait()
	if records := testserver.SearchRecordsWhere(t, database, "true"); len(records) != 0 {
		t.Fatalf("a search of the zero origin stored %+v, want no record", records)
	}
}

// The worst search record fits 9,000 bytes, its index entries left out, as pg_column_size of the
// whole row counts it. Three rows are measured.
//
// The first is the worst a route search stores, through GET /api/v2/search-results: words of
// 1,000 UTF-16 units, 999 random characters of three UTF-8 bytes each, which do not compress, and
// one ASCII space between its two words (the words' own comment says why); a User-Agent and a
// caller id of 300 bytes, each a three-byte character across byte 256; an author of 320
// three-byte characters, who wrote every hit; 12 distinct project keys of 10 characters, of which
// the record keeps 10 and the count; a number_project of 10 characters; a status; four kinds, the
// most a record names, since all five are every kind, which a record leaves out; a window; and 50
// hits, comments under long titles with long snippets. The client and the caller id are stored
// cut to 256 bytes, the words are stored whole and marked whole, and the row holds no title and no
// snippet.
//
// The second is the exact worst case, which no route search can both send and find hits for:
// words of exactly 1,000 random three-byte characters and no space, stored through the record's
// own insert as runSearch stores a search it took and answered (newSearchTrace, take, settle,
// storeSearchRecord), with no statement run; an origin of GET /api/v2/search-results whose client
// is the 300-byte User-Agent and whose caller is a broker token of the 300-byte caller id; the
// first row's filters, with the longest issue status; an answer of 50 results, each with a kind, a
// uuid id, a long title and a long snippet; and every other column at the largest value it takes
// (each step, the longest shape and fallback reason, a vector set, a route's status). Its client
// and caller id are stored as the access log cuts them, its words whole and marked whole, and its
// row holds no title and no snippet.
//
// The third is an answerer search, whose words no route bounds, of 2,000 such characters, its
// question's client 300 bytes: its record keeps the first 1,000 UTF-16 units of the words, marks
// them cut, and its row too fits 9,000 bytes.
// If this test fails because it is brittle, delete it.
func TestTheWorstSearchRecordRowFitsNineThousandBytes(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
	random := rand.New(rand.NewPCG(5536, 9000))
	threeByte := func(count int) string {
		var text strings.Builder
		for range count {
			text.WriteRune(rune(0x4E00 + random.IntN(0x9FA5-0x4E00)))
		}
		return text.String()
	}
	words := threeByte(500) + " " + threeByte(499)
	if units := text.Units16(words); units != contracts.SearchQueryMax || len(words) != 999*3+1 {
		t.Fatalf("the words are %d UTF-16 units and %d bytes, want %d units of three-byte characters", units, len(words), contracts.SearchQueryMax)
	}
	author := threeByte(apiMoveSearch.SearchAuthorMaxForTest)
	searcher := strings.Repeat("s", 255) + "€" + strings.Repeat("t", 42)
	agent := strings.Repeat("u", 255) + "€" + strings.Repeat("v", 42)
	if len(searcher) != 300 || len(agent) != 300 {
		t.Fatalf("the caller id and the User-Agent are %d and %d bytes, want 300", len(searcher), len(agent))
	}
	projects := make([]string, 12)
	for index := range projects {
		projects[index] = fmt.Sprintf("WORSTROW%02d", index+1)
	}
	from := time.Now().UTC().Add(-time.Minute)
	status := ""
	for _, project := range projects[:5] {
		if created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project}, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
		title := "The harbour lighthouse logbook of " + project + strings.Repeat(" kept by the night keeper through every storm of the long winter", 12)
		issue := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": title, "spec": "The keeper of " + project + " logs the tide."}, author)
		if issue.Code != http.StatusCreated {
			t.Fatalf("create the issue of %s: status=%d body=%s", project, issue.Code, issue.Body.String())
		}
		created := apitest.DecodeBody[struct {
			Key    string `json:"key"`
			Status string `json:"status"`
		}](t, issue)
		status = created.Status
		for index := range 10 {
			apitest.SearchComment(t, handler, created.Key, author, fmt.Sprintf("%s quokkaledger%d %s", words, index, strings.Repeat("the tide turned at the harbour wall ", 20)))
		}
	}
	to := time.Now().UTC().Add(time.Minute)
	query := url.Values{"q": {words}, "project": projects, "number_project": {"NUMBERPROJ"}, "status": {status}, "author": {author},
		"from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}, "kind": {"issue", "document", "comment", "message"}, "limit": {"50"}}
	response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v2/search-results?"+query.Encode(), searcher, agent))
	if response.Code != http.StatusOK {
		t.Fatalf("the worst search answered %d %s", response.Code, response.Body.String())
	}
	answer := apitest.DecodeBody[apiMoveSearch.SearchResultsV2ForTest](t, response)
	if len(answer.Items) != apiMoveSearch.SearchMaxLimitForTest {
		t.Fatalf("the worst search answered %d hits, want %d", len(answer.Items), apiMoveSearch.SearchMaxLimitForTest)
	}
	api.ServerDetachedForTest(served).Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", answer.SearchID)
	if record.Client != accesslog.ClipShown(agent) || len(record.Client) > 256 {
		t.Errorf("the client is stored as %d bytes %q, want the 300 bytes sent cut to %d as the access log cuts them", len(record.Client), record.Client, len(accesslog.ClipShown(agent)))
	}
	if record.CallerID != accesslog.ClipID(searcher) || len(record.CallerID) > 256 {
		t.Errorf("the caller id is stored as %d bytes %q, want the 300 bytes sent cut as the access log cuts them", len(record.CallerID), record.CallerID)
	}
	if len(record.ResultIDs) != apiMoveSearch.SearchMaxLimitForTest || record.Filters.ProjectCount != 12 || !slices.Equal(record.Filters.Projects, projects[:10]) ||
		record.Filters.Author != author || len(record.Filters.Kinds) != 4 || record.Words != words || record.WordsCut {
		t.Errorf("the worst record holds %d results, the filters %+v and words cut %v, want every field of the worst search, its words whole",
			len(record.ResultIDs), record.Filters, record.WordsCut)
	}
	var size int
	var row string
	if err := database.Pool.QueryRow(context.Background(),
		`select pg_column_size(t.*), t::text from search_records t where t.id = $1::uuid`, record.ID).Scan(&size, &row); err != nil {
		t.Fatalf("measure the worst row: %v", err)
	}
	for _, hit := range answer.Items {
		for what, text := range map[string]string{"title": hit.Owner.Title, "snippet": hit.Snippet} {
			if strings.Contains(row, text) {
				t.Errorf("the row holds the %s %q of a hit", what, text)
			}
		}
	}
	if strings.Contains(row, "quokkaledger") || strings.Contains(row, "harbour") {
		t.Errorf("the row holds a hit's own text: %s", row)
	}
	t.Logf("the worst search record takes %d bytes (pg_column_size(t.*)), its index entries left out", size)
	if size > 9000 {
		t.Fatalf("the worst search record takes %d bytes, past the 9,000 a record may take", size)
	}

	exact := threeByte(contracts.SearchQueryMax)
	if units := text.Units16(exact); units != contracts.SearchQueryMax || len(exact) != 3*contracts.SearchQueryMax {
		t.Fatalf("the exact worst words are %d UTF-16 units and %d bytes, want %d units and %d bytes",
			units, len(exact), contracts.SearchQueryMax, 3*contracts.SearchQueryMax)
	}
	var origin searchorigin.Origin
	sent := httptest.NewRequest(http.MethodGet, searchorigin.V2SearchResults.String(), nil)
	sent.Header.Set("User-Agent", agent)
	accesslog.HandlerFunc(searchorigin.V2SearchResults.String(), func(_ http.ResponseWriter, r *http.Request) {
		accesslog.Note(r.Context(), accesslog.KindBrokerToken, searcher)
		origin = searchorigin.FromRoute(r, searchorigin.V2SearchResults)
	}, nil).ServeHTTP(httptest.NewRecorder(), sent)
	kinds, known := apiMoveSearch.ParseSearchKindsForTest([]string{"issue", "document", "comment", "message"})
	if !known {
		t.Fatal("the four kinds of the exact worst case do not parse")
	}
	longestStatus := slices.MaxFunc(model.IssueStatuses, func(a, b string) int { return len(a) - len(b) })
	parameters := *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: exact, Projects: projects, NumberProject: "NUMBERPROJ", Status: longestStatus,
		Author: author, Since: &from, Until: &to, Kinds: kinds, Limit: apiMoveSearch.SearchMaxLimitForTest, Viewer: apitest.EveryProjectViewer})
	answered := displaymodel.SearchResponse{Results: make([]displaymodel.SearchResult, apiMoveSearch.SearchMaxLimitForTest), Total: apiMoveSearch.SearchMaxLimitForTest, Limit: apiMoveSearch.SearchMaxLimitForTest}
	taskLine, taskTail, held := strings.Cut(string(searchTaskOriginRead(t, "short-unchecked-heading.md")), "\n")
	if !held {
		t.Fatal("the named task source has no marker line")
	}
	denseSource := strings.Repeat(taskLine+"\n", 200) + strings.Replace(taskTail, "zqorigin", "quokkaledger", 1)
	denseHeadline := strings.ReplaceAll(strings.Replace(denseSource, "quokkaledger", apitest.MarkStart+"quokkaledger"+apitest.MarkEnd, 1),
		pmdoc.TaskFormComment, " ")
	denseCut := pmdoc.SearchSnippet(denseHeadline, denseSource, apitest.MarkStart, apitest.MarkEnd, pmdoc.DisplayLatest)
	denseTree, denseOrdinals, err := pmdoc.DisplaySearchSnippetJSON(denseCut, denseSource, apitest.MarkStart, apitest.MarkEnd,
		pmdoc.DisplayLatest, pmdoc.SearchSource{Text: denseSource, WindowStart: 1})
	if err != nil || len(denseOrdinals) != 200 {
		t.Fatalf("dense snippet has %d eligible comments, want 200: %v", len(denseOrdinals), err)
	}
	for index := range answered.Results {
		answered.Results[index] = displaymodel.SearchResult{Kind: "document", ID: uuid.NewString(),
			Owner: model.SearchOwner{Kind: "document",
				Title: fmt.Sprintf("The harbour lighthouse logbook %02d%s", index, strings.Repeat(" kept by the night keeper through every storm of the long winter", 12))},
			Snippet:     searchkit.MarkSnippetForTest(denseCut.Markdown, apitest.MarkStart, apitest.MarkEnd),
			SnippetTree: displaymodel.DisplayTree(denseTree), SnippetTreeTaskComments: denseOrdinals}
	}
	trace := searchkit.NewSearchTraceForTest2()
	searchkit.SearchTraceTakeForTest(trace, origin, parameters)
	printable := func(count int) string {
		var text strings.Builder
		for range count {
			text.WriteByte(byte(0x21 + random.IntN(0x7F-0x21)))
		}
		return text.String()
	}
	worstCalls := make([]searchkit.SearchEmbedCallForTest, len(searchkit.ServerQueryEmbeddersForTest(served.Server)))
	for index := range worstCalls {
		headers := make(map[string]string, len(embed.CallHeaders))
		for _, name := range embed.CallHeaders {
			headers[name] = printable(embed.CallHeaderMax)
		}
		others := make([]string, embed.CallOtherHeadersMax)
		for name := range others {
			others[name] = printable(embed.CallOtherHeaderBytes / embed.CallOtherHeadersMax)
		}
		worstCalls[index] = searchkit.SearchEmbedCallForTest{Deployment: printable(embed.CallDeploymentMax), US: math.MaxInt64, Outcome: core.SearchOutcomeTimedOutForTest, Taken: true,
			IdleUS: new(int64(math.MaxInt64)), Headers: headers, OtherHeaders: others}
	}
	for _, step := range []string{searchkit.SearchStepIndexesForTest, searchkit.SearchStepKeysForTest, searchkit.SearchStepNumnodeForTest, searchkit.SearchStepMeaningSlotForTest, searchkit.SearchStepEmbedForTest, searchkit.SearchStepBM25ReadForTest, searchkit.SearchStepEmbedWait,
		searchkit.SearchStepCountForTest, searchkit.SearchStepRound1ForTest, searchkit.SearchStepSlowestWalkForTest, searchkit.SearchStepSlowestExactForTest, searchkit.SearchStepRound2ForTest, searchkit.SearchStepPageForTest, searchkit.SearchStepHelpersForTest, searchkit.SearchStepStatementForTest,
		searchkit.SearchStepKeywordFallbackForTest, searchkit.SearchStepPostMarksForTest, api.SearchStepAsksAtCutForTest, api.SearchStepDisplayForTest} {
		switch step {
		case searchkit.SearchStepIndexesForTest:
			searchkit.SearchStepClockEndForTest(searchkit.SearchTraceStartForTest(trace, step), contracts.SearchDegradedIndexesBuilding)
		case searchkit.SearchStepEmbedForTest:
			searchkit.SearchStepClockEndEmbeddingForTest(searchkit.SearchTraceStartForTest(trace, step), searchkit.SearchFallbackEmbedCancelledForTest, searchkit.SearchTraceEmbedCallsForTest(trace))
			searchkit.SearchTraceStepsForTest(trace)[len(searchkit.SearchTraceStepsForTest(trace))-1].Calls = worstCalls
		case searchkit.SearchStepBM25ReadForTest:
			searchkit.SearchStepClockEndForTest(searchkit.SearchTraceStartForTest(trace, step), core.SearchOutcomeTimedOutForTest)
			searchkit.SearchTraceStepsForTest(trace)[len(searchkit.SearchTraceStepsForTest(trace))-1].Path = searchkit.SearchBM25NarrowForTest.String()
		case searchkit.SearchStepHelpersForTest:
			searchkit.SearchStepClockEndForTest(searchkit.SearchTraceStartForTest(trace, step), core.SearchOutcomeTimedOut)
			searchkit.SearchTraceStepsForTest(trace)[len(searchkit.SearchTraceStepsForTest(trace))-1].Helpers = &searchkit.SearchHelpersForTest{Asked: searchkit.MeaningQueueHelpersForTest, Opened: searchkit.MeaningQueueHelpersForTest}
		default:
			searchkit.SearchStepClockEndForTest(searchkit.SearchTraceStartForTest(trace, step), core.SearchOutcomeTimedOutForTest)
		}
	}
	searchkit.SearchStepClockEndForTest(searchkit.SearchTraceStartForTest(trace, searchkit.SearchStepBM25ReadForTest), core.SearchOutcomeOK)
	searchkit.SearchTraceStepsForTest(trace)[len(searchkit.SearchTraceStepsForTest(trace))-1].Path = searchkit.SearchBM25NarrowForTest.String()
	searchkit.SearchStepClockEndForTest(searchkit.SearchTraceStartForTest(trace, searchkit.SearchStepCountForTest), core.SearchOutcomeOK)
	searchkit.SearchStepClockEndForTest(searchkit.SearchTraceStartForTest(trace, searchkit.SearchStepPageForTest), core.SearchOutcomeOK)
	dropped := searchkit.SearchColdDropsForTest{Count: math.MaxInt}
	for index := range 10 {
		dropped.Sample = append(dropped.Sample, [2]string{"message_block", projects[index]})
	}
	sampleJSON, err := json.Marshal(dropped)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the full cold-budget drop sample takes %d JSON bytes", len(sampleJSON))
	searchkit.AppendSearchTraceStepsForTest(trace, searchkit.SearchStep{Name: searchkit.SearchStepColdDroppedForTest, Outcome: core.SearchOutcomeTimedOut, Dropped: &dropped})
	widest := slices.MaxFunc([]core.MeaningFilteredOutcomeForTest{core.MeaningFilteredCompleteForTest, core.MeaningFilteredRowBoundForTest, core.MeaningFilteredTimedOutForTest, core.MeaningFilteredIndexesMissingForTest},
		func(a, b core.MeaningFilteredOutcomeForTest) int { return len(a.String()) - len(b.String()) })
	passes := []searchkit.SearchStep{
		{Name: searchkit.SearchStepFilteredPassForTest, US: math.MaxInt64, Outcome: widest.String(), Path: "document"},
		{Name: searchkit.SearchStepFilteredPassForTest, US: math.MaxInt64, Outcome: widest.String(), Path: "comment"},
		{Name: searchkit.SearchStepFilteredPassForTest, US: math.MaxInt64, Outcome: widest.String(), Path: "message"},
	}
	searchkit.AppendSearchTraceStepsForTest(trace, passes...)
	searchkit.SearchTraceNoteShapeForTest(trace, searchkit.SearchShapeMeaningAsOfScopedForTest)
	searchkit.SearchTraceNoteVectorSetForTest(trace, embed.BedrockModel)
	searchkit.SearchTraceSettleForTest(trace, context.Background(), answered, nil)
	status503 := http.StatusServiceUnavailable
	(*searchkit.SearchTraceHttpStatusForTest(trace)), (*searchkit.SearchTraceTotalUSForTest(trace)) = &status503, math.MaxInt64
	api.ServerStoreSearchRecordForTest(served, context.Background(), trace)
	api.ServerDetachedForTest(served).Wait()
	exactRecord := oneSearchRecord(t, database, "id = $1::uuid", searchkit.SearchTraceRecordIDForTest(trace))
	if exactRecord.Client != accesslog.ClipShown(agent) || len(exactRecord.Client) > 256 {
		t.Errorf("the exact worst case's client is stored as %d bytes %q, want the 300 bytes sent cut to %d as the access log cuts them",
			len(exactRecord.Client), exactRecord.Client, len(accesslog.ClipShown(agent)))
	}
	if exactRecord.CallerID != accesslog.ClipID(searcher) || len(exactRecord.CallerID) > 256 {
		t.Errorf("the exact worst case's caller id is stored as %d bytes %q, want the 300 bytes sent cut to %d as the access log cuts them",
			len(exactRecord.CallerID), exactRecord.CallerID, len(accesslog.ClipID(searcher)))
	}
	if exactRecord.Words != exact || exactRecord.WordsCut {
		t.Errorf("the exact worst case's words are stored as %d UTF-16 units, cut %v, want the %d characters sent, whole and not cut",
			text.Units16(exactRecord.Words), exactRecord.WordsCut, contracts.SearchQueryMax)
	}
	if len(exactRecord.ResultIDs) != apiMoveSearch.SearchMaxLimitForTest || exactRecord.CallerKind != accesslog.KindBrokerToken || exactRecord.Filters.ProjectCount != 12 ||
		!slices.Equal(exactRecord.Filters.Projects, projects[:10]) || exactRecord.Filters.Author != author || len(exactRecord.Filters.Kinds) != 4 {
		t.Errorf("the exact worst record holds %d results, the caller kind %s and the filters %+v, want every field of the worst case",
			len(exactRecord.ResultIDs), exactRecord.CallerKind, exactRecord.Filters)
	}
	dropAt := slices.IndexFunc(exactRecord.Steps, func(step searchkit.SearchStep) bool { return step.Name == searchkit.SearchStepColdDroppedForTest })
	if dropAt < 0 || exactRecord.Steps[dropAt].Dropped == nil || exactRecord.Steps[dropAt].Dropped.Count != math.MaxInt ||
		!slices.Equal(exactRecord.Steps[dropAt].Dropped.Sample, dropped.Sample) {
		t.Fatalf("the exact worst record did not retain all 10 dropped meaning items: %+v", exactRecord.Steps)
	}
	sameStep := func(a, b searchkit.SearchStep) bool {
		return a.Name == b.Name && a.US == b.US && a.Outcome == b.Outcome && a.Path == b.Path && a.Calls == nil && b.Calls == nil && a.Dropped == nil && b.Dropped == nil
	}
	if kept := slices.DeleteFunc(slices.Clone(exactRecord.Steps), func(step searchkit.SearchStep) bool { return step.Name != searchkit.SearchStepFilteredPassForTest }); !slices.EqualFunc(kept, passes, sameStep) {
		t.Fatalf("the exact worst record kept the filtered_pass steps %+v, want %+v", kept, passes)
	}
	if at := slices.IndexFunc(exactRecord.Steps, func(step searchkit.SearchStep) bool { return step.Name == searchkit.SearchStepEmbedForTest }); at < 0 || len(exactRecord.Steps[at].Calls) != len(worstCalls) {
		t.Errorf("the exact worst record lists the steps %+v, want an embed step with its %d calls", exactRecord.Steps, len(worstCalls))
	}
	if err := database.Pool.QueryRow(context.Background(),
		`select pg_column_size(t.*), t::text from search_records t where t.id = $1::uuid`, exactRecord.ID).Scan(&size, &row); err != nil {
		t.Fatalf("measure the exact worst row: %v", err)
	}
	if strings.Contains(row, "snippet_tree_task_comments") || strings.Contains(row, "<!--") {
		t.Errorf("the exact worst row retained snippet origin metadata or comments: %s", row)
	}
	for _, result := range answered.Results {
		for what, text := range map[string]string{"title": result.Owner.Title, "snippet": result.Snippet} {
			if strings.Contains(row, text) {
				t.Errorf("the exact worst row holds the %s %q of a result", what, text)
			}
		}
	}
	if strings.Contains(row, "quokkaledger") || strings.Contains(row, "harbour") {
		t.Errorf("the exact worst row holds a result's own text: %s", row)
	}
	t.Logf("the exact worst search record, its words 1,000 three-byte characters, takes %d bytes (pg_column_size(t.*)), its index entries left out", size)
	if size > 9000 {
		t.Fatalf("the exact worst search record takes %d bytes, past the 9,000 a record may take", size)
	}

	long := threeByte(2 * contracts.SearchQueryMax)
	asking := httptest.NewRequest(http.MethodPost, "/api/v2/going-requests", nil)
	asking.Header.Set("User-Agent", agent)
	if _, err := api.ServerGoingSearchForTest(served, searchorigin.ForAnswerRun(asking), projects[0], model.Actor{Kind: "user", ID: "alice"}, model.BrowserActor("alice"))(context.Background(), long); err != nil {
		t.Fatalf("the answerer's search of %d units: %v", text.Units16(long), err)
	}
	api.ServerDetachedForTest(served).Wait()
	cut := oneSearchRecord(t, database, "source = $1", searchorigin.AnswererSource)
	if want := string([]rune(long)[:contracts.SearchQueryMax]); cut.Words != want || !cut.WordsCut {
		t.Errorf("the answerer's record keeps %d units of the words, cut %v, want the first %d units, cut",
			text.Units16(cut.Words), cut.WordsCut, contracts.SearchQueryMax)
	}
	if err := database.Pool.QueryRow(context.Background(),
		`select pg_column_size(t.*) from search_records t where t.id = $1::uuid`, cut.ID).Scan(&size); err != nil {
		t.Fatalf("measure the answerer's row: %v", err)
	}
	t.Logf("the answerer's record of 2,000 three-byte characters takes %d bytes (pg_column_size(t.*))", size)
	if size > 9000 {
		t.Fatalf("the answerer's record takes %d bytes, past the 9,000 a record may take", size)
	}
}

// Each field of a search's record that the search sends is stored as the request sent it: the
// words, the filters, keyword-only, the page, the source, the caller's kind and id as the access
// log names them, the session a broker token proved, the client (the User-Agent), and the time,
// between the request's start and its answer; and the results it answered, each as its kind and id
// in rank order.
func TestASearchRecordHoldsEveryFieldOfTheSearch(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	apitest.CreateInteractionIssue(t, rig.Handler, "FIELD", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	testserver.AwaitBackgroundWrites(t, rig.Served)
	testserver.SafeHorizon(t, rig.Served)
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.FillTextVersionsPast(t, rig.Database, cut)
	personal := testserver.PersonalTokenHolding(t, rig.Database)
	caller := testserver.NewBrokerCaller(t)
	const brokerToken = "a-token-the-broker-issued-for-a-search"
	rig.Broker.Says(brokerToken, apitest.LiveNamedToken(caller.Jkt))
	twelve := make([]string, 12)
	for index := range twelve {
		twelve[index] = fmt.Sprintf("TWELVE%02d", index+1)
	}
	bearer := func(token string) func(*testing.T, string) *http.Request {
		return func(_ *testing.T, target string) *http.Request {
			request := httptest.NewRequest(http.MethodGet, target, nil)
			request.Header.Set("Authorization", "Bearer "+token)
			return request
		}
	}
	person := func(_ *testing.T, target string) *http.Request { return apitest.SearchAs(target, "alice", "") }
	everyKind := []string{"issue", "document", "comment", "ask", "message"}
	for _, row := range []struct {
		name      string
		send      func(t *testing.T, target string) *http.Request
		target    string
		agent     string
		want      testserver.StoredSearchRecord
		wantLimit int
	}{
		{name: "a person's keyword-only search naming every filter", send: person, agent: "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
			target: "/api/v1/search/results?" + url.Values{"q": {"lighthouse keeper"}, "keywords_only": {"true"}, "project": {"FIELD"}, "status": {model.IssueStatuses[0]},
				"author": {"alice"}, "updated_since": {"2026-01-02T05:04:05+02:00"}, "kind": {"issue", "comment"}, "number_project": {"OTHER"}, "limit": {"7"}, "offset": {"1"}}.Encode(),
			want: testserver.StoredSearchRecord{Source: "/api/v1/search/results", CallerKind: accesslog.KindUser, CallerID: "alice", Words: "lighthouse keeper", KeywordsOnly: true, Limit: 7, Offset: 1,
				Filters: searchkit.SearchRecordFiltersForTest{Projects: []string{"FIELD"}, ProjectCount: 1, NumberProject: "OTHER", Status: model.IssueStatuses[0], Author: "alice",
					Since: "2026-01-02T03:04:05Z", Kinds: []string{"issue", "comment"}}}},
		{name: "a personal token's full search", send: bearer(personal), agent: "dispatch/1.4.0 (example-plugin)", target: "/api/v1/search?q=lighthouse",
			want: testserver.StoredSearchRecord{Source: "/api/v1/search", CallerKind: accesslog.KindToken, CallerID: "alice", Words: "lighthouse", Limit: searchkit.SearchDefaultLimitForTest}},
		{name: "the shared agent token's search", send: bearer("agent-token"), agent: "Bun/1.3.0", target: "/api/v1/search?q=lighthouse",
			want: testserver.StoredSearchRecord{Source: "/api/v1/search", CallerKind: accesslog.KindSharedToken, Words: "lighthouse", Limit: searchkit.SearchDefaultLimitForTest}},
		{name: "a broker token's search", agent: "pi-envoy/1.4.0", target: "/api/v1/search/results?q=lighthouse",
			send: func(t *testing.T, target string) *http.Request {
				return caller.Presenting(t, http.MethodGet, target, brokerToken, nil)
			},
			want: testserver.StoredSearchRecord{Source: "/api/v1/search/results", CallerKind: accesslog.KindBrokerToken, CallerID: apitest.BrokerTestPerson, ActingSession: apitest.BrokerTestSession, Words: "lighthouse", Limit: searchkit.SearchDefaultLimitForTest}},
		{name: "a person's search at a cut", send: person, agent: "claude-envoy/1.4.0", target: "/api/v1/search?" + url.Values{"q": {"lighthouse"}, core.AsOfParameterForTest: {cut.String()}}.Encode(),
			want: testserver.StoredSearchRecord{Source: "/api/v1/search", CallerKind: accesslog.KindUser, CallerID: "alice", Words: "lighthouse", Limit: searchkit.SearchDefaultLimitForTest,
				Filters: searchkit.SearchRecordFiltersForTest{AsOf: cut.Time().UTC().Format(time.RFC3339Nano)}}},
		{name: "a person's search of 12 projects through /api/v2", send: person, agent: "codex-envoy/1.4.0",
			target: "/api/v2/search-results?" + url.Values{"q": {"lighthouse"}, "project": twelve, "from": {"2026-01-02T03:04:05Z"}, "to": {"2026-12-02T03:04:05Z"}}.Encode(),
			want: testserver.StoredSearchRecord{Source: "/api/v2/search-results", CallerKind: accesslog.KindUser, CallerID: "alice", Words: "lighthouse", Limit: searchkit.SearchDefaultLimitForTest,
				Filters: searchkit.SearchRecordFiltersForTest{Projects: twelve[:10], ProjectCount: 12, Since: "2026-01-02T03:04:05Z", Until: "2026-12-02T03:04:05Z"}}},
		{name: "a person's run ID search naming no kind", send: person, agent: "dispatch/1.4.0", target: "/api/v1/search?q=" + searchedRunID,
			want: testserver.StoredSearchRecord{Source: "/api/v1/search", CallerKind: accesslog.KindUser, CallerID: "alice", Words: searchedRunID, Limit: searchkit.SearchDefaultLimitForTest}},
		{name: "a person's run ID search naming every kind", send: person, agent: "dispatch/1.4.0", target: "/api/v1/search?" + url.Values{"q": {searchedRunID}, "kind": everyKind}.Encode(),
			want: testserver.StoredSearchRecord{Source: "/api/v1/search", CallerKind: accesslog.KindUser, CallerID: "alice", Words: searchedRunID, Limit: searchkit.SearchDefaultLimitForTest,
				Filters: searchkit.SearchRecordFiltersForTest{Kinds: everyKind}}},
		{name: "a person's run ID search naming every kind through /api/v2", send: person, agent: "dispatch/1.4.0", target: "/api/v2/search-results?" + url.Values{"q": {searchedRunID}, "kind": everyKind}.Encode(),
			want: testserver.StoredSearchRecord{Source: "/api/v2/search-results", CallerKind: accesslog.KindUser, CallerID: "alice", Words: searchedRunID, Limit: searchkit.SearchDefaultLimitForTest,
				Filters: searchkit.SearchRecordFiltersForTest{Kinds: everyKind}}},
		{name: "a person's run ID search naming every kind at a cut", send: person, agent: "dispatch/1.4.0", target: "/api/v1/search?" + url.Values{"q": {searchedRunID}, "kind": everyKind, core.AsOfParameterForTest: {cut.String()}}.Encode(),
			want: testserver.StoredSearchRecord{Source: "/api/v1/search", CallerKind: accesslog.KindUser, CallerID: "alice", Words: searchedRunID, Limit: searchkit.SearchDefaultLimitForTest,
				Filters: searchkit.SearchRecordFiltersForTest{AsOf: cut.Time().UTC().Format(time.RFC3339Nano)}}},
		{name: "a person's prose search naming every kind", send: person, agent: "dispatch/1.4.0", target: "/api/v1/search?" + url.Values{"q": {"lighthouse"}, "kind": everyKind}.Encode(),
			want: testserver.StoredSearchRecord{Source: "/api/v1/search", CallerKind: accesslog.KindUser, CallerID: "alice", Words: "lighthouse", Limit: searchkit.SearchDefaultLimitForTest}},
	} {
		t.Run(row.name, func(t *testing.T) {
			request := row.send(t, row.target)
			request.Header.Set("User-Agent", row.agent)
			before := time.Now()
			response := apitest.ServeSearch(rig.Handler, request)
			after := time.Now()
			id := apitest.SearchIDOf(t, row.target, response)
			api.ServerDetachedForTest(rig.Served).Wait()
			got := oneSearchRecord(t, rig.Database, "id = $1::uuid", id)
			want := row.want
			want.Client = row.agent
			want.ResultKinds, want.ResultIDs = answeredResults(t, row.target, response)
			requireSearchRecordFields(t, row.name, got, want, before, after)
		})
	}
}

// A User-Agent is text the caller wrote, and HTTP lets it hold bytes that are not UTF-8, such as
// Latin-1's é (0xE9). A search sent with one still stores its one record, a route search and an
// answerer search alike, and the record's client is valid UTF-8 that keeps the valid start of what
// was sent, so a client the real-caller rule names by its start (realCallerClientPrefixes) still
// reads as one.
func TestASearchRecordIsStoredForAUserAgentThatIsNotUTF8(t *testing.T) {
	t.Parallel()
	answerer := &testserver.ScriptedAnswerer{Searches: map[string][]string{"when do the herons nest?": {"heron nesting"}}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: answerer})
	testserver.SeedGoingProject(t, handler, "HERON")
	const start = "dispatch/1.4.0 (caf"
	agent := start + "\xe9)"
	if utf8.ValidString(agent) {
		t.Fatalf("the User-Agent %q is valid UTF-8; the test needs one that is not", agent)
	}
	id := apitest.SearchIDOf(t, "a search whose User-Agent is not UTF-8", apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=heron", "alice", agent)))
	askAs(t, handler, "/api/v2/going-requests", "bob", agent, map[string]any{"words": "when do the herons nest?", "project": "HERON"})
	api.ServerDetachedForTest(served).Wait()
	for _, record := range []testserver.StoredSearchRecord{
		oneSearchRecord(t, database, "id = $1::uuid", id),
		oneSearchRecord(t, database, "words = $1", "heron nesting"),
	} {
		if !utf8.ValidString(record.Client) || !strings.HasPrefix(record.Client, start) {
			t.Errorf("the %s search's client is stored as %q, want valid UTF-8 that starts %q", record.Source, record.Client, start)
		}
	}
}

// The words are text a caller wrote too, and may hold what a text column cannot store: q=heron%E9
// decodes to "heron" and Latin-1's é (0xE9), a byte that is not UTF-8. A route never takes such
// words: the API's input layer refuses a query parameter holding such a byte, 400 INVALID_UTF8,
// before the handler runs (storable_text.go), so that search, refused before runSearch took it,
// stores no record. The answerer's words reach runSearch through no such layer (goingSearch), so
// its search of such words, a byte that is not UTF-8 or a U+0000, still stores its one record,
// whatever it answers: words a column stores that keep the valid start of what was searched, and
// the status of what the search answered, ok where it answered and failed where Postgres refused
// the statement's parameter, with no HTTP status.
func TestASearchRecordIsStoredForWordsAColumnCannotStore(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, handler, "WORDS", "Heron nesting survey", "The herons nest by the reeds.")
	refused := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=heron%E9", "alice", ""))
	if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_UTF8" {
		t.Errorf("the route search of q=heron%%E9 answered %d %s, want 400 INVALID_UTF8 from the input layer", refused.Code, refused.Body.String())
	}
	api.ServerDetachedForTest(served).Wait()
	if routed := testserver.SearchRecordsWhere(t, database, "source = $1", searchorigin.V1Search.String()); len(routed) != 0 {
		t.Errorf("the refused route search stored %d records, want none: %+v", len(routed), routed)
	}
	asking := httptest.NewRequest(http.MethodPost, "/api/v2/going-requests", nil)
	search := api.ServerGoingSearchForTest(served, searchorigin.ForAnswerRun(asking), "WORDS", model.Actor{Kind: "user", ID: "alice"}, model.BrowserActor("alice"))
	for _, row := range []struct{ name, start, rest string }{
		{"a byte that is not UTF-8", "heron", "\xe9"},
		{"a U+0000", "egret", "\x00"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := search(context.Background(), row.start+row.rest)
			api.ServerDetachedForTest(served).Wait()
			record := oneSearchRecord(t, database, "source = $1 and starts_with(words, $2)", searchorigin.AnswererSource, row.start)
			if !utf8.ValidString(record.Words) || strings.IndexByte(record.Words, 0) >= 0 {
				t.Errorf("the answerer's words are stored as %q, want text a column stores", record.Words)
			}
			outcome := core.SearchOutcomeOKForTest
			if err != nil {
				outcome = searchkit.SearchOutcomeFailedForTest
			}
			if record.Status != outcome || record.HTTPStatus != nil {
				t.Errorf("the answerer's search answered %v and its record's status and HTTP status are %s and %v, want %s and none",
					err, record.Status, record.HTTPStatus, outcome)
			}
		})
	}
}

// Each search of an answer run is the answerer's: source answerer, with the caller and the client
// of the request that asked the question, each question asked with a User-Agent of its own.
func TestAnAnswerersSearchRecordsTheClientOfTheQuestion(t *testing.T) {
	t.Parallel()
	answerer := &testserver.ScriptedAnswerer{Searches: map[string][]string{
		"when do the pelicans arrive?": {"pelican arrival"},
		"when do the pelicans leave?":  {"pelican departure"},
	}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: answerer})
	testserver.SeedGoingProject(t, handler, "ASKER")
	for _, row := range []struct {
		login, agent, question, searched string
	}{
		{"alice", "Mozilla/5.0 (X11; Linux x86_64)", "when do the pelicans arrive?", "pelican arrival"},
		{"bob", "pi-envoy/1.4.0", "when do the pelicans leave?", "pelican departure"},
	} {
		t.Run(row.login, func(t *testing.T) {
			before := time.Now()
			askAs(t, handler, "/api/v2/going-requests", row.login, row.agent, map[string]any{"words": row.question, "project": "ASKER"})
			api.ServerDetachedForTest(served).Wait()
			after := time.Now()
			record := oneSearchRecord(t, database, "words = $1", row.searched)
			requireSearchRecordFields(t, "the run's search asked by "+row.login, record,
				answerer.WantRecord(row.login, row.agent, "ASKER", row.searched), before, after)
		})
	}
}

// The record holds the results the search answered, each as its kind and id in rank order, and
// the page's offset, and no other text of a hit: a page read at offset 2 of three hits is stored
// as those three, page_offset 2, and the row's text holds no title and no snippet of them.
func TestASearchRecordHoldsTheRankedResultsAndTheOffsetWithNoText(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	createSixIssuesNaming(t, handler, "RANKS", "Quillbeacon")
	const target, agent = "/api/v1/search?q=quillbeacon&offset=2&limit=3", "dispatch/1.4.0 (ranked-page-at-offset)"
	before := time.Now()
	response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", agent))
	after := time.Now()
	id := apitest.SearchIDOf(t, "the search at offset 2", response)
	answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
	if len(answer.Results) != 3 {
		t.Fatalf("the search at offset 2 of limit 3 answered %d hits, want 3", len(answer.Results))
	}
	api.ServerDetachedForTest(served).Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", id)
	var kinds, ids []string
	for _, hit := range answer.Results {
		kinds, ids = append(kinds, hit.Kind), append(ids, hit.ID)
	}
	if !slices.Equal(record.ResultKinds, kinds) || !slices.Equal(record.ResultIDs, ids) {
		t.Errorf("the record's results are %v %v, want the answer's in rank order, %v %v", record.ResultKinds, record.ResultIDs, kinds, ids)
	}
	if record.Offset != 2 || record.Limit != 3 || record.Total == nil || *record.Total != answer.Total {
		t.Errorf("the record's page is offset %d, limit %d, total %v; want 2, 3, %d", record.Offset, record.Limit, record.Total, answer.Total)
	}
	want := alicesRecord(searchorigin.V1Search, agent, "quillbeacon")
	want.Offset, want.Limit = 2, 3
	want.ResultKinds, want.ResultIDs = answeredResults(t, target, response)
	requireSearchRecordFields(t, "the search at offset 2", record, want, before, after)
	var row string
	if err := database.Pool.QueryRow(context.Background(), `select t::text from search_records t where t.id = $1::uuid`, id).Scan(&row); err != nil {
		t.Fatalf("read the row's text: %v", err)
	}
	for _, hit := range answer.Results {
		for _, text := range []string{hit.Owner.Title, hit.Snippet, "harbour", "tide", "pelican", "storm", "lamp", "fog"} {
			if text != "" && strings.Contains(strings.ToLower(row), strings.ToLower(text)) {
				t.Errorf("the row holds %q, text of a hit: %s", text, row)
			}
		}
	}
}

// A route takes any offset a 64-bit integer holds, and so do the record's page_offset and an
// opened hit's rank, which is that offset plus the hit's place: alice's search at offset 2^31
// answers 200 and stores its record with page_offset 2^31. With that record's results set to one
// real hit (no corpus holds 2^31 hits), her report of that hit at rank 2^31 + 1 is 201 and stores
// that rank.
func TestASearchRecordHoldsAnOffsetAndARankPastThe32BitIntegers(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	createSixIssuesNaming(t, handler, "FAR", "Quillbeacon")
	_, hits := searchPage(t, handler, "/api/v1/search?q=quillbeacon&limit=1", 1)
	const offset = 1 << 31
	response := apitest.ServeSearch(handler, apitest.SearchAs(fmt.Sprintf("/api/v1/search?q=quillbeacon&offset=%d", offset), "alice", ""))
	if response.Code != http.StatusOK {
		t.Fatalf("the search at offset 2^31 answered %d %s, want 200", response.Code, response.Body.String())
	}
	id := apitest.SearchIDOf(t, "the search at offset 2^31", response)
	api.ServerDetachedForTest(served).Wait()
	if record := oneSearchRecord(t, database, "id = $1::uuid", id); record.Offset != offset {
		t.Fatalf("the record's page_offset is %d, want %d", record.Offset, offset)
	}
	if _, err := database.Pool.Exec(context.Background(),
		`update search_records set result_kinds = array[$2], result_ids = array[$3] where id = $1::uuid`, id, hits[0].Kind, hits[0].ID); err != nil {
		t.Fatalf("give the record one result: %v", err)
	}
	if opened := openHit(t, handler, "/api/v1", id, "alice", uuid.NewString(), openedHitOf(hits[0], offset+1)); opened.Code != http.StatusCreated {
		t.Fatalf("the hit at rank 2^31 + 1 answered %d %s, want 201", opened.Code, opened.Body.String())
	}
	requireOpenedHits(t, database, "the hit at rank 2^31 + 1", id, storedOpenedHit{Rank: offset + 1, Kind: hits[0].Kind, ItemID: hits[0].ID})
}

// A search's record names why its meaning half fell back to keywords, with one reason, whatever
// the search's status: no_embedder where none is configured; embed_failed where the embedder
// errs; embed_timeout where it has not answered when the search's budget for it ends
// (searchEmbedBudget, 900 ms after the embedding began, in real time), well before the
// embedding's own 3 s bound (searchEmbedTimeout); embed_cancelled, status canceled, where the
// test cancels the request while the embedder runs, and where an answer run's deadline passes
// while it runs, an answer run's search having no such budget; and embed_failed, status failed,
// where the embedder errs and the keyword statement then fails.
// If this test fails because it is brittle, delete it.
func TestASearchRecordNamesWhyItFellBack(t *testing.T) {
	t.Parallel()
	t.Run("no embedder", func(t *testing.T) {
		t.Parallel()
		handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		const target, agent = "/api/v1/search?q=lighthouse", "dispatch/1.4.0 (fallback-no-embedder)"
		before := time.Now()
		response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", agent))
		after := time.Now()
		id := apitest.SearchIDOf(t, "a search with no embedder", response)
		api.ServerDetachedForTest(served).Wait()
		record := oneSearchRecord(t, database, "id = $1::uuid", id)
		if core.DerefForTest(record.FallbackReason) != searchkit.SearchFallbackNoEmbedderForTest || record.Status != core.SearchOutcomeOKForTest {
			t.Errorf("a full search with no embedder records %q, %s; want %s, ok", core.DerefForTest(record.FallbackReason), record.Status, searchkit.SearchFallbackNoEmbedderForTest)
		}
		want := alicesRecord(searchorigin.V1Search, agent, "lighthouse")
		want.ResultKinds, want.ResultIDs = answeredResults(t, target, response)
		requireSearchRecordFields(t, "a search with no embedder", record, want, before, after)
	})
	const question = "when is the lighthouse lit?"
	cancelled, overdue := make(chan struct{}, queryEmbeddingCalls), make(chan struct{}, queryEmbeddingCalls)
	deadline := newHeldDeadline()
	embedder := &scriptedEmbedder{queries: map[string]func(context.Context) ([][]float32, error){
		"lighthouse refused":   embeddingFails,
		"lighthouse wedged":    embeddingHangs,
		"lighthouse abandoned": embeddingSignals(cancelled),
		"lighthouse overdue":   embeddingSignals(overdue),
		"lighthouse broken":    embeddingFails,
	}}
	answerer := &testserver.ScriptedAnswerer{Searches: map[string][]string{question: {"lighthouse overdue"}}, Deadlines: map[string]*apitest.HeldDeadline{question: deadline}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder, Answerer: answerer})
	apitest.CreateInteractionIssue(t, handler, "FALLS", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	recordOf := func(t *testing.T, words string) testserver.StoredSearchRecord {
		t.Helper()
		api.ServerDetachedForTest(served).Wait()
		return oneSearchRecord(t, database, "words = $1", words)
	}
	require := func(t *testing.T, record testserver.StoredSearchRecord, reason, status string) {
		t.Helper()
		if core.DerefForTest(record.FallbackReason) != reason || record.Status != status {
			t.Errorf("the search of %q records the fallback reason %q and the status %s, want %s and %s",
				record.Words, core.DerefForTest(record.FallbackReason), record.Status, reason, status)
		}
	}
	(*api.ServerEmbedBudgetForTest(served)) = searchkit.SearchEmbedBudgetForTest
	for _, row := range []struct{ words, reason, agent string }{
		{"lighthouse refused", searchkit.SearchFallbackEmbedFailedForTest, "pi-envoy/1.4.0 (fallback-embed-failed)"},
		{"lighthouse wedged", searchkit.SearchFallbackEmbedTimeoutForTest, "claude-envoy/1.4.0 (fallback-embed-timeout)"},
	} {
		target := "/api/v1/search?" + url.Values{"q": {row.words}}.Encode()
		before := time.Now()
		response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", row.agent))
		after := time.Now()
		apitest.SearchIDOf(t, row.words, response)
		record := recordOf(t, row.words)
		require(t, record, row.reason, core.SearchOutcomeOKForTest)
		want := alicesRecord(searchorigin.V1Search, row.agent, row.words)
		want.ResultKinds, want.ResultIDs = answeredResults(t, target, response)
		requireSearchRecordFields(t, "the search of "+row.words, record, want, before, after)
	}

	(*api.ServerEmbedBudgetForTest(served)) = apitest.PastTheRun
	const abandonedAgent = "codex-envoy/1.4.0 (fallback-embed-cancelled)"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan *httptest.ResponseRecorder, 1)
	request := apitest.SearchAs("/api/v1/search?q=lighthouse+abandoned", "alice", abandonedAgent).WithContext(ctx)
	before := time.Now()
	go func() { answered <- apitest.ServeSearch(handler, request) }()
	testwait.Receive(t, "the abandoned search's embedding to start", cancelled)
	cancel()
	testwait.Receive(t, "the abandoned search's answer", answered)
	after := time.Now()
	abandoned := recordOf(t, "lighthouse abandoned")
	require(t, abandoned, searchkit.SearchFallbackEmbedCancelledForTest, searchkit.SearchOutcomeCanceledForTest)
	if abandoned.HTTPStatus == nil || *abandoned.HTTPStatus != accesslog.StatusClientClosed {
		t.Errorf("the search its client cancelled records the status %v, want %d", abandoned.HTTPStatus, accesslog.StatusClientClosed)
	}
	requireSearchRecordFields(t, "the search its client cancelled", abandoned,
		alicesRecord(searchorigin.V1Search, abandonedAgent, "lighthouse abandoned"), before, after)

	const overdueAgent = "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0"
	before = time.Now()
	askAs(t, handler, "/api/v2/going-requests", "alice", overdueAgent, map[string]any{"words": question})
	testwait.Receive(t, "the answerer's embedding to start", overdue)
	deadline.Pass()
	overdueRecord := recordOf(t, "lighthouse overdue")
	after = time.Now()
	require(t, overdueRecord, searchkit.SearchFallbackEmbedCancelledForTest, searchkit.SearchOutcomeCanceledForTest)
	requireSearchRecordFields(t, "the answerer's search its run's deadline ended", overdueRecord,
		answerer.WantRecord("alice", overdueAgent, "", "lighthouse overdue"), before, after)

	renameMessages(t, database)
	const brokenAgent = "dispatch/1.4.0 (fallback-statement-failed)"
	before = time.Now()
	broken := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=lighthouse+broken", "alice", brokenAgent))
	after = time.Now()
	if broken.Code != http.StatusInternalServerError {
		t.Fatalf("the search whose keyword statement fails answered %d %s, want 500", broken.Code, broken.Body.String())
	}
	brokenRecord := recordOf(t, "lighthouse broken")
	require(t, brokenRecord, searchkit.SearchFallbackEmbedFailedForTest, searchkit.SearchOutcomeFailedForTest)
	requireSearchRecordFields(t, "the search whose keyword statement failed", brokenRecord,
		alicesRecord(searchorigin.V1Search, brokenAgent, "lighthouse broken"), before, after)
}

// searchFallbackReason reads the contexts and not the error: for every combination of the
// search's own context (live, cancelled, past its deadline), embedQuery's bound (live, or ended
// by its own deadline) and the embedding's answer (none, the embedder's error, a context's error),
// it names no fallback for an embedding that answered, embed_cancelled once the search's own
// context has ended, embed_timeout where the bound alone has, and embed_failed otherwise.
func TestSearchFallbackReasonReadsTheContexts(t *testing.T) {
	t.Parallel()
	searches := map[string]func() context.Context{
		"live": context.Background,
		"cancelled": func() context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		},
		"past its deadline": func() context.Context {
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			testcleanup.Add(t, cancel)
			return ctx
		},
	}
	bounds := map[string]func(search context.Context) context.Context{
		"live": func(search context.Context) context.Context {
			ctx, cancel := context.WithTimeout(search, time.Hour)
			testcleanup.Add(t, cancel)
			return ctx
		},
		"ended by its own bound": func(search context.Context) context.Context {
			ctx, cancel := context.WithDeadline(search, time.Now().Add(-time.Second))
			testcleanup.Add(t, cancel)
			return ctx
		},
	}
	answers := map[string]error{
		"answered":           nil,
		"the embedder's":     errors.New("the model service refused the query"),
		"a deadline's":       context.DeadlineExceeded,
		"a cancel's":         context.Canceled,
		"a vector count's":   errors.New("embed: embedder returned 0 vectors for 1 query text"),
		"a wrapped cancel's": fmt.Errorf("embed: %w", context.Canceled),
	}
	for searchName, search := range searches {
		for boundName, bound := range bounds {
			for answerName, err := range answers {
				searchContext := search()
				boundContext := bound(searchContext)
				want := searchkit.SearchFallbackEmbedFailedForTest
				switch {
				case err == nil:
					want = ""
				case searchName != "live":
					want = searchkit.SearchFallbackEmbedCancelledForTest
				case boundName != "live":
					want = searchkit.SearchFallbackEmbedTimeoutForTest
				}
				if got := searchkit.SearchFallbackReasonForTest(searchContext, boundContext, err); got != want {
					t.Errorf("the search %s, the bound %s, %s error: %q, want %q", searchName, boundName, answerName, got, want)
				}
			}
		}
	}
}

// A search whose meaning statement Postgres ended falls back to one keyword read
// (runMeaningSearchWithFallback), and its record says so whatever that read finds: the fifth
// fallback reason, meaning_timeout, the word its answer's degraded uses; no vector set, since no
// vector answered it; and the steps statement, the meaning statement, timed_out, then
// keyword_fallback, the keyword read, with that read's own outcome. A read that finds hits answers
// them, 200 and degraded meaning_timeout, and the record's status is ok; one that finds none
// answers 503 SEARCH_TIMEOUT, and the record's status is timed_out. Each search runs while
// embeddings is held (holdMeaningStatements), so its meaning statement waits rather than answers,
// and once Postgres shows it waiting the test ends it with pg_cancel_backend, which Postgres answers
// with SQLSTATE 57014, the error of a statement_timeout (SearchStatementEnded); the keyword read,
// which reads no embedding, answers. A server that hedges (Deps.SearchHedgeAfter) starts that read
// beside the meaning statement (runHedgedMeaningSearch): there the test ends the meaning statement
// only once that read has answered, and the record lists the same steps.
//
// The bound (endSearchStatementsAt) is an hour, so it ends no statement of these searches. A bound
// short enough to end the held meaning statement also bounds the bm25 read that runs before it in
// its transaction (readBM25), which a loaded machine can make outlast it, and the record then lists
// a timed-out bm25_read and no meaning statement. A meaning statement its bound ends is
// TestASearchWithNoHedgeFallsBackAfterTheBound's.
func TestASearchWhoseMeaningStatementTimedOutRecordsItsKeywordFallback(t *testing.T) {
	t.Parallel()
	for _, server := range []struct {
		name       string
		hedgeAfter time.Duration
	}{
		{name: "on a server with no hedge"},
		{name: "on a server that hedges", hedgeAfter: 25 * time.Millisecond},
	} {
		t.Run(server.name, func(t *testing.T) {
			requireTheKeywordFallbackRecorded(t, server.hedgeAfter)
		})
	}
}

func requireTheKeywordFallbackRecorded(t *testing.T, hedgeAfter time.Duration) {
	t.Helper()
	const bound = time.Hour
	trace := &apitest.StatementTrace{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}, Tracer: trace, SearchHedgeAfter: hedgeAfter})
	testserver.EndSearchStatementsAt(t, served, bound)
	(*api.ServerSearchFallbackBudgetForTest(served)) = apitest.PastTheRun
	meaning, keyword := hedgeStatements()
	issue := apitest.CreateInteractionIssue(t, handler, "TIMED", "Celestial navigation device maintenance", "Routine upkeep notes.")
	search := func(t *testing.T, words, agent string) (*httptest.ResponseRecorder, testserver.StoredSearchRecord) {
		t.Helper()
		release := apitest.HoldMeaningStatements(t, database)
		request := apitest.AliceSearch(t.Context(), "/api/v1/search", url.Values{"q": {words}}.Encode())
		request.Header.Set("User-Agent", agent)
		mark := len(trace.Recorded())
		before := time.Now()
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			answered <- recorder
		}()
		endHeldMeaningStatement(t, database, trace, mark, meaning, keyword, hedgeAfter > 0, answered)
		answer := testwait.Receive(t, "the search to answer", answered)
		after := time.Now()
		release()
		api.ServerDetachedForTest(served).Wait()
		record := oneSearchRecord(t, database, "words = $1", words)
		want := alicesRecord(searchorigin.V1Search, agent, words)
		want.ResultKinds, want.ResultIDs = answeredResults(t, "/api/v1/search", answer)
		requireSearchRecordFields(t, "the search of "+words, record, want, before, after)
		return answer, record
	}
	requireRecord := func(t *testing.T, record testserver.StoredSearchRecord, status string, httpStatus int, steps []searchkit.SearchStepForTest) {
		t.Helper()
		written := 0
		if record.HTTPStatus != nil {
			written = *record.HTTPStatus
		}
		if core.DerefForTest(record.FallbackReason) != searchkit.SearchFallbackMeaningTimeoutForTest || record.Status != status || written != httpStatus {
			t.Errorf("the search of %q records the fallback reason %q, the status %s and the HTTP status %d, want %s, %s and %d",
				record.Words, core.DerefForTest(record.FallbackReason), record.Status, written, searchkit.SearchFallbackMeaningTimeoutForTest, status, httpStatus)
		}
		if record.Embedder != nil || record.TextVersion != nil {
			t.Errorf("the search of %q names the embedder %q and a text_version (%t), want neither: the keyword read answered it",
				record.Words, core.DerefForTest(record.Embedder), record.TextVersion != nil)
		}
		listed := make([]searchkit.SearchStepForTest, len(record.Steps))
		for index, step := range record.Steps {
			listed[index] = searchkit.SearchStepForTest{Name: step.Name, Outcome: step.Outcome}
		}
		if !slices.EqualFunc(listed, steps, func(a, b searchkit.SearchStepForTest) bool { return a.Name == b.Name && a.Outcome == b.Outcome }) {
			t.Errorf("the search of %q lists the steps %+v, want %+v", record.Words, listed, steps)
		}
		requireStepsWithinTotal(t, record.Words, record)
	}
	fellBack := []searchkit.SearchStep{
		{Name: searchkit.SearchStepKeysForTest, Outcome: core.SearchOutcomeOK},
		{Name: searchkit.SearchStepNumnodeForTest, Outcome: core.SearchOutcomeOK},
		{Name: searchkit.SearchStepEmbedForTest, Outcome: core.SearchOutcomeOK},
		{Name: "bm25_read", Outcome: core.SearchOutcomeOK},
		{Name: searchkit.SearchStepCountForTest, Outcome: core.SearchOutcomeOK},
		{Name: searchkit.SearchStepEmbedWait, Outcome: core.SearchOutcomeOK},
		{Name: searchkit.SearchStepPageForTest, Outcome: core.SearchOutcomeTimedOut},
		{Name: searchkit.SearchStepStatementForTest, Outcome: core.SearchOutcomeTimedOut},
		{Name: searchkit.SearchStepBM25ReadForTest, Outcome: core.SearchOutcomeOK},
		{Name: searchkit.SearchStepCountForTest, Outcome: core.SearchOutcomeOK},
		{Name: searchkit.SearchStepPageForTest, Outcome: core.SearchOutcomeOK},
		{Name: searchkit.SearchStepKeywordFallbackForTest, Outcome: core.SearchOutcomeOK},
	}

	t.Run("a keyword read that finds hits", func(t *testing.T) {
		answer, record := search(t, "navigation", "pi-envoy/1.4.0 (meaning-timeout-hits)")
		if answer.Code != http.StatusOK {
			t.Fatalf("the search whose keyword read finds hits answered %d %s, want 200", answer.Code, answer.Body.String())
		}
		if result := apitest.DecodeBody[displaymodel.SearchResponse](t, answer); result.Degraded != contracts.SearchDegradedMeaningTimeout ||
			len(result.Results) != 1 || result.Results[0].ID != issue.Key {
			t.Fatalf("the search whose keyword read finds hits answered degraded %q and %+v, want %s and %s",
				result.Degraded, result.Results, contracts.SearchDegradedMeaningTimeout, issue.Key)
		}
		requireRecord(t, record, core.SearchOutcomeOKForTest, http.StatusOK, append(slices.Clone(fellBack),
			searchkit.SearchStepForTest{Name: searchkit.SearchStepPostMarksForTest, Outcome: core.SearchOutcomeOKForTest}, searchkit.SearchStepForTest{Name: api.SearchStepDisplayForTest, Outcome: core.SearchOutcomeOKForTest}))
	})

	t.Run("a keyword read that finds none", func(t *testing.T) {
		answer, record := search(t, "wibbleflorp", "claude-envoy/1.4.0 (meaning-timeout-none)")
		apitest.RequireSearchTimedOut(t, answer, bound, issue.Key)
		requireRecord(t, record, core.SearchOutcomeTimedOutForTest, http.StatusServiceUnavailable, fellBack)
	})
}

// searchKeywordFallbackOutcome reads the contexts as searchFallbackReason does, beside the error:
// a keyword read that answered is ok, whatever it found and whenever; one that met the search's own
// context ended is canceled, the client gone or the answer run's deadline passed, whatever ended
// the read; one its own bound ended is timed_out, the bound's deadline or the statement_timeout of
// the same span (SQLSTATE 57014); and any other error is failed.
func TestTheKeywordFallbacksOutcomeReadsTheContexts(t *testing.T) {
	t.Parallel()
	live := context.Background
	ended := func(parent context.Context) context.Context {
		ctx, cancel := context.WithDeadline(parent, time.Now().Add(-time.Second))
		testcleanup.Add(t, cancel)
		return ctx
	}
	cancelled := func() context.Context {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		return ctx
	}
	bounded := func(parent context.Context) context.Context {
		ctx, cancel := context.WithTimeout(parent, time.Hour)
		testcleanup.Add(t, cancel)
		return ctx
	}
	statementEnded := fmt.Errorf("read the keyword hits: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"})
	for _, row := range []struct {
		name   string
		search func() context.Context
		bound  func(context.Context) context.Context
		err    error
		want   string
	}{
		{"an answer", live, bounded, nil, core.SearchOutcomeOKForTest},
		{"an answer as its bound ended", live, ended, nil, core.SearchOutcomeOKForTest},
		{"its statement_timeout", live, bounded, statementEnded, core.SearchOutcomeTimedOutForTest},
		{"its projected text consumed the bound", live, bounded, fmt.Errorf("project exact-number text: %w", searchkit.ErrSearchOutOfTimeForTest), core.SearchOutcomeTimedOutForTest},
		{"its bound's deadline", live, ended, context.DeadlineExceeded, core.SearchOutcomeTimedOutForTest},
		{"the search's client gone", cancelled, bounded, context.Canceled, searchkit.SearchOutcomeCanceledForTest},
		{"a " + pgerrcode.QueryCanceled + " after the search's client went", cancelled, bounded, statementEnded, searchkit.SearchOutcomeCanceledForTest},
		{"a projection timeout after the search's client went", cancelled, bounded, searchkit.ErrSearchOutOfTimeForTest, searchkit.SearchOutcomeCanceledForTest},
		{"the answer run's deadline", func() context.Context { return ended(context.Background()) }, bounded, context.DeadlineExceeded, searchkit.SearchOutcomeCanceledForTest},
		{"a statement that failed", live, bounded, errors.New(`relation "messages" does not exist`), searchkit.SearchOutcomeFailedForTest},
	} {
		search := row.search()
		if got := searchkit.SearchKeywordFallbackOutcomeForTest(search, row.bound(search), row.err); got != row.want {
			t.Errorf("%s: %s, want %s", row.name, got, row.want)
		}
	}
}

func TestTheRecordOfASearchSaysThatItsTimeRanOut(t *testing.T) {
	t.Parallel()
	gone, leave := context.WithCancel(t.Context())
	leave()
	ended := fmt.Errorf("read the search's words: %w", &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"})
	for _, row := range []struct {
		name string
		ctx  context.Context
		err  error
		want string
	}{
		{"a read that the server ended", t.Context(), ended, core.SearchOutcomeTimedOutForTest},
		{"a deadline that passed before a read was sent", t.Context(), fmt.Errorf("read the search's words: %w", searchkit.ErrSearchDeadlinePassed), core.SearchOutcomeTimedOutForTest},
		{"a read that ended after the search's client went", gone, ended, searchkit.SearchOutcomeCanceledForTest},
		{"a read that failed", t.Context(), errors.New(`relation "messages" does not exist`), searchkit.SearchOutcomeFailedForTest},
	} {
		if got := searchkit.SearchOutcomeOfForTest(row.ctx, row.err); got != row.want {
			t.Errorf("%s: %s, want %s", row.name, got, row.want)
		}
	}
}

// A search names its vector set, the embedder's identity and the version of the embedded text, on
// a meaning search alone: a full search that did not fall back names fakeEmbedder's identity and
// refs.EmbeddedTextVersion, and a keyword-only search, one that fell back and a query of no lexeme
// name none.
func TestOnlyAMeaningSearchNamesItsVectorSet(t *testing.T) {
	t.Parallel()
	embedder := &scriptedEmbedder{queries: map[string]func(context.Context) ([][]float32, error){
		"lighthouse keeper":  embeddingAnswers,
		"lighthouse refused": embeddingFails,
	}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	apitest.CreateInteractionIssue(t, handler, "VECTOR", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	for _, row := range []struct {
		name, agent string
		query       url.Values
		meaning     bool
	}{
		{"a full search that did not fall back", "dispatch/1.4.0 (vector-set-meaning)", url.Values{"q": {"lighthouse keeper"}}, true},
		{"a keyword-only search", "pi-envoy/1.4.0 (vector-set-keywords-only)", url.Values{"q": {"lighthouse keeper"}, "keywords_only": {"true"}}, false},
		{"a search that fell back", "claude-envoy/1.4.0 (vector-set-fell-back)", url.Values{"q": {"lighthouse refused"}}, false},
		{"a query of no lexeme", "codex-envoy/1.4.0 (vector-set-no-lexeme)", url.Values{"q": {"the of"}}, false},
	} {
		target := "/api/v1/search/results?" + row.query.Encode()
		before := time.Now()
		response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", row.agent))
		after := time.Now()
		id := apitest.SearchIDOf(t, row.name, response)
		api.ServerDetachedForTest(served).Wait()
		record := oneSearchRecord(t, database, "id = $1::uuid", id)
		want := alicesRecord(searchorigin.V1SearchResults, row.agent, row.query.Get("q"))
		want.KeywordsOnly = row.query.Get("keywords_only") == "true"
		want.ResultKinds, want.ResultIDs = answeredResults(t, target, response)
		requireSearchRecordFields(t, row.name, record, want, before, after)
		named := record.Embedder != nil || record.TextVersion != nil
		if row.meaning && (core.DerefForTest(record.Embedder) != embed.BedrockModel || record.TextVersion == nil || *record.TextVersion != refs.EmbeddedTextVersion) {
			t.Errorf("%s names the vector set %v, %v, want %q and %d", row.name, record.Embedder, record.TextVersion, embed.BedrockModel, refs.EmbeddedTextVersion)
		}
		if !row.meaning && named {
			t.Errorf("%s names the vector set %q, %v, want none", row.name, core.DerefForTest(record.Embedder), record.TextVersion)
		}
	}
}

// A failed candidate read is recorded as such, with the path it chose before it failed; the page
// statement did not run.
// If this test fails because it is brittle, delete it.
func TestFailedBM25ReadDoesNotRecordAStatement(t *testing.T) {
	t.Parallel()
	trace := searchkit.NewSearchTraceForTest2()
	searchkit.SearchTraceStartStatementForTest(trace, searchkit.SearchStepStatementForTest)
	step := searchkit.SearchTraceStartReadForTest(trace, searchkit.SearchStepBM25ReadForTest)
	err := errors.New("candidate read failed")
	searchkit.SearchStepClockFinishReadForTest(step, context.Background(), err, searchkit.SearchBM25NarrowForTest.String())
	searchkit.SearchTraceEndStatementForTest(trace, context.Background(), err)
	if len(searchkit.SearchTraceStepsForTest(trace)) != 1 || searchkit.SearchTraceStepsForTest(trace)[0].Name != "bm25_read" || searchkit.SearchTraceStepsForTest(trace)[0].Outcome != searchkit.SearchOutcomeFailedForTest || searchkit.SearchTraceStepsForTest(trace)[0].Path != "narrow" {
		t.Fatalf("steps after the failed candidate read: %+v; want only a failed bm25_read on the narrow path", searchkit.SearchTraceStepsForTest(trace))
	}
	t.Logf("control: failed BM25 read recorded no page statement")
}

// The statement step keeps the work before and after the candidate read and loses only the read's
// own time. The times are set on the clocks rather than slept. Negative control: a statement clock
// restarted at the read's end holds none of the work before the read, and the bound below refuses it.
func TestBM25ReadTimeLeavesTheStatementStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const before, read = 40 * time.Millisecond, 10 * time.Millisecond
	trace := searchkit.NewSearchTraceForTest2()
	searchkit.SearchTraceStartStatementForTest(trace, searchkit.SearchStepStatementForTest)
	(*searchkit.SearchStepClockStartedForTest(searchkit.SearchTraceStatementForTest(trace))) = searchkit.SearchStepClockStartedForTest(searchkit.SearchTraceStatementForTest(trace)).Add(-before)
	step := searchkit.SearchTraceStartReadForTest(trace, searchkit.SearchStepBM25ReadForTest)
	(*searchkit.SearchStepClockStartedForTest(&step)) = searchkit.SearchStepClockStartedForTest(&step).Add(-read)
	searchkit.SearchStepClockFinishReadForTest(step, ctx, nil, searchkit.SearchBM25WideForTest.String())
	if len(searchkit.SearchTraceStepsForTest(trace)) != 1 || searchkit.SearchTraceStepsForTest(trace)[0].Name != searchkit.SearchStepBM25ReadForTest || searchkit.SearchTraceStepsForTest(trace)[0].Outcome != core.SearchOutcomeOKForTest || searchkit.SearchTraceStepsForTest(trace)[0].Path != "wide" {
		t.Fatalf("steps after the candidate read: %+v; want one bm25_read on the wide path that answered", searchkit.SearchTraceStepsForTest(trace))
	}
	took := time.Duration(searchkit.SearchTraceStepsForTest(trace)[0].US) * time.Microsecond
	if took < read {
		t.Fatalf("the candidate read recorded %v, want at least %v", took, read)
	}
	searchkit.SearchTraceEndStatementForTest(trace, ctx, nil)
	if len(searchkit.SearchTraceStepsForTest(trace)) != 2 || searchkit.SearchTraceStepsForTest(trace)[1].Name != searchkit.SearchStepStatementForTest || searchkit.SearchTraceStepsForTest(trace)[1].Outcome != core.SearchOutcomeOKForTest {
		t.Fatalf("steps after the statement: %+v; want bm25_read then statement", searchkit.SearchTraceStepsForTest(trace))
	}
	least := before - took
	if statement := time.Duration(searchkit.SearchTraceStepsForTest(trace)[1].US) * time.Microsecond; statement < least {
		t.Fatalf("the statement step took %v, less than the %v of work before the read", statement, least)
	}
	restarted := *searchkit.NewSearchStepClockForTest(core.SearchStepClockFieldsForTest{Name: searchkit.SearchStepStatementForTest, Started: time.Now()})
	if us := searchkit.SearchStepClockEndForTest(restarted, core.SearchOutcomeOKForTest); time.Duration(us)*time.Microsecond >= least {
		t.Fatalf("control: a statement clock restarted at the read's end took %dus, not less than %v, so the bound above cannot fail", us, least)
	}
	t.Logf("control: a statement clock restarted at the read's end held less than the %v of work before the read", least)
}

// A search's record lists each step that ran, in order, each with its time and outcome: a full
// search's embedding is a step, and its time is the record's embed_us; a keyword-only search has
// no embedding; a search at a cut reads what it leaves out of its asks; and a query of no lexeme
// runs the key and numnode reads alone, and nothing for display. In each, the steps take no more
// than total_us.
func TestASearchRecordListsEachStepThatRan(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
	issue := apitest.CreateInteractionIssue(t, handler, "STEPS", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	apitest.SearchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.FillTextVersionsPast(t, database, cut)
	for _, row := range []struct {
		name, agent string
		query       url.Values
		steps       []string
	}{
		{"a full search", "dispatch/1.4.0 (steps-full)", url.Values{"q": {"lighthouse"}},
			[]string{searchkit.SearchStepKeysForTest, searchkit.SearchStepNumnodeForTest, searchkit.SearchStepEmbedForTest, "bm25_read", searchkit.SearchStepCountForTest, searchkit.SearchStepEmbedWait, searchkit.SearchStepPageForTest, searchkit.SearchStepStatementForTest, searchkit.SearchStepPostMarksForTest, api.SearchStepDisplayForTest}},
		{"a keyword-only search", "pi-envoy/1.4.0 (steps-keywords-only)", url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}},
			[]string{searchkit.SearchStepKeysForTest, searchkit.SearchStepNumnodeForTest, "bm25_read", searchkit.SearchStepCountForTest, searchkit.SearchStepPageForTest, searchkit.SearchStepStatementForTest, searchkit.SearchStepPostMarksForTest, api.SearchStepDisplayForTest}},
		{"a search at a cut", "codex-envoy/1.4.0 (steps-at-a-cut)", url.Values{"q": {"keeper"}, "keywords_only": {"true"}, core.AsOfParameter: {cut.String()}},
			[]string{searchkit.SearchStepKeysForTest, searchkit.SearchStepNumnodeForTest, searchkit.SearchStepPageForTest, searchkit.SearchStepStatementForTest, searchkit.SearchStepPostMarksForTest, api.SearchStepAsksAtCutForTest, api.SearchStepDisplayForTest}},
		{"a search by meaning at a cut", "dispatch/1.4.0 (steps-meaning-at-a-cut)", url.Values{"q": {"lighthouse"}, core.AsOfParameter: {cut.String()}},
			[]string{searchkit.SearchStepKeysForTest, searchkit.SearchStepNumnodeForTest, searchkit.SearchStepEmbedForTest, core.SearchStepSecondConnForTest, core.SearchStepWordsReadForTest, searchkit.SearchStepEmbedWaitForTest,
				searchkit.SearchStepPageForTest, searchkit.SearchStepStatementForTest, searchkit.SearchStepPostMarksForTest, api.SearchStepAsksAtCutForTest, api.SearchStepDisplayForTest}},
		{"comments alone at a cut", "dispatch/1.4.0 (steps-comments-at-a-cut)", url.Values{"q": {"keeper"}, "kind": {"comment"}, core.AsOfParameter: {cut.String()}},
			[]string{searchkit.SearchStepKeysForTest, searchkit.SearchStepNumnodeForTest, searchkit.SearchStepPageForTest, searchkit.SearchStepStatementForTest, searchkit.SearchStepPostMarksForTest, api.SearchStepAsksAtCutForTest, api.SearchStepDisplayForTest}},
		{"documents alone at a cut", "dispatch/1.4.0 (steps-documents-at-a-cut)", url.Values{"q": {"keeper"}, "kind": {"document"}, core.AsOfParameter: {cut.String()}},
			[]string{searchkit.SearchStepKeysForTest, searchkit.SearchStepNumnodeForTest, searchkit.SearchStepPageForTest, searchkit.SearchStepStatementForTest, searchkit.SearchStepPostMarksForTest, api.SearchStepAsksAtCutForTest, api.SearchStepDisplayForTest}},
		{"documents and comments alone at a cut", "dispatch/1.4.0 (steps-documents-comments-at-a-cut)",
			url.Values{"q": {"keeper"}, "kind": {"document", "comment"}, core.AsOfParameter: {cut.String()}},
			[]string{searchkit.SearchStepKeysForTest, searchkit.SearchStepNumnodeForTest, searchkit.SearchStepPageForTest, searchkit.SearchStepStatementForTest, searchkit.SearchStepPostMarksForTest, api.SearchStepAsksAtCutForTest, api.SearchStepDisplayForTest}},
		{"a query of no lexeme", "Bun/1.3.0", url.Values{"q": {"the of"}},
			[]string{searchkit.SearchStepKeysForTest, searchkit.SearchStepNumnodeForTest}},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := "/api/v1/search?" + row.query.Encode()
			before := time.Now()
			response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", row.agent))
			after := time.Now()
			id := apitest.SearchIDOf(t, row.name, response)
			api.ServerDetachedForTest(served).Wait()
			record := oneSearchRecord(t, database, "id = $1::uuid", id)
			want := alicesRecord(searchorigin.V1Search, row.agent, row.query.Get("q"))
			want.KeywordsOnly = row.query.Get("keywords_only") == "true"
			if row.query.Has(core.AsOfParameterForTest) {
				want.Filters.AsOf = cut.Time().UTC().Format(time.RFC3339Nano)
			}
			want.Filters.Kinds = row.query["kind"]
			want.ResultKinds, want.ResultIDs = answeredResults(t, target, response)
			requireSearchRecordFields(t, row.name, record, want, before, after)
			if row.query.Has(core.AsOfParameterForTest) && row.query.Has("kind") && record.Shape != searchkit.SearchShapeKeywordForTest {
				t.Errorf("the document/comment-only search at a cut records shape %q, want %q", record.Shape, searchkit.SearchShapeKeywordForTest)
			}
			if names := searchStepNames(record.Steps); !slices.Equal(names, row.steps) {
				t.Errorf("the steps are %v, want %v", names, row.steps)
			}
			for _, step := range record.Steps {
				want := core.SearchOutcomeOKForTest
				if step.Name == core.SearchStepSecondConnForTest {
					want = core.SearchOutcomeTimedOutForTest
				}
				if step.Outcome != want {
					t.Errorf("the step %s ended %s, want %s", step.Name, step.Outcome, want)
				}
				if step.Name == searchkit.SearchStepEmbedForTest && (record.EmbedUS == nil || *record.EmbedUS != step.US) {
					t.Errorf("the embedding took %d us and embed_us is %v, want the step's", step.US, record.EmbedUS)
				}
			}
			if !slices.Contains(row.steps, searchkit.SearchStepEmbedForTest) && record.EmbedUS != nil {
				t.Errorf("a search that made no embedding records embed_us %d", *record.EmbedUS)
			}
			requireStepsWithinTotal(t, row.name, record)
		})
	}
}

// A search that fails in a read after its page's items records that read's step last and as failed,
// after steps that each answered: display, which reads the answers of a resolved ask, and at a past
// time asks_at_cut, which reads what to leave out of the page's asks. Each fails as its connection is
// ended right before its statement.
func TestASearchRecordNamesTheReadAfterThePageThatFailed(t *testing.T) {
	t.Parallel()
	hook := &endsTheConnectionOf{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: hook})
	issue := apitest.CreateInteractionIssue(t, handler, "STEPS", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	id := apitest.CreateSearchAsk(t, handler, issue.Key, "Which sextant mirror?", "Silver")
	apitest.AnswerSearchAsk(t, handler, id, map[string]any{"text": "Keep the silver."})
	retractSearchAsk(t, database, id)
	testserver.AwaitBackgroundWrites(t, served)
	testserver.SafeHorizon(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.FillTextVersionsPast(t, database, cut)
	for _, row := range []struct {
		step, words, statement string
		asOf                   []string
	}{
		{api.SearchStepDisplayForTest, "sextant", "with answer_events as materialized", nil},
		{api.SearchStepAsksAtCutForTest, "mirror", "is distinct from (select max(p.number) from public.artifact_versions p", []string{cut.String()}},
	} {
		t.Run(row.step, func(t *testing.T) {
			query := apitest.Keywords(row.words)
			if row.asOf != nil {
				query[core.AsOfParameterForTest] = row.asOf
			}
			hook.arm(database, row.statement)
			failed := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?"+query.Encode(), "alice", "dispatch/1.4.0 (steps-failed-"+row.step+")"))
			if err := hook.ended(); err != nil {
				t.Fatalf("end the connection of the %s read: %v", row.step, err)
			}
			if failed.Code != http.StatusInternalServerError {
				t.Fatalf("the search whose %s read failed answered %d %s, want 500", row.step, failed.Code, failed.Body.String())
			}
			api.ServerDetachedForTest(served).Wait()
			record := oneSearchRecord(t, database, "words = $1", row.words)
			last := len(record.Steps) - 1
			if record.Status != searchkit.SearchOutcomeFailedForTest || last < 0 || record.Steps[last].Name != row.step || record.Steps[last].Outcome != searchkit.SearchOutcomeFailedForTest {
				t.Fatalf("the search whose %s read failed records %s and the steps %+v, want failed, with that step last and failed", row.step, record.Status, record.Steps)
			}
			for _, step := range record.Steps[:last] {
				if step.Outcome != core.SearchOutcomeOKForTest {
					t.Errorf("the step %s before the failed %s ended %s, want ok", step.Name, row.step, step.Outcome)
				}
			}
		})
	}
}

type endsTheConnectionOf struct {
	mu        sync.Mutex
	database  *store.Store
	statement string
	err       error
}

func (h *endsTheConnectionOf) arm(database *store.Store, statement string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.database, h.statement, h.err = database, statement, errors.New("no statement of the search was that read")
}

func (h *endsTheConnectionOf) ended() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.statement = ""
	return h.err
}

func (h *endsTheConnectionOf) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.mu.Lock()
	reads := h.statement != "" && strings.Contains(data.SQL, h.statement)
	if reads {
		h.statement = ""
	}
	database := h.database
	h.mu.Unlock()
	if reads {
		_, err := database.Pool.Exec(context.Background(), `select pg_terminate_backend($1, 5000)`, int32(conn.PgConn().PID()))
		h.mu.Lock()
		h.err = err
		h.mu.Unlock()
	}
	return ctx
}

func (*endsTheConnectionOf) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (h *endsTheConnectionOf) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		h.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: queued.SQL})
	}
	return ctx
}

func (*endsTheConnectionOf) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*endsTheConnectionOf) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// A search's record names, on its bm25_read step, the path its candidate read took
// (searchBM25Path): wide for a search of every project, author for one narrowed by an author, and
// narrow for one narrowed by a query's condition (searchBM25PathFor). No other step names a path. The
// steps are read as the column stores them, JSON, so a step that names no path is one whose stored
// object has none.
func TestASearchRecordNamesItsCandidateReadsPath(t *testing.T) {
	t.Parallel()
	aSearchRecordNamesItsCandidateReadsPath(t, kindLists)
}

// TestASearchRecordNamesItsCandidateReadsPathOnTheOneKeywordList reads one-wide, one-author and
// one-narrow with DISPATCH_SEARCH_KEYWORD_LIST=one.
func TestASearchRecordNamesItsCandidateReadsPathOnTheOneKeywordList(t *testing.T) {
	t.Parallel()
	aSearchRecordNamesItsCandidateReadsPath(t, oneList)
}

func aSearchRecordNamesItsCandidateReadsPath(t *testing.T, lists core.SearchKeywordListsForTest) {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, serverOnLists(lists))
	apitest.CreateInteractionIssue(t, handler, "PATHS", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	testserver.AwaitBackgroundWrites(t, served)
	for _, row := range []struct {
		name  string
		query url.Values
		want  string
	}{
		{"every project", url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}}, "wide"},
		{"every project, by an author", url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}, "author": {"alice"}}, "author"},
		{"every project, a query with a condition", url.Values{"q": {"lighthouse -ferry"}, "keywords_only": {"true"}}, "narrow"},
		{"every project, a word that holds a parenthesis", url.Values{"q": {"lighthouse v72(b) f(x)"}, "keywords_only": {"true"}}, "wide"},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?"+row.query.Encode(), "alice", "dispatch/1.4.0 (read-path)"))
			id := apitest.SearchIDOf(t, row.name, response)
			api.ServerDetachedForTest(served).Wait()
			var raw []byte
			if err := database.Pool.QueryRow(context.Background(), "select steps from search_records where id = $1::uuid", id).Scan(&raw); err != nil {
				t.Fatalf("read the record's steps: %v", err)
			}
			var steps []map[string]any
			if err := json.Unmarshal(raw, &steps); err != nil {
				t.Fatalf("decode the record's steps %s: %v", raw, err)
			}
			read := 0
			for _, step := range steps {
				path, named := step["path"]
				switch {
				case step["name"] != searchkit.SearchStepBM25ReadForTest && named:
					t.Errorf("the step %v names the path %v, want only the bm25_read step to name one", step["name"], path)
				case step["name"] == searchkit.SearchStepBM25ReadForTest:
					read++
					if want := pathOf(lists, row.want); path != want {
						t.Errorf("the bm25_read step is %s, want it to name the path %q", raw, want)
					}
				}
			}
			if read != 1 {
				t.Errorf("the record's steps %s hold %d bm25_read steps, want one", raw, read)
			}
		})
	}
}

// A route search's record names the handler's whole time and the status it wrote, a failure after
// its page was found included: an answered search (ok, 200); one whose page's items could not be
// read, through a hook only tests set (failed, 500), whose steps up to that read all fit in its
// total time; the same failure landing as its client goes away, which the request's line names
// 500, since the failure is not the client's cancel, and so does the record (canceled, 500); a
// statement its bound ended, as endSearchStatementsAt makes it end (timed_out, 503
// SEARCH_TIMEOUT); a search whose client went away while its statement waited (canceled, 499,
// the access log's status for it); and one that the read deadline ended while its statement
// waited (canceled, and the 503 its client got). A search that failed after its page was found
// keeps that page in its record, though its own answer, a 500, is no page.
// If this test fails because it is brittle, delete it.
func TestARouteSearchRecordsTheHandlersTimeAndStatus(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, handler, "STATUS", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	requireRecord := func(t *testing.T, words, status string, httpStatus int) testserver.StoredSearchRecord {
		t.Helper()
		api.ServerDetachedForTest(served).Wait()
		record := oneSearchRecord(t, database, "words = $1", words)
		if record.Status != status || record.HTTPStatus == nil || *record.HTTPStatus != httpStatus {
			stored := "no HTTP status"
			if record.HTTPStatus != nil {
				stored = fmt.Sprint(*record.HTTPStatus)
			}
			t.Errorf("the search of %q records %s, %s, want %s, %d", words, record.Status, stored, status, httpStatus)
		}
		requireStepsWithinTotal(t, words, record)
		return record
	}
	keywords := func(words string) string {
		return "/api/v1/search?" + url.Values{"q": {words}, "keywords_only": {"true"}}.Encode()
	}
	keywordRecord := func(agent, words string, kinds, ids []string) testserver.StoredSearchRecord {
		want := alicesRecord(searchorigin.V1Search, agent, words)
		want.KeywordsOnly, want.ResultKinds, want.ResultIDs = true, kinds, ids
		return want
	}
	answeredAgain := func(t *testing.T, words, agent string) (kinds, ids []string) {
		t.Helper()
		target := keywords(words)
		response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", agent))
		apitest.SearchIDOf(t, "the search of "+words+" served again", response)
		kinds, ids = answeredResults(t, target, response)
		if len(ids) == 0 {
			t.Fatalf("the search of %q served again answers no result, so the failed search's record would be compared with none", words)
		}
		return kinds, ids
	}

	t.Run("answered", func(t *testing.T) {
		const agent = "dispatch/1.4.0 (route-answered)"
		target := keywords("lighthouse")
		before := time.Now()
		response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", agent))
		after := time.Now()
		apitest.SearchIDOf(t, "an answered search", response)
		record := requireRecord(t, "lighthouse", core.SearchOutcomeOKForTest, http.StatusOK)
		kinds, ids := answeredResults(t, target, response)
		requireSearchRecordFields(t, "an answered search", record, keywordRecord(agent, "lighthouse", kinds, ids), before, after)
	})

	t.Run("a failure after its page was found", func(t *testing.T) {
		const agent = "pi-envoy/1.4.0 (route-ask-states-failed)"
		(*api.ServerBeforeSearchAskStatesForTest(served)) = func(context.Context) error { return errors.New("the ask states could not be read") }
		before := time.Now()
		failed := apitest.ServeSearch(handler, apitest.SearchAs(keywords("keeper"), "alice", agent))
		after := time.Now()
		(*api.ServerBeforeSearchAskStatesForTest(served)) = nil
		if failed.Code != http.StatusInternalServerError {
			t.Fatalf("the search whose ask states failed answered %d %s, want 500", failed.Code, failed.Body.String())
		}
		record := requireRecord(t, "keeper", searchkit.SearchOutcomeFailed, http.StatusInternalServerError)
		want := []string{searchkit.SearchStepKeysForTest, searchkit.SearchStepNumnodeForTest, "bm25_read", searchkit.SearchStepCountForTest, searchkit.SearchStepPageForTest, searchkit.SearchStepStatementForTest, searchkit.SearchStepPostMarksForTest}
		if names := searchStepNames(record.Steps); !slices.Equal(names, want) {
			t.Fatalf("the steps are %v, want %v", names, want)
		}
		if items := record.Steps[len(record.Steps)-1]; items.Outcome != searchkit.SearchOutcomeFailedForTest {
			t.Errorf("the step of the page's items ended %s, want failed", items.Outcome)
		}
		kinds, ids := answeredAgain(t, "keeper", "pi-envoy/1.4.0 (route-ask-states-failed-again)")
		requireSearchRecordFields(t, "the search whose ask states failed", record, keywordRecord(agent, "keeper", kinds, ids), before, after)
	})

	t.Run("a failure that lands as its client goes away", func(t *testing.T) {
		const agent = "claude-envoy/1.4.0 (route-ask-states-client-gone)"
		ctx, closeClient := context.WithCancel(context.Background())
		defer closeClient()
		(*api.ServerBeforeSearchAskStatesForTest(served)) = func(context.Context) error {
			closeClient()
			return errors.New("the ask states could not be read")
		}
		before := time.Now()
		failed := apitest.ServeSearch(handler, apitest.SearchAs(keywords("roster"), "alice", agent).WithContext(ctx))
		after := time.Now()
		(*api.ServerBeforeSearchAskStatesForTest(served)) = nil
		if failed.Code != http.StatusInternalServerError {
			t.Fatalf("the search whose ask states failed as its client went away answered %d %s, want 500", failed.Code, failed.Body.String())
		}
		record := requireRecord(t, "roster", searchkit.SearchOutcomeCanceledForTest, http.StatusInternalServerError)
		kinds, ids := answeredAgain(t, "roster", "claude-envoy/1.4.0 (route-ask-states-client-gone-again)")
		requireSearchRecordFields(t, "the search whose ask states failed as its client went away", record,
			keywordRecord(agent, "roster", kinds, ids), before, after)
	})

	t.Run("a statement its bound ended", func(t *testing.T) {
		const agent = "codex-envoy/1.4.0 (route-statement-bound)"
		testserver.EndSearchStatementsAt(t, served, 100*time.Millisecond)
		release := holdKeywordStatements(t, database)
		before := time.Now()
		ended := apitest.ServeSearch(handler, apitest.SearchAs(keywords("lighthouse tide"), "alice", agent))
		after := time.Now()
		release()
		if ended.Code != http.StatusServiceUnavailable || !strings.Contains(ended.Body.String(), "SEARCH_TIMEOUT") {
			t.Fatalf("the search its bound ended answered %d %s, want 503 SEARCH_TIMEOUT", ended.Code, ended.Body.String())
		}
		record := requireRecord(t, "lighthouse tide", core.SearchOutcomeTimedOutForTest, http.StatusServiceUnavailable)
		requireSearchRecordFields(t, "the search its bound ended", record, keywordRecord(agent, "lighthouse tide", nil, nil), before, after)
	})

	t.Run("a client that went away", func(t *testing.T) {
		const agent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15"
		release := holdKeywordStatements(t, database)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		answered := make(chan *httptest.ResponseRecorder, 1)
		request := apitest.SearchAs(keywords("lighthouse dawn"), "alice", agent).WithContext(ctx)
		before := time.Now()
		go func() { answered <- apitest.ServeSearch(handler, request) }()
		apitest.AwaitLockWaiters(t, database, 1)
		cancel()
		apitest.AwaitAnswer(t, answered, "the search whose client went away")
		after := time.Now()
		release()
		record := requireRecord(t, "lighthouse dawn", searchkit.SearchOutcomeCanceledForTest, accesslog.StatusClientClosed)
		requireSearchRecordFields(t, "the search whose client went away", record, keywordRecord(agent, "lighthouse dawn", nil, nil), before, after)
	})

	t.Run("a read that the read deadline ended", func(t *testing.T) {
		const agent = "pi-envoy/1.4.0 (route-read-deadline)"
		release := holdKeywordStatements(t, database)
		fake := clocktest.New(time.Now())
		answered := make(chan *httptest.ResponseRecorder, 1)
		request := apitest.SearchAs(keywords("lighthouse dusk"), "alice", agent)
		before := time.Now()
		go func() { answered <- apitest.ReadOnClock(handler, fake, request) }()
		apitest.AwaitLockWaiters(t, database, 1)
		fake.Advance(time.Minute)
		ended := apitest.AwaitAnswer(t, answered, "the search that the read deadline ended")
		after := time.Now()
		release()
		if ended.Code != http.StatusServiceUnavailable || !strings.Contains(ended.Body.String(), "REQUEST_TIMEOUT") {
			t.Fatalf("the search that the read deadline ended answered %d %s, want 503 REQUEST_TIMEOUT", ended.Code, ended.Body.String())
		}
		record := requireRecord(t, "lighthouse dusk", searchkit.SearchOutcomeCanceledForTest, http.StatusServiceUnavailable)
		requireSearchRecordFields(t, "the search that the read deadline ended", record, keywordRecord(agent, "lighthouse dusk", nil, nil), before, after)
	})
}

// An answerer's search stores its record when runSearch returns, with runSearch's own time and
// status and no HTTP status: an answered one (ok); one whose statement the 15 s bound ends, as
// endSearchStatementsAt makes it end (timed_out, the status a route's search records with its 503
// SEARCH_TIMEOUT); and one whose statement fails (failed). The two whose statement ended or failed
// answered no hits, and their records hold none.
func TestAnAnswerersSearchStoresItsRecordWhenRunSearchReturns(t *testing.T) {
	t.Parallel()
	answerer := &testserver.ScriptedAnswerer{Searches: map[string][]string{
		"is the lighthouse lit?":    {"lighthouse"},
		"is the lighthouse late?":   {"lighthouse late"},
		"is the lighthouse broken?": {"lighthouse broken"},
	}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Answerer: answerer})
	apitest.CreateInteractionIssue(t, handler, "ANSWERS", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	ask := func(t *testing.T, question, words, agent, status string) {
		t.Helper()
		before := time.Now()
		askAs(t, handler, "/api/v2/going-requests", "alice", agent, map[string]any{"words": question})
		api.ServerDetachedForTest(served).Wait()
		after := time.Now()
		record := oneSearchRecord(t, database, "words = $1", words)
		if record.Source != searchorigin.AnswererSource || record.Status != status || record.HTTPStatus != nil {
			t.Errorf("the answerer's search of %q records %s, %s, http_status %v, want answerer, %s and none",
				words, record.Source, record.Status, record.HTTPStatus, status)
		}
		requireStepsWithinTotal(t, words, record)
		if record.TotalUS <= 0 {
			t.Errorf("the answerer's search of %q records total_us %d", words, record.TotalUS)
		}
		requireSearchRecordFields(t, "the answerer's search of "+words, record, answerer.WantRecord("alice", agent, "", words), before, after)
	}
	t.Run("answered", func(t *testing.T) {
		ask(t, "is the lighthouse lit?", "lighthouse", "dispatch/1.4.0 (answerer-answered)", core.SearchOutcomeOKForTest)
	})
	t.Run("a statement its bound ended", func(t *testing.T) {
		testserver.EndSearchStatementsAt(t, served, 100*time.Millisecond)
		release := holdKeywordStatements(t, database)
		defer release()
		ask(t, "is the lighthouse late?", "lighthouse late", "pi-envoy/1.4.0 (answerer-statement-bound)", core.SearchOutcomeTimedOutForTest)
	})
	t.Run("a statement that failed", func(t *testing.T) {
		renameMessages(t, database)
		ask(t, "is the lighthouse broken?", "lighthouse broken", "claude-envoy/1.4.0 (answerer-statement-failed)", searchkit.SearchOutcomeFailedForTest)
	})
}

type searchResultsV2BeforeTheRecord struct {
	core.PageForTest[displaymodel.SearchResult]
	Reachable int                                  `json:"reachable"`
	TookMS    int64                                `json:"took_ms"`
	Degraded  string                               `json:"degraded,omitempty"`
	Query     model.SearchQueryReading             `json:"query"`
	Filters   apiMoveSearch.SearchFiltersV2ForTest `json:"filters"`
}

// A client built before the record reads each route's answer, which now carries search_id beside
// what it read: the answers of GET /api/v1/search and GET /api/v1/search/results hold to the
// SearchResponse schema of 5dd96109 (testdata/search-response-before-record.schema.json), which
// leaves search_id unnamed and open; GET /api/v2/search-results's decodes as 5dd96109's struct did,
// its hits as the new answer's. Each answer carries the id of the record its search stored.
// If this test fails because it is brittle, delete it.
func TestAClientBuiltBeforeTheRecordReadsTheAnswer(t *testing.T) {
	t.Parallel()
	location, err := filepath.Abs(filepath.Join("../../testdata", "search-response-before-record.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	before, err := compiler.Compile(location)
	if err != nil {
		t.Fatalf("compile the SearchResponse schema of 5dd96109: %v", err)
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, handler, "OLDER", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	recorded := func(t *testing.T, id string) {
		t.Helper()
		api.ServerDetachedForTest(served).Wait()
		oneSearchRecord(t, database, "id = $1::uuid", id)
	}
	for _, target := range []string{"/api/v1/search?q=lighthouse", "/api/v1/search/results?q=lighthouse"} {
		t.Run(target, func(t *testing.T) {
			response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", ""))
			id := apitest.SearchIDOf(t, target, response)
			value, err := jsonschema.UnmarshalJSON(strings.NewReader(response.Body.String()))
			if err != nil {
				t.Fatalf("the answer is no JSON: %v", err)
			}
			if err := before.Validate(value); err != nil {
				t.Errorf("the answer holds to no SearchResponse of 5dd96109:\n%v\nthe answer: %s", err, response.Body.String())
			}
			recorded(t, id)
		})
	}
	t.Run("/api/v2/search-results", func(t *testing.T) {
		response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v2/search-results?q=lighthouse", "alice", ""))
		id := apitest.SearchIDOf(t, "the /api/v2 search", response)
		var older searchResultsV2BeforeTheRecord
		if err := json.Unmarshal(response.Body.Bytes(), &older); err != nil {
			t.Fatalf("the answer does not decode as 5dd96109's searchResultsV2: %v", err)
		}
		newer := apitest.DecodeBody[apiMoveSearch.SearchResultsV2ForTest](t, response)
		if len(older.Items) == 0 || !slices.EqualFunc(older.Items, newer.Items, func(a, b displaymodel.SearchResult) bool { return a.Kind == b.Kind && a.ID == b.ID }) ||
			older.Total != newer.Total {
			t.Errorf("5dd96109's struct reads %d hits of %d, want the answer's %d of %d", len(older.Items), older.Total, len(newer.Items), newer.Total)
		}
		recorded(t, id)
	})
}

// A failure to store a record fails no search, and the server's metrics count it: with a trigger
// that refuses every insert into search_records, the search answers 200 and
// envoy_dispatch_search_record_failures_total reads 1.
// If this test fails because it is brittle, delete it.
func TestASearchAnswersWhenItsRecordCannotBeStored(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Metrics: registry})
	for _, statement := range []string{
		`create function search_records_refuse() returns trigger language plpgsql as $$
		begin raise exception 'the record cannot be stored'; end $$`,
		`create trigger search_records_refuse before insert on search_records for each row execute function search_records_refuse()`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("make the record's insert fail: %v", err)
		}
	}
	apitest.SearchIDOf(t, "a search whose record cannot be stored", apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=lighthouse", "alice", "")))
	api.ServerDetachedForTest(served).Wait()
	if records := testserver.SearchRecordsWhere(t, database, "true"); len(records) != 0 {
		t.Fatalf("the refused insert stored %+v", records)
	}
	if scraped := apitest.Scrape(t, registry); !strings.Contains(scraped, apiMoveSearch.SearchRecordFailuresMetricForTest+" 1\n") {
		t.Fatalf("/metrics reads %s, want %s 1", scraped, apiMoveSearch.SearchRecordFailuresMetricForTest)
	}
}

// The store adds nothing to the caller's wait: while a transaction holds search_records locked,
// the search answers, its record's insert then waits on the lock, and once the lock is released
// the record is stored. The order of those events is the proof; no time is read.
func TestASearchAnswersBeforeItsRecordIsStored(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, handler, "ORDER", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	release := apitest.HoldLock(t, database, "lock table search_records in access exclusive mode")
	answered := make(chan *httptest.ResponseRecorder, 1)
	request := apitest.SearchAs("/api/v1/search?q=lighthouse", "alice", "")
	go func() { answered <- apitest.ServeSearch(handler, request) }()
	id := apitest.SearchIDOf(t, "the search while its record's table is held", apitest.AwaitAnswer(t, answered, "the search while its record's table is held"))
	apitest.AwaitLockWaiters(t, database, 1)
	release()
	api.ServerDetachedForTest(served).Wait()
	oneSearchRecord(t, database, "id = $1::uuid", id)
}

// A read-only token still searches, and its search stores its record: the search routes are reads
// (readWritesNothing), and the record's insert is one of the writes a read may make. Each kind of
// read-only token - a person's read-only personal token, and the broker's token of a read entry -
// searches 200 and stores one record under its own caller.
func TestAReadOnlyTokensSearchStoresItsRecord(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	apitest.CreateInteractionIssue(t, rig.Handler, "READER", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	personal := testserver.ReadOnlyPersonalTokens(t, rig)[0]
	caller := testserver.NewBrokerCaller(t)
	const readToken = "a-read-entrys-token-that-searches"
	rig.Broker.Says(readToken, apitest.ReadOnlyToken(caller.Jkt))
	for _, row := range []struct {
		name    string
		request *http.Request
		kind    string
	}{
		{personal.Name, apitest.BrokerRequest(t, http.MethodGet, "/api/v1/search?q=lighthouse", nil, "Bearer "+personal.Token, ""), accesslog.KindToken},
		{"the read entry's token", caller.Presenting(t, http.MethodGet, "/api/v1/search/results?q=lighthouse", readToken, nil), accesslog.KindBrokerToken},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := apitest.SearchIDOf(t, row.name, rig.Serve(row.request))
			api.ServerDetachedForTest(rig.Served).Wait()
			if record := oneSearchRecord(t, rig.Database, "id = $1::uuid", id); record.CallerKind != row.kind {
				t.Errorf("%s's search is recorded for %s, want %s", row.name, record.CallerKind, row.kind)
			}
		})
	}
}
