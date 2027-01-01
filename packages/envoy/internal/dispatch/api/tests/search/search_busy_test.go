//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type heldSearchEmbedder struct {
	apitest.FakeEmbedder
	entered chan string
	release chan struct{}
	pass    string
	gates   map[string]chan struct{}
}

func (e *heldSearchEmbedder) Embed(ctx context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if kind == embed.InputQuery {
		select {
		case e.entered <- texts[0]:
		default:
			select {
			case e.entered <- texts[0]:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if texts[0] != e.pass {
			release := e.release
			if gate, ok := e.gates[texts[0]]; ok {
				release = gate
			}
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return e.FakeEmbedder.Embed(ctx, texts, kind)
}

func newHeldSearchEmbedder() *heldSearchEmbedder {
	return &heldSearchEmbedder{
		FakeEmbedder: apitest.FakeEmbedder{Vectors: map[string][]float32{"sextant": apitest.QueryVector()}},
		entered:      make(chan string, 64),
		release:      make(chan struct{}),
	}
}

func requireEntered(t *testing.T, e *heldSearchEmbedder, what, want string) {
	t.Helper()
	for range queryEmbeddingCalls {
		if text := testwait.Receive(t, what+": a call of the embedding of "+want+" to start", e.entered); text != want {
			t.Fatalf("%s: the embedder was asked for %q, want %q", what, text, want)
		}
	}
}

func startHeldSearches(t *testing.T, handler http.Handler, e *heldSearchEmbedder, held chan *httptest.ResponseRecorder) {
	t.Helper()
	for range 4 {
		go func() { held <- apitest.SearchRequest(t, handler, "q=sextant") }()
	}
	deadline := testwait.Context(t).Done()
	for range 4 * queryEmbeddingCalls {
		select {
		case text := <-e.entered:
			if text != "sextant" {
				t.Fatalf("the embedder was asked for %q, want the held searches' sextant", text)
			}
		case response := <-held:
			t.Fatalf("a search meant to hold a slot answered %d %s", response.Code, response.Body)
		case <-deadline:
			t.Fatal("four searches did not reach the embedder before the test binary's deadline")
		}
	}
}

func requireBusy(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	code, text := testserver.RefusalOf(t, response)
	if response.Code != http.StatusServiceUnavailable || code != "SEARCH_BUSY" || response.Header().Get("Retry-After") != "1" {
		t.Fatalf("%s answered %d Retry-After=%q %s, want 503 SEARCH_BUSY with Retry-After: 1",
			what, response.Code, response.Header().Get("Retry-After"), response.Body)
	}
	if !strings.Contains(text, "its result is unknown") {
		t.Errorf("%s refused with %q, want it to say the result is unknown, so no caller reads it as no hits", what, text)
	}
	if strings.Contains(strings.ToLower(text), "try again") {
		t.Errorf("%s refused with %q, want no advice to try again: a refusal every caller repeats multiplies the load that caused it", what, text)
	}
}

const busySlotWait = 50 * time.Millisecond

func holdEverySlot(t *testing.T, srv *api.ServerForTest) (release func()) {
	t.Helper()
	slots := core.MeaningSlotsSharedOfForTest(api.ServerMeaningSearchSlotsForTest(srv))
	if err := slots.Acquire(t.Context(), core.DefaultMeaningSlots); err != nil {
		t.Fatalf("hold every meaning slot: %v", err)
	}
	release = sync.OnceFunc(func() { slots.Release(core.DefaultMeaningSlots) })
	testcleanup.Add(t, release)
	return release
}

func newPassingSearchEmbedder() *heldSearchEmbedder {
	e := newHeldSearchEmbedder()
	close(e.release)
	return e
}

func requireNoEmbedding(t *testing.T, e *heldSearchEmbedder, what, words string) {
	t.Helper()
	for {
		select {
		case text := <-e.entered:
			if text == words {
				t.Fatalf("%s: the embedder was asked for %q without a meaning slot", what, text)
			}
		default:
			return
		}
	}
}

func requireEmbedded(t *testing.T, e *heldSearchEmbedder, what, words string) {
	t.Helper()
	for seen := 0; seen < queryEmbeddingCalls; {
		if testwait.Receive(t, what+": a call of the embedding of "+words+" to start", e.entered) == words {
			seen++
		}
	}
}

func requireKeywordBusyRecord(t *testing.T, srv *api.ServerForTest, database *store.Store, what, id, wantStatus string) {
	t.Helper()
	api.ServerDetachedForTest(srv).Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", id)
	if record.Shape != searchkit.SearchShapeKeywordBusyForTest || record.Status != wantStatus || record.FallbackReason != nil ||
		record.Embedder != nil || record.EmbedUS != nil {
		t.Errorf("%s: record shape=%q status=%q fallback=%q embedder=%v embed_us=%v, want shape %q, status %q, no fallback reason and no embedding",
			what, record.Shape, record.Status, core.DerefForTest(record.FallbackReason), record.Embedder, record.EmbedUS, searchkit.SearchShapeKeywordBusyForTest, wantStatus)
	}
	var waited *searchkit.SearchStepForTest
	for i := range record.Steps {
		if record.Steps[i].Name == searchkit.SearchStepMeaningSlotForTest {
			waited = &record.Steps[i]
		}
		if record.Steps[i].Name == searchkit.SearchStepEmbedForTest {
			t.Errorf("%s: the record lists an embedding step %+v for a search that had no slot", what, record.Steps[i])
		}
	}
	if wait := api.ServerMeaningSlotWaitBoundForTest(srv); waited == nil || waited.Outcome != core.SearchOutcomeTimedOutForTest || time.Duration(waited.US)*time.Microsecond < wait {
		t.Errorf("%s: the meaning_slot step is %+v, want one that timed out after at least %s (steps %v)",
			what, waited, wait, searchStepNames(record.Steps))
	}
}

func TestSearchWithEverySlotHeldAnswersByKeywordsMarkedKeywordOnly(t *testing.T) {
	t.Parallel()
	e := newPassingSearchEmbedder()
	handler, database, _, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: e, SlotWait: busySlotWait},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "BUSY", "Sextant calibration", "The sextant drifts by a degree.")
	testserver.AwaitBackgroundWrites(t, srv)
	release := holdEverySlot(t, srv)

	for _, path := range []string{"/api/v1/search", "/api/v2/search-results"} {
		started := time.Now()
		response := apitest.ServeSearch(handler, apitest.SearchAs(path+"?q=sextant", "alice", ""))
		took := time.Since(started)
		if response.Code != http.StatusOK {
			t.Fatalf("%s answered %d Retry-After=%q %s, want 200 with its keyword hits", path, response.Code, response.Header().Get("Retry-After"), response.Body)
		}
		id := apitest.SearchIDOf(t, path, response)
		answer := apitest.DecodeBody[struct {
			Results  []displaymodel.SearchResult `json:"results"`
			Items    []displaymodel.SearchResult `json:"items"`
			Degraded string                      `json:"degraded"`
		}](t, response)
		if answer.Degraded != contracts.SearchDegradedEmbedderUnavailable {
			t.Errorf("%s answered degraded %q, want %q, which released clients print as keyword-only", path, answer.Degraded, contracts.SearchDegradedEmbedderUnavailable)
		}
		hits := append(answer.Results, answer.Items...)
		if !slices.ContainsFunc(hits, func(r displaymodel.SearchResult) bool { return r.Kind == "issue" && r.ID == issue.Key }) {
			t.Errorf("%s answered %+v, want the keyword hit %s", path, hits, issue.Key)
		}
		if took < busySlotWait {
			t.Errorf("%s answered in %s, want it to wait %s in line for a slot first", path, took, busySlotWait)
		}
		requireNoEmbedding(t, e, path, "sextant")
		requireKeywordBusyRecord(t, srv, database, path, id, core.SearchOutcomeOKForTest)
	}

	keywordsOnly := apitest.SearchRequest(t, handler, "q=sextant&keywords_only=true")
	keywordsOnlyID := apitest.SearchIDOf(t, "the keyword-only search", keywordsOnly)
	if answer := apitest.DecodeBody[displaymodel.SearchResponse](t, keywordsOnly); answer.Degraded != "" {
		t.Errorf("a keyword-only search answered degraded %q, want none: it asked for the words alone", answer.Degraded)
	}
	api.ServerDetachedForTest(srv).Wait()
	if record := oneSearchRecord(t, database, "id = $1::uuid", keywordsOnlyID); record.Shape != searchkit.SearchShapeKeywordForTest ||
		slices.Contains(searchStepNames(record.Steps), searchkit.SearchStepMeaningSlotForTest) {
		t.Errorf("the keyword-only search's record has shape %q and steps %v, want shape %q and no %s step: it takes no meaning slot",
			record.Shape, searchStepNames(record.Steps), searchkit.SearchShapeKeywordForTest, searchkit.SearchStepMeaningSlotForTest)
	}

	stageDeadline, endStage := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer endStage()
	local := api.ServerRelatedMeaningStageForTest(srv, stageDeadline, nil, "", "astrolabe", nil, apitest.EveryProjectViewer, nil, nil, false)
	if searchkit.RelatedStageReasonForTest(&local) != searchkit.RelatedReasonMeaningTimeoutForTest {
		t.Errorf("related stage returned %q with all four slots held until its deadline, want %q", searchkit.RelatedStageReasonForTest(&local), searchkit.RelatedReasonMeaningTimeoutForTest)
	}
	legDeadline, endLeg := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer endLeg()
	if _, crossErr := api.ServerRelatedOtherProjectsForTest(srv, legDeadline, apitest.QueryVector(), "ACME", e.Identity(), apitest.EveryProjectViewer, nil); !errors.Is(crossErr, context.DeadlineExceeded) {
		t.Errorf("cross-project related search returned %v with all four slots held until its deadline, want the deadline's end", crossErr)
	}
	requireNoEmbedding(t, e, "the related checks", "astrolabe")

	release()
	answer := apitest.SearchResponse(t, handler, "q=sextant")
	if answer.Degraded != "" {
		t.Errorf("with the slots given back, a search answered degraded %q, want a meaning search", answer.Degraded)
	}
	requireEmbedded(t, e, "a search once the slots were given back", "sextant")
	requireMeaningSlotsFree(t, srv, "every search had answered")
}

// With all four meaning slots held, a search whose keyword statement finds nothing answers 503
// SEARCH_BUSY with Retry-After: 1, not an empty page: its meaning half never ran, so an empty
// page would read as "nothing matches" when the search does not know. Its record names the
// keyword-busy shape and the wait that ran out. The refusal keys on that wait and not on the
// answer's degraded, which a busy search shares with an embedder failure: the same search on a
// server with no embedder, whose keyword half finds nothing just as well, answers its empty page
// marked embedder_unavailable.
func TestSearchWithEverySlotHeldAndNoKeywordHitIsBusyNotEmpty(t *testing.T) {
	t.Parallel()
	e := newPassingSearchEmbedder()
	handler, database, _, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: e, SlotWait: busySlotWait},
	})
	apitest.CreateInteractionIssue(t, handler, "EMPTY", "Lighthouse roster", "The keeper logs the tide.")
	testserver.AwaitBackgroundWrites(t, srv)
	holdEverySlot(t, srv)
	for _, path := range []string{"/api/v1/search", "/api/v2/search-results"} {
		response := apitest.ServeSearch(handler, apitest.SearchAs(path+"?q=astrolabe", "alice", ""))
		requireBusy(t, path, response)
		requireNoEmbedding(t, e, path, "astrolabe")
		api.ServerDetachedForTest(srv).Wait()
		record := oneSearchRecord(t, database, "words = 'astrolabe' and source = $1", path)
		requireKeywordBusyRecord(t, srv, database, path, record.ID, searchkit.SearchOutcomeFailedForTest)
	}

	unembedded, _, _, plain := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateInteractionIssue(t, unembedded, "EMPTY", "Lighthouse roster", "The keeper logs the tide.")
	testserver.AwaitBackgroundWrites(t, plain)
	for _, path := range []string{"/api/v1/search", "/api/v2/search-results"} {
		response := apitest.ServeSearch(unembedded, apitest.SearchAs(path+"?q=astrolabe", "alice", ""))
		if response.Code != http.StatusOK {
			t.Fatalf("%s with no embedder answered %d %s, want 200 with an empty page: only a busy search refuses SEARCH_BUSY", path, response.Code, response.Body)
		}
		answer := apitest.DecodeBody[struct {
			Results  []displaymodel.SearchResult `json:"results"`
			Items    []displaymodel.SearchResult `json:"items"`
			Degraded string                      `json:"degraded"`
		}](t, response)
		if hits := append(answer.Results, answer.Items...); len(hits) != 0 || answer.Degraded != contracts.SearchDegradedEmbedderUnavailable {
			t.Errorf("%s with no embedder answered %+v degraded %q, want no hits marked %q", path, hits, answer.Degraded, contracts.SearchDegradedEmbedderUnavailable)
		}
	}
}

