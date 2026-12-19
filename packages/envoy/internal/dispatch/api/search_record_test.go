package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The search record (search_record.go): each search runSearch handles stores one row of
// search_records, read back here from the store itself rather than through the read route
// (search_records_read.go), which its own tests read. A record is stored on the server's
// background work once its search is over, so every test waits for that work
// (served.detached.Wait) before it reads one.

// directSearchOrigin is the origin of a search a test runs through runSearch itself, as the
// package's tests of the statements do: GET /api/v1/search's, for a request no credential named.
func directSearchOrigin() searchorigin.Origin {
	return searchorigin.FromRoute(httptest.NewRequest(http.MethodGet, searchorigin.V1Search.String(), nil), searchorigin.V1Search)
}

// storedSearchRecord is one row of search_records as a test reads it.
type storedSearchRecord struct {
	ID              string
	SearchedAt      time.Time
	Source          string
	CallerKind      string
	CallerID        string
	Client          string
	Words           string
	WordsCut        bool
	Filters         searchRecordFilters
	KeywordsOnly    bool
	Limit           int
	Offset          int
	Total           *int
	Broadened       bool
	Shape           string
	ResultKinds     []string
	ResultIDs       []string
	FallbackReason  *string
	Embedder        *string
	TextVersion     *int
	Steps           []searchStep
	TotalUS         int64
	EmbedUS         *int64
	Status          string
	HTTPStatus      *int
	PipelineVersion string
}

