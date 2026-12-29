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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
			select {
			case embedding <- everySlotFree():
			default:
			}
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

type pageHeldPastItsContext struct{ armed, held atomic.Bool }

func (p *pageHeldPastItsContext) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, pageStatementKey{}, p.armed.Load() && strings.Contains(data.SQL, searchHeadlineSelectSQL))
}

func (p *pageHeldPastItsContext) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if page, _ := ctx.Value(pageStatementKey{}).(bool); page && data.Err == nil {
		<-ctx.Done()
		p.held.Store(true)
	}
}

func rerankedSlowSearch(t *testing.T, options testServerOptions, arm func(), fallback time.Duration) (answer, fused displaymodel.SearchResponse, calls int) {
	t.Helper()
	w := newSearchAtCutWorldWith(t, options, "SPENT", "Celestial navigation device maintenance", "Routine upkeep notes.")
	for _, body := range []string{"The navigation lamp needs a new wick.", "The navigation lamp has a new wick.", "A new navigation table came."} {
		w.comment(t, body)
	}
	fused = searchResponse(t, w.handler, "q=navigation&keywords_only=true")
	w.served.searchFallbackBudget = fallback
	w.served.meaningStatementBound = 50 * time.Millisecond
	w.served.deps.SearchReranking = SearchReranking{Timeout: 10 * time.Second, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		calls++
		return reverseRerank(ctx, q, inputs)
	})}
	arm()
	release := holdMeaningStatements(t, w.database)
	response := searchBeforeTheBinaryDeadline(t, w.handler, aliceSearch(t.Context(), "/api/v1/search", "q=navigation&limit=2"))
	release()
	if response.Code != http.StatusOK {
		t.Fatalf("the search lost the page its fallback had found: it answered %d %s, want 200", response.Code, response.Body.String())
	}
	answer = decodeBody[displaymodel.SearchResponse](t, response)
	if answer.Degraded != contracts.SearchDegradedMeaningTimeout || len(fused.Results) < 4 {
		t.Fatalf("the search answered %v marked %q, the keyword page is %v; want the fallback's page of at least four hits", searchRowsOf(answer), answer.Degraded, searchRowsOf(fused))
	}
	return answer, fused, calls
}

func TestSearchReranksAFinishedFallbackPageAndCutsIt(t *testing.T) {
	t.Parallel()
	page := &pageHeldPastItsContext{}
	answer, fused, calls := rerankedSlowSearch(t, testServerOptions{tracer: page}, func() { page.armed.Store(true) }, 3*time.Second)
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
	answer, fused, _ := rerankedSlowSearch(t, testServerOptions{clock: clocktest.WithNow(clock.Real(), page.now), tracer: page},
		func() { page.armed.Store(true) }, 5*time.Second)
	if page.ahead.Load() == 0 {
		t.Fatal("no page's statement ended, so the search's deadline never passed")
	}
	if got, want := searchRowsOf(answer), searchRowsOf(fused)[:2]; answer.RerankFallback != searchOutcomeTimedOut || !slices.Equal(got, want) {
		t.Errorf("a search with no time left answered %v (fallback %q); want its own order cut to its limit, %v, marked %q", got, answer.RerankFallback, want, searchOutcomeTimedOut)
	}
}

func TestSearchRerankerReceivesNothingOfAProjectItsCallerMayNotRead(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	file := func(project, place string) string {
		key := rig.issue(t, project, "Kestrel census "+place, map[string]any{"spec": "Count each kestrel " + place + "."})
		for part, body := range map[string]map[string]any{
			"comments": {"body": "A kestrel comment " + place + "."},
			"messages": {"body": "A kestrel message " + place + "."},
			"asks":     {"question": "Which kestrel " + place + "?", "options": []map[string]string{{"label": "Male"}, {"label": "Female"}}},
		} {
			requireTaken(t, "add "+part+" to "+key, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+key+"/"+part, body), http.StatusCreated)
		}
		return key
	}
	open, hidden := file(brokerTestProject, "in the field"), file(privateTestProject, "behind the wall")
	rig.makePrivate(t)
	var sent []rerank.Input
	rig.served.deps.SearchReranking = SearchReranking{Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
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
	requireTaken(t, "a search by the project's owner", rig.asPerson(t, http.MethodGet, path, nil), http.StatusOK)
	if got := kindsOf(hidden, "behind the wall"); !slices.Equal(got, every) {
		t.Fatalf("control: the reranker got %v of the private project for its owner, want %v: %+v", got, every, sent)
	}
	sent = nil
	requireTaken(t, "a search by a caller of the other project", rig.send(t, scopedToken, http.MethodGet, path, nil), http.StatusOK)
	if got := kindsOf(open, "in the field"); !slices.Equal(got, every) || len(sent) != len(every) {
		t.Errorf("the reranker got %d inputs and %v of the project its caller may read, want %v and nothing else: %+v", len(sent), got, every, sent)
	}
	if text := fmt.Sprintf("%+v", sent); strings.Contains(text, hidden) || strings.Contains(text, "behind the wall") {
		t.Errorf("the reranker got text of a project its caller may not read: %s", text)
	}
}