// A search waiting in line for a meaning slot takes one that comes free within its wait, and
// searches by meaning: its answer is not marked, and its record lists the wait, ok, before the
// embedding, and names the unscoped meaning shape, searchShapeMeaningEvery, the shape of a search
// naming no project, filter or cut (meaningStatementFor). Its server waits pastTheRun, so the row
// does not race the wait to give the slot back.
func TestSearchWaitingForASlotTakesOneThatComesFree(t *testing.T) {
	t.Parallel()
	e := newPassingSearchEmbedder()
	handler, database, _, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: e, SlotWait: apitest.PastTheRun},
	})
	apitest.CreateInteractionIssue(t, handler, "FREE", "Sextant calibration", "The sextant drifts by a degree.")
	testserver.AwaitBackgroundWrites(t, srv)
	slots := core.MeaningSlotsSharedOfForTest(api.ServerMeaningSearchSlotsForTest(srv))
	if err := slots.Acquire(t.Context(), core.DefaultMeaningSlots); err != nil {
		t.Fatalf("hold every meaning slot: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=sextant", "alice", ""))
	}()
	apitest.WaitUntil(t, "the search to wait in line for a slot", func() bool { return placeIsQueued(slots) })
	requireNoEmbedding(t, e, "a search waiting in line", "sextant")
	slots.Release(1)
	requireEmbedded(t, e, "the search once a slot came free", "sextant")
	response := testwait.Receive(t, "the search that took the freed slot", answered)
	id := apitest.SearchIDOf(t, "the search that took the freed slot", response)
	if answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response); answer.Degraded != "" {
		t.Errorf("the search that took a freed slot answered degraded %q, want a meaning search", answer.Degraded)
	}
	api.ServerDetachedForTest(srv).Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", id)
	names := searchStepNames(record.Steps)
	slot, embed := slices.Index(names, searchkit.SearchStepMeaningSlotForTest), slices.Index(names, searchkit.SearchStepEmbedForTest)
	if slot < 0 || embed < slot || record.Steps[slot].Outcome != core.SearchOutcomeOKForTest || record.Shape != searchkit.SearchShapeMeaningEveryForTest {
		t.Errorf("the record's steps are %+v and its shape %q, want a meaning_slot step ended ok before the embedding, and the shape %q",
			record.Steps, record.Shape, searchkit.SearchShapeMeaningEveryForTest)
	}
	slots.Release(core.DefaultMeaningSlots - 1)
	requireMeaningSlotsFree(t, srv, "the search that took the freed slot had answered and the test gave back its three")
}

