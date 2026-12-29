package api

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
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rerank"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type namedTestReranker struct {
	rerankForTest
	name string
}

func (r namedTestReranker) Identity() string { return r.name }

func reverseRerank(_ context.Context, _ string, inputs []rerank.Input) ([]int, error) {
	order := make([]int, len(inputs))
	for i := range order {
		order[i] = len(order) - 1 - i
	}
	return order, nil
}

func TestEachRerankerInputChangesThePipelineVersion(t *testing.T) {
	versions := make(map[string]string)
	for _, tc := range []struct {
		name, model string
		bound       time.Duration
	}{
		{"off", "", 0},
		{"on", "first", time.Second},
		{"identity", "second", time.Second},
		{"timeout", "first", 2 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var step SearchReranking
			if tc.model != "" {
				step = SearchReranking{Client: namedTestReranker{reverseRerank, tc.model}, Timeout: tc.bound}
			}
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{reranking: step})
			createInteractionIssue(t, handler, "STAMP", "Harbour charts", "Navigation")
			answer := searchResponse(t, handler, "q=harbour&kind=issue")
			served.detached.Wait()
			record := oneSearchRecord(t, database, "id = $1::uuid", answer.SearchID)
			if len(answer.Results) != 1 || record.PipelineVersion == "" ||
				slices.Contains(searchStepNames(record.Steps), "rerank") != (tc.model != "") {
				t.Fatalf("setting did not reach the search: %+v", record)
			}
			if prior, found := versions[record.PipelineVersion]; found {
				t.Errorf("%s and %s stored the same version %s", prior, tc.name, record.PipelineVersion)
			}
			versions[record.PipelineVersion] = tc.name
		})
	}
}

func TestSearchRerankerFailureKeepsFusedOrderAndRecordsItsTime(t *testing.T) {
	const target = "/api/v1/search/results?q=mariner&kind=issue"
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: &fakeEmbedder{}})
	createInteractionIssue(t, handler, "SAIL", "Mariner charts", "Tide tables")
	createSearchIssue(t, handler, "SAIL", "Mariner compass", "Magnetic north")
	read := func() *httptest.ResponseRecorder {
		return serveSearch(handler, searchAs(target, "alice", "rerank-bound"))
	}
	_, original := answeredResults(t, target, read())
	if len(original) != 2 {
		t.Fatalf("expected two fused hits; got %v", original)
	}
	const bound = 50 * time.Millisecond
	for _, outcome := range []string{"failed", "timed_out"} {
		var entered, deadline time.Time
		var bounded bool
		served.deps.SearchReranking = SearchReranking{Timeout: bound, Client: rerankForTest(func(ctx context.Context, _ string, _ []rerank.Input) ([]int, error) {
			entered = time.Now()
			deadline, bounded = ctx.Deadline()
			if outcome == "timed_out" {
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return nil, errors.New("unavailable")
		})}
		logged := captureLog(t)
		response := read()
		id := searchIDOf(t, target, response)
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
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		served.detached.Wait()
		record := oneSearchRecord(t, database, "id = $1::uuid", id)
		if answer.RerankFallback != outcome || previous.Reachable != 2 || previous.Total != 2 ||
			len(previous.Results) != 2 || previous.Results[0].ID != original[0] || previous.Results[1].ID != original[1] ||
			!slices.Equal(record.ResultIDs, original) {
			t.Fatalf("%s: old client decoded %+v; record %+v", outcome, previous, record)
		}
		requireStepsWithinTotal(t, outcome, record)
		i := slices.Index(searchStepNames(record.Steps), "rerank")
		if i < 0 || record.Steps[i].Outcome != outcome || record.Steps[i].US <= 0 ||
			outcome == "timed_out" && (record.Steps[i].US < bound.Microseconds() || previous.TookMS < bound.Milliseconds()) {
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
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
			if tc.name != "no reranker" {
				served.deps.SearchReranking = SearchReranking{Timeout: time.Minute, Client: rerankForTest(func(context.Context, string, []rerank.Input) ([]int, error) {
					t.Error("a search with no hits called the reranker")
					return nil, nil
				})}
			}
			target := "/api/v1/search/results?" + tc.query
			response := serveSearch(handler, searchAs(target, "alice", ""))
			id := searchIDOf(t, target, response)
			if answer := decodeBody[displaymodel.SearchResponse](t, response); len(answer.Results) != 0 || answer.RerankFallback != "" {
				t.Fatalf("the search answered %+v, want no hits and no fallback", answer)
			}
			served.detached.Wait()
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
	var served *server
	everySlotFree := func() bool {
		return allPlacesFree(served.meaningSearchSlots().shared, meaningSearchLimit)
	}
	embedding, reranking := make(chan bool, 1), make(chan bool, 1)
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{embedder: &scriptedEmbedder{queries: map[string]func(context.Context) ([][]float32, error){
		"mariner": func(context.Context) ([][]float32, error) {
			embedding <- everySlotFree()
			return [][]float32{defaultVector()}, nil
		},
	}}})
	createInteractionIssue(t, handler, "SAIL", "Mariner charts", "Tide tables")
	served.deps.SearchReranking = SearchReranking{Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		reranking <- everySlotFree()
		return reverseRerank(ctx, q, inputs)
	})}
	answer := searchResponse(t, handler, "q=mariner")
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