//nolint:paralleltest // the document writer's staged schema setting is process-wide.
func TestSearchRerankerReceivesNoPlanBindingToAPrivateIssue(t *testing.T) {
	t.Cleanup(pmdoc.CreateStagedForTest())
	rig := newPrivateProjectRig(t, testServerOptions{settle: time.Hour})
	producer := rig.issue(t, privateTestProject, "First producer", nil)
	const privateTask, prose = "hidden-input", "Record the orrery ledger before assembly."
	createIssueDocument(t, rig.handler, producer, "plan.md", ":::plan_task{#"+privateTask+" role=\"implementer\"}\nPrepare the first input.\n:::\n")
	task := ":::plan_task{#assemble role=\"implementer\" issue=\"dispatch://" + producer + "\" needs=\"dispatch://" + producer + "/artifact/plan-md#b-" + privateTask + "\"}\n" + prose + "\n:::\n"
	plain := rig.issue(t, brokerTestProject, "Orrery assembly plan", map[string]any{"spec": task})
	afterAsk := rig.issue(t, brokerTestProject, "Orrery repair manual", map[string]any{"spec": "Write `:::ask{` to open a question.\n\n" + task})
	braced := rig.issue(t, brokerTestProject, "Orrery brace ledger", map[string]any{"spec": "Write `:::ask{` to open a question.\n\n" +
		":::plan_task{#brace role=\"implementer\" docs=\"[&#x22;docs/{name}.md&#x22;]\" issue=\"dispatch://" + producer + "\"}\n" + prose + "\n:::\n"})
	footnoted := rig.issue(t, brokerTestProject, "Orrery footnote ledger", map[string]any{"spec": "Text[^1].\n\n[^1]: " + task})
	rig.makePrivate(t)
	var sent []rerank.Input
	rig.served.deps.SearchReranking = SearchReranking{Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		sent = slices.Clone(inputs)
		return reverseRerank(ctx, q, inputs)
	})}
	settleServed(t, rig.served)
	for _, row := range []string{"none", "indexed", "stale"} {
		switch row {
		case "indexed":
			drainSearchItems(t, t.Context(), rig.database)
		case "stale":
			written, err := rig.database.Pool.Exec(t.Context(), `update search_items set text = $2 where kind = 'issue' and id = $1`,
				plain, ":::plan_task{#old owner=\"literal issue=\" issue=\"dispatch://"+producer+"\"}\n"+prose+"\n:::\n")
			if err != nil || written.RowsAffected() != 1 {
				t.Fatalf("write a row from before the cut: %v, %d rows", err, written.RowsAffected())
			}
		}
		sent = nil
		requireTaken(t, "a search by a caller who may not read the producer",
			rig.send(t, scopedToken, http.MethodGet, "/api/v1/search/results?q=orrery", nil), http.StatusOK)
		held := make(map[string]string)
		for _, input := range sent {
			held[input.OwnerKey+" "+input.Kind] = input.Text + "\n" + input.Passage
		}
		if len(sent) != 8 || !strings.Contains(held[plain+" document"], prose) || !strings.Contains(held[afterAsk+" document"], prose) ||
			!strings.Contains(held[braced+" document"], prose) || !strings.Contains(held[footnoted+" document"], prose) ||
			!strings.Contains(held[plain+" issue"], prose) {
			t.Fatalf("control, index row %s: the reranker got %+v, want each issue and its spec with the text of the plan task", row, sent)
		}
		for item, text := range held {
			if strings.Contains(text, producer) || strings.Contains(text, privateTask) {
				t.Errorf("index row %s: the reranker got a plan binding to an issue its caller may not read, of %s: %s", row, item, text)
			}
		}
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
		createSearchIssue(t, world.handler, "WING", title, "Bird survey.")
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
			project: "WING", text: "ringed", viewer: fixedRelatedViewer(everyProjectViewer),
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
	slices.Reverse(want[:50])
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
	found, err := find(t.Context(), words)
	if err != nil || len(found.Hits) != searchDefaultLimit || calls != 7 {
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
		createSearchIssue(t, world.handler, "WING", fmt.Sprintf("Reference %d to %s", n, world.issue), "Bird census.")
	}
	named, _ := read(path + "?q=" + world.issue)
	if len(named) < 4 || calls != 8 || named[0] != world.issue {
		t.Errorf("the issue %s, which the query names, does not stand first: %v", world.issue, named)
	}
	pair := createInteractionIssue(t, world.handler, "TAIL", "Osprey", "Osprey: the bankside passage.")
	answer := searchResponse(t, world.handler, "q=osprey&project=TAIL")
	if calls != 9 || len(answer.Results) != 2 || answer.Results[0].ID != pair.Key || answer.Results[1].ID != pair.PrimaryArtifactID ||
		answer.Results[0].Snippet != answer.Results[1].Snippet || !strings.Contains(answer.Results[0].Snippet, "bankside") {
		t.Fatalf("expected the issue immediately above its passage: %+v", answer.Results)
	}
}