func TestTheConfiguredMeaningSlotsAreSharedAndOneIsLeftToSearches(t *testing.T) {
	t.Parallel()
	for _, slots := range []int{core.MinMeaningSlots, core.DefaultMeaningSlots + 2} {
		t.Run(strconv.Itoa(slots), func(t *testing.T) {
			t.Parallel()
			e := newPassingSearchEmbedder()
			hold := make(chan struct{})
			e.gates = map[string]chan struct{}{"astrolabe": hold}
			handler, _, _, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: e, MeaningSlots: slots, SlotWait: busySlotWait})
			apitest.CreateInteractionIssue(t, handler, "CONF", "Sextant calibration", "The sextant drifts by a degree.")
			testserver.AwaitBackgroundWrites(t, srv)
			release := sync.OnceFunc(func() { close(hold) })
			testcleanup.Add(t, release)
			take := func(within time.Duration) (searchkit.RelatedMeaningSlotForTest, error) {
				ctx, cancel := context.WithTimeout(t.Context(), within)
				defer cancel()
				check := *searchkit.NewRelatedMeaningSlotForTest(core.RelatedMeaningSlotFieldsForTest{Slots: api.ServerMeaningSearchSlotsForTest(srv)})
				return check, searchkit.RelatedMeaningSlotTakeForTest(&check, ctx)
			}
			for n := range slots - 1 {
				if _, err := take(5 * time.Second); err != nil {
					t.Fatalf("with %d slots, related check %d took none: %v", slots, n+1, err)
				}
			}
			if _, err := take(busySlotWait); !errors.Is(err, searchkit.ErrMeaningSlotWaitForTest) {
				t.Fatalf("with %d slots, related check %d answered %v, want it to wait: the last slot is the searches'", slots, slots, err)
			}
			held := make(chan *httptest.ResponseRecorder, 1)
			go func() { held <- apitest.SearchRequest(t, handler, "q=astrolabe") }()
			requireEmbedded(t, e, "the search on the last slot", "astrolabe")
			if answer := apitest.SearchResponse(t, handler, "q=sextant"); answer.Degraded != contracts.SearchDegradedEmbedderUnavailable {
				t.Errorf("with all %d slots held, a search answered degraded %q, want %q", slots, answer.Degraded, contracts.SearchDegradedEmbedderUnavailable)
			}
			requireNoEmbedding(t, e, "a search with every slot held", "sextant")
			release()
			if response := testwait.Receive(t, "the search on the last slot", held); response.Code != http.StatusOK {
				t.Errorf("the search on the last slot answered %d %s, want 200", response.Code, response.Body)
			}
		})
	}
}