func TestSearchReranksEveryCallerAndPage(t *testing.T) {
	const words = "kestrel"
	world := newSearchAtCutWorld(t, "WING", "Kestrel table", "First specimen.")
	for n := 1; n < 55; n++ {
		createSearchIssue(t, world.handler, "WING", fmt.Sprintf("Kestrel specimen %d", n), "Bird survey.")
	}
	cut := world.cut(t)
	world.fill(t, cut)
	const path = "/api/v1/search/results"
	const query = "?q=kestrel&project=WING"
	read := func(target string) ([]string, storedSearchRecord) {
		t.Helper()
		response := serveSearch(world.handler, searchAs(target, "alice", "rerank-every-caller"))
		id := searchIDOf(t, target, response)
		_, ids := answeredResults(t, target, response)
		world.served.detached.Wait()
		return ids, oneSearchRecord(t, world.database, "id = $1::uuid", id)
	}
	related := func() []string {
		result := world.served.relatedCheck(withHeldViewer(t.Context(), everyProjectViewer), relatedInput{
			project: "WING", text: words, viewer: fixedRelatedViewer(everyProjectViewer),
		})
		if result == nil || result.Outcome != "found" {
			t.Fatalf("no related-item control: %+v", result)
		}
		return relatedOwnerKeys(result.Related)
	}
	original, off := read(path + query + "&limit=50")
	tail, past := read(path + query + "&offset=50&limit=20")
	original = append(original, tail...)
	if len(original) != 55 || slices.Contains(searchStepNames(off.Steps), "rerank") || slices.Contains(searchStepNames(past.Steps), "rerank") {
		t.Fatalf("disabled control returned %d hits, steps %v and %v", len(original), off.Steps, past.Steps)
	}
	want := slices.Clone(original)
	slices.Reverse(want[searchIssueLeads:50])
	historical := withAsOf(t, path+query+"&limit=20", cut)
	keywords := path + query + "&keywords_only=true&limit=20"
	atCut, _ := read(historical)
	typed, _ := read(keywords)
	duplicates := related()
	calls := 0
	world.served.deps.SearchReranking = SearchReranking{Timeout: time.Second, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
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
	find := world.served.goingSearch(searchorigin.ForAnswerRun(asking), "WING", model.Actor{Kind: "user", ID: "alice"}, model.BrowserActor("alice"))
	hits, err := find(t.Context(), words)
	if err != nil || len(hits) != searchDefaultLimit || calls != 7 {
		t.Fatalf("answerer returned %d hits (%v), calls %d", len(hits), err, calls)
	}
	for i, hit := range hits {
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
		createSearchIssue(t, world.handler, "WING", fmt.Sprintf("Reference %d to %s", n, world.issue), "Bird census.")
	}
	named, _ := read(path + "?q=" + world.issue)
	if len(named) < 4 || calls != 8 || named[0] != world.issue {
		t.Errorf("the issue %s, which the query names, does not stand first: %v", world.issue, named)
	}
	pair := createInteractionIssue(t, world.handler, "TAIL", "Harbour notes", "Osprey: the bankside passage.")
	answer := searchResponse(t, world.handler, "q=osprey&project=TAIL")
	if calls != 9 || len(answer.Results) != 2 || answer.Results[0].ID != pair.Key || answer.Results[1].ID != pair.PrimaryArtifactID ||
		answer.Results[0].Snippet != answer.Results[1].Snippet || !strings.Contains(answer.Results[0].Snippet, "bankside") {
		t.Fatalf("expected the issue immediately above its passage: %+v", answer.Results)
	}
}

func TestSearchRerankLeavesTheLeadingIssuesFirst(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	const query = "quillfeather lantern rota"
	host := createInteractionIssue(t, handler, "LEADS", "Weekly crew log", "Nothing of note.").Key
	for range 4 {
		searchComment(t, handler, host, "alice", query+", "+query+".")
	}
	first := "issue/" + createSearchIssue(t, handler, "LEADS", "Quillfeather lantern rota", "Nothing of note.")
	second := "issue/" + createSearchIssue(t, handler, "LEADS", "Lantern rota plan", "Nothing of note.")
	target := "/api/v1/search?" + url.Values{"q": {query}}.Encode()
	for reader, search := range map[string]func() *httptest.ResponseRecorder{
		"a person": func() *httptest.ResponseRecorder { return serveSearch(handler, searchAs(target, "alice", "")) },
		"an agent": func() *httptest.ResponseRecorder { return sessionRequest(t, handler, http.MethodGet, target, nil) },
	} {
		served.deps.SearchReranking = SearchReranking{}
		fused := kindAndIDOf(decodeBody[displaymodel.SearchResponse](t, search()).Results)
		var ranked []string
		served.deps.SearchReranking = SearchReranking{Timeout: time.Second, Client: rerankForTest(func(_ context.Context, _ string, inputs []rerank.Input) ([]int, error) {
			var comments, issues []int
			for i, input := range slices.Backward(inputs) {
				if input.Kind == "comment" {
					comments = append(comments, i)
				} else {
					issues = append(issues, i)
				}
			}
			order := slices.Concat(comments, issues)
			for _, i := range order {
				ranked = append(ranked, fused[i])
			}
			return order, nil
		})}
		answer := decodeBody[displaymodel.SearchResponse](t, search())
		if answer.RerankFallback != "" || len(ranked) != 6 || !strings.HasPrefix(ranked[3], "comment/") || !slices.Equal(ranked[4:], []string{second, first}) {
			t.Fatalf("%s: the reranker ordered %v (fallback %q); want four comments, then %s and %s, or the case decides nothing", reader, ranked, answer.RerankFallback, second, first)
		}
		if got, want := kindAndIDOf(answer.Results), slices.Concat([]string{first, second}, ranked[:4]); !slices.Equal(got, want) {
			t.Errorf("%s: the page is %v; want %v, the leading issues in their order and then the reranker's", reader, got, want)
		}
	}
}

func TestSearchRerankerReadsOnlyTheFusedPayload(t *testing.T) {
	trace := &statementTrace{}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{embedder: &fakeEmbedder{}, tracer: trace})
	const target = "q=harrier&limit=50"
	for n := range 25 {
		title := fmt.Sprintf("Harrier territory %d", n)
		body := "Harrier survey  " + strings.Repeat("öcean   ", 100) + "past the limit"
		if n == 0 {
			createInteractionIssue(t, handler, "BIRD", title, body)
		} else {
			createSearchIssue(t, handler, "BIRD", title, body)
		}
	}
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	read := func() (displaymodel.SearchResponse, int) {
		start := len(trace.recorded())
		page := searchResponse(t, handler, target)
		served.detached.Wait()
		calls := 0
		for _, event := range trace.recorded()[start:] {
			if !event.ended {
				calls++
			}
		}
		if page.Degraded != "" || page.RerankFallback != "" || len(page.Results) != 50 || calls == 0 {
			t.Fatalf("found %d hits with %d statements, degraded=%q fallback=%q", len(page.Results), calls, page.Degraded, page.RerankFallback)
		}
		return page, calls
	}
	read() // Warm the same index and viewer caches before counting either path.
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
		chars := []rune(text)
		if len(chars) <= 600 || hit.Kind == "issue" && strings.HasPrefix(text, hit.Owner.Title) ||
			hit.Kind == "document" && (name == "" || slug == "" || !strings.HasPrefix(text, name+" "+slug)) {
			t.Fatalf("fixture did not distinguish indexed text from a title or body: %s %q", hit.Kind, text)
		}
		expected[i] = rerank.Input{Kind: hit.Kind, OwnerKey: hit.Owner.Key, OwnerTitle: hit.Owner.Title,
			DocumentName: name, Text: space.ReplaceAllString(string(chars[:600]), " ")}
	}
	denied := storetest.SecondProcess(t, database)
	denied.Pool.Close()
	if _, err := denied.Pool.Exec(t.Context(), "select 1"); err == nil {
		t.Fatal("the control pool did not refuse a statement")
	}
	for _, blockReads := range []bool{false, true} {
		if blockReads {
			served.searchScanned = func(displaymodel.SearchResponse) { served.deps.Store = denied }
		}
		calls := 0
		served.deps.SearchReranking = SearchReranking{Timeout: time.Second, Client: rerankForTest(func(ctx context.Context, query string, inputs []rerank.Input) ([]int, error) {
			calls++
			if (served.deps.Store == denied) != blockReads {
				t.Fatal("the reranker did not run with the selected pool")
			}
			defer func() { served.deps.Store = database }()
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
