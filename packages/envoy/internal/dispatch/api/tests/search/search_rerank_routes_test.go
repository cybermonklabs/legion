//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rerank"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/searchorigin"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/jackc/pgx/v5"
)

type namedTestReranker struct {
	rerankForTest
	name string
}

func (r namedTestReranker) Identity() string { return r.name }

var reverseRerank = rerank.Reverse{}.Rerank

func TestEachRerankerInputChangesThePipelineVersion(t *testing.T) {
	versions := make(map[string]string)
	for _, tc := range []struct {
		name, model string
		bound       time.Duration
		every       bool
	}{
		{"off", "", 0, false},
		{"on", "first", time.Second, false},
		{"identity", "second", time.Second, false},
		{"timeout", "first", 2 * time.Second, false},
		{"every search", "first", time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var step core.SearchReranking
			if tc.model != "" {
				step = core.SearchReranking{Client: namedTestReranker{reverseRerank, tc.model}, Timeout: tc.bound, EverySearch: tc.every}
			}
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Reranking: step})
			apitest.CreateInteractionIssue(t, handler, "STAMP", "Harbour charts", "Navigation")
			search := func(asks bool) testserver.StoredSearchRecord {
				t.Helper()
				request := apitest.SearchAs("/api/v1/search/results?q=harbour&kind=issue", "alice", "rerank-pipeline")
				if asks {
					request.Header.Set(searchkit.RerankerHeader, "on")
				}
				response := apitest.ServeSearch(handler, request)
				if response.Code != http.StatusOK {
					t.Fatalf("the search answered %d: %s", response.Code, response.Body.String())
				}
				answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
				api.ServerDetachedForTest(served).Wait()
				record := oneSearchRecord(t, database, "id = $1::uuid", answer.SearchID)
				if len(answer.Results) != 1 || record.PipelineVersion == "" ||
					slices.Contains(searchStepNames(record.Steps), "rerank") != (tc.model != "" && (asks || tc.every)) {
					t.Fatalf("setting did not reach the search that asks %t: %+v", asks, record)
				}
				return record
			}
			asked, plain := search(true), search(false)
			if asked.PipelineVersion != plain.PipelineVersion {
				t.Errorf("the header changed the stored version from %s to %s", plain.PipelineVersion, asked.PipelineVersion)
			}
			if prior, found := versions[plain.PipelineVersion]; found {
				t.Errorf("%s and %s stored the same version %s", prior, tc.name, plain.PipelineVersion)
			}
			versions[plain.PipelineVersion] = tc.name
		})
	}
}