func TestTheSearchRouteDescribesTheConfiguredMeaningSlots(t *testing.T) {
	t.Parallel()
	described := func(slots int) string {
		served := &api.ServerForTest{Server: &core.Server{}}
		(*api.ServerDepsForTest(served)).MeaningSlots = slots
		at := slices.IndexFunc(api.ServerRoutesForTest(served), func(route core.ApiRoute) bool {
			return route.Method == http.MethodGet && route.Pattern == "/api/v1/search"
		})
		return api.ServerRoutesForTest(served)[at].Description
	}
	unset := described(0)
	if described(core.DefaultMeaningSlots) != unset {
		t.Errorf("GET /api/v1/search describes %d configured slots otherwise than the default", core.DefaultMeaningSlots)
	}
	if described(core.DefaultMeaningSlots+3) == unset {
		t.Errorf("GET /api/v1/search describes %d configured slots as it describes the default %d", core.DefaultMeaningSlots+3, core.DefaultMeaningSlots)
	}
}

// A search whose client goes away while it waits in line for a slot leaves the line holding
// nothing, and runs no statement: once the test gives its own slots back, every slot is free. Its
// server waits pastTheRun, so the search answers before the test binary's deadline only because
// its client left, and the line it leaves is empty once it has answered.
func TestSearchWhoseClientLeavesWhileWaitingHoldsNoSlot(t *testing.T) {
	t.Parallel()
	e := newPassingSearchEmbedder()
	handler, _, _, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: e, SlotWait: apitest.PastTheRun},
	})
	slots := core.MeaningSlotsSharedOfForTest(api.ServerMeaningSearchSlotsForTest(srv))
	release := holdEverySlot(t, srv)
	client, leave := context.WithCancel(t.Context())
	defer leave()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q=sextant", "alice", "").WithContext(client))
	}()
	apitest.WaitUntil(t, "the search to wait in line for a slot", func() bool { return placeIsQueued(slots) })
	leave()
	testwait.Receive(t, "the search whose client left, whose wait for a slot runs past the test binary's deadline", answered)
	if placeIsQueued(slots) {
		t.Error("the search whose client left answered, and something still waits in line for a slot, want the line empty")
	}
	requireNoEmbedding(t, e, "a search whose client left", "sextant")
	release()
	requireMeaningSlotsFree(t, srv, "the search whose client left had answered")
}