func TestSearchRerankLeavesTheNamedIssuesFirst(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	const words = "quillfeather lantern rota"
	host := createInteractionIssue(t, handler, "NAMES", "Weekly crew log", "Nothing of note.").Key
	for range 4 {
		searchComment(t, handler, host, "alice", words+", "+words+".")
	}
	second := createSearchIssue(t, handler, "NAMES", "Harbour ledger", "Nothing of note.")
	first := createSearchIssue(t, handler, "NAMES", "Tide tables", "Nothing of note.")
	titled := createSearchIssue(t, handler, "NAMES", "Quillfeather lantern rota", "Nothing of note.")
	target := "/api/v1/search?" + url.Values{"q": {first + " " + second + " " + words}}.Encode()
	for reader, search := range map[string]func() *httptest.ResponseRecorder{
		"a person": func() *httptest.ResponseRecorder { return serveSearch(handler, searchAs(target, "alice", "")) },
		"an agent": func() *httptest.ResponseRecorder { return sessionRequest(t, handler, http.MethodGet, target, nil) },
	} {
		served.deps.SearchReranking = SearchReranking{}
		fused := searchRowsOf(decodeBody[displaymodel.SearchResponse](t, search()))
		if len(fused) < 7 || !slices.Equal(fused[:2], []string{"issue " + first, "issue " + second}) || !slices.Contains(fused[2:], "issue "+titled) {
			t.Fatalf("%s: with no reranker the page is %v; want %s and %s, which the query names, then at least %s and four comments", reader, fused, first, second, titled)
		}
		served.deps.SearchReranking = SearchReranking{Timeout: time.Second, Client: rerankForTest(reverseRerank)}
		answer := decodeBody[displaymodel.SearchResponse](t, search())
		want := slices.Clone(fused)
		slices.Reverse(want[2:])
		if got := searchRowsOf(answer); answer.RerankFallback != "" || !slices.Equal(got, want) {
			t.Errorf("%s: the page is %v (fallback %q); want %v, the named issues in their order and then the reranker's", reader, got, answer.RerankFallback, want)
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

func TestASearchWhosePageStartsAfterItsLastHitReranksNothing(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "PASTPAGE", "Mariner charts", "Tide tables for the mariner.")
	calls := 0
	served.deps.SearchReranking = SearchReranking{Timeout: time.Minute, Client: rerankForTest(func(ctx context.Context, q string, inputs []rerank.Input) ([]int, error) {
		calls++
		return reverseRerank(ctx, q, inputs)
	})}
	read := func(t *testing.T, target string, wantCalls int, want []string) displaymodel.SearchResponse {
		t.Helper()
		calls = 0
		response := serveSearch(handler, searchAs(target, "alice", ""))
		id := searchIDOf(t, target, response)
		answer := decodeBody[displaymodel.SearchResponse](t, response)
		if answer.RerankFallback != "" || calls != wantCalls {
			t.Fatalf("%s answered fallback %q after %d reranker calls, want no fallback and %d calls", target, answer.RerankFallback, calls, wantCalls)
		}
		served.detached.Wait()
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