// searchRecordsWhere is every record of database the predicate where keeps, oldest first.
func searchRecordsWhere(t *testing.T, database *store.Store, where string, args ...any) []storedSearchRecord {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id::text, searched_at, source, caller_kind, caller_id, client, words, filters, keywords_only,
		       page_limit, page_offset, total, broadened, shape, result_kinds, result_ids, fallback_reason,
		       embedder, text_version, steps, total_us, embed_us, status, http_status, pipeline_version, words_cut
		  from search_records where `+where+` order by searched_at, id`, args...)
	if err != nil {
		t.Fatalf("read the search records where %s: %v", where, err)
	}
	defer rows.Close()
	var records []storedSearchRecord
	for rows.Next() {
		var record storedSearchRecord
		var filters, steps []byte
		if err := rows.Scan(&record.ID, &record.SearchedAt, &record.Source, &record.CallerKind, &record.CallerID,
			&record.Client, &record.Words, &filters, &record.KeywordsOnly, &record.Limit, &record.Offset, &record.Total,
			&record.Broadened, &record.Shape, &record.ResultKinds, &record.ResultIDs, &record.FallbackReason,
			&record.Embedder, &record.TextVersion, &steps, &record.TotalUS, &record.EmbedUS, &record.Status,
			&record.HTTPStatus, &record.PipelineVersion, &record.WordsCut); err != nil {
			t.Fatalf("scan a search record: %v", err)
		}
		if err := json.Unmarshal(filters, &record.Filters); err != nil {
			t.Fatalf("decode the filters %s: %v", filters, err)
		}
		if err := json.Unmarshal(steps, &record.Steps); err != nil {
			t.Fatalf("decode the steps %s: %v", steps, err)
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the search records where %s: %v", where, err)
	}
	return records
}

// oneSearchRecord is the one record where keeps, failing t for none or more than one.
func oneSearchRecord(t *testing.T, database *store.Store, where string, args ...any) storedSearchRecord {
	t.Helper()
	records := searchRecordsWhere(t, database, where, args...)
	if len(records) != 1 {
		t.Fatalf("the search records where %s %v are %d, want one: %+v", where, args, len(records), records)
	}
	return records[0]
}

// searchStepNames is the name of each step of steps, in order.
func searchStepNames(steps []searchStep) []string {
	names := make([]string, 0, len(steps))
	for _, step := range steps {
		names = append(names, step.Name)
	}
	return names
}

// requireStepsWithinTotal fails what when record's steps take more than its total time, or a step
// a negative one: no two steps overlap but the embedding of a search of the present (one whose
// filters name no as_of), which runs beside the rest of the search from before its BM25 read,
// whether the search then waited for it (embed_wait) or ended it uncollected, as where its read
// failed or ran out of time. So the other steps' sum is at most the whole, and that embedding alone
// is too. A search at a cut embeds before its statement, so its embedding counts with the rest.
func requireStepsWithinTotal(t *testing.T, what string, record storedSearchRecord) {
	t.Helper()
	beside := record.Filters.AsOf == ""
	var sum int64
	for _, step := range record.Steps {
		if step.US < 0 {
			t.Errorf("%s: the step %s took %d us", what, step.Name, step.US)
		}
		if beside && step.Name == searchStepEmbed {
			if step.US > record.TotalUS {
				t.Errorf("%s: the embedding took %d us, past the search's total_us %d", what, step.US, record.TotalUS)
			}
			continue
		}
		sum += step.US
	}
	if sum > record.TotalUS {
		t.Errorf("%s: the steps %+v take %d us, past the search's total_us %d", what, record.Steps, sum, record.TotalUS)
	}
}

// requireSearchRecordFields fails t, naming what and each wrong field, unless got, a search's
// stored record, holds every field below as want, what the search sent and answered, gives it:
// the words and words_cut; the filters, compared whole as JSON; keyword-only; the source; the
// caller's kind and id, and the client, the id and the client each cut as the access log cuts
// them (accesslog.Clip); each result the search answered, its kind and its id in rank order, none
// for a search that answered no page; the offset and the limit; and the time, between before, the
// request's start, and after, its answer, with one second of slack each side.
func requireSearchRecordFields(t *testing.T, what string, got, want storedSearchRecord, before, after time.Time) {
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
	if kept := accesslog.Clip(want.CallerID); got.CallerID != kept {
		wrong("caller_id", got.CallerID, kept)
	}
	if kept := accesslog.Clip(want.Client); got.Client != kept {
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

// searchAs is a GET of target as the person login (the test header identity), sending agent as its
// User-Agent, and none where agent is empty.
func searchAs(target, login, agent string) *http.Request {
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", login)
	if agent != "" {
		request.Header.Set("User-Agent", agent)
	}
	return request
}

// serveSearch serves request on handler and answers its answer.
func serveSearch(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// searchIDOf is the search_id an answer carries, failing t for an answer that is not a 200.
func searchIDOf(t *testing.T, what string, response *httptest.ResponseRecorder) string {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s answered %d %s, want 200", what, response.Code, response.Body.String())
	}
	return decodeBody[struct {
		SearchID string `json:"search_id"`
	}](t, response).SearchID
}

// alicesRecord is the record of alice's search of words through route (searchAs, the test header
// identity), sent as agent with no filter and the default page, which a test changes where its
// search sent otherwise. It names no result: a test sets those from what the search answered
// (answeredResults).
func alicesRecord(route searchorigin.Route, agent, words string) storedSearchRecord {
	return storedSearchRecord{Source: route.String(), CallerKind: accesslog.KindUser, CallerID: "alice", Client: agent,
		Words: words, Limit: searchDefaultLimit}
}

// answeredResults is the kind and the id of each result response, a route search's answer to
// target, answered, in rank order: /api/v1's results (displaymodel.SearchResponse), or the items of
// GET /api/v2/search-results (searchResultsV2). An answer that is not a 200 is no page, and holds
// none.
func answeredResults(t *testing.T, target string, response *httptest.ResponseRecorder) (kinds, ids []string) {
	t.Helper()
	if response.Code != http.StatusOK {
		return nil, nil
	}
	var results []displaymodel.SearchResult
	if strings.HasPrefix(target, searchorigin.V2SearchResults.String()) {
		results = decodeBody[searchResultsV2](t, response).Items
	} else {
		results = decodeBody[displaymodel.SearchResponse](t, response).Results
	}
	for _, result := range results {
		kinds, ids = append(kinds, result.Kind), append(ids, result.ID)
	}
	return kinds, ids
}

// askAs asks a question through path (POST /api/v1/going/requests or POST
// /api/v2/going-requests) as the person login, sending agent as its User-Agent, and fails t unless
// the run is recorded.
func askAs(t *testing.T, handler http.Handler, path, login, agent string, body any) {
	t.Helper()
	request := newDispatchRequest(t, http.MethodPost, path, body, login)
	if agent != "" {
		request.Header.Set("User-Agent", agent)
	}
	if response := serveSearch(handler, request); response.Code != http.StatusCreated {
		t.Fatalf("ask through %s: status=%d body=%s", path, response.Code, response.Body.String())
	}
}

// scriptedAnswerer is the answerer of these tests: for each question it makes the searches its
// script names for the question's words, in turn, through the run's own search (goingSearch), and
// then ends its answer. fakeAnswerer searches one string, and a run that searches more than once
// must store a record of each. A question its deadlines name searches on that heldDeadline, which
// stands in for the run's own deadline (its ends_at), so a test passes it at a moment of its own.
// It keeps the hits each search answered, so a test compares a search's record with the search's
// own answer (wantRecord).
type scriptedAnswerer struct {
	searches  map[string][]string
	deadlines map[string]*heldDeadline
	// found is the hits the search of each words answered, nil for one that failed. The run's
	// goroutine writes it and the test reads it, under mu.
	mu    sync.Mutex
	found map[string][]going.Hit
}

func (a *scriptedAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	searching := ctx
	if deadline := a.deadlines[request.Words]; deadline != nil {
		deadline.Context = ctx
		searching = deadline
	}
	for _, words := range a.searches[request.Words] {
		hits, err := request.Search(searching, words)
		a.mu.Lock()
		if a.found == nil {
			a.found = map[string][]going.Hit{}
		}
		a.found[words] = hits
		a.mu.Unlock()
		if err != nil {
			return emit(going.Fault(contracts.GoingErrorAnswerFailed))
		}
	}
	return emit(going.End(0, 0))
}

// wantRecord is the record the answerer's search of words stores for a question login asked of
// project (none for every project) through a request sent as agent: source answerer, the asking
// request's caller and client, the project as its one filter, goingSearch's page, and each hit
// that search answered, its kind and its id in rank order, none where it failed. Read it once the
// run is over (served.detached.Wait).
func (a *scriptedAnswerer) wantRecord(login, agent, project, words string) storedSearchRecord {
	want := storedSearchRecord{Source: searchorigin.AnswererSource, CallerKind: accesslog.KindUser, CallerID: login, Client: agent,
		Words: words, Limit: searchDefaultLimit}
	if project != "" {
		want.Filters = searchRecordFilters{Projects: []string{project}, ProjectCount: 1}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, hit := range a.found[words] {
		want.ResultKinds, want.ResultIDs = append(want.ResultKinds, hit.Kind), append(want.ResultIDs, hit.ID)
	}
	return want
}

// heldDeadline is an answer run's deadline that the test passes itself (pass): a context that
// ends, with context.DeadlineExceeded as a run's own deadline ends it, when the test says so
// rather than at a time a loaded machine may reach first. It carries the run's values.
type heldDeadline struct {
	context.Context
	passed chan struct{}
	once   sync.Once
}

func newHeldDeadline() *heldDeadline { return &heldDeadline{passed: make(chan struct{})} }

func (d *heldDeadline) Done() <-chan struct{} { return d.passed }

func (d *heldDeadline) Err() error {
	select {
	case <-d.passed:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// pass ends the deadline.
func (d *heldDeadline) pass() { d.once.Do(func() { close(d.passed) }) }

// scriptedEmbedder answers each query text as its script says, so the searches of one server each
// meet the embedding a row wants: one that answers, one that errors, one held until its context
// ends. Every other text, and every document, is embedded at defaultVector, as fakeEmbedder embeds
// a text it does not know. The script is written before the server starts and never after.
type scriptedEmbedder struct {
	queries map[string]func(ctx context.Context) ([][]float32, error)
}

func (e *scriptedEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	if answer, scripted := e.queries[texts[0]]; inputType == embed.InputQuery && len(texts) == 1 && scripted {
		return answer(ctx)
	}
	vectors := make([][]float32, len(texts))
	for index := range texts {
		vectors[index] = defaultVector()
	}
	return vectors, nil
}

// Identity and Limits are fakeEmbedder's.
func (e *scriptedEmbedder) Identity() string     { return embed.BedrockModel }
func (e *scriptedEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

// The scripts of scriptedEmbedder's queries.
var (
	// embeddingAnswers answers the query's embedding.
	embeddingAnswers = func(context.Context) ([][]float32, error) { return [][]float32{queryVector()}, nil }
	// embeddingFails is the model service refusing the query.
	embeddingFails = func(context.Context) ([][]float32, error) {
		return nil, errors.New("the model service refused the query")
	}
	// embeddingHangs answers only once its context ends, with that context's error.
	embeddingHangs = func(ctx context.Context) ([][]float32, error) { <-ctx.Done(); return nil, ctx.Err() }
)

// embeddingSignals is embeddingHangs that first says on entered that the embedding has started.
// Each of a query embedding's queryEmbeddingCalls calls says so, so entered needs room for that
// many; a call that finds no room waits for it only until its context ends, since embed.FirstOf
// returns only once every call it sent has returned.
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

// renameMessages takes messages away from the search's statements, so a keyword search of the
// present fails with SQLSTATE 42P01 on this test's own database: its bm25 read names messages to
// leave out deleted posts (searchBM25OwnerFilter), and its keyword statement's message arm names it
// too. It is a failure of a statement that is no bound and no cancel.
func renameMessages(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `alter table messages rename to messages_taken_away`); err != nil {
		t.Fatalf("take messages away: %v", err)
	}
}

// searchEntryPoints is each function of this package that calls runSearch, with the source of each
// search that reaches runSearch through it: the three routes searchAnswer answers, and the answerer
// goingSearch searches for. TestEverySearchEntryPointWritesOneRecord drives a search of each source,
// and TestEveryCallerOfRunSearchIsAnEntryPointTheRecordTestDrives holds the list to the package's
// source, so each new caller of runSearch is a search the record test must drive.
var searchEntryPoints = map[string][]string{
	"searchAnswer": {searchorigin.V1Search.String(), searchorigin.V1SearchResults.String(), searchorigin.V2SearchResults.String()},
	"goingSearch":  {searchorigin.AnswererSource},
}

// Each search runSearch handles stores exactly one record, whatever its entry point: a search of
// each route searchAnswer serves stores one, under that route's source and the id its answer
// carries, and an answer run's goingSearch stores one for each search the run makes, source
// answerer - three for a run whose answerer searches three times.
func TestEverySearchEntryPointWritesOneRecord(t *testing.T) {
	t.Parallel()
	const question, asker = "when do the pelicans arrive?", "Mozilla/5.0 (X11; Linux x86_64)"
	answerer := &scriptedAnswerer{searches: map[string][]string{question: {"pelican", "migration", "spring arrival"}}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{answerer: answerer})
	seedGoingProject(t, handler, "ENTRY")
	// A drive sends the searches of one source and answers the record each should store: a route
	// search's under the search_id its answer carries, holding the results it answered, and each
	// search of an answer run's, holding the hits that search answered.
	route := func(through searchorigin.Route, agent string) func(*testing.T) []storedSearchRecord {
		return func(t *testing.T) []storedSearchRecord {
			target := through.String() + "?q=pelican"
			response := serveSearch(handler, searchAs(target, "alice", agent))
			want := alicesRecord(through, agent, "pelican")
			want.ID = searchIDOf(t, target, response)
			want.ResultKinds, want.ResultIDs = answeredResults(t, target, response)
			return []storedSearchRecord{want}
		}
	}
	drives := map[string]func(*testing.T) []storedSearchRecord{
		searchorigin.V1Search.String():        route(searchorigin.V1Search, "dispatch/1.4.0 (entry-v1-search)"),
		searchorigin.V1SearchResults.String(): route(searchorigin.V1SearchResults, "pi-envoy/1.4.0 (entry-v1-search-results)"),
		searchorigin.V2SearchResults.String(): route(searchorigin.V2SearchResults, "codex-envoy/1.4.0 (entry-v2-search-results)"),
		searchorigin.AnswererSource: func(t *testing.T) []storedSearchRecord {
			askAs(t, handler, "/api/v1/going/requests", "alice", asker, map[string]any{"words": question, "project": "ENTRY"})
			// What each search answered is read once the run is over.
			served.detached.Wait()
			var wants []storedSearchRecord
			for _, words := range answerer.searches[question] {
				wants = append(wants, answerer.wantRecord("alice", asker, "ENTRY", words))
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
				served.detached.Wait()
				before := searchRecordsWhere(t, database, "source = $1", source)
				started := time.Now()
				wants := drive(t)
				served.detached.Wait()
				ended := time.Now()
				after := searchRecordsWhere(t, database, "source = $1", source)
				searches += len(wants)
				if stored := len(after) - len(before); stored != len(wants) {
					t.Fatalf("%d searches from %s stored %d records, want one each: %+v", len(wants), source, stored, after[len(before):])
				}
				fresh := after[len(before):]
				for _, want := range wants {
					found := slices.IndexFunc(fresh, func(record storedSearchRecord) bool {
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
	if all := searchRecordsWhere(t, database, "true"); len(all) != searches {
		t.Fatalf("%d searches stored %d records in all, want one each", searches, len(all))
	}
}

// runSearchCallerProblems is what is wrong with searchEntryPoints against sources, this package's
// non-test files by name: each function that names runSearch (a call or a method value) that the
// list does not hold, and each the list holds that names it nowhere.
func runSearchCallerProblems(t *testing.T, sources map[string][]byte) []string {
	t.Helper()
	positions := token.NewFileSet()
	callers := map[string]string{}
	for _, file := range parseSources(t, positions, sources) {
		for _, declaration := range file.Decls {
			name := "a package-level declaration"
			if function, ok := declaration.(*ast.FuncDecl); ok {
				name = function.Name.Name
			}
			ast.Inspect(declaration, func(node ast.Node) bool {
				selector, ok := node.(*ast.SelectorExpr)
				if ok && selector.Sel.Name == "runSearch" {
					if _, seen := callers[name]; !seen {
						callers[name] = positions.Position(selector.Pos()).String()
					}
				}
				return true
			})
		}
	}
	if len(callers) == 0 {
		t.Fatal("the package's source names runSearch nowhere: the check read nothing")
	}
	var problems []string
	for name, at := range callers {
		if _, listed := searchEntryPoints[name]; !listed {
			problems = append(problems, fmt.Sprintf("%s calls runSearch (%s) and searchEntryPoints does not name it, so no record test drives its searches", name, at))
		}
	}
	for name := range searchEntryPoints {
		if _, calls := callers[name]; !calls {
			problems = append(problems, fmt.Sprintf("searchEntryPoints names %s, which calls runSearch nowhere", name))
		}
	}
	slices.Sort(problems)
	return problems
}

// packageSources is this package's non-test files, by name.
func packageSources(t *testing.T) map[string][]byte {
	t.Helper()
	sources := map[string][]byte{}
	for _, name := range goFilesOfThisPackage(t) {
		source, err := os.ReadFile(name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		sources[name] = source
	}
	return sources
}

// Every function of the package that calls runSearch is one searchEntryPoints names, which
// TestEverySearchEntryPointWritesOneRecord drives, and each it names calls runSearch. The control
// plants a method that calls runSearch and must be named.
func TestEveryCallerOfRunSearchIsAnEntryPointTheRecordTestDrives(t *testing.T) {
	t.Parallel()
	sources := packageSources(t)
	if problems := runSearchCallerProblems(t, sources); len(problems) != 0 {
		t.Fatalf("the callers of runSearch and searchEntryPoints differ:\n%s", strings.Join(problems, "\n"))
	}
	planted := maps.Clone(sources)
	planted["planted_search.go"] = []byte("package api\n\nimport \"context\"\n\nfunc (s *server) plantedSearch(ctx context.Context) {\n\t_, _ = s.runSearch(ctx, directSearchOrigin(), searchParameters{})\n}\n")
	found := runSearchCallerProblems(t, planted)
	if len(found) != 1 || !strings.HasPrefix(found[0], "plantedSearch calls runSearch") {
		t.Fatalf("control: with a planted caller of runSearch the check reports %q, want it named", found)
	}
}

// plantedTypeErrors type-checks this package's non-test files with one file more, planted, under
// the name file, each import an empty stub as lockSiteProblems checks them (lockSiteImporter), and
// answers every error the checker reports in that file.
func plantedTypeErrors(t *testing.T, file, planted string) []types.Error {
	t.Helper()
	sources := packageSources(t)
	sources[file] = []byte(planted)
	positions := token.NewFileSet()
	var reported []types.Error
	config := types.Config{Importer: lockSiteImporter{}, Error: func(err error) {
		var typed types.Error
		if errors.As(err, &typed) && typed.Fset.Position(typed.Pos).Filename == file {
			reported = append(reported, typed)
		}
	}}
	_, _ = config.Check("github.com/sjawhar/envoy/internal/dispatch/api", positions, parseSources(t, positions, sources), nil)
	return reported
}

// runSearch takes the search's origin as a parameter of its own, so a call that leaves it out does
// not build: the package's files type-checked with one more that calls s.runSearch(ctx,
// searchParameters{}) are refused at that call, not enough arguments. The control plants the same
// call naming an origin, which draws no count error.
func TestRunSearchWithoutAnOriginDoesNotTypeCheck(t *testing.T) {
	t.Parallel()
	const without = "package api\n\nimport \"context\"\n\nfunc plantedSearch(s *server, ctx context.Context) {\n" +
		"\t_, _ = s.runSearch(ctx, searchParameters{})\n}\n"
	refused := plantedTypeErrors(t, "planted_search.go", without)
	if !slices.ContainsFunc(refused, func(err types.Error) bool {
		return err.Fset.Position(err.Pos).Line == 6 && strings.Contains(err.Msg, "not enough arguments in call to s.runSearch")
	}) {
		t.Fatalf("a call of runSearch with no origin type-checks: the checker reports %v at it, want not enough arguments", refused)
	}
	const with = "package api\n\nimport (\n\t\"context\"\n\n\t\"github.com/sjawhar/envoy/internal/dispatch/searchorigin\"\n)\n\n" +
		"func plantedSearch(s *server, ctx context.Context, origin searchorigin.Origin) {\n" +
		"\t_, _ = s.runSearch(ctx, origin, searchParameters{})\n}\n"
	for _, err := range plantedTypeErrors(t, "planted_search.go", with) {
		if strings.Contains(err.Msg, "arguments in call to s.runSearch") {
			t.Fatalf("control: a call of runSearch naming an origin is refused as %q", err.Msg)
		}
	}
}

// The zero origin names no source, and runSearch refuses it before any statement, storing no
// record: called directly, and through a route whose request carries the zero origin as a run's
// answerer origin (searchorigin.WithAnswerer), which the route then answers as a failure.
func TestRunSearchRefusesTheZeroOriginAndStoresNoRecord(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "ZERO", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	response, err := served.runSearch(context.Background(), searchorigin.Origin{}, searchParameters{text: "lighthouse", limit: searchDefaultLimit})
	if !errors.Is(err, errSearchWithoutOrigin) || response.Results != nil {
		t.Fatalf("runSearch of the zero origin answered %+v, %v, want nothing and errSearchWithoutOrigin", response, err)
	}
	request := searchAs("/api/v1/search?q=lighthouse", "alice", "Bun/1.3.0")
	request = request.WithContext(searchorigin.WithAnswerer(request.Context(), searchorigin.Origin{}))
	if refused := serveSearch(handler, request); refused.Code != http.StatusInternalServerError {
		t.Fatalf("a route search carrying the zero origin answered %d %s, want 500", refused.Code, refused.Body.String())
	}
	served.detached.Wait()
	if records := searchRecordsWhere(t, database, "true"); len(records) != 0 {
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
func TestTheWorstSearchRecordRowFitsNineThousandBytes(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: &fakeEmbedder{}})
	random := rand.New(rand.NewPCG(5536, 9000))
	threeByte := func(count int) string {
		var text strings.Builder
		for range count {
			text.WriteRune(rune(0x4E00 + random.IntN(0x9FA5-0x4E00)))
		}
		return text.String()
	}
	// One ASCII space splits the words in two, of 1,500 and 1,497 bytes. The search reads its words
	// with websearch_to_tsquery('english', ...), and no character of these breaks a word: 1,000 such
	// characters would be one word of 3,000 bytes, which PostgreSQL drops as longer than 2,047 bytes,
	// so numnode would be 0 and runSearch would answer with no statement and no hit. Two words under
	// that bound are lexemes each comment below holds, so the search answers its 50 hits, which is
	// what shows that no title and no snippet of a hit reaches the row. The second row stores the
	// 1,000 characters.
	words := threeByte(500) + " " + threeByte(499)
	if units := itemblocks.Units16(words); units != contracts.SearchQueryMax || len(words) != 999*3+1 {
		t.Fatalf("the words are %d UTF-16 units and %d bytes, want %d units of three-byte characters", units, len(words), contracts.SearchQueryMax)
	}
	author := threeByte(searchAuthorMax)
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
		if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project}, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", project, created.Code, created.Body.String())
		}
		title := "The harbour lighthouse logbook of " + project + strings.Repeat(" kept by the night keeper through every storm of the long winter", 12)
		issue := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": title, "spec": "The keeper of " + project + " logs the tide."}, author)
		if issue.Code != http.StatusCreated {
			t.Fatalf("create the issue of %s: status=%d body=%s", project, issue.Code, issue.Body.String())
		}
		created := decodeBody[struct {
			Key    string `json:"key"`
			Status string `json:"status"`
		}](t, issue)
		status = created.Status
		for index := range 10 {
			searchComment(t, handler, created.Key, author, fmt.Sprintf("%s quokkaledger%d %s", words, index, strings.Repeat("the tide turned at the harbour wall ", 20)))
		}
	}
	to := time.Now().UTC().Add(time.Minute)
	query := url.Values{"q": {words}, "project": projects, "number_project": {"NUMBERPROJ"}, "status": {status}, "author": {author},
		"from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}, "kind": {"issue", "document", "comment", "message"}, "limit": {"50"}}
	response := serveSearch(handler, searchAs("/api/v2/search-results?"+query.Encode(), searcher, agent))
	if response.Code != http.StatusOK {
		t.Fatalf("the worst search answered %d %s", response.Code, response.Body.String())
	}
	answer := decodeBody[searchResultsV2](t, response)
	if len(answer.Items) != searchMaxLimit {
		t.Fatalf("the worst search answered %d hits, want %d", len(answer.Items), searchMaxLimit)
	}
	served.detached.Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", answer.SearchID)
	if record.Client != accesslog.Clip(agent) || len(record.Client) > 256 {
		t.Errorf("the client is stored as %d bytes %q, want the 300 bytes sent cut to %d as the access log cuts them", len(record.Client), record.Client, len(accesslog.Clip(agent)))
	}
	if record.CallerID != accesslog.Clip(searcher) || len(record.CallerID) > 256 {
		t.Errorf("the caller id is stored as %d bytes %q, want the 300 bytes sent cut as the access log cuts them", len(record.CallerID), record.CallerID)
	}
	if len(record.ResultIDs) != searchMaxLimit || record.Filters.ProjectCount != 12 || !slices.Equal(record.Filters.Projects, projects[:10]) ||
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

	// The exact worst case: words of exactly 1,000 three-byte characters, one word no route search
	// could find a hit for (the first row's words say why), stored through the record's own insert.
	exact := threeByte(contracts.SearchQueryMax)
	if units := itemblocks.Units16(exact); units != contracts.SearchQueryMax || len(exact) != 3*contracts.SearchQueryMax {
		t.Fatalf("the exact worst words are %d UTF-16 units and %d bytes, want %d units and %d bytes",
			units, len(exact), contracts.SearchQueryMax, 3*contracts.SearchQueryMax)
	}
	// The origin GET /api/v2/search-results makes (searchorigin.FromRoute) of a request sent with the
	// 300-byte User-Agent, read while the request's line is open (accesslog.HandlerFunc) once the
	// authentication layer has noted its caller there (accesslog.Note): a broker token naming the
	// 300-byte caller id, broker-token being the longest caller kind that names an id.
	var origin searchorigin.Origin
	sent := httptest.NewRequest(http.MethodGet, searchorigin.V2SearchResults.String(), nil)
	sent.Header.Set("User-Agent", agent)
	accesslog.HandlerFunc(searchorigin.V2SearchResults.String(), func(_ http.ResponseWriter, r *http.Request) {
		accesslog.Note(r.Context(), accesslog.KindBrokerToken, searcher)
		origin = searchorigin.FromRoute(r, searchorigin.V2SearchResults)
	}).ServeHTTP(httptest.NewRecorder(), sent)
	kinds, known := parseSearchKinds([]string{"issue", "document", "comment", "message"})
	if !known {
		t.Fatal("the four kinds of the exact worst case do not parse")
	}
	longestStatus := slices.MaxFunc(model.IssueStatuses, func(a, b string) int { return len(a) - len(b) })
	parameters := searchParameters{text: exact, projects: projects, numberProject: "NUMBERPROJ", status: longestStatus,
		author: author, since: &from, until: &to, kinds: kinds, limit: searchMaxLimit, viewer: everyProjectViewer}
	// 50 results of the longest kind, each under a uuid id, with a long title and a long snippet.
	answered := displaymodel.SearchResponse{Results: make([]displaymodel.SearchResult, searchMaxLimit), Total: searchMaxLimit, Limit: searchMaxLimit}
	taskLine, taskTail, held := strings.Cut(string(searchTaskOriginRead(t, "short-unchecked-heading.md")), "\n")
	if !held {
		t.Fatal("the named task source has no marker line")
	}
	denseSource := strings.Repeat(taskLine+"\n", 200) + strings.Replace(taskTail, "zqorigin", "quokkaledger", 1)
	// The headline as ts_headline writes it, each tag one space (search_snippet_tags_test.go), over
	// the whole source, whose task lines hold no word it counts. A headline holding the comments'
	// own bytes is read alone, with no provenance, and its comments are none of them eligible.
	denseHeadline := strings.ReplaceAll(strings.Replace(denseSource, "quokkaledger", markStart+"quokkaledger"+markEnd, 1),
		pmdoc.TaskFormComment, " ")
	denseCut := pmdoc.SearchSnippet(denseHeadline, denseSource, markStart, markEnd, pmdoc.DisplayLatest)
	denseTree, denseOrdinals, err := pmdoc.DisplaySearchSnippetJSON(denseCut, denseSource, markStart, markEnd,
		pmdoc.DisplayLatest, pmdoc.SearchSource{Text: denseSource, WindowStart: 1})
	if err != nil || len(denseOrdinals) != 200 {
		t.Fatalf("dense snippet has %d eligible comments, want 200: %v", len(denseOrdinals), err)
	}
	for index := range answered.Results {
		answered.Results[index] = displaymodel.SearchResult{Kind: "document", ID: uuid.NewString(),
			Owner: model.SearchOwner{Kind: "document",
				Title: fmt.Sprintf("The harbour lighthouse logbook %02d%s", index, strings.Repeat(" kept by the night keeper through every storm of the long winter", 12))},
			Snippet:     markSnippet(denseCut.Markdown, markStart, markEnd),
			SnippetTree: displaymodel.DisplayTree(denseTree), SnippetTreeTaskComments: denseOrdinals}
	}
	trace := newSearchTrace()
	trace.take(origin, parameters)
	// Every other column at the largest value it takes, though no one search reaches all of them at
	// once, so the measure bounds every row: each step a search records, the embedding's with the
	// longest fallback reason and its time, and each call a query embedding sends (queryEmbedders)
	// at its largest: a deployment name at the most a call keeps of one (embed.CallDeploymentMax),
	// the longest outcome, the largest times, every header a call
	// keeps (embed.CallHeaders) at the most it keeps of one, and the most names of other headers it
	// keeps, embed.CallOtherHeadersMax names sharing embed.CallOtherHeaderBytes, all random printable
	// ASCII; the candidate read's with the longer path name, the longest shape, a vector set beside
	// it, a route's status and the whole time.
	printable := func(count int) string {
		var text strings.Builder
		for range count {
			text.WriteByte(byte(0x21 + random.IntN(0x7F-0x21)))
		}
		return text.String()
	}
	worstCalls := make([]searchEmbedCall, len(served.queryEmbedders()))
	for index := range worstCalls {
		headers := make(map[string]string, len(embed.CallHeaders))
		for _, name := range embed.CallHeaders {
			headers[name] = printable(embed.CallHeaderMax)
		}
		others := make([]string, embed.CallOtherHeadersMax)
		for name := range others {
			others[name] = printable(embed.CallOtherHeaderBytes / embed.CallOtherHeadersMax)
		}
		worstCalls[index] = searchEmbedCall{Deployment: printable(embed.CallDeploymentMax), US: math.MaxInt64, Outcome: searchOutcomeTimedOut, Taken: true,
			IdleUS: new(int64(math.MaxInt64)), Headers: headers, OtherHeaders: others}
	}
	for _, step := range []string{searchStepIndexes, searchStepKeys, searchStepNumnode, searchStepMeaningSlot, searchStepEmbed, searchStepBM25Read, searchStepEmbedWait, searchStepStatement, searchStepKeywordFallback,
		searchStepPostMarks, searchStepAsksAtCut, searchStepDisplay} {
		switch step {
		case searchStepIndexes:
			trace.start(step).end(contracts.SearchDegradedIndexesBuilding)
		case searchStepEmbed:
			trace.start(step).endEmbedding(searchFallbackEmbedCancelled, trace.embedCalls())
			trace.steps[len(trace.steps)-1].Calls = worstCalls
		case searchStepBM25Read:
			trace.start(step).end(searchOutcomeTimedOut)
			trace.steps[len(trace.steps)-1].Path = searchBM25Narrow.String()
		default:
			trace.start(step).end(searchOutcomeTimedOut)
		}
	}
	trace.noteShape(searchShapeMeaningAsOfScoped)
	trace.noteVectorSet(embed.BedrockModel)
	trace.settle(context.Background(), answered, nil)
	status503 := http.StatusServiceUnavailable
	trace.httpStatus, trace.totalUS = &status503, math.MaxInt64
	served.storeSearchRecord(context.Background(), trace)
	served.detached.Wait()
	exactRecord := oneSearchRecord(t, database, "id = $1::uuid", trace.recordID())
	if exactRecord.Client != accesslog.Clip(agent) || len(exactRecord.Client) > 256 {
		t.Errorf("the exact worst case's client is stored as %d bytes %q, want the 300 bytes sent cut to %d as the access log cuts them",
			len(exactRecord.Client), exactRecord.Client, len(accesslog.Clip(agent)))
	}
	if exactRecord.CallerID != accesslog.Clip(searcher) || len(exactRecord.CallerID) > 256 {
		t.Errorf("the exact worst case's caller id is stored as %d bytes %q, want the 300 bytes sent cut to %d as the access log cuts them",
			len(exactRecord.CallerID), exactRecord.CallerID, len(accesslog.Clip(searcher)))
	}
	if exactRecord.Words != exact || exactRecord.WordsCut {
		t.Errorf("the exact worst case's words are stored as %d UTF-16 units, cut %v, want the %d characters sent, whole and not cut",
			itemblocks.Units16(exactRecord.Words), exactRecord.WordsCut, contracts.SearchQueryMax)
	}
	if len(exactRecord.ResultIDs) != searchMaxLimit || exactRecord.CallerKind != accesslog.KindBrokerToken || exactRecord.Filters.ProjectCount != 12 ||
		!slices.Equal(exactRecord.Filters.Projects, projects[:10]) || exactRecord.Filters.Author != author || len(exactRecord.Filters.Kinds) != 4 {
		t.Errorf("the exact worst record holds %d results, the caller kind %s and the filters %+v, want every field of the worst case",
			len(exactRecord.ResultIDs), exactRecord.CallerKind, exactRecord.Filters)
	}
	if at := slices.IndexFunc(exactRecord.Steps, func(step searchStep) bool { return step.Name == searchStepEmbed }); at < 0 || len(exactRecord.Steps[at].Calls) != len(worstCalls) {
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
	asking := httptest.NewRequest(http.MethodPost, "/api/v1/going/requests", nil)
	asking.Header.Set("User-Agent", agent)
	if _, err := served.goingSearch(searchorigin.ForAnswerRun(asking), projects[0], model.Actor{Kind: "user", ID: "alice"}, model.BrowserActor("alice"))(context.Background(), long); err != nil {
		t.Fatalf("the answerer's search of %d units: %v", itemblocks.Units16(long), err)
	}
	served.detached.Wait()
	cut := oneSearchRecord(t, database, "source = $1", searchorigin.AnswererSource)
	if want := string([]rune(long)[:contracts.SearchQueryMax]); cut.Words != want || !cut.WordsCut {
		t.Errorf("the answerer's record keeps %d units of the words, cut %v, want the first %d units, cut",
			itemblocks.Units16(cut.Words), cut.WordsCut, contracts.SearchQueryMax)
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
// log names them, the client (the User-Agent), and the time, between the request's start and its
// answer; and the results it answered, each as its kind and id in rank order. One row for each
// kind of caller - a person at the browser, a personal token, the deployment's shared agent token
// and a broker token - each with its own User-Agent; a keyword-only search with every filter
// /api/v1 takes and a full one; one at a cut; and one through GET /api/v2/search-results naming
// 12 projects, which keeps the first 10 and the count.
func TestASearchRecordHoldsEveryFieldOfTheSearch(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	createInteractionIssue(t, rig.handler, "FIELD", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	awaitBackgroundWrites(t, rig.served)
	safeHorizon(t, rig.served)
	cut := databaseCut(t, rig.database)
	fillTextVersionsPast(t, rig.database, cut)
	personal := personalTokenHolding(t, rig.database)
	caller := newBrokerCaller(t)
	const brokerToken = "a-token-the-broker-issued-for-a-search"
	rig.broker.Says(brokerToken, liveNamedToken(caller.jkt))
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
	person := func(_ *testing.T, target string) *http.Request { return searchAs(target, "alice", "") }
	for _, row := range []struct {
		name      string
		send      func(t *testing.T, target string) *http.Request
		target    string
		agent     string
		want      storedSearchRecord
		wantLimit int
	}{
		{name: "a person's keyword-only search naming every filter", send: person, agent: "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
			target: "/api/v1/search/results?" + url.Values{"q": {"lighthouse keeper"}, "keywords_only": {"true"}, "project": {"FIELD"}, "status": {model.IssueStatuses[0]},
				"author": {"alice"}, "updated_since": {"2026-01-02T05:04:05+02:00"}, "kind": {"issue", "comment"}, "number_project": {"OTHER"}, "limit": {"7"}, "offset": {"1"}}.Encode(),
			want: storedSearchRecord{Source: "/api/v1/search/results", CallerKind: accesslog.KindUser, CallerID: "alice", Words: "lighthouse keeper", KeywordsOnly: true, Limit: 7, Offset: 1,
				Filters: searchRecordFilters{Projects: []string{"FIELD"}, ProjectCount: 1, NumberProject: "OTHER", Status: model.IssueStatuses[0], Author: "alice",
					Since: "2026-01-02T03:04:05Z", Kinds: []string{"issue", "comment"}}}},
		{name: "a personal token's full search", send: bearer(personal), agent: "dispatch/1.4.0 (example-plugin)", target: "/api/v1/search?q=lighthouse",
			want: storedSearchRecord{Source: "/api/v1/search", CallerKind: accesslog.KindToken, CallerID: "alice", Words: "lighthouse", Limit: searchDefaultLimit}},
		{name: "the shared agent token's search", send: bearer("agent-token"), agent: "Bun/1.3.0", target: "/api/v1/search?q=lighthouse",
			want: storedSearchRecord{Source: "/api/v1/search", CallerKind: accesslog.KindSharedToken, Words: "lighthouse", Limit: searchDefaultLimit}},
		{name: "a broker token's search", agent: "pi-envoy/1.4.0", target: "/api/v1/search/results?q=lighthouse",
			send: func(t *testing.T, target string) *http.Request {
				return caller.presenting(t, http.MethodGet, target, brokerToken, nil)
			},
			want: storedSearchRecord{Source: "/api/v1/search/results", CallerKind: accesslog.KindBrokerToken, CallerID: brokerTestPerson, Words: "lighthouse", Limit: searchDefaultLimit}},
		{name: "a person's search at a cut", send: person, agent: "claude-envoy/1.4.0", target: "/api/v1/search?" + url.Values{"q": {"lighthouse"}, asOfParameter: {cut.String()}}.Encode(),
			want: storedSearchRecord{Source: "/api/v1/search", CallerKind: accesslog.KindUser, CallerID: "alice", Words: "lighthouse", Limit: searchDefaultLimit,
				Filters: searchRecordFilters{AsOf: cut.Time().UTC().Format(time.RFC3339Nano)}}},
		{name: "a person's search of 12 projects through /api/v2", send: person, agent: "codex-envoy/1.4.0",
			target: "/api/v2/search-results?" + url.Values{"q": {"lighthouse"}, "project": twelve, "from": {"2026-01-02T03:04:05Z"}, "to": {"2026-12-02T03:04:05Z"}}.Encode(),
			want: storedSearchRecord{Source: "/api/v2/search-results", CallerKind: accesslog.KindUser, CallerID: "alice", Words: "lighthouse", Limit: searchDefaultLimit,
				Filters: searchRecordFilters{Projects: twelve[:10], ProjectCount: 12, Since: "2026-01-02T03:04:05Z", Until: "2026-12-02T03:04:05Z"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			request := row.send(t, row.target)
			request.Header.Set("User-Agent", row.agent)
			before := time.Now()
			response := serveSearch(rig.handler, request)
			after := time.Now()
			id := searchIDOf(t, row.target, response)
			rig.served.detached.Wait()
			got := oneSearchRecord(t, rig.database, "id = $1::uuid", id)
			want := row.want
			want.Client = row.agent
			want.ResultKinds, want.ResultIDs = answeredResults(t, row.target, response)
			requireSearchRecordFields(t, row.name, got, want, before, after)
		})
	}
}

// The client is the User-Agent and the caller id the one the access log names, and both are kept
// as the access log keeps them (accesslog.Clip): a 300-byte User-Agent and a 300-byte caller id,
// each with a three-byte character across byte 256, are each stored as Clip of what was sent.
func TestASearchRecordClipsTheClientAndTheCallerIDAsTheAccessLogDoes(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	agent := strings.Repeat("a", 255) + "€" + strings.Repeat("b", 42)
	login := strings.Repeat("c", 255) + "€" + strings.Repeat("d", 42)
	if len(agent) != 300 || len(login) != 300 {
		t.Fatalf("the User-Agent and the caller id are %d and %d bytes, want 300", len(agent), len(login))
	}
	id := searchIDOf(t, "a search with a 300-byte caller and client", serveSearch(handler, searchAs("/api/v1/search?q=lighthouse", login, agent)))
	served.detached.Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", id)
	if record.Client != accesslog.Clip(agent) {
		t.Errorf("the client is stored as %q, want %q, the access log's cut of the User-Agent sent", record.Client, accesslog.Clip(agent))
	}
	if record.CallerID != accesslog.Clip(login) {
		t.Errorf("the caller id is stored as %q, want %q, the access log's cut of the caller sent", record.CallerID, accesslog.Clip(login))
	}
	if len(record.Client) > 256 || len(record.CallerID) > 256 {
		t.Errorf("the client and the caller id are stored as %d and %d bytes, past 256", len(record.Client), len(record.CallerID))
	}
}

// A User-Agent is text the caller wrote, and HTTP lets it hold bytes that are not UTF-8, such as
// Latin-1's é (0xE9). A search sent with one still stores its one record, a route search and an
// answerer search alike, and the record's client is valid UTF-8 that keeps the valid start of what
// was sent, so a client the real-caller rule names by its start (realCallerClientPrefixes) still
// reads as one.
func TestASearchRecordIsStoredForAUserAgentThatIsNotUTF8(t *testing.T) {
	t.Parallel()
	answerer := &scriptedAnswerer{searches: map[string][]string{"when do the herons nest?": {"heron nesting"}}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{answerer: answerer})
	seedGoingProject(t, handler, "HERON")
	const start = "dispatch/1.4.0 (caf"
	agent := start + "\xe9)"
	if utf8.ValidString(agent) {
		t.Fatalf("the User-Agent %q is valid UTF-8; the test needs one that is not", agent)
	}
	id := searchIDOf(t, "a search whose User-Agent is not UTF-8", serveSearch(handler, searchAs("/api/v1/search?q=heron", "alice", agent)))
	askAs(t, handler, "/api/v1/going/requests", "bob", agent, map[string]any{"words": "when do the herons nest?", "project": "HERON"})
	served.detached.Wait()
	for _, record := range []storedSearchRecord{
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
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "WORDS", "Heron nesting survey", "The herons nest by the reeds.")
	refused := serveSearch(handler, searchAs("/api/v1/search?q=heron%E9", "alice", ""))
	if code, _ := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_UTF8" {
		t.Errorf("the route search of q=heron%%E9 answered %d %s, want 400 INVALID_UTF8 from the input layer", refused.Code, refused.Body.String())
	}
	served.detached.Wait()
	if routed := searchRecordsWhere(t, database, "source = $1", searchorigin.V1Search.String()); len(routed) != 0 {
		t.Errorf("the refused route search stored %d records, want none: %+v", len(routed), routed)
	}
	asking := httptest.NewRequest(http.MethodPost, "/api/v1/going/requests", nil)
	search := served.goingSearch(searchorigin.ForAnswerRun(asking), "WORDS", model.Actor{Kind: "user", ID: "alice"}, model.BrowserActor("alice"))
	for _, row := range []struct{ name, start, rest string }{
		{"a byte that is not UTF-8", "heron", "\xe9"},
		{"a U+0000", "egret", "\x00"},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := search(context.Background(), row.start+row.rest)
			served.detached.Wait()
			record := oneSearchRecord(t, database, "source = $1 and starts_with(words, $2)", searchorigin.AnswererSource, row.start)
			if !utf8.ValidString(record.Words) || strings.IndexByte(record.Words, 0) >= 0 {
				t.Errorf("the answerer's words are stored as %q, want text a column stores", record.Words)
			}
			outcome := searchOutcomeOK
			if err != nil {
				outcome = searchOutcomeFailed
			}
			if record.Status != outcome || record.HTTPStatus != nil {
				t.Errorf("the answerer's search answered %v and its record's status and HTTP status are %s and %v, want %s and none",
					err, record.Status, record.HTTPStatus, outcome)
			}
		})
	}
}

// Each search of an answer run is the answerer's: source answerer, with the caller and the client
// of the request that asked the question, whichever version of the route asked it, each question
// asked with a User-Agent of its own.
func TestAnAnswerersSearchRecordsTheClientOfTheQuestion(t *testing.T) {
	t.Parallel()
	answerer := &scriptedAnswerer{searches: map[string][]string{
		"when do the pelicans arrive?": {"pelican arrival"},
		"when do the pelicans leave?":  {"pelican departure"},
	}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{answerer: answerer})
	seedGoingProject(t, handler, "ASKER")
	for _, row := range []struct {
		path, login, agent, question, searched string
	}{
		{"/api/v1/going/requests", "alice", "Mozilla/5.0 (X11; Linux x86_64)", "when do the pelicans arrive?", "pelican arrival"},
		{"/api/v2/going-requests", "bob", "pi-envoy/1.4.0", "when do the pelicans leave?", "pelican departure"},
	} {
		t.Run(row.path, func(t *testing.T) {
			before := time.Now()
			askAs(t, handler, row.path, row.login, row.agent, map[string]any{"words": row.question, "project": "ASKER"})
			served.detached.Wait()
			after := time.Now()
			record := oneSearchRecord(t, database, "words = $1", row.searched)
			requireSearchRecordFields(t, "the run's search asked through "+row.path, record,
				answerer.wantRecord(row.login, row.agent, "ASKER", row.searched), before, after)
		})
	}
}

// The record holds the results the search answered, each as its kind and id in rank order, and
// the page's offset, and no other text of a hit: a page read at offset 2 of three hits is stored
// as those three, page_offset 2, and the row's text holds no title and no snippet of them.
func TestASearchRecordHoldsTheRankedResultsAndTheOffsetWithNoText(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createSixIssuesNaming(t, handler, "RANKS", "Quillbeacon")
	const target, agent = "/api/v1/search?q=quillbeacon&offset=2&limit=3", "dispatch/1.4.0 (ranked-page-at-offset)"
	before := time.Now()
	response := serveSearch(handler, searchAs(target, "alice", agent))
	after := time.Now()
	id := searchIDOf(t, "the search at offset 2", response)
	answer := decodeBody[displaymodel.SearchResponse](t, response)
	if len(answer.Results) != 3 {
		t.Fatalf("the search at offset 2 of limit 3 answered %d hits, want 3", len(answer.Results))
	}
	served.detached.Wait()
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
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createSixIssuesNaming(t, handler, "FAR", "Quillbeacon")
	_, hits := searchPage(t, handler, "/api/v1/search?q=quillbeacon&limit=1", 1)
	const offset = 1 << 31
	response := serveSearch(handler, searchAs(fmt.Sprintf("/api/v1/search?q=quillbeacon&offset=%d", offset), "alice", ""))
	if response.Code != http.StatusOK {
		t.Fatalf("the search at offset 2^31 answered %d %s, want 200", response.Code, response.Body.String())
	}
	id := searchIDOf(t, "the search at offset 2^31", response)
	served.detached.Wait()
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
func TestASearchRecordNamesWhyItFellBack(t *testing.T) {
	t.Parallel()
	t.Run("no embedder", func(t *testing.T) {
		t.Parallel()
		handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
		const target, agent = "/api/v1/search?q=lighthouse", "dispatch/1.4.0 (fallback-no-embedder)"
		before := time.Now()
		response := serveSearch(handler, searchAs(target, "alice", agent))
		after := time.Now()
		id := searchIDOf(t, "a search with no embedder", response)
		served.detached.Wait()
		record := oneSearchRecord(t, database, "id = $1::uuid", id)
		if deref(record.FallbackReason) != searchFallbackNoEmbedder || record.Status != searchOutcomeOK {
			t.Errorf("a full search with no embedder records %q, %s; want %s, ok", deref(record.FallbackReason), record.Status, searchFallbackNoEmbedder)
		}
		want := alicesRecord(searchorigin.V1Search, agent, "lighthouse")
		want.ResultKinds, want.ResultIDs = answeredResults(t, target, response)
		requireSearchRecordFields(t, "a search with no embedder", record, want, before, after)
	})
	const question = "when is the lighthouse lit?"
	// Each of the query embedding's queryEmbeddingCalls calls signals; the case reads one.
	cancelled, overdue := make(chan struct{}, queryEmbeddingCalls), make(chan struct{}, queryEmbeddingCalls)
	deadline := newHeldDeadline()
	embedder := &scriptedEmbedder{queries: map[string]func(context.Context) ([][]float32, error){
		"lighthouse refused":   embeddingFails,
		"lighthouse wedged":    embeddingHangs,
		"lighthouse abandoned": embeddingSignals(cancelled),
		"lighthouse overdue":   embeddingSignals(overdue),
		"lighthouse broken":    embeddingFails,
	}}
	answerer := &scriptedAnswerer{searches: map[string][]string{question: {"lighthouse overdue"}}, deadlines: map[string]*heldDeadline{question: deadline}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder, answerer: answerer})
	createInteractionIssue(t, handler, "FALLS", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	recordOf := func(t *testing.T, words string) storedSearchRecord {
		t.Helper()
		served.detached.Wait()
		return oneSearchRecord(t, database, "words = $1", words)
	}
	require := func(t *testing.T, record storedSearchRecord, reason, status string) {
		t.Helper()
		if deref(record.FallbackReason) != reason || record.Status != status {
			t.Errorf("the search of %q records the fallback reason %q and the status %s, want %s and %s",
				record.Words, deref(record.FallbackReason), record.Status, reason, status)
		}
	}
	for _, row := range []struct{ words, reason, agent string }{
		{"lighthouse refused", searchFallbackEmbedFailed, "pi-envoy/1.4.0 (fallback-embed-failed)"},
		{"lighthouse wedged", searchFallbackEmbedTimeout, "claude-envoy/1.4.0 (fallback-embed-timeout)"},
	} {
		target := "/api/v1/search?" + url.Values{"q": {row.words}}.Encode()
		before := time.Now()
		response := serveSearch(handler, searchAs(target, "alice", row.agent))
		after := time.Now()
		searchIDOf(t, row.words, response)
		record := recordOf(t, row.words)
		require(t, record, row.reason, searchOutcomeOK)
		want := alicesRecord(searchorigin.V1Search, row.agent, row.words)
		want.ResultKinds, want.ResultIDs = answeredResults(t, target, response)
		requireSearchRecordFields(t, "the search of "+row.words, record, want, before, after)
	}

	const abandonedAgent = "codex-envoy/1.4.0 (fallback-embed-cancelled)"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan *httptest.ResponseRecorder, 1)
	request := searchAs("/api/v1/search?q=lighthouse+abandoned", "alice", abandonedAgent).WithContext(ctx)
	before := time.Now()
	go func() { answered <- serveSearch(handler, request) }()
	testwait.Receive(t, "the abandoned search's embedding to start", cancelled)
	cancel()
	testwait.Receive(t, "the abandoned search's answer", answered)
	after := time.Now()
	abandoned := recordOf(t, "lighthouse abandoned")
	require(t, abandoned, searchFallbackEmbedCancelled, searchOutcomeCanceled)
	if abandoned.HTTPStatus == nil || *abandoned.HTTPStatus != accesslog.StatusClientClosed {
		t.Errorf("the search its client cancelled records the status %v, want %d", abandoned.HTTPStatus, accesslog.StatusClientClosed)
	}
	// Its client went away before runSearch answered, so it answered no page and its record holds
	// no result.
	requireSearchRecordFields(t, "the search its client cancelled", abandoned,
		alicesRecord(searchorigin.V1Search, abandonedAgent, "lighthouse abandoned"), before, after)

	const overdueAgent = "Mozilla/5.0 (X11; Linux x86_64; rv:133.0) Gecko/20100101 Firefox/133.0"
	before = time.Now()
	askAs(t, handler, "/api/v1/going/requests", "alice", overdueAgent, map[string]any{"words": question})
	testwait.Receive(t, "the answerer's embedding to start", overdue)
	deadline.pass()
	overdueRecord := recordOf(t, "lighthouse overdue")
	after = time.Now()
	require(t, overdueRecord, searchFallbackEmbedCancelled, searchOutcomeCanceled)
	// The run's deadline passed before runSearch answered, so the search answered no hit
	// (scriptedAnswerer.wantRecord holds none for it).
	requireSearchRecordFields(t, "the answerer's search its run's deadline ended", overdueRecord,
		answerer.wantRecord("alice", overdueAgent, "", "lighthouse overdue"), before, after)

	renameMessages(t, database)
	const brokenAgent = "dispatch/1.4.0 (fallback-statement-failed)"
	before = time.Now()
	broken := serveSearch(handler, searchAs("/api/v1/search?q=lighthouse+broken", "alice", brokenAgent))
	after = time.Now()
	if broken.Code != http.StatusInternalServerError {
		t.Fatalf("the search whose keyword statement fails answered %d %s, want 500", broken.Code, broken.Body.String())
	}
	brokenRecord := recordOf(t, "lighthouse broken")
	require(t, brokenRecord, searchFallbackEmbedFailed, searchOutcomeFailed)
	// Its keyword statement failed inside runSearch, so it answered no page and its record holds no
	// result.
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
				want := searchFallbackEmbedFailed
				switch {
				case err == nil:
					want = ""
				case searchName != "live":
					want = searchFallbackEmbedCancelled
				case boundName != "live":
					want = searchFallbackEmbedTimeout
				}
				if got := searchFallbackReason(searchContext, boundContext, err); got != want {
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
// with SQLSTATE 57014, the error of a statement_timeout (searchStatementEnded); the keyword read,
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

// requireTheKeywordFallbackRecorded is TestASearchWhoseMeaningStatementTimedOutRecordsItsKeywordFallback
// on a server whose Deps.SearchHedgeAfter is hedgeAfter, zero for none.
func requireTheKeywordFallbackRecorded(t *testing.T, hedgeAfter time.Duration) {
	t.Helper()
	const bound = time.Hour
	trace := &statementTrace{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: &fakeEmbedder{}, tracer: trace, searchHedgeAfter: hedgeAfter})
	endSearchStatementsAt(t, served, bound)
	// This test reads the fallback's record, not whether the keyword read meets a deadline.
	served.searchFallbackBudget = pastTheRun
	meaning, keyword := hedgeStatements()
	issue := createInteractionIssue(t, handler, "TIMED", "Celestial navigation device maintenance", "Routine upkeep notes.")
	search := func(t *testing.T, words, agent string) (*httptest.ResponseRecorder, storedSearchRecord) {
		t.Helper()
		release := holdMeaningStatements(t, database)
		request := aliceSearch(t.Context(), "/api/v1/search", url.Values{"q": {words}}.Encode())
		request.Header.Set("User-Agent", agent)
		mark := len(trace.recorded())
		before := time.Now()
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			recorder := httptest.NewRecorder()
			handler.ServeHTTP(recorder, request)
			answered <- recorder
		}()
		pid, early := statementWaitsOrSearchAnswers(t, database, trace, mark, meaning, answered)
		if early != nil {
			t.Fatalf("the search of %q answered %d %s before its meaning statement waited on embeddings", words, early.Code, early.Body.String())
		}
		if hedgeAfter > 0 {
			testwait.Until(t, "the keyword statement the hedge started to answer beside the held meaning statement", func() (string, bool) {
				return "it has not answered", statementTraceAt(trace.recorded()[mark:], keyword, true) >= 0
			})
		}
		var cancelled bool
		if err := database.Pool.QueryRow(t.Context(), `select pg_cancel_backend($1)`, int64(pid)).Scan(&cancelled); err != nil || !cancelled {
			t.Fatalf("cancel the meaning statement on backend %d: cancelled %t, %v", pid, cancelled, err)
		}
		// The lock stays held until the search answers, so the meaning statement cannot take it
		// and answer before Postgres has read the cancel.
		answer := testwait.Receive(t, "the search to answer", answered)
		after := time.Now()
		release()
		served.detached.Wait()
		record := oneSearchRecord(t, database, "words = $1", words)
		want := alicesRecord(searchorigin.V1Search, agent, words)
		want.ResultKinds, want.ResultIDs = answeredResults(t, "/api/v1/search", answer)
		requireSearchRecordFields(t, "the search of "+words, record, want, before, after)
		return answer, record
	}
	requireRecord := func(t *testing.T, record storedSearchRecord, status string, httpStatus int, steps []searchStep) {
		t.Helper()
		written := 0 // no HTTP status, which only an answerer search records
		if record.HTTPStatus != nil {
			written = *record.HTTPStatus
		}
		if deref(record.FallbackReason) != searchFallbackMeaningTimeout || record.Status != status || written != httpStatus {
			t.Errorf("the search of %q records the fallback reason %q, the status %s and the HTTP status %d, want %s, %s and %d",
				record.Words, deref(record.FallbackReason), record.Status, written, searchFallbackMeaningTimeout, status, httpStatus)
		}
		if record.Embedder != nil || record.TextVersion != nil {
			t.Errorf("the search of %q names the embedder %q and a text_version (%t), want neither: the keyword read answered it",
				record.Words, deref(record.Embedder), record.TextVersion != nil)
		}
		listed := make([]searchStep, len(record.Steps))
		for index, step := range record.Steps {
			listed[index] = searchStep{Name: step.Name, Outcome: step.Outcome}
		}
		if !slices.EqualFunc(listed, steps, func(a, b searchStep) bool { return a.Name == b.Name && a.Outcome == b.Outcome }) {
			t.Errorf("the search of %q lists the steps %+v, want %+v", record.Words, listed, steps)
		}
		requireStepsWithinTotal(t, record.Words, record)
	}
	// The steps up to the keyword read, which both searches run: the embedding, made beside the
	// BM25 read, answered, and the meaning statement after it did not.
	fellBack := []searchStep{
		{Name: searchStepKeys, Outcome: searchOutcomeOK},
		{Name: searchStepNumnode, Outcome: searchOutcomeOK},
		{Name: searchStepEmbed, Outcome: searchOutcomeOK},
		{Name: "bm25_read", Outcome: searchOutcomeOK},
		{Name: searchStepEmbedWait, Outcome: searchOutcomeOK},
		{Name: searchStepStatement, Outcome: searchOutcomeTimedOut},
		{Name: searchStepKeywordFallback, Outcome: searchOutcomeOK},
	}

	t.Run("a keyword read that finds hits", func(t *testing.T) {
		answer, record := search(t, "navigation", "pi-envoy/1.4.0 (meaning-timeout-hits)")
		if answer.Code != http.StatusOK {
			t.Fatalf("the search whose keyword read finds hits answered %d %s, want 200", answer.Code, answer.Body.String())
		}
		if result := decodeBody[displaymodel.SearchResponse](t, answer); result.Degraded != contracts.SearchDegradedMeaningTimeout ||
			len(result.Results) != 1 || result.Results[0].ID != issue.Key {
			t.Fatalf("the search whose keyword read finds hits answered degraded %q and %+v, want %s and %s",
				result.Degraded, result.Results, contracts.SearchDegradedMeaningTimeout, issue.Key)
		}
		requireRecord(t, record, searchOutcomeOK, http.StatusOK, append(slices.Clone(fellBack),
			searchStep{Name: searchStepPostMarks, Outcome: searchOutcomeOK}, searchStep{Name: searchStepDisplay, Outcome: searchOutcomeOK}))
	})

	t.Run("a keyword read that finds none", func(t *testing.T) {
		answer, record := search(t, "wibbleflorp", "claude-envoy/1.4.0 (meaning-timeout-none)")
		requireSearchTimedOut(t, answer, bound, issue.Key)
		requireRecord(t, record, searchOutcomeTimedOut, http.StatusServiceUnavailable, fellBack)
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
	statementEnded := fmt.Errorf("read the keyword hits: %w", &pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"})
	for _, row := range []struct {
		name   string
		search func() context.Context
		bound  func(context.Context) context.Context
		err    error
		want   string
	}{
		{"an answer", live, bounded, nil, searchOutcomeOK},
		{"an answer as its bound ended", live, ended, nil, searchOutcomeOK},
		{"its statement_timeout", live, bounded, statementEnded, searchOutcomeTimedOut},
		{"its bound's deadline", live, ended, context.DeadlineExceeded, searchOutcomeTimedOut},
		{"the search's client gone", cancelled, bounded, context.Canceled, searchOutcomeCanceled},
		{"a 57014 after the search's client went", cancelled, bounded, statementEnded, searchOutcomeCanceled},
		{"the answer run's deadline", func() context.Context { return ended(context.Background()) }, bounded, context.DeadlineExceeded, searchOutcomeCanceled},
		{"a statement that failed", live, bounded, errors.New(`relation "messages" does not exist`), searchOutcomeFailed},
	} {
		search := row.search()
		if got := searchKeywordFallbackOutcome(search, row.bound(search), row.err); got != row.want {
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
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: embedder})
	createInteractionIssue(t, handler, "VECTOR", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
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
		response := serveSearch(handler, searchAs(target, "alice", row.agent))
		after := time.Now()
		id := searchIDOf(t, row.name, response)
		served.detached.Wait()
		record := oneSearchRecord(t, database, "id = $1::uuid", id)
		want := alicesRecord(searchorigin.V1SearchResults, row.agent, row.query.Get("q"))
		want.KeywordsOnly = row.query.Get("keywords_only") == "true"
		want.ResultKinds, want.ResultIDs = answeredResults(t, target, response)
		requireSearchRecordFields(t, row.name, record, want, before, after)
		named := record.Embedder != nil || record.TextVersion != nil
		if row.meaning && (deref(record.Embedder) != embed.BedrockModel || record.TextVersion == nil || *record.TextVersion != refs.EmbeddedTextVersion) {
			t.Errorf("%s names the vector set %v, %v, want %q and %d", row.name, record.Embedder, record.TextVersion, embed.BedrockModel, refs.EmbeddedTextVersion)
		}
		if !row.meaning && named {
			t.Errorf("%s names the vector set %q, %v, want none", row.name, deref(record.Embedder), record.TextVersion)
		}
	}
}

// A failed candidate read is recorded as such, with the path it chose before it failed; the page
// statement did not run.
func TestFailedBM25ReadDoesNotRecordAStatement(t *testing.T) {
	t.Parallel()
	trace := newSearchTrace()
	trace.startStatement(searchStepStatement)
	step := trace.startBM25()
	err := errors.New("candidate read failed")
	step.finishBM25(context.Background(), err, searchBM25Narrow.String())
	trace.endStatement(context.Background(), err)
	if len(trace.steps) != 1 || trace.steps[0].Name != "bm25_read" || trace.steps[0].Outcome != searchOutcomeFailed || trace.steps[0].Path != "narrow" {
		t.Fatalf("steps after the failed candidate read: %+v; want only a failed bm25_read on the narrow path", trace.steps)
	}
	t.Logf("control: failed BM25 read recorded no page statement")
}

// The statement step keeps the work before and after the candidate read and loses only the read's
// own time: finishBM25 moves the statement's start later by exactly the read's recorded time. The
// times are set on the clocks rather than slept. Negative control: a statement clock restarted at
// the read's end, as finishBM25 first did, holds none of the work before the read, and the bound
// below refuses it.
func TestBM25ReadTimeLeavesTheStatementStep(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const before, read = 40 * time.Millisecond, 10 * time.Millisecond
	trace := newSearchTrace()
	trace.startStatement(searchStepStatement)
	trace.statement.started = trace.statement.started.Add(-before)
	step := trace.startBM25()
	step.started = step.started.Add(-read)
	opened := trace.statement.started
	step.finishBM25(ctx, nil, searchBM25Wide.String())
	if len(trace.steps) != 1 || trace.steps[0].Name != searchStepBM25Read || trace.steps[0].Outcome != searchOutcomeOK || trace.steps[0].Path != "wide" {
		t.Fatalf("steps after the candidate read: %+v; want one bm25_read on the wide path that answered", trace.steps)
	}
	took := time.Duration(trace.steps[0].US) * time.Microsecond
	if took < read {
		t.Fatalf("the candidate read recorded %v, want at least %v", took, read)
	}
	if want := opened.Add(took); !trace.statement.started.Equal(want) {
		t.Fatalf("after the read the statement's start is %v, want its start %v moved by the read's %v", trace.statement.started, opened, took)
	}
	trace.endStatement(ctx, nil)
	if len(trace.steps) != 2 || trace.steps[1].Name != searchStepStatement || trace.steps[1].Outcome != searchOutcomeOK {
		t.Fatalf("steps after the statement: %+v; want bm25_read then statement", trace.steps)
	}
	least := before - took
	if statement := time.Duration(trace.steps[1].US) * time.Microsecond; statement < least {
		t.Fatalf("the statement step took %v, less than the %v of work before the read", statement, least)
	}
	restarted := searchStepClock{name: searchStepStatement, started: time.Now()}
	if us := restarted.end(searchOutcomeOK); time.Duration(us)*time.Microsecond >= least {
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
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: &fakeEmbedder{}})
	issue := createInteractionIssue(t, handler, "STEPS", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	searchComment(t, handler, issue.Key, "alice", "The lighthouse keeper logs the tide at dawn.")
	awaitBackgroundWrites(t, served)
	safeHorizon(t, served)
	cut := databaseCut(t, database)
	fillTextVersionsPast(t, database, cut)
	for _, row := range []struct {
		name, agent string
		query       url.Values
		steps       []string
	}{
		{"a full search", "dispatch/1.4.0 (steps-full)", url.Values{"q": {"lighthouse"}},
			[]string{searchStepKeys, searchStepNumnode, searchStepEmbed, "bm25_read", searchStepEmbedWait, searchStepStatement, searchStepPostMarks, searchStepDisplay}},
		{"a keyword-only search", "pi-envoy/1.4.0 (steps-keywords-only)", url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}},
			[]string{searchStepKeys, searchStepNumnode, "bm25_read", searchStepStatement, searchStepPostMarks, searchStepDisplay}},
		{"a search at a cut", "codex-envoy/1.4.0 (steps-at-a-cut)", url.Values{"q": {"keeper"}, "keywords_only": {"true"}, asOfParameter: {cut.String()}},
			[]string{searchStepKeys, searchStepNumnode, searchStepStatement, searchStepPostMarks, searchStepAsksAtCut, searchStepDisplay}},
		{"comments alone at a cut", "dispatch/1.4.0 (steps-comments-at-a-cut)", url.Values{"q": {"keeper"}, "kind": {"comment"}, asOfParameter: {cut.String()}},
			[]string{searchStepKeys, searchStepNumnode, searchStepStatement, searchStepPostMarks, searchStepAsksAtCut, searchStepDisplay}},
		{"documents alone at a cut", "dispatch/1.4.0 (steps-documents-at-a-cut)", url.Values{"q": {"keeper"}, "kind": {"document"}, asOfParameter: {cut.String()}},
			[]string{searchStepKeys, searchStepNumnode, searchStepStatement, searchStepPostMarks, searchStepAsksAtCut, searchStepDisplay}},
		{"documents and comments alone at a cut", "dispatch/1.4.0 (steps-documents-comments-at-a-cut)",
			url.Values{"q": {"keeper"}, "kind": {"document", "comment"}, asOfParameter: {cut.String()}},
			[]string{searchStepKeys, searchStepNumnode, searchStepStatement, searchStepPostMarks, searchStepAsksAtCut, searchStepDisplay}},
		{"a query of no lexeme", "Bun/1.3.0", url.Values{"q": {"the of"}},
			[]string{searchStepKeys, searchStepNumnode}},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := "/api/v1/search?" + row.query.Encode()
			before := time.Now()
			response := serveSearch(handler, searchAs(target, "alice", row.agent))
			after := time.Now()
			id := searchIDOf(t, row.name, response)
			served.detached.Wait()
			record := oneSearchRecord(t, database, "id = $1::uuid", id)
			want := alicesRecord(searchorigin.V1Search, row.agent, row.query.Get("q"))
			want.KeywordsOnly = row.query.Get("keywords_only") == "true"
			if row.query.Has(asOfParameter) {
				want.Filters.AsOf = cut.Time().UTC().Format(time.RFC3339Nano)
			}
			want.Filters.Kinds = row.query["kind"]
			want.ResultKinds, want.ResultIDs = answeredResults(t, target, response)
			requireSearchRecordFields(t, row.name, record, want, before, after)
			if row.query.Has(asOfParameter) && row.query.Has("kind") && record.Shape != searchShapeKeyword {
				t.Errorf("the document/comment-only search at a cut records shape %q, want %q", record.Shape, searchShapeKeyword)
			}
			if names := searchStepNames(record.Steps); !slices.Equal(names, row.steps) {
				t.Errorf("the steps are %v, want %v", names, row.steps)
			}
			for _, step := range record.Steps {
				if step.Outcome != searchOutcomeOK {
					t.Errorf("the step %s ended %s, want ok", step.Name, step.Outcome)
				}
				if step.Name == searchStepEmbed && (record.EmbedUS == nil || *record.EmbedUS != step.US) {
					t.Errorf("the embedding took %d us and embed_us is %v, want the step's", step.US, record.EmbedUS)
				}
			}
			if !slices.Contains(row.steps, searchStepEmbed) && record.EmbedUS != nil {
				t.Errorf("a search that made no embedding records embed_us %d", *record.EmbedUS)
			}
			requireStepsWithinTotal(t, row.name, record)
		})
	}
}

// A search's record names, on its bm25_read step, the path its candidate read took
// (searchBM25Path): wide for a search of every project, and narrow for one narrowed by an author or
// by a query's condition (searchBM25PathFor). No other step names a path. The steps are read as
// the column stores them, JSON, so a step that names no path is one whose stored object has none.
func TestASearchRecordNamesItsCandidateReadsPath(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "PATHS", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	awaitBackgroundWrites(t, served)
	for _, row := range []struct {
		name  string
		query url.Values
		want  string
	}{
		{"every project", url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}}, "wide"},
		{"every project, by an author", url.Values{"q": {"lighthouse"}, "keywords_only": {"true"}, "author": {"alice"}}, "narrow"},
		{"every project, a query with a condition", url.Values{"q": {"lighthouse -ferry"}, "keywords_only": {"true"}}, "narrow"},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := serveSearch(handler, searchAs("/api/v1/search?"+row.query.Encode(), "alice", "dispatch/1.4.0 (read-path)"))
			id := searchIDOf(t, row.name, response)
			served.detached.Wait()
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
				case step["name"] != searchStepBM25Read && named:
					t.Errorf("the step %v names the path %v, want only the bm25_read step to name one", step["name"], path)
				case step["name"] == searchStepBM25Read:
					read++
					if path != row.want {
						t.Errorf("the bm25_read step is %s, want it to name the path %q", raw, row.want)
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
// runSearch answered included: an answered search (ok, 200); one whose ask states could not be
// read once runSearch answered, through a hook only tests set (failed, 500), whose steps of
// runSearch and its display all fit in its total time; the same failure landing as its client goes
// away, which the request's line names 500, since the failure is not the client's cancel, and so
// does the record (canceled, 500); a statement its bound ended, as endSearchStatementsAt makes it
// end (timed_out, 503 SEARCH_TIMEOUT); and a search whose client went away while its statement
// waited (canceled, 499, the access log's status for it). A search that failed after runSearch
// answered keeps in its record what runSearch answered, though its own answer, a 500, is no page.
func TestARouteSearchRecordsTheHandlersTimeAndStatus(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "STATUS", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	requireRecord := func(t *testing.T, words, status string, httpStatus int) storedSearchRecord {
		t.Helper()
		served.detached.Wait()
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
	// keywordRecord is the record of alice's keyword-only search of words sent as agent, holding
	// the results that kinds and ids name.
	keywordRecord := func(agent, words string, kinds, ids []string) storedSearchRecord {
		want := alicesRecord(searchorigin.V1Search, agent, words)
		want.KeywordsOnly, want.ResultKinds, want.ResultIDs = true, kinds, ids
		return want
	}
	// answeredAgain is each result alice's keyword-only search of words answers when it is served
	// again as agent with no hook (beforeSearchAskStates): what runSearch answers that search in
	// the same state, which the record of a search of the same words that failed after runSearch
	// answered keeps (searchTrace.fail). It stores a record of those words too, so a test calls it
	// once it has read the failed search's own.
	answeredAgain := func(t *testing.T, words, agent string) (kinds, ids []string) {
		t.Helper()
		target := keywords(words)
		response := serveSearch(handler, searchAs(target, "alice", agent))
		searchIDOf(t, "the search of "+words+" served again", response)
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
		response := serveSearch(handler, searchAs(target, "alice", agent))
		after := time.Now()
		searchIDOf(t, "an answered search", response)
		record := requireRecord(t, "lighthouse", searchOutcomeOK, http.StatusOK)
		kinds, ids := answeredResults(t, target, response)
		requireSearchRecordFields(t, "an answered search", record, keywordRecord(agent, "lighthouse", kinds, ids), before, after)
	})

	t.Run("a failure after runSearch answered", func(t *testing.T) {
		const agent = "pi-envoy/1.4.0 (route-ask-states-failed)"
		served.beforeSearchAskStates = func(context.Context) error { return errors.New("the ask states could not be read") }
		before := time.Now()
		failed := serveSearch(handler, searchAs(keywords("keeper"), "alice", agent))
		after := time.Now()
		served.beforeSearchAskStates = nil
		if failed.Code != http.StatusInternalServerError {
			t.Fatalf("the search whose ask states failed answered %d %s, want 500", failed.Code, failed.Body.String())
		}
		record := requireRecord(t, "keeper", searchOutcomeFailed, http.StatusInternalServerError)
		want := []string{searchStepKeys, searchStepNumnode, "bm25_read", searchStepStatement, searchStepPostMarks, searchStepDisplay}
		if names := searchStepNames(record.Steps); !slices.Equal(names, want) {
			t.Fatalf("the steps are %v, want %v", names, want)
		}
		if display := record.Steps[len(record.Steps)-1]; display.Outcome != searchOutcomeFailed {
			t.Errorf("the display step ended %s, want failed", display.Outcome)
		}
		kinds, ids := answeredAgain(t, "keeper", "pi-envoy/1.4.0 (route-ask-states-failed-again)")
		requireSearchRecordFields(t, "the search whose ask states failed", record, keywordRecord(agent, "keeper", kinds, ids), before, after)
	})

	t.Run("a failure that lands as its client goes away", func(t *testing.T) {
		const agent = "claude-envoy/1.4.0 (route-ask-states-client-gone)"
		ctx, closeClient := context.WithCancel(context.Background())
		defer closeClient()
		served.beforeSearchAskStates = func(context.Context) error {
			closeClient()
			return errors.New("the ask states could not be read")
		}
		before := time.Now()
		failed := serveSearch(handler, searchAs(keywords("roster"), "alice", agent).WithContext(ctx))
		after := time.Now()
		served.beforeSearchAskStates = nil
		if failed.Code != http.StatusInternalServerError {
			t.Fatalf("the search whose ask states failed as its client went away answered %d %s, want 500", failed.Code, failed.Body.String())
		}
		record := requireRecord(t, "roster", searchOutcomeCanceled, http.StatusInternalServerError)
		kinds, ids := answeredAgain(t, "roster", "claude-envoy/1.4.0 (route-ask-states-client-gone-again)")
		requireSearchRecordFields(t, "the search whose ask states failed as its client went away", record,
			keywordRecord(agent, "roster", kinds, ids), before, after)
	})

	t.Run("a statement its bound ended", func(t *testing.T) {
		const agent = "codex-envoy/1.4.0 (route-statement-bound)"
		endSearchStatementsAt(t, served, 100*time.Millisecond)
		release := holdKeywordStatements(t, database)
		before := time.Now()
		ended := serveSearch(handler, searchAs(keywords("lighthouse tide"), "alice", agent))
		after := time.Now()
		release()
		if ended.Code != http.StatusServiceUnavailable || !strings.Contains(ended.Body.String(), "SEARCH_TIMEOUT") {
			t.Fatalf("the search its bound ended answered %d %s, want 503 SEARCH_TIMEOUT", ended.Code, ended.Body.String())
		}
		record := requireRecord(t, "lighthouse tide", searchOutcomeTimedOut, http.StatusServiceUnavailable)
		// Its statement was ended inside runSearch, so it answered no page and its record holds no
		// result.
		requireSearchRecordFields(t, "the search its bound ended", record, keywordRecord(agent, "lighthouse tide", nil, nil), before, after)
	})

	t.Run("a client that went away", func(t *testing.T) {
		const agent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 14_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.1 Safari/605.1.15"
		release := holdKeywordStatements(t, database)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		answered := make(chan *httptest.ResponseRecorder, 1)
		request := searchAs(keywords("lighthouse dawn"), "alice", agent).WithContext(ctx)
		before := time.Now()
		go func() { answered <- serveSearch(handler, request) }()
		awaitLockWaiters(t, database, 1)
		cancel()
		awaitAnswer(t, answered, "the search whose client went away")
		after := time.Now()
		release()
		record := requireRecord(t, "lighthouse dawn", searchOutcomeCanceled, accesslog.StatusClientClosed)
		// Its client went away while its statement waited inside runSearch, so it answered no page
		// and its record holds no result.
		requireSearchRecordFields(t, "the search whose client went away", record, keywordRecord(agent, "lighthouse dawn", nil, nil), before, after)
	})
}

// An answerer's search stores its record when runSearch returns, with runSearch's own time and
// status and no HTTP status: an answered one (ok); one whose statement the 15 s bound ends, as
// endSearchStatementsAt makes it end (timed_out, the status a route's search records with its 503
// SEARCH_TIMEOUT); and one whose statement fails (failed). The two whose statement ended or failed
// answered no hits, and their records hold none.
func TestAnAnswerersSearchStoresItsRecordWhenRunSearchReturns(t *testing.T) {
	t.Parallel()
	answerer := &scriptedAnswerer{searches: map[string][]string{
		"is the lighthouse lit?":    {"lighthouse"},
		"is the lighthouse late?":   {"lighthouse late"},
		"is the lighthouse broken?": {"lighthouse broken"},
	}}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{answerer: answerer})
	createInteractionIssue(t, handler, "ANSWERS", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	ask := func(t *testing.T, question, words, agent, status string) {
		t.Helper()
		before := time.Now()
		askAs(t, handler, "/api/v1/going/requests", "alice", agent, map[string]any{"words": question})
		served.detached.Wait()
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
		requireSearchRecordFields(t, "the answerer's search of "+words, record, answerer.wantRecord("alice", agent, "", words), before, after)
	}
	t.Run("answered", func(t *testing.T) {
		ask(t, "is the lighthouse lit?", "lighthouse", "dispatch/1.4.0 (answerer-answered)", searchOutcomeOK)
	})
	t.Run("a statement its bound ended", func(t *testing.T) {
		endSearchStatementsAt(t, served, 100*time.Millisecond)
		release := holdKeywordStatements(t, database)
		defer release()
		ask(t, "is the lighthouse late?", "lighthouse late", "pi-envoy/1.4.0 (answerer-statement-bound)", searchOutcomeTimedOut)
	})
	t.Run("a statement that failed", func(t *testing.T) {
		renameMessages(t, database)
		ask(t, "is the lighthouse broken?", "lighthouse broken", "claude-envoy/1.4.0 (answerer-statement-failed)", searchOutcomeFailed)
	})
}

// The record's id is made before the search runs and carried in the answer: on each of the three
// routes, search_id is the id of the record the search stored, under that route's source.
func TestTheSearchAnswerCarriesItsRecordID(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "CARRY", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	for source, target := range map[string]string{
		searchorigin.V1Search.String():        "/api/v1/search?q=lighthouse",
		searchorigin.V1SearchResults.String(): "/api/v1/search/results?q=lighthouse",
		searchorigin.V2SearchResults.String(): "/api/v2/search-results?q=lighthouse",
	} {
		id := searchIDOf(t, target, serveSearch(handler, searchAs(target, "alice", "")))
		if id == "" {
			t.Fatalf("%s answered no search_id", target)
		}
		served.detached.Wait()
		if record := oneSearchRecord(t, database, "id = $1::uuid", id); record.Source != source {
			t.Errorf("%s's search_id names a record of %s, want %s", target, record.Source, source)
		}
	}
}

// searchResultsV2BeforeTheRecord is GET /api/v2/search-results's answer as the build at 5dd96109
// declared it (v2_misc.go's searchResultsV2 there), with no search_id: what a Go client built
// before the record decodes the answer into, and a TypeScript one reads by the same members
// (packages/contracts/src/dispatch-api-v2.ts declares types alone).
type searchResultsV2BeforeTheRecord struct {
	page[displaymodel.SearchResult]
	Reachable int                      `json:"reachable"`
	TookMS    int64                    `json:"took_ms"`
	Degraded  string                   `json:"degraded,omitempty"`
	Query     model.SearchQueryReading `json:"query"`
	Filters   searchFiltersV2          `json:"filters"`
}

// A client built before the record reads each route's answer, which now carries search_id beside
// what it read: the answers of GET /api/v1/search and GET /api/v1/search/results hold to the
// SearchResponse schema of 5dd96109 (testdata/search-response-before-record.schema.json), which
// leaves search_id unnamed and open; GET /api/v2/search-results's decodes as 5dd96109's struct did,
// its hits as the new answer's. Each answer carries the id of the record its search stored.
func TestAClientBuiltBeforeTheRecordReadsTheAnswer(t *testing.T) {
	t.Parallel()
	location, err := filepath.Abs(filepath.Join("testdata", "search-response-before-record.schema.json"))
	if err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	compiler.DefaultDraft(jsonschema.Draft2020)
	before, err := compiler.Compile(location)
	if err != nil {
		t.Fatalf("compile the SearchResponse schema of 5dd96109: %v", err)
	}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "OLDER", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	recorded := func(t *testing.T, id string) {
		t.Helper()
		served.detached.Wait()
		oneSearchRecord(t, database, "id = $1::uuid", id)
	}
	for _, target := range []string{"/api/v1/search?q=lighthouse", "/api/v1/search/results?q=lighthouse"} {
		t.Run(target, func(t *testing.T) {
			response := serveSearch(handler, searchAs(target, "alice", ""))
			id := searchIDOf(t, target, response)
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
		response := serveSearch(handler, searchAs("/api/v2/search-results?q=lighthouse", "alice", ""))
		id := searchIDOf(t, "the /api/v2 search", response)
		var older searchResultsV2BeforeTheRecord
		if err := json.Unmarshal(response.Body.Bytes(), &older); err != nil {
			t.Fatalf("the answer does not decode as 5dd96109's searchResultsV2: %v", err)
		}
		newer := decodeBody[searchResultsV2](t, response)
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
func TestASearchAnswersWhenItsRecordCannotBeStored(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{metrics: registry})
	for _, statement := range []string{
		`create function search_records_refuse() returns trigger language plpgsql as $$
		begin raise exception 'the record cannot be stored'; end $$`,
		`create trigger search_records_refuse before insert on search_records for each row execute function search_records_refuse()`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("make the record's insert fail: %v", err)
		}
	}
	searchIDOf(t, "a search whose record cannot be stored", serveSearch(handler, searchAs("/api/v1/search?q=lighthouse", "alice", "")))
	served.detached.Wait()
	if records := searchRecordsWhere(t, database, "true"); len(records) != 0 {
		t.Fatalf("the refused insert stored %+v", records)
	}
	if scraped := scrape(t, registry); !strings.Contains(scraped, searchRecordFailuresMetric+" 1\n") {
		t.Fatalf("/metrics reads %s, want %s 1", scraped, searchRecordFailuresMetric)
	}
}

// The store adds nothing to the caller's wait: while a transaction holds search_records locked,
// the search answers, its record's insert then waits on the lock, and once the lock is released
// the record is stored. The order of those events is the proof; no time is read.
func TestASearchAnswersBeforeItsRecordIsStored(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "ORDER", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	release := holdLock(t, database, "lock table search_records in access exclusive mode")
	answered := make(chan *httptest.ResponseRecorder, 1)
	request := searchAs("/api/v1/search?q=lighthouse", "alice", "")
	go func() { answered <- serveSearch(handler, request) }()
	id := searchIDOf(t, "the search while its record's table is held", awaitAnswer(t, answered, "the search while its record's table is held"))
	awaitLockWaiters(t, database, 1)
	release()
	served.detached.Wait()
	oneSearchRecord(t, database, "id = $1::uuid", id)
}

// A read-only token still searches, and its search stores its record: the search routes are reads
// (readWritesNothing), and the record's insert is one of the writes a read may make. Each kind of
// read-only token - a person's read-only personal token, and the broker's token of a read entry -
// searches 200 and stores one record under its own caller.
func TestAReadOnlyTokensSearchStoresItsRecord(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	createInteractionIssue(t, rig.handler, "READER", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	personal := readOnlyPersonalTokens(t, rig)[0]
	caller := newBrokerCaller(t)
	const readToken = "a-read-entrys-token-that-searches"
	rig.broker.Says(readToken, readOnlyToken(caller.jkt))
	for _, row := range []struct {
		name    string
		request *http.Request
		kind    string
	}{
		{personal.name, brokerRequest(t, http.MethodGet, "/api/v1/search?q=lighthouse", nil, "Bearer "+personal.token, ""), accesslog.KindToken},
		{"the read entry's token", caller.presenting(t, http.MethodGet, "/api/v1/search/results?q=lighthouse", readToken, nil), accesslog.KindBrokerToken},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := searchIDOf(t, row.name, rig.serve(row.request))
			rig.served.detached.Wait()
			if record := oneSearchRecord(t, rig.database, "id = $1::uuid", id); record.CallerKind != row.kind {
				t.Errorf("%s's search is recorded for %s, want %s", row.name, record.CallerKind, row.kind)
			}
		})
	}
}