// The related-item check's meaning stage holds a slot for its embedding and gives it back while
// stage 1 still picks the terms. Once they are picked it waits, through an admission of its own,
// for a slot while four searches hold them all, and runs its meaning statement once one of the
// searches gives its slot back. The four searches keep their slots until the test releases their
// embeddings, since the test server's budget for an embedding lies past the run, and each answers
// by meaning.
func TestRelatedCheckHoldsNoSlotWhileItsTermsWait(t *testing.T) {
	t.Parallel()
	e := newHeldSearchEmbedder()
	e.pass = "astrolabe"
	handler, _, _, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: e},
		Clock:             clocktest.Held(),
	})
	apitest.CreateSuggestionProject(t, handler, "SLOT")
	slots := core.MeaningSlotsSharedOfForTest(api.ServerMeaningSearchSlotsForTest(srv))
	pick := searchkit.NewRelatedPickForTest(searchkit.RelatedPickFieldsForTest{Ready: make(chan struct{}), Matched: make(chan struct{})})
	answered := make(chan searchkit.RelatedStageForTest, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		answered <- api.ServerRelatedMeaningStageForTest(srv, core.WithHeldViewerForTest(t.Context(), apitest.EveryProjectViewer), nil, "SLOT", "astrolabe", nil, apitest.EveryProjectViewer, pick, nil, false)
	}()
	releaseAll := sync.OnceFunc(func() { close(e.release) })
	testcleanup.Add(t, func() { <-stopped })
	testcleanup.Add(t, releaseAll)
	requireEntered(t, e, "the stage's embedding", "astrolabe")

	if err := slots.Acquire(testwait.Context(t), 4); err != nil {
		t.Fatalf("the meaning stage kept its slot while it waited for the terms: %v", err)
	}
	slots.Release(4)
	held := make(chan *httptest.ResponseRecorder, 4)
	startHeldSearches(t, handler, e, held)

	(*searchkit.RelatedPickTermsForTest(pick)) = searchkit.RelatedTermsForTest{Terms: []searchkit.RelatedTermForTest{{Lexeme: "astrolabe", IDF: 1}}, TSQuery: "'astrolabe'"}
	close(searchkit.RelatedPickReadyForTest(pick))
	searchkit.RelatedPickFoundForTest(pick, searchkit.RelatedMatchesForTest{}, nil)
	apitest.WaitUntil(t, "the stage to take its internal place, or to answer", func() bool {
		if len(answered) > 0 {
			return true
		}
		return !allPlacesFree(core.MeaningSlotsRelatedWorkOfForTest(api.ServerMeaningSearchSlotsForTest(srv)), core.DefaultMeaningSlots-1)
	})
	select {
	case stage := <-answered:
		t.Fatalf("with all four slots held, the stage answered reason %q instead of waiting for a slot", searchkit.RelatedStageReasonForTest(&stage))
	default:
	}
	select {
	case e.release <- struct{}{}:
	case <-testwait.Context(t).Done():
		t.Fatal("no held search took the release of one embedding before the test binary's deadline")
	}
	if stage := testwait.Receive(t, "the stage to answer once a slot came free", answered); searchkit.RelatedStageReasonForTest(&stage) != "" {
		t.Errorf("once a slot came free, the stage answered reason %q, want its meaning statement's answer", searchkit.RelatedStageReasonForTest(&stage))
	}
	releaseAll()
	for range 4 {
		response := testwait.Receive(t, "a held search to answer once released", held)
		if response.Code != http.StatusOK {
			t.Fatalf("a held search answered %d %s, want 200", response.Code, response.Body)
		}
		if degraded := apitest.DecodeBody[displaymodel.SearchResponse](t, response).Degraded; degraded != "" {
			t.Errorf("a held search answered degraded %q, want it to have waited for its embedding under its slot until the test released it", degraded)
		}
	}
	requireMeaningSlotsFree(t, srv, "every search and the stage had answered")
}