func TestSearchRerankerFailureKeepsFusedOrderAndRecordsItsTime(t *testing.T) {
	const target = "/api/v1/search/results?q=mariner&kind=issue"
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}})
	apitest.CreateInteractionIssue(t, handler, "SAIL", "Mariner charts", "Tide tables")
	apitest.CreateSearchIssue(t, handler, "SAIL", "Mariner compass", "Magnetic north")
	read := func() *httptest.ResponseRecorder {
		return apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", "rerank-bound"))
	}
	_, original := answeredResults(t, target, read())
	if len(original) != 2 {
		t.Fatalf("expected two fused hits; got %v", original)
	}
	const bound = time.Second
	for _, outcome := range []string{"failed", "timed_out"} {
		var entered, deadline time.Time
		var bounded bool
		api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: bound, Client: rerankForTest(func(ctx context.Context, _ string, _ []rerank.Input) ([]int, error) {
			entered = time.Now()
			deadline, bounded = ctx.Deadline()
			if outcome == "timed_out" {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return nil, errors.New("unavailable")
		})}
		logged := apitest.CaptureLog(t)
		response := read()
		id := apitest.SearchIDOf(t, target, response)
		if warned := logged.Lines("dispatch search: reranking"); strings.Count(warned, "level=WARN") != 1 || !strings.Contains(warned, " search_id="+id+" ") {
			t.Errorf("%s: logged %q, want one warning that names its search, %s", outcome, warned, id)
		}
		if !bounded || deadline.Sub(entered) > bound {
			t.Errorf("%s: the reranker's call ends %s after it began (bounded %t), want at most %s", outcome, deadline.Sub(entered), bounded, bound)
		}
		var previous struct {
			Results   []displaymodel.SearchResult `json:"results"`
			Reachable int                         `json:"reachable"`
			Total     int                         `json:"total"`
			TookMS    int64                       `json:"took_ms"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &previous); err != nil {
			t.Fatal(err)
		}
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		api.ServerDetachedForTest(served).Wait()
		record := oneSearchRecord(t, database, "id = $1::uuid", id)
		if answer.RerankFallback != outcome || previous.Reachable != 2 || previous.Total != 2 ||
			len(previous.Results) != 2 || previous.Results[0].ID != original[0] || previous.Results[1].ID != original[1] ||
			!slices.Equal(record.ResultIDs, original) {
			t.Fatalf("%s: old client decoded %+v; record %+v", outcome, previous, record)
		}
		requireStepsWithinTotal(t, outcome, record)
		i := slices.Index(searchStepNames(record.Steps), "rerank")
		if i < 0 || record.Steps[i].Outcome != outcome || record.Steps[i].US <= 0 ||
			outcome == "timed_out" && (record.Steps[i].US < 1_000_000 || previous.TookMS < 1_000) {
			t.Errorf("%s: the timed step is missing from the search: %+v, took_ms=%d", outcome, record, previous.TookMS)
		}
	}
}

func TestAFullSearchWithNoHitsRecordsASkippedRerank(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, query string
		want        []string
	}{
		{"no item holds the word", "q=mariner", []string{"skipped"}},
		{"no word to search by", "q=the", []string{"skipped"}},
		{"keywords only", "q=mariner&keywords_only=true", nil},
		{"no reranker", "q=mariner", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			if tc.name != "no reranker" {
				api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(context.Context, string, []rerank.Input) ([]int, error) {
					t.Error("a search with no hits called the reranker")
					return nil, nil
				})}
			}
			target := "/api/v1/search/results?" + tc.query
			response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", ""))
			id := apitest.SearchIDOf(t, target, response)
			if answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response); len(answer.Results) != 0 || answer.RerankFallback != "" {
				t.Fatalf("the search answered %+v, want no hits and no fallback", answer)
			}
			api.ServerDetachedForTest(served).Wait()
			record := oneSearchRecord(t, database, "id = $1::uuid", id)
			var outcomes []string
			for _, step := range record.Steps {
				if step.Name != "rerank" {
					continue
				}
				outcomes = append(outcomes, step.Outcome)
				if step.US >= time.Millisecond.Microseconds() {
					t.Errorf("the skipped rerank took %d us, want 0 ms", step.US)
				}
			}
			if !slices.Equal(outcomes, tc.want) {
				t.Errorf("the record's rerank steps are %v, want %v: %+v", outcomes, tc.want, record.Steps)
			}
			requireStepsWithinTotal(t, tc.name, record)
		})
	}
}

func TestASearchHoldsNoMeaningSlotWhileItReranks(t *testing.T) {
	t.Parallel()
	var served *api.ServerForTest
	everySlotFree := func() bool {
		return allPlacesFree(core.MeaningSlotsSharedForTest(new(api.ServerMeaningSearchSlotsForTest(served))), core.DefaultMeaningSlots)
	}
	embedding, reranking := make(chan bool, 1), make(chan bool, 1)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: &scriptedEmbedder{queries: map[string]func(context.Context) ([][]float32, error){
		"mariner": func(context.Context) ([][]float32, error) {
			select {
			case embedding <- everySlotFree():
			default:
			}
			return [][]float32{apitest.DefaultVector()}, nil
		},
	}}})
	apitest.CreateInteractionIssue(t, handler, "SAIL", "Mariner charts", "Tide tables")
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		reranking <- everySlotFree()
		return reverseRerank(ctx, q, inputs)
	})}
	answer := apitest.SearchResponse(t, handler, "q=mariner")
	if len(answer.Results) == 0 || answer.Degraded != "" || answer.RerankFallback != "" {
		t.Fatalf("the search answered %+v, want hits by meaning and a rerank", answer)
	}
	if testwait.Receive(t, "the search's embedding", embedding) {
		t.Error("every meaning slot was free while the search embedded its query, so a free slot later shows nothing")
	}
	if !testwait.Receive(t, "the search's rerank", reranking) {
		t.Error("the search still held its meaning slot while it reranked")
	}
	if !everySlotFree() {
		t.Error("a meaning slot is still held after the search")
	}
}

// A search that names only a project its reader may not see answers nothing before its reranker's
// part, on the read of what the reader sees at the request's start (findNothing in
// runSearchStages). Where the project is given to the reader after that read, the search still
// finds nothing, calls no reranker, records no rerank step and keeps no meaning slot. The next
// search reads the project: its words are reranked once, to the reverse of the same search without
// the reranker, and a key alone keeps the order of that search without the reranker, though the two
// issues that name the key give the reranker two hits to order below the named issue.
func TestASearchOfAProjectGivenToItsReaderWhileItSearchesCallsNoReranker(t *testing.T) {
	t.Parallel()
	const word = "Lanternwort"
	for _, row := range []struct {
		name     string
		words    func(key string) string
		calls    int32
		reranked []string
		reversed bool
	}{
		{"a word", func(string) string { return word }, 1, []string{"reranked"}, true},
		{"a key alone", func(key string) string { return key }, 0, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.AfterTheViewerRead{}
			embedder := &apitest.FakeEmbedder{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
				Tracer: hook, SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder},
			})
			apitest.SeedSnapshotReader(t, rig.Database)
			key := rig.Issue(t, apitest.PrivateTestProject, word+" orrery", nil)
			naming := rig.Issue(t, apitest.PrivateTestProject, word+" harbour beside "+key, nil)
			alsoNaming := rig.Issue(t, apitest.PrivateTestProject, word+" quay beside "+key, nil)
			rig.MakePrivate(t)
			apitest.ProcessAllPending(t, rig.Database, embedder)
			testserver.AwaitQuietDatabase(t, rig.Database, false)
			everySlotFree := func() bool {
				return allPlacesFree(core.MeaningSlotsSharedForTest(new(api.ServerMeaningSearchSlotsForTest(rig.Served))), core.DefaultMeaningSlots)
			}
			var calls atomic.Int32
			api.ServerDepsForTest(rig.Served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
				calls.Add(1)
				return reverseRerank(ctx, q, inputs)
			})}
			path := "/api/v1/search?" + url.Values{"q": {row.words(key)}, "project": {apitest.PrivateTestProject}}.Encode()
			search := func(what string) (order []string, called int32, reranked []string) {
				t.Helper()
				calls.Store(0)
				response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
				if response.Code != http.StatusOK {
					t.Fatalf("%s: %s as %s answered %d %s, want 200", what, path, apitest.SnapshotReader, response.Code, response.Body.String())
				}
				called = calls.Load()
				id := apitest.SearchIDOf(t, path, response)
				testserver.AwaitBackgroundWrites(t, rig.Served)
				for _, step := range oneSearchRecord(t, rig.Database, "id = $1::uuid", id).Steps {
					if step.Name == searchkit.SearchStepRerankForTest {
						reranked = append(reranked, step.Outcome)
					}
				}
				return searchOrder(apitest.DecodeBody[displaymodel.SearchResponse](t, response).Results), called, reranked
			}
			hook.Act = func() {
				apitest.AccessWrite(t, rig.Database, "give the project to every member", func(tx pgx.Tx) error {
					_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, model.ProjectPublic,
						model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
					return err
				})
			}
			hook.Armed.Store(true)
			order, called, reranked := search("the search the grant came into")
			if !hook.Ran.Load() {
				t.Fatalf("%s read nothing of what its caller sees, so nothing was given to it", path)
			}
			if len(order) != 0 || called != 0 || len(reranked) != 0 {
				t.Errorf("%s as %s, given the project after its first read, found %q, called the reranker %d times and recorded the rerank steps %q, want nothing found, no call and no rerank step",
					path, apitest.SnapshotReader, order, called, reranked)
			}
			if !everySlotFree() {
				t.Error("a meaning slot is still held after the search the grant came into")
			}
			order, called, reranked = search("the next search")
			found := []string{"issue/" + key, "issue/" + naming, "issue/" + alsoNaming}
			if len(order) != len(found) || slices.ContainsFunc(found, func(hit string) bool { return !slices.Contains(order, hit) }) {
				t.Errorf("%s as %s found %q once the project is open, want %q in some order", path, apitest.SnapshotReader, order, found)
			}
			if called != row.calls || !slices.Equal(reranked, row.reranked) {
				t.Errorf("%s as %s called the reranker %d times and recorded the rerank steps %q once the project is open, want %d and %q",
					path, apitest.SnapshotReader, called, reranked, row.calls, row.reranked)
			}
			api.ServerDepsForTest(rig.Served).SearchReranking = core.SearchReranking{}
			unranked, called, reranked := search("the same search without the reranker")
			if len(unranked) < 2 || called != 0 || len(reranked) != 0 {
				t.Fatalf("%s as %s without the reranker found %q, called it %d times and recorded the rerank steps %q, want two or more hits, no call and no rerank step",
					path, apitest.SnapshotReader, unranked, called, reranked)
			}
			want := slices.Clone(unranked)
			if row.reversed {
				slices.Reverse(want)
			}
			if !slices.Equal(order, want) {
				t.Errorf("%s as %s found %q with the reranker and %q without it, want %q", path, apitest.SnapshotReader, order, unranked, want)
			}
		})
	}
}

func TestASearchOfKeysWhoseProjectIsGivenBeforeItsAnswerCallsNoReranker(t *testing.T) {
	t.Parallel()
	const word = "Lanternwort"
	hook := &apitest.AfterTheBatchOf{SQL: searchkit.SearchEngineAndKeysReadingSQLForTest}
	embedder := &apitest.FakeEmbedder{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Tracer: hook, SearchTestOptions: apitest.SearchTestOptions{Embedder: embedder},
	})
	apitest.SeedSnapshotReader(t, rig.Database)
	key := rig.Issue(t, apitest.PrivateTestProject, word+" orrery", nil)
	naming := rig.Issue(t, apitest.PrivateTestProject, word+" harbour beside "+key, nil)
	alsoNaming := rig.Issue(t, apitest.PrivateTestProject, word+" quay beside "+key, nil)
	rig.MakePrivate(t)
	apitest.ProcessAllPending(t, rig.Database, embedder)
	testserver.AwaitQuietDatabase(t, rig.Database, false)
	var calls atomic.Int32
	api.ServerDepsForTest(rig.Served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		calls.Add(1)
		return reverseRerank(ctx, q, inputs)
	})}
	path := "/api/v1/search?" + url.Values{"q": {key}}.Encode()
	search := func(what string) []string {
		t.Helper()
		calls.Store(0)
		response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.SnapshotReader))
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %s as %s answered %d %s, want 200", what, path, apitest.SnapshotReader, response.Code, response.Body.String())
		}
		called := calls.Load()
		id := apitest.SearchIDOf(t, path, response)
		testserver.AwaitBackgroundWrites(t, rig.Served)
		var reranked []string
		for _, step := range oneSearchRecord(t, rig.Database, "id = $1::uuid", id).Steps {
			if step.Name == searchkit.SearchStepRerankForTest {
				reranked = append(reranked, step.Outcome)
			}
		}
		if called != 0 || len(reranked) != 0 {
			t.Errorf("%s: %s as %s called the reranker %d times and recorded the rerank steps %q, want no call and no rerank step",
				what, path, apitest.SnapshotReader, called, reranked)
		}
		return searchOrder(apitest.DecodeBody[displaymodel.SearchResponse](t, response).Results)
	}
	hook.Act = func() {
		apitest.AccessWrite(t, rig.Database, "give the project to every member", func(tx pgx.Tx) error {
			_, _, err := access.SetVisibility(t.Context(), tx, rig.Deps.Events, apitest.PrivateTestProject, model.ProjectPublic,
				model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
			return err
		})
	}
	hook.Armed.Store(true)
	given := search("the search whose project was given after its early read")
	if !hook.Ran.Load() {
		t.Fatalf("%s sent no early read of its keys, so nothing was given between that read and its answer", path)
	}
	api.ServerDepsForTest(rig.Served).SearchReranking = core.SearchReranking{}
	unranked := search("the same search without the reranker")
	found := []string{"issue/" + key, "issue/" + naming, "issue/" + alsoNaming}
	if slices.ContainsFunc(found, func(hit string) bool { return !slices.Contains(unranked, hit) }) {
		t.Fatalf("%s as %s without the reranker found %q, want %q among them", path, apitest.SnapshotReader, unranked, found)
	}
	if !slices.Equal(given, unranked) {
		t.Errorf("%s as %s, given the project after its early read, found %q, want %q, the order of the same search without the reranker",
			path, apitest.SnapshotReader, given, unranked)
	}
}

// TestTheRerankerReordersASearchOnEitherKeywordList searches with a reranker that reverses its input, on a
// server that makes a keyword list for each kind and on one that makes the one keyword list
// (DISPATCH_SEARCH_KEYWORD_LIST=one). On each, the search reads its keywords on that server's list, calls
// the reranker once, records a reranked step, and finds the exact reverse of the same search without it.
func TestTheRerankerReordersASearchOnEitherKeywordList(t *testing.T) {
	t.Parallel()
	const word = "Sanderling"
	for name, lists := range map[string]searchkit.SearchKeywordListsForTest{"a list for each kind": kindLists, "the one list": oneList} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, served := testserver.NewRegisteredTestServer(t, serverOnLists(lists))
			apitest.CreateInteractionIssue(t, handler, "SAND", word+" roster", "Nothing of note.")
			apitest.CreateSearchIssue(t, handler, "SAND", word+" census", "Nothing of note.")
			apitest.CreateSearchIssue(t, handler, "SAND", word+" tally", "Nothing of note.")
			testserver.AwaitBackgroundWrites(t, served)
			var calls atomic.Int32
			path := "/api/v1/search?" + url.Values{"q": {word}}.Encode()
			search := func(what string) (order []string, called int32, reranked, reads []string) {
				t.Helper()
				calls.Store(0)
				response := apitest.ServeSearch(handler, apitest.SearchAs(path, "alice", ""))
				if response.Code != http.StatusOK {
					t.Fatalf("%s: %s on %s answered %d %s, want 200", what, path, name, response.Code, response.Body.String())
				}
				called = calls.Load()
				id := apitest.SearchIDOf(t, path, response)
				api.ServerDetachedForTest(served).Wait()
				for _, step := range oneSearchRecord(t, database, "id = $1::uuid", id).Steps {
					switch step.Name {
					case searchkit.SearchStepRerankForTest:
						reranked = append(reranked, step.Outcome)
					case searchkit.SearchStepBM25ReadForTest:
						reads = append(reads, step.Path)
					}
				}
				answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
				if answer.RerankFallback != "" {
					t.Errorf("%s: %s on %s fell back %q, want no fallback", what, path, name, answer.RerankFallback)
				}
				return searchOrder(answer.Results), called, reranked, reads
			}
			api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
				calls.Add(1)
				return reverseRerank(ctx, q, inputs)
			})}
			order, called, reranked, reads := search("the search with the reranker")
			if called != 1 || !slices.Equal(reranked, []string{"reranked"}) {
				t.Errorf("%s on %s called the reranker %d times and recorded the rerank steps %q, want 1 and [\"reranked\"]", path, name, called, reranked)
			}
			onTheOneList := func(read string) bool { return strings.HasPrefix(read, "one-") }
			if len(reads) == 0 || slices.ContainsFunc(reads, func(read string) bool { return onTheOneList(read) != (lists == oneList) }) {
				t.Errorf("%s on %s read its keywords on the paths %q, want one or more, each on the one list: %t", path, name, reads, lists == oneList)
			}
			api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{}
			unranked, called, reranked, _ := search("the same search without the reranker")
			if len(unranked) < 2 || called != 0 || len(reranked) != 0 {
				t.Fatalf("%s on %s without the reranker found %q, called it %d times and recorded the rerank steps %q, want two or more hits, no call and no rerank step",
					path, name, unranked, called, reranked)
			}
			want := slices.Clone(unranked)
			slices.Reverse(want)
			if !slices.Equal(order, want) {
				t.Errorf("%s on %s found %q with the reranker and %q without it, want %q", path, name, order, unranked, want)
			}
		})
	}
}

// searchOrder is the kind and id of each result, in the answer's order.
func searchOrder(results []displaymodel.SearchResult) []string {
	order := make([]string, 0, len(results))
	for _, result := range results {
		order = append(order, result.Kind+"/"+result.ID)
	}
	return order
}

type pageHeldPastItsContext struct{ armed, held atomic.Bool }

func (p *pageHeldPastItsContext) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, pageStatementKey{}, p.armed.Load() && strings.Contains(data.SQL, searchkit.SearchHeadlineSelectSQLForTest))
}

func (p *pageHeldPastItsContext) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if page, _ := ctx.Value(pageStatementKey{}).(bool); page && data.Err == nil {
		<-ctx.Done()
		p.held.Store(true)
	}
}

func rerankedSlowSearch(t *testing.T, options testserver.TestServerOptions, arm func(), fallback time.Duration) (answer, fused displaymodel.SearchResponse, calls int) {
	t.Helper()
	w := newSearchAtCutWorldWith(t, options, "SPENT", "Celestial navigation device maintenance", "Routine upkeep notes.")
	for _, body := range []string{"The navigation lamp needs a new wick.", "The navigation lamp has a new wick.", "A new navigation table came."} {
		w.Comment(t, body)
	}
	fused = apitest.SearchResponse(t, w.handler, "q=navigation&keywords_only=true")
	(*api.ServerSearchFallbackBudgetForTest(w.served)) = fallback
	w.served.MeaningStatementBound = 50 * time.Millisecond
	api.ServerDepsForTest(w.served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: 10 * time.Second, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		calls++
		return reverseRerank(ctx, q, inputs)
	})}
	arm()
	release := apitest.HoldMeaningStatements(t, w.database)
	response := apitest.SearchBeforeTheBinaryDeadline(t, w.handler, apitest.AliceSearch(t.Context(), "/api/v1/search", "q=navigation&limit=2"))
	release()
	if response.Code != http.StatusOK {
		t.Fatalf("the search lost the page its fallback had found: it answered %d %s, want 200", response.Code, response.Body.String())
	}
	answer = apitest.DecodeBody[displaymodel.SearchResponse](t, response)
	if answer.Degraded != contracts.SearchDegradedMeaningTimeout || len(fused.Results) < 4 {
		t.Fatalf("the search answered %v marked %q, the keyword page is %v; want the fallback's page of at least four hits", searchRowsOf(answer), answer.Degraded, searchRowsOf(fused))
	}
	return answer, fused, calls
}

func TestSearchReranksAFinishedFallbackPageAndCutsIt(t *testing.T) {
	t.Parallel()
	page := &pageHeldPastItsContext{}
	answer, fused, calls := rerankedSlowSearch(t, testserver.TestServerOptions{Tracer: page}, func() { page.armed.Store(true) }, 3*time.Second)
	if !page.held.Load() {
		t.Fatal("no page's statement outlived the fallback's time, so the test shows nothing")
	}
	want := searchRowsOf(fused)
	slices.Reverse(want)
	if got := searchRowsOf(answer); calls != 1 || answer.RerankFallback != "" || !slices.Equal(got, want[:2]) {
		t.Errorf("the fallback's page is %v (fallback %q, %d reranker calls); want the first two of the reranker's order, %v", got, answer.RerankFallback, calls, want)
	}
}

func TestSearchPastItsDeadlineKeepsItsPageWithoutTheReranker(t *testing.T) {
	t.Parallel()
	page := &pageEndsPastTheDeadline{}
	answer, fused, _ := rerankedSlowSearch(t, testserver.TestServerOptions{Clock: clocktest.WithNow(clock.Real(), page.now), Tracer: page},
		func() { page.armed.Store(true) }, 5*time.Second)
	if page.ahead.Load() == 0 {
		t.Fatal("no page's statement ended, so the search's deadline never passed")
	}
	if got, want := searchRowsOf(answer), searchRowsOf(fused)[:2]; answer.RerankFallback != core.SearchOutcomeTimedOutForTest || !slices.Equal(got, want) {
		t.Errorf("a search with no time left answered %v (fallback %q); want its own order cut to its limit, %v, marked %q", got, answer.RerankFallback, want, core.SearchOutcomeTimedOutForTest)
	}
}

// A meaning search that runs out of time answers 503 SEARCH_TIMEOUT when the page that its caller
// asked for starts after the last hit of its words, with the reranker as without it. The words'
// fallback reads the reranker's page from place 0, but the caller's page is the one cut from it, and
// that page holds nothing: the search did not finish, and its answer is not an empty result.
func TestAMeaningSearchPastItsWordsLastHitTimesOutWithTheReranker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		hedge    time.Duration
		reranker bool
	}{
		{"the fallback after the meaning statement, reranked", 0, true},
		{"the words read beside a hedged meaning statement, reranked", 10 * time.Millisecond, true},
		{"the fallback after the meaning statement, with no reranker", 0, false},
		{"the words read beside a hedged meaning statement, with no reranker", 10 * time.Millisecond, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{SearchTestOptions: apitest.SearchTestOptions{SearchHedgeAfter: tc.hedge}},
				"SPENT", "Celestial navigation device maintenance", "Routine upkeep notes.")
			for _, body := range []string{"The navigation lamp needs a new wick.", "The navigation lamp has a new wick.", "A new navigation table came."} {
				w.Comment(t, body)
			}
			fused := apitest.SearchResponse(t, w.handler, "q=navigation&keywords_only=true")
			if fused.Total == 0 || fused.Total >= 48 || len(fused.Results) != fused.Total {
				t.Fatalf("the words find %d hits on a page of %d; want all of them on one page, and fewer than 48", fused.Total, len(fused.Results))
			}
			(*api.ServerSearchFallbackBudgetForTest(w.served)) = 3 * time.Second
			w.served.MeaningStatementBound = 50 * time.Millisecond
			var calls atomic.Int32
			if tc.reranker {
				api.ServerDepsForTest(w.served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: 10 * time.Second, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
					calls.Add(1)
					return reverseRerank(ctx, q, inputs)
				})}
			}
			release := apitest.HoldMeaningStatements(t, w.database)
			query := fmt.Sprintf("q=navigation&limit=2&offset=%d", fused.Total)
			response := apitest.SearchBeforeTheBinaryDeadline(t, w.handler, apitest.AliceSearch(t.Context(), "/api/v1/search", query))
			release()
			if response.Code != http.StatusServiceUnavailable || apitest.GateRefusalOf(response).Code != apicode.SearchTimeout.V1Name() || calls.Load() != 0 {
				t.Errorf("%s, past the %d hits of its words, answered %d %s after %d reranker calls; want 503 SEARCH_TIMEOUT and no call",
					query, fused.Total, response.Code, response.Body.String(), calls.Load())
			}
		})
	}
}

func TestSearchRerankerReceivesNothingOfAProjectItsCallerMayNotRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	file := func(project, place string) string {
		key := rig.Issue(t, project, "Kestrel census "+place, map[string]any{"spec": "Count each kestrel " + place + "."})
		for part, body := range map[string]map[string]any{
			"comments": {"body": "A kestrel comment " + place + "."},
			"messages": {"body": "A kestrel message " + place + "."},
			"asks":     {"question": "Which kestrel " + place + "?", "options": []map[string]string{{"label": "Male"}, {"label": "Female"}}},
		} {
			apitest.RequireTaken(t, "add "+part+" to "+key, rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+key+"/"+part, body), http.StatusCreated)
		}
		return key
	}
	open, hidden := file(apitest.BrokerTestProject, "in the field"), file(apitest.PrivateTestProject, "behind the wall")
	rig.MakePrivate(t)
	var sent []rerank.Input
	api.ServerDepsForTest(rig.Served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		sent = slices.Clone(inputs)
		return reverseRerank(ctx, q, inputs)
	})}
	const path = "/api/v1/search/results?q=kestrel"
	kindsOf := func(owner, place string) []string {
		var kinds []string
		for _, input := range sent {
			if input.OwnerKey == owner && strings.Contains(input.OwnerTitle+input.Text+input.Passage, place) {
				kinds = append(kinds, input.Kind)
			}
		}
		slices.Sort(kinds)
		return kinds
	}
	every := []string{"ask", "comment", "document", "issue", "message"}
	apitest.RequireTaken(t, "a search by the project's owner", rig.AsPerson(t, http.MethodGet, path, nil), http.StatusOK)
	if got := kindsOf(hidden, "behind the wall"); !slices.Equal(got, every) {
		t.Fatalf("control: the reranker got %v of the private project for its owner, want %v: %+v", got, every, sent)
	}
	sent = nil
	apitest.RequireTaken(t, "a search by a caller of the other project", rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil), http.StatusOK)
	if got := kindsOf(open, "in the field"); !slices.Equal(got, every) || len(sent) != len(every) {
		t.Errorf("the reranker got %d inputs and %v of the project its caller may read, want %v and nothing else: %+v", len(sent), got, every, sent)
	}
	if text := fmt.Sprintf("%+v", sent); strings.Contains(text, hidden) || strings.Contains(text, "behind the wall") {
		t.Errorf("the reranker got text of a project its caller may not read: %s", text)
	}
}

func TestSearchReranksEveryCallerAndPage(t *testing.T) {
	const words = "kestrel"
	world := newSearchAtCutWorld(t, "WING", "Kestrel table", "First specimen.")
	for n := 1; n < 55; n++ {
		title := fmt.Sprintf("Kestrel specimen %d", n)
		if n <= 5 {
			title = fmt.Sprintf("Kestrel specimen %d, ringed", n)
		}
		apitest.CreateSearchIssue(t, world.handler, "WING", title, "Bird survey.")
	}
	cut := world.Cut(t)
	world.Fill(t, cut)
	const path = "/api/v1/search/results"
	const query = "?q=kestrel&project=WING"
	read := func(target string) ([]string, testserver.StoredSearchRecord) {
		t.Helper()
		response := apitest.ServeSearch(world.handler, apitest.SearchAs(target, "alice", "rerank-every-caller"))
		id := apitest.SearchIDOf(t, target, response)
		_, ids := answeredResults(t, target, response)
		api.ServerDetachedForTest(world.served).Wait()
		return ids, oneSearchRecord(t, world.database, "id = $1::uuid", id)
	}
	related := func() []string {
		result := api.ServerRelatedCheckForTest(world.served, core.WithHeldViewerForTest(t.Context(), apitest.EveryProjectViewer), *searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{
			Project: "WING", Text: "ringed", Viewer: search.FixedRelatedViewerForTest(apitest.EveryProjectViewer),
		}))
		if result == nil || result.Outcome != "found" {
			t.Fatalf("no related-item control: %+v", result)
		}
		return apitest.RelatedOwnerKeys(result.Related)
	}
	original, off := read(path + query + "&limit=50")
	tail, past := read(path + query + "&offset=50&limit=20")
	original = append(original, tail...)
	if len(original) != 55 || slices.Contains(searchStepNames(off.Steps), "rerank") || slices.Contains(searchStepNames(past.Steps), "rerank") {
		t.Fatalf("disabled control returned %d hits, steps %v and %v", len(original), off.Steps, past.Steps)
	}
	want := slices.Clone(original)
	slices.Reverse(want[:50])
	historical := testserver.WithAsOf(t, path+query+"&limit=20", cut)
	keywords := path + query + "&keywords_only=true&limit=20"
	atCut, _ := read(historical)
	typed, _ := read(keywords)
	duplicates := related()
	calls := 0
	api.ServerDepsForTest(world.served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Second, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		calls++
		if q == words && len(inputs) != 50 {
			t.Errorf("sent %d candidates, want the fused first 50", len(inputs))
		}
		return reverseRerank(ctx, q, inputs)
	})}
	for _, route := range []string{"/api/v1/search", path, "/api/v2/search-results"} {
		for _, offset := range []int{0, 20, 50} {
			expectedCalls := calls
			if offset < 50 {
				expectedCalls++
			}
			got, record := read(fmt.Sprintf("%s%s&limit=20&offset=%d", route, query, offset))
			expected := want[offset:min(offset+20, len(want))]
			if !slices.Equal(got, expected) || !slices.Equal(got, record.ResultIDs) || calls != expectedCalls {
				t.Fatalf("%s at %d: %v, want %v; provider calls %d, want %d", route, offset, got, expected, calls, expectedCalls)
			}
		}
	}
	asking := httptest.NewRequest(http.MethodPost, "/api/v2/going-requests", nil)
	find := api.ServerGoingSearchForTest(world.served, searchorigin.ForAnswerRun(asking), "WING", model.Actor{Kind: "user", ID: "alice"}, model.BrowserActor("alice"))
	found, err := find(t.Context(), words)
	if err != nil || len(found.Hits) != searchkit.SearchDefaultLimitForTest || calls != 7 {
		t.Fatalf("answerer returned %d hits (%v), calls %d", len(found.Hits), err, calls)
	}
	for i, hit := range found.Hits {
		if hit.ID != want[i] {
			t.Errorf("answerer hit %d: %s, want %s", i+1, hit.ID, want[i])
		}
	}
	for target, expected := range map[string][]string{historical: atCut, keywords: typed} {
		got, record := read(target)
		if len(expected) == 0 || !slices.Equal(got, expected) || slices.Contains(searchStepNames(record.Steps), "rerank") {
			t.Errorf("%s: got %v, want unmodified %v", target, got, expected)
		}
	}
	if got := related(); !slices.Equal(got, duplicates) || calls != 7 {
		t.Errorf("related hits %v, want %v; unexpected reranking calls %d", got, duplicates, calls-7)
	}
	for n := range 4 {
		apitest.CreateSearchIssue(t, world.handler, "WING", fmt.Sprintf("Reference %d to %s", n, world.issue), "Bird census.")
	}
	named, _ := read(path + "?" + url.Values{"q": {world.issue + " reference"}}.Encode())
	if len(named) < 4 || calls != 8 || named[0] != world.issue {
		t.Errorf("the issue %s, which the query names, does not stand first: %v", world.issue, named)
	}
	pair := apitest.CreateInteractionIssue(t, world.handler, "TAIL", "Osprey", "Osprey: the bankside passage.")
	answer := apitest.SearchResponse(t, world.handler, "q=osprey&project=TAIL")
	if calls != 9 || len(answer.Results) != 2 || answer.Results[0].ID != pair.Key || answer.Results[1].ID != pair.PrimaryArtifactID ||
		answer.Results[0].Snippet != answer.Results[1].Snippet || !strings.Contains(answer.Results[0].Snippet, "bankside") {
		t.Fatalf("expected the issue immediately above its passage: %+v", answer.Results)
	}
}

func TestSearchRerankLeavesTheNamedIssuesFirst(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	const words = "quillfeather lantern rota"
	host := apitest.CreateInteractionIssue(t, handler, "NAMES", "Weekly crew log", "Nothing of note.").Key
	for range 4 {
		apitest.SearchComment(t, handler, host, "alice", words+", "+words+".")
	}
	second := apitest.CreateSearchIssue(t, handler, "NAMES", "Harbour ledger", "Nothing of note.")
	first := apitest.CreateSearchIssue(t, handler, "NAMES", "Tide tables", "Nothing of note.")
	titled := apitest.CreateSearchIssue(t, handler, "NAMES", "Quillfeather lantern rota", "Nothing of note.")
	target := "/api/v1/search?" + url.Values{"q": {first + " " + second + " " + words}}.Encode()
	for reader, search := range map[string]func() *httptest.ResponseRecorder{
		"a person": func() *httptest.ResponseRecorder {
			return apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", ""))
		},
		"an agent": func() *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, handler, http.MethodGet, target, nil)
		},
	} {
		api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{}
		fused := searchRowsOf(apitest.DecodeBody[displaymodel.SearchResponse](t, search()))
		if len(fused) < 7 || !slices.Equal(fused[:2], []string{"issue " + first, "issue " + second}) || !slices.Contains(fused[2:], "issue "+titled) {
			t.Fatalf("%s: with no reranker the page is %v; want %s and %s, which the query names, then at least %s and four comments", reader, fused, first, second, titled)
		}
		api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Second, Client: rerankForTest(reverseRerank)}
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, search())
		want := slices.Clone(fused)
		slices.Reverse(want[2:])
		if got := searchRowsOf(answer); answer.RerankFallback != "" || !slices.Equal(got, want) {
			t.Errorf("%s: the page is %v (fallback %q); want %v, the named issues in their order and then the reranker's", reader, got, answer.RerankFallback, want)
		}
	}
}

func TestSearchRerankerReadsOnlyTheFusedPayload(t *testing.T) {
	statements := &storetest.StatementCounter{}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: &apitest.FakeEmbedder{}, Tracer: statements})
	const target = "q=harrier&limit=50"
	for n := range 25 {
		title := fmt.Sprintf("Harrier territory %d", n)
		body := "Harrier survey  " + strings.Repeat("öcean   ", 100) + "past the limit"
		if n == 0 {
			apitest.CreateInteractionIssue(t, handler, "BIRD", title, body)
		} else {
			apitest.CreateSearchIssue(t, handler, "BIRD", title, body)
		}
	}
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, t.Context(), database)
	read := func() (displaymodel.SearchResponse, int) {
		start := statements.Count()
		page := apitest.SearchResponse(t, handler, target)
		api.ServerDetachedForTest(served).Wait()
		calls := int(statements.Count() - start)
		if page.Degraded != "" || page.RerankFallback != "" || len(page.Results) != 50 || calls == 0 {
			t.Fatalf("found %d hits with %d statements, degraded=%q fallback=%q", len(page.Results), calls, page.Degraded, page.RerankFallback)
		}
		return page, calls
	}
	read()
	plain, without := read()
	space := regexp.MustCompile(`\s+`)
	expected := make([]rerank.Input, len(plain.Results))
	for i, hit := range plain.Results {
		var text, name, slug string
		err := database.Pool.QueryRow(t.Context(), `select si.text, coalesce(a.name, ''), coalesce(a.slug, '')
			from search_items si left join artifacts a on si.kind = 'document' and si.id = a.id::text
			where si.kind = $1 and si.id = $2`, hit.Kind, hit.ID).Scan(&text, &name, &slug)
		if err != nil {
			t.Fatal(err)
		}
		collapsed := strings.TrimSpace(space.ReplaceAllString(text, " "))
		chars := []rune(collapsed)
		if len(chars) <= 600 || len(chars) > 1600 || hit.Kind == "issue" && strings.HasPrefix(text, hit.Owner.Title) ||
			hit.Kind == "document" && (name == "" || slug == "" || !strings.HasPrefix(text, name+" "+slug)) {
			t.Fatalf("fixture did not distinguish indexed text from a title or body: %s %q", hit.Kind, text)
		}
		expected[i] = rerank.Input{Kind: hit.Kind, OwnerKey: hit.Owner.Key, OwnerTitle: hit.Owner.Title,
			DocumentName: name, Text: collapsed}
	}
	denied := storetest.SecondProcess(t, database)
	denied.Pool.Close()
	if _, err := denied.Pool.Exec(t.Context(), "select 1"); err == nil {
		t.Fatal("the control pool did not refuse a statement")
	}
	for _, blockReads := range []bool{false, true} {
		if blockReads {
			(*api.ServerSearchScannedForTest(served)) = func(displaymodel.SearchResponse) { api.ServerDepsForTest(served).Store = denied }
		}
		calls := 0
		api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Second, Client: rerankForTest(func(ctx context.Context, query string, inputs []rerank.Input) ([]int, error) {
			calls++
			if (api.ServerDepsForTest(served).Store == denied) != blockReads {
				t.Fatal("the reranker did not run with the selected pool")
			}
			defer func() { api.ServerDepsForTest(served).Store = database }()
			if len(inputs) != len(expected) {
				t.Fatalf("provider got %d inputs, want %d", len(inputs), len(expected))
			}
			for i, input := range inputs {
				if input != expected[i] {
					t.Fatalf("input %d (%s): got %+v, want %+v", i, input.Kind, input, expected[i])
				}
			}
			return reverseRerank(ctx, query, inputs)
		})}
		_, with := read()
		if with > without || calls != 1 {
			t.Fatalf("without reranking %d statements, with %d; reranker calls %d", without, with, calls)
		}
		t.Logf("provider inputs: %d, statements: %d without, %d with, read denial: %t", len(expected), without, with, blockReads)
	}
}

// The statement gives the step each hit's whole text as the item holds it now, so a word past the
// first passage reaches the reranker, also where the issue's indexed row is older than the issue.
func TestSearchRerankerReadsAMatchPastTheFirstPassage(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	body := "Tide survey.\n\n" + strings.Repeat("The team met and the notes were kept for the record.\n\n", 60) + "Nine pelicans landed."
	apitest.CreateInteractionIssue(t, handler, "FARPAGE", "Harbour ledger", body)
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, t.Context(), database)
	stale, err := database.Pool.Exec(t.Context(), `update search_items set text = 'Tide survey of pelicans.' where kind = 'issue' and id = 'FARPAGE-1'`)
	if err != nil || stale.RowsAffected() != 1 {
		t.Fatalf("leave the issue an older indexed row: %v, %d rows", err, stale.RowsAffected())
	}
	var sent []rerank.Input
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, query string, inputs []rerank.Input) ([]int, error) {
		sent = slices.Clone(inputs)
		return reverseRerank(ctx, query, inputs)
	})}
	apitest.SearchResponse(t, handler, "q=pelicans")
	api.ServerDetachedForTest(served).Wait()
	kinds := make([]string, 0, len(sent))
	for _, input := range sent {
		kinds = append(kinds, input.Kind)
		if strings.Contains(input.Text, "pelicans") || !strings.Contains(input.Passage, "Nine pelicans landed.") {
			t.Errorf("the %s is sent with the opening %q and the passage %q, want the match in the passage alone", input.Kind, input.Text, input.Passage)
		}
	}
	slices.Sort(kinds)
	if want := []string{"document", "issue"}; !slices.Equal(kinds, want) {
		t.Fatalf("the reranker got %v, want %v", kinds, want)
	}
}

func TestASearchWhosePageStartsAfterItsLastHitReranksNothing(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, handler, "PASTPAGE", "Mariner charts", "Tide tables for the mariner.")
	calls := 0
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		calls++
		return reverseRerank(ctx, q, inputs)
	})}
	read := func(t *testing.T, target string, wantCalls int, want []string) displaymodel.SearchResponse {
		t.Helper()
		calls = 0
		response := apitest.ServeSearch(handler, apitest.SearchAs(target, "alice", ""))
		id := apitest.SearchIDOf(t, target, response)
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		if answer.RerankFallback != "" || calls != wantCalls {
			t.Fatalf("%s answered fallback %q after %d reranker calls, want no fallback and %d calls", target, answer.RerankFallback, calls, wantCalls)
		}
		api.ServerDetachedForTest(served).Wait()
		var outcomes []string
		for _, step := range oneSearchRecord(t, database, "id = $1::uuid", id).Steps {
			if step.Name == "rerank" {
				outcomes = append(outcomes, step.Outcome)
			}
		}
		if !slices.Equal(outcomes, want) {
			t.Errorf("%s records the rerank steps %v, want %v", target, outcomes, want)
		}
		return answer
	}
	first := read(t, "/api/v1/search/results?q=mariner", 1, []string{"reranked"})
	if len(first.Results) == 0 {
		t.Fatalf("control: the query found nothing to rerank: %+v", first)
	}
	past := read(t, "/api/v1/search/results?q=mariner&offset=40", 0, []string{"skipped"})
	if len(past.Results) != 0 || past.Total != first.Total {
		t.Errorf("the page after the last hit answered %d of %d hits, want none of %d", len(past.Results), past.Total, first.Total)
	}
}

func TestTheRerankerGetsNoTextOfAnIssuesDeletedSpecification(t *testing.T) {
	t.Parallel()
	const title, kept, gone = "Petrel ledger", "petrel", "fennelquay"
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "DELSPEC", title, "The "+gone+" survey of each "+kept+".")
	var sent []rerank.Input
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		sent = slices.Clone(inputs)
		return reverseRerank(ctx, q, inputs)
	})}
	issueText := func(t *testing.T) string {
		t.Helper()
		sent = nil
		apitest.SearchResponse(t, handler, url.Values{"q": {kept}}.Encode())
		for _, input := range sent {
			if input.Kind == "issue" && input.OwnerKey == issue.Key {
				return input.Text + "\n" + input.Passage
			}
		}
		t.Fatalf("the reranker got no input for %s: %+v", issue.Key, sent)
		return ""
	}
	if text := issueText(t); !strings.Contains(text, gone) {
		t.Fatalf("control: the issue's text %q lacks its specification's %q", text, gone)
	}
	var primary string
	if err := database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and is_primary`, issue.Key).Scan(&primary); err != nil {
		t.Fatalf("read the primary document of %s: %v", issue.Key, err)
	}
	if removal := apitest.RemoveDocument(t, handler, primary); removal.Code != http.StatusConflict || !strings.Contains(removal.Body.String(), "it is the issue's spec") {
		t.Fatalf("the removal of %s's specification answered %d %s, want the 409 that keeps every specification", issue.Key, removal.Code, removal.Body.String())
	}
	apitest.MarkDeleted(t, database, primary, 1)
	if text := issueText(t); strings.Contains(text, gone) {
		t.Errorf("the reranker got the text of %s's deleted specification: %q", issue.Key, text)
	}
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestTheRerankerGetsNoPlanTaskAttributes(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	producer := rig.Issue(t, apitest.PrivateTestProject, "First producer", nil)
	testserver.CreateIssueDocument(t, rig.Handler, producer, "plan.md",
		":::plan_task{#hidden-input role=\"implementer\"}\nPrepare the first input.\n:::\n")
	words := "Record the orrery ledger before assembly."
	task := func(id string) string {
		return ":::plan_task{#" + id + " role=\"implementer\" needs=\"dispatch://" + producer + "/artifact/plan-md#b-hidden-input\"}\n" +
			words + "\n:::\n"
	}
	filler := strings.TrimSpace(strings.Repeat("The team met and the notes were kept for the record. ", 40))
	specified := rig.Issue(t, apitest.BrokerTestProject, "Assembly spec", map[string]any{"spec": task("specified")})
	opening := rig.Issue(t, apitest.BrokerTestProject, "Assembly plan", nil)
	testserver.CreateIssueDocument(t, rig.Handler, opening, "plan.md", task("opening"))
	passage := rig.Issue(t, apitest.BrokerTestProject, "Assembly notes", nil)
	testserver.CreateIssueDocument(t, rig.Handler, passage, "plan.md", "Workshop notes.\n\n"+filler+"\n\n"+filler+"\n\n"+task("later"))
	mentioned := rig.Issue(t, apitest.BrokerTestProject, "Assembly mention", nil)
	testserver.CreateIssueDocument(t, rig.Handler, mentioned, "plan.md", "Write `:::ask{#id}` to ask a person.\n\n"+task("mentioned"))
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	var mu sync.Mutex
	var inputs []rerank.Input
	api.ServerDepsForTest(rig.Served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute,
		Client: rerankForTest(func(_ context.Context, _ string, given []rerank.Input) ([]int, error) {
			mu.Lock()
			defer mu.Unlock()
			inputs = append(inputs, given...)
			positions := make([]int, len(given))
			for i := range positions {
				positions[i] = i
			}
			return positions, nil
		})}
	response := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/search/results?q=orrery+ledger&limit=20", nil)
	api.ServerDetachedForTest(rig.Served).Wait()
	if response.Code != http.StatusOK {
		t.Fatalf("the search answered %d %s", response.Code, response.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	sent := map[string]rerank.Input{}
	for _, input := range inputs {
		sent[input.Kind+" "+input.OwnerKey] = input
		for _, hidden := range []string{producer, "hidden-input"} {
			if strings.Contains(input.Text, hidden) || strings.Contains(input.Passage, hidden) {
				t.Errorf("the reranker got %q in the %s of %s: text %q, passage %q", hidden, input.Kind, input.OwnerKey, input.Text, input.Passage)
			}
		}
	}
	for _, want := range []struct {
		kind, key string
		passage   bool
	}{{"issue", specified, false}, {"document", opening, false}, {"document", passage, true}, {"document", mentioned, false}} {
		input, ok := sent[want.kind+" "+want.key]
		got := input.Text
		if want.passage {
			got = input.Passage
		}
		if !ok || !strings.Contains(got, words) || want.passage && strings.Contains(input.Text, words) {
			t.Errorf("control: the reranker got the %s of %s (%t) with text %q and passage %q, want the task's words in its passage alone: %t",
				want.kind, want.key, ok, input.Text, input.Passage, want.passage)
		}
	}
}

func TestAPageAcrossPlaceFiftySendsTheRerankerFiftyHits(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.RequireTaken(t, "create HAWK", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "HAWK", "name": "HAWK"}, "alice"), http.StatusCreated)
	for n := range 70 {
		apitest.CreateSearchIssue(t, handler, "HAWK", fmt.Sprintf("Harrier survey %02d", n), fmt.Sprintf("Routine note %02d.", n))
	}
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, t.Context(), database)
	var sent []int
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		sent = append(sent, len(inputs))
		return reverseRerank(ctx, q, inputs)
	})}
	seen := map[string]int{}
	for _, offset := range []int{0, 20, 40, 60} {
		page := apitest.SearchResponse(t, handler, fmt.Sprintf("q=harrier&limit=20&offset=%d", offset))
		if page.Total != 70 || page.RerankFallback != "" {
			t.Fatalf("the page at offset %d counts %d hits, fallback %q, want 70 and none", offset, page.Total, page.RerankFallback)
		}
		for _, hit := range page.Results {
			seen[hit.ID]++
		}
	}
	api.ServerDetachedForTest(served).Wait()
	if !slices.Equal(sent, []int{50, 50, 50}) {
		t.Errorf("the reranker got %v hits for the pages at offsets 0, 20, 40 and 60, want 50, 50 and 50 and no call for the page past place 50", sent)
	}
	twice := 0
	for _, count := range seen {
		if count != 1 {
			twice++
		}
	}
	if len(seen) != 70 || twice != 0 {
		t.Errorf("four pages of 20 showed %d distinct hits, %d of them more than once, want each of the 70 once", len(seen), twice)
	}
}