// One document edit's five new questions share the internal places: three meaning stages run at
// once, an interactive search still takes the fourth slot, and the other two stages wait for a
// place, so all five search by meaning. Each query embedding sends queryEmbeddingCalls calls under
// its one slot or place, so three stages in the embedder are three questions with that many calls
// each, and the search's calls come next. The held clock keeps their allowances live: this test
// checks place ownership and ordering, not allowance expiration. The checks run on the test's
// context, which ends before the cleanups join them, so a stage left waiting for a place ends
// there rather than holding the cleanup past the test binary's deadline.
func TestDecisionBlockChecksLeaveASlotForSearch(t *testing.T) {
	t.Parallel()
	e := newHeldSearchEmbedder()
	handler, _, _, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: e},
		Clock:             clocktest.Held(),
	})
	apitest.CreateSuggestionProject(t, handler, "FANO")
	document := testserver.CreateProjectDocument(t, handler, "FANO", "plan.md", "# Plan\n\nLedger notes for the quarter.\n")
	releaseAll := sync.OnceFunc(func() { close(e.release) })
	blocks := []docs.AddedAskBlock{
		{ID: "rounding", Question: "Should ledger totals round down?"},
		{ID: "window", Question: "Which ledger window closes the quarter?"},
		{ID: "owner", Question: "Who owns the ledger export?"},
		{ID: "format", Question: "Which format does the ledger export use?"},
		{ID: "audit", Question: "When does the ledger audit run?"},
	}
	questions := map[string]bool{}
	for _, block := range blocks {
		questions[block.Question] = true
	}
	checked := make(chan []displaymodel.DecisionBlockCheck, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		checked <- api.ServerDecisionBlockChecksForTest(srv, core.WithRequestViewerForTest(t.Context(), model.BrowserActor("alice")), model.Artifact{ID: document.ID, Project: "FANO"}, blocks,
			model.Actor{Kind: "user", ID: "alice"}, api.ServerClockForTest(srv).Now(), func(ctx context.Context) (model.Viewer, error) {
				return api.ServerViewerOfForTest(srv, ctx, model.BrowserActor("alice"))
			})
	}()
	testcleanup.Add(t, func() { <-finished })
	testcleanup.Add(t, releaseAll)
	running := map[string]int{}
	for range 3 * queryEmbeddingCalls {
		text := testwait.Receive(t, "three of the edit's questions to reach the embedder", e.entered)
		if !questions[text] {
			t.Fatalf("the embedder was asked for %q, want one of the edit's questions", text)
		}
		running[text]++
	}
	if len(running) != 3 || slices.ContainsFunc(slices.Collect(maps.Values(running)), func(calls int) bool { return calls != queryEmbeddingCalls }) {
		t.Fatalf("the edit's questions in the embedder sent %v calls, want three questions of %d calls each, one stage in each of the three internal places", running, queryEmbeddingCalls)
	}
	searched := make(chan *httptest.ResponseRecorder, 1)
	go func() { searched <- apitest.SearchRequest(t, handler, "q=sextant") }()
	for range queryEmbeddingCalls {
		select {
		case text := <-e.entered:
			if text != "sextant" {
				t.Fatalf("a fourth question's meaning stage (%q) took the slot an interactive search needs", text)
			}
		case response := <-searched:
			t.Fatalf("with three of one edit's questions in the embedder, an interactive search answered %d %s instead of running",
				response.Code, response.Body)
		case <-testwait.Context(t).Done():
			t.Fatal("with three of one edit's questions in the embedder, an interactive search did not reach the embedder before the test binary's deadline")
		}
	}
	releaseAll()
	if response := testwait.Receive(t, "the interactive search to answer once released", searched); response.Code != http.StatusOK {
		t.Fatalf("the interactive search answered %d %s once released, want 200", response.Code, response.Body)
	}
	checks := testwait.Receive(t, "the edit's checks to answer", checked)
	for _, check := range checks {
		if check.Suggestions == nil || check.Suggestions.Search != searchkit.RelatedMeaningAndKeywordsForTest {
			t.Errorf("block %s answered %+v, want a search by meaning and keywords: its stage should wait for a place within its allowance",
				check.BlockID, check.Suggestions)
		}
	}
}

const relatedLegQuestion = "astrolabe"

func pickedRelatedTerms() *searchkit.RelatedPickForTest {
	pick := searchkit.NewRelatedPickForTest(searchkit.RelatedPickFieldsForTest{
		Ready:   make(chan struct{}),
		Matched: make(chan struct{}),
		Terms:   searchkit.RelatedTermsForTest{Terms: []searchkit.RelatedTermForTest{{Lexeme: relatedLegQuestion, IDF: 1}}, TSQuery: "'" + relatedLegQuestion + "'"},
	})
	close(searchkit.RelatedPickReadyForTest(pick))
	searchkit.RelatedPickFoundForTest(pick, searchkit.RelatedMatchesForTest{}, nil)
	return pick
}

func concurrentReads(t *testing.T, ctx context.Context) (stage, leg context.Context) {
	t.Helper()
	stage, err := poolguard.ForConcurrentRead(ctx)
	if err != nil {
		t.Fatalf("mark the stage's read: %v", err)
	}
	leg, err = poolguard.ForConcurrentRead(ctx)
	if err != nil {
		t.Fatalf("mark the leg's read: %v", err)
	}
	return stage, leg
}

func placeIsQueued(places *semaphore.Weighted) bool {
	return !places.TryAcquire(0)
}

func allPlacesFree(places *semaphore.Weighted, capacity int64) bool {
	if !places.TryAcquire(capacity) {
		return false
	}
	places.Release(capacity)
	return true
}

func requireMeaningSlotsFree(t *testing.T, srv *api.ServerForTest, after string) {
	t.Helper()
	slots := api.ServerMeaningSearchSlotsForTest(srv)
	if !allPlacesFree(core.MeaningSlotsSharedForTest(&slots), core.DefaultMeaningSlots) {
		t.Fatalf("a meaning slot was still held once %s", after)
	}
	if !allPlacesFree(core.MeaningSlotsRelatedWorkForTest(&slots), core.DefaultMeaningSlots-1) {
		t.Fatalf("a related place was still held once %s", after)
	}
}

func requireStoredRelatedLegDrop(t *testing.T, srv *api.ServerForTest, database *store.Store, project string, outcome *asks.CrossProject, wantReason string) {
	t.Helper()
	source := apitest.SeedRelatedTitles(t, database, project, []string{"Ledger close checklist"})[0]
	searchkit.ServerRecordRelatedCheckForTest(srv.Server, t.Context(),
		*searchkit.NewSuggestionSourceForTest(core.SuggestionSourceFieldsForTest{Kind: "issue", IssueKey: source, Actor: model.Actor{Kind: "user", ID: "alice"}}),
		&displaymodel.Suggestions{
			Outcome: searchkit.RelatedNoneForTest, Search: searchkit.RelatedMeaningAndKeywordsForTest, Related: []displaymodel.WriteSuggestion{},
		},
		project, []string{}, outcome,
	)
	var took *int
	var dropped *bool
	var reason *string
	if err := database.Pool.QueryRow(t.Context(), `
		select cross_project_ms, cross_project_dropped, cross_project_drop_reason
		  from related_checks where source_issue_key = $1`, source).Scan(&took, &dropped, &reason); err != nil {
		t.Fatalf("read the check's stored cross-project outcome: %v", err)
	}
	if took == nil || *took <= 0 || dropped == nil || !*dropped || reason == nil || *reason != wantReason {
		t.Errorf("the check's stored cross-project outcome is time=%v dropped=%v reason=%v, want a positive time, dropped=true and reason=%q",
			took, dropped, reason, wantReason)
	}
}