func TestTheRerankerLeavesFiveSecondsOfItsSearchForThePage(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.RequireTaken(t, "create HAWK", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "HAWK", "name": "HAWK"}, "alice"), http.StatusCreated)
	apitest.CreateSearchIssue(t, handler, "HAWK", "Harrier survey", "Routine note.")
	apitest.CreateSearchIssue(t, handler, "HAWK", "Harrier census", "Routine note.")
	testserver.AwaitBackgroundWrites(t, served)
	apitest.DrainSearchItems(t, t.Context(), database)
	var deadline time.Time
	var bounded bool
	api.ServerDepsForTest(served).SearchReranking = core.SearchReranking{EverySearch: true, Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		deadline, bounded = ctx.Deadline()
		return reverseRerank(ctx, q, inputs)
	})}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	searchDeadline, _ := ctx.Deadline()
	response := apitest.SearchBeforeTheBinaryDeadline(t, handler, apitest.AliceSearch(ctx, "/api/v1/search", "q=harrier"))
	if response.Code != http.StatusOK {
		t.Fatalf("the search answered %d %s", response.Code, response.Body.String())
	}
	if left := searchDeadline.Sub(deadline); !bounded || left < 4900*time.Millisecond || left > 6*time.Second {
		t.Errorf("the reranker's call ends %s before its search's deadline (bounded %t), want the 5 seconds kept for the page, less the time between their reads of the clock", left, bounded)
	}
}