func TestRelatedLegQueuedBehindLaterQuestionsSaysItWaitedForASlot(t *testing.T) {
	t.Parallel()
	embedding := make(chan struct{})
	e := newHeldSearchEmbedder()
	e.gates = map[string]chan struct{}{relatedLegQuestion: embedding}
	handler, database, _, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: e},
	})
	apitest.CreateSuggestionProject(t, handler, "QUEUE")
	places := core.MeaningSlotsRelatedWorkOfForTest(api.ServerMeaningSearchSlotsForTest(srv))
	if err := places.Acquire(t.Context(), 2); err != nil {
		t.Fatalf("hold two internal places for the earlier questions: %v", err)
	}
	meaning, endMeaning := context.WithCancel(core.WithHeldViewerForTest(t.Context(), apitest.EveryProjectViewer))
	defer endMeaning()
	stageRead, legRead := concurrentReads(t, meaning)
	var running sync.WaitGroup
	testcleanup.Add(t, running.Wait)
	answered := make(chan searchkit.RelatedStageForTest, 1)
	running.Go(func() {
		answered <- api.ServerRelatedMeaningStageForTest(srv, stageRead, legRead, "QUEUE", relatedLegQuestion, nil, apitest.EveryProjectViewer, pickedRelatedTerms(), nil, false)
	})
	requireEntered(t, e, "the question's embedding, in the last internal place", relatedLegQuestion)
	later := make(chan error, 1)
	running.Go(func() { later <- places.Acquire(t.Context(), 1) })
	apitest.WaitUntil(t, "the later question to wait for a place", func() bool { return placeIsQueued(places) })
	close(embedding)

	stage := testwait.Receive(t, "the question's meaning stage", answered)
	if searchkit.RelatedStageReasonForTest(&stage) != "" || searchkit.RelatedStageCrossForTest(&stage) == nil {
		t.Fatalf("the stage answered reason %q, leg started %t, want its meaning statement's answer and its leg started",
			searchkit.RelatedStageReasonForTest(&stage), searchkit.RelatedStageCrossForTest(&stage) != nil)
	}
	if err := testwait.Receive(t, "the later question's place", later); err != nil {
		t.Fatalf("the later question took no place once the stage gave its own back: %v", err)
	}
	apitest.WaitUntil(t, "the leg to wait for a place", func() bool { return placeIsQueued(places) })
	results, outcome := api.ServerAwaitCrossProjectForTest(srv, meaning, searchkit.RelatedStageCrossForTest(&stage), searchkit.RelatedStageLegForTest(&stage))
	if results != nil {
		t.Fatalf("the check took %d results from a leg that never had a slot", len(results))
	}
	endMeaning()
	if results := testwait.Receive(t, "the leg to end once the check ended it", searchkit.RelatedStageCrossForTest(&stage)); len(results) != 0 {
		t.Fatalf("the leg that never had a slot answered %d results", len(results))
	}
	places.Release(3)
	requireMeaningSlotsFree(t, srv, "the check had ended the leg and the other questions gave their places back")
	requireStoredRelatedLegDrop(t, srv, database, "QUEUE", outcome, "slot_wait")
}

func TestRelatedLegCutInItsReadSaysItsReadDidNotAnswer(t *testing.T) {
	t.Parallel()
	e := newHeldSearchEmbedder()
	e.pass = relatedLegQuestion
	handler, database, _, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		SearchTestOptions: apitest.SearchTestOptions{Embedder: e},
	})
	apitest.CreateSuggestionProject(t, handler, "READ")
	reading := make(chan struct{}, 1)
	(*api.ServerBeforeCrossProjectReadForTest(srv)) = func(ctx context.Context) error {
		reading <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	meaning, endMeaning := context.WithCancel(core.WithHeldViewerForTest(t.Context(), apitest.EveryProjectViewer))
	defer endMeaning()
	stageRead, legRead := concurrentReads(t, meaning)

	stage := api.ServerRelatedMeaningStageForTest(srv, stageRead, legRead, "READ", relatedLegQuestion, nil, apitest.EveryProjectViewer, pickedRelatedTerms(), nil, false)
	if searchkit.RelatedStageReasonForTest(&stage) != "" || searchkit.RelatedStageCrossForTest(&stage) == nil {
		t.Fatalf("the stage answered reason %q, leg started %t, want its meaning statement's answer and its leg started",
			searchkit.RelatedStageReasonForTest(&stage), searchkit.RelatedStageCrossForTest(&stage) != nil)
	}
	testwait.Receive(t, "the leg to come to its read", reading)
	if allPlacesFree(core.MeaningSlotsRelatedWorkOfForTest(api.ServerMeaningSearchSlotsForTest(srv)), core.DefaultMeaningSlots-1) {
		t.Errorf("the leg held no internal place while it read, as a statement it stands for does")
	}
	results, outcome := api.ServerAwaitCrossProjectForTest(srv, meaning, searchkit.RelatedStageCrossForTest(&stage), searchkit.RelatedStageLegForTest(&stage))
	if results != nil {
		t.Fatalf("the check took %d results from a leg whose read never answered", len(results))
	}
	endMeaning()
	testwait.Receive(t, "the leg to end once the check ended it", searchkit.RelatedStageCrossForTest(&stage))
	requireMeaningSlotsFree(t, srv, "the check had ended the leg")
	requireStoredRelatedLegDrop(t, srv, database, "READ", outcome, "grace_ended")
}
