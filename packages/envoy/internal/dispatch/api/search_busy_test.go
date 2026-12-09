package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// busyAnswerTarget is how soon a search that finds every meaning slot held answers by its keyword
// half: one keyword statement over the test's few rows, far under the 3 s the held searches hold
// their slots, so an answer within it did not wait for one.
const busyAnswerTarget = time.Second

// heldSearchEmbedder holds each query embedding until release is closed or receives a value,
// which lets one held embedding answer. entered receives each query embedding's text as it
// starts. A text equal to pass is reported on entered and answers at once, and a text gates
// names waits for its own gate instead of release.
type heldSearchEmbedder struct {
	fakeEmbedder
	entered chan string
	release chan struct{}
	pass    string
	gates   map[string]chan struct{}
}

func (e *heldSearchEmbedder) Embed(ctx context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if kind == embed.InputQuery {
		select {
		case e.entered <- texts[0]:
		case <-ctx.Done():
			return nil, ctx.Err()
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
	return e.fakeEmbedder.Embed(ctx, texts, kind)
}

// newHeldSearchEmbedder is a heldSearchEmbedder with room on entered for every embedding a test
// of this file starts, so none waits for the test to read it.
func newHeldSearchEmbedder() *heldSearchEmbedder {
	return &heldSearchEmbedder{
		fakeEmbedder: fakeEmbedder{vectors: map[string][]float32{"sextant": queryVector()}},
		entered:      make(chan string, 16),
		release:      make(chan struct{}),
	}
}

// requireEntered fails the test unless the next query embedding to start is of want.
func requireEntered(t *testing.T, e *heldSearchEmbedder, what, want string) {
	t.Helper()
	select {
	case text := <-e.entered:
		if text != want {
			t.Fatalf("%s: the embedder was asked for %q, want %q", what, text, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("%s: no embedding of %q started", what, want)
	}
}

// heldSearches is a server whose four meaning slots are each held by a search waiting in the
// embedder. held receives each held search's answer, and releaseAll lets every embedding answer,
// those held now and any later one. Each held search gives its slot back by itself at
// searchEmbedTimeout (3 s), when its embedding times out, so a test must finish within it.
// document is a project document whose text holds the held searches' word, sextant, which the
// keyword statement finds.
type heldSearches struct {
	embedder   *heldSearchEmbedder
	handler    http.Handler
	database   *store.Store
	srv        *server
	held       chan *httptest.ResponseRecorder
	releaseAll func()
	document   string
}

// holdMeaningSlots writes a project document holding sextant, starts four meaning searches of it
// and answers once each has reached the embedder.
func holdMeaningSlots(t *testing.T) heldSearches {
	t.Helper()
	e := newHeldSearchEmbedder()
	handler, database, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e})
	createSuggestionProject(t, handler, "BUSY")
	document := createProjectDocument(t, handler, "BUSY", "instruments.md", "# Instruments\n\nThe sextant needs a new mirror.\n")
	hold := heldSearches{
		embedder:   e,
		handler:    handler,
		database:   database,
		srv:        srv,
		held:       make(chan *httptest.ResponseRecorder, 5),
		releaseAll: sync.OnceFunc(func() { close(e.release) }),
		document:   document.ID,
	}
	t.Cleanup(hold.releaseAll)
	startHeldSearches(t, hold.handler, e, hold.held)
	return hold
}

// startHeldSearches starts four meaning searches, each of which answers on held, and answers
// once each has reached the embedder: through its own admission, each holds a meaning slot.
func startHeldSearches(t *testing.T, handler http.Handler, e *heldSearchEmbedder, held chan *httptest.ResponseRecorder) {
	t.Helper()
	for range 4 {
		go func() { held <- searchRequest(t, handler, "q=sextant") }()
	}
	for range 4 {
		select {
		case text := <-e.entered:
			if text != "sextant" {
				t.Fatalf("the embedder was asked for %q, want the held searches' sextant", text)
			}
		case response := <-held:
			t.Fatalf("a search meant to hold a slot answered %d %s", response.Code, response.Body)
		case <-time.After(2 * time.Second):
			t.Fatal("four searches did not reach the embedder")
		}
	}
}

// requireBusyAnswer fails the test unless response, a search sent while every meaning slot was
// held, is its keyword half's answer: 200 with no Retry-After, marked meaning_busy, holding the
// document the keyword statement finds. degraded and results are what the route answered, read
// from the shape of its version.
func requireBusyAnswer(t *testing.T, what string, response *httptest.ResponseRecorder, document, degraded string, results []model.SearchResult) {
	t.Helper()
	if degraded != contracts.SearchDegradedMeaningBusy ||
		!slices.ContainsFunc(results, func(r model.SearchResult) bool { return r.Kind == "document" && r.ID == document }) {
		t.Fatalf("%s answered degraded %q and %+v, want %q and the keyword hit, document %s",
			what, degraded, results, contracts.SearchDegradedMeaningBusy, document)
	}
	if retry := response.Header().Get("Retry-After"); retry != "" {
		t.Errorf("%s answered with Retry-After: %s, want none: it answered", what, retry)
	}
}

// requireBusyV1 is requireBusyAnswer for an answer of GET /api/v1/search.
func requireBusyV1(t *testing.T, what string, response *httptest.ResponseRecorder, document string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s answered %d Retry-After=%q %s, want 200 by its keyword half: every meaning slot was held",
			what, response.Code, response.Header().Get("Retry-After"), response.Body)
	}
	answer := decodeBody[model.SearchResponse](t, response)
	requireBusyAnswer(t, what, response, document, answer.Degraded, answer.Results)
}

// requireBusyV2 is requireBusyAnswer for an answer of GET /api/v2/search-results, and answers it.
func requireBusyV2(t *testing.T, what string, response *httptest.ResponseRecorder, document string) searchResultsV2 {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s answered %d Retry-After=%q %s, want 200 by its keyword half: every meaning slot was held",
			what, response.Code, response.Header().Get("Retry-After"), response.Body)
	}
	answer := decodeBody[searchResultsV2](t, response)
	requireBusyAnswer(t, what, response, document, answer.Degraded, answer.Items)
	return answer
}

// With four meaning searches held in the embedder, a fifth answers at once by its keyword half,
// marked meaning_busy: it starts no embedding, its answer arrives while the four still hold their
// slots, and within busyAnswerTarget. GET /api/v2/search-results answers the same, and its record
// names the shape keyword-busy and no fallback reason. The related-item check's work waits for a
// slot instead, within its own deadline. The busy answer takes no slot and gives none back: once
// every search has answered, every slot is free.
func TestSearchBusyAnswersAtOnce(t *testing.T) {
	// Not parallel: captureLog swaps the default logger.
	hold := holdMeaningSlots(t)
	type timedAnswer struct {
		response *httptest.ResponseRecorder
		took     time.Duration
	}
	fifth := make(chan timedAnswer, 1)
	go func() {
		started := time.Now()
		response := searchRequest(t, hold.handler, "q=sextant")
		fifth <- timedAnswer{response: response, took: time.Since(started)}
	}()
	select {
	case <-hold.embedder.entered:
		t.Fatal("fifth search started a meaning request instead of answering by its keyword half")
	case answer := <-fifth:
		requireBusyV1(t, "the fifth search", answer.response, hold.document)
		// None of the four has answered, so each still held its slot when the fifth answered:
		// the keyword answer is the limit's, not the end of a held search's embedding timeout.
		select {
		case response := <-hold.held:
			t.Fatalf("a held search answered %d before the busy answer was read, so the four slots were not all held", response.Code)
		default:
		}
		t.Logf("the fifth search answered by keywords in %s, target %s", answer.took, busyAnswerTarget)
		if answer.took > busyAnswerTarget {
			t.Errorf("the fifth search answered in %s, past the %s target", answer.took, busyAnswerTarget)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fifth search waited instead of answering by its keyword half")
	}
	logged := captureLog(t)
	v2Answer := requireBusyV2(t, "the v2 search", searchRequestOn(t, hold.handler, "/api/v2/search-results", "q=sextant"), hold.document)
	lines := accessLines(t, logged)
	if len(lines) != 1 || !strings.Contains(lines[0], " search_shape=keyword-busy") {
		t.Errorf("v2 busy search wrote request lines %v, want one with search_shape=keyword-busy", lines)
	}
	hold.srv.detached.wait()
	record := oneSearchRecord(t, hold.database, "id = $1::uuid", v2Answer.SearchID)
	if record.Shape != searchShapeKeywordBusy || record.FallbackReason != nil || record.Embedder != nil || record.Status != searchOutcomeOK {
		t.Errorf("the v2 busy search's record names shape %q, fallback reason %q, embedder %q and status %s; want %s, none, none and %s",
			record.Shape, deref(record.FallbackReason), deref(record.Embedder), record.Status, searchShapeKeywordBusy, searchOutcomeOK)
	}
	// Each deadline stands in for the meaning allowance its caller gives it.
	stageDeadline, endStage := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer endStage()
	local := hold.srv.relatedMeaningStage(stageDeadline, nil, "", "astrolabe", nil, nil)
	if local.reason != relatedReasonMeaningTimeout {
		t.Errorf("related stage returned %q with all four slots held until its deadline, want %q", local.reason, relatedReasonMeaningTimeout)
	}
	if warning := warningLine(logged.String(), `msg="dispatch: related-item check searches by keywords only"`); !strings.Contains(warning, "wait for a meaning-search slot") {
		t.Errorf("the stage whose deadline ended while it waited for a slot warned %q, want its error to say it waited for a meaning-search slot, "+
			"not only that its deadline ended, which a slow embedding or statement says too", warning)
	}
	select {
	case text := <-hold.embedder.entered:
		t.Errorf("with all four slots held, the related stage asked the embedder for %q without a slot", text)
	default:
	}
	legDeadline, endLeg := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer endLeg()
	if _, crossErr := hold.srv.relatedOtherProjects(legDeadline, queryVector(), "ACME", hold.embedder.Identity()); !errors.Is(crossErr, context.DeadlineExceeded) {
		t.Errorf("cross-project related search returned %v with all four slots held until its deadline, want the deadline's end", crossErr)
	}
	if response := searchRequest(t, hold.handler, "q=sextant&keywords_only=true"); response.Code != http.StatusOK {
		t.Fatalf("keyword-only search refused: %d %s", response.Code, response.Body)
	}
	hold.releaseAll()
	for range 4 {
		response := <-hold.held
		if response.Code != http.StatusOK {
			t.Fatalf("admitted search failed: %d %s", response.Code, response.Body)
		}
	}
	if response := searchRequest(t, hold.handler, "q=sextant"); response.Code != http.StatusOK {
		t.Fatalf("search slots were not released: %d %s", response.Code, response.Body)
	}
	requireMeaningSlotsFree(t, hold.srv, "every search had answered")
}

// A search that ends gives back its own slot and no other: with three searches still held, the
// next meaning search reaches the embedder, and a GET /api/v2/search-results after it answers by
// its keyword half again.
func TestSearchBusyFreesItsPlace(t *testing.T) {
	// Not parallel: the held searches give their slots back by themselves at searchEmbedTimeout,
	// so the steps below must not wait behind a loaded pool.
	hold := holdMeaningSlots(t)
	select {
	case hold.embedder.release <- struct{}{}:
	case <-time.After(2 * time.Second):
		t.Fatal("no held search took the release of one embedding")
	}
	select {
	case response := <-hold.held:
		if response.Code != http.StatusOK {
			t.Fatalf("the released search answered %d %s, want 200", response.Code, response.Body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the released search did not answer")
	}
	go func() { hold.held <- searchRequest(t, hold.handler, "q=sextant") }()
	select {
	case <-hold.embedder.entered:
	case response := <-hold.held:
		t.Fatalf("with three searches held, the next search answered %d %s instead of reaching the embedder", response.Code, response.Body)
	case <-time.After(2 * time.Second):
		t.Fatal("with three searches held, the next search did not reach the embedder")
	}
	requireBusyV2(t, "with four searches held again, a v2 search",
		searchRequestOn(t, hold.handler, "/api/v2/search-results", "q=sextant"), hold.document)
	hold.releaseAll()
	for range 4 {
		if response := <-hold.held; response.Code != http.StatusOK {
			t.Fatalf("a held search answered %d %s once released, want 200", response.Code, response.Body)
		}
	}
}

// The related-item check's meaning stage holds a slot for its embedding and gives it back while
// stage 1 still picks the terms. Once they are picked it waits, through an admission of its own,
// for a slot while four searches hold them all, and runs its meaning statement once one of the
// searches gives its slot back.
func TestRelatedCheckHoldsNoSlotWhileItsTermsWait(t *testing.T) {
	// Not parallel: the held searches give their slots back by themselves at searchEmbedTimeout.
	e := newHeldSearchEmbedder()
	e.pass = "astrolabe"
	handler, _, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e})
	createSuggestionProject(t, handler, "SLOT")
	slots := srv.meaningSearchSlots().shared
	pick := &relatedPick{ready: make(chan struct{})}
	answered := make(chan relatedStage, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		answered <- srv.relatedMeaningStage(t.Context(), nil, "SLOT", "astrolabe", pick, nil)
	}()
	releaseAll := sync.OnceFunc(func() { close(e.release) })
	// t.Context() ends before these run, which ends a stage still waiting; releaseAll runs first.
	t.Cleanup(func() { <-stopped })
	t.Cleanup(releaseAll)
	requireEntered(t, e, "the stage's embedding", "astrolabe")

	// The embedding has answered and stage 1 has picked nothing: all four slots come free only
	// once the stage gives its slot back.
	free, endFree := context.WithTimeout(t.Context(), 2*time.Second)
	defer endFree()
	if err := slots.Acquire(free, 4); err != nil {
		t.Fatalf("the meaning stage kept its slot while it waited for the terms: %v", err)
	}
	slots.Release(4)
	held := make(chan *httptest.ResponseRecorder, 4)
	startHeldSearches(t, handler, e, held)

	pick.terms = relatedTerms{Terms: []relatedTerm{{Lexeme: "astrolabe", IDF: 1}}, TSQuery: "'astrolabe'"}
	close(pick.ready)
	// The stage takes an internal place and then waits for a slot; it has no slot to run its
	// statement in, so it must not answer.
	waitUntil(t, "the stage to take its internal place, or to answer", func() bool {
		if len(answered) > 0 {
			return true
		}
		return !allPlacesFree(srv.meaningSearchSlots().relatedWork, meaningSearchLimit-1)
	})
	select {
	case stage := <-answered:
		t.Fatalf("with all four slots held, the stage answered reason %q instead of waiting for a slot", stage.reason)
	default:
	}
	select {
	case e.release <- struct{}{}:
	case <-time.After(2 * time.Second):
		t.Fatal("no held search took the release of one embedding")
	}
	select {
	case stage := <-answered:
		if stage.reason != "" {
			t.Errorf("once a slot came free, the stage answered reason %q, want its meaning statement's answer", stage.reason)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the stage did not answer once a slot came free")
	}
	releaseAll()
	for range 4 {
		if response := <-held; response.Code != http.StatusOK {
			t.Fatalf("a held search answered %d %s, want 200", response.Code, response.Body)
		}
	}
	requireMeaningSlotsFree(t, srv, "every search and the stage had answered")
}

// One document edit's five new questions share the internal places: three meaning stages run at
// once, an interactive search still takes the fourth slot, and the other two stages wait for a
// place within their meaning allowance, so all five search by meaning.
func TestDecisionBlockChecksLeaveASlotForSearch(t *testing.T) {
	// Not parallel: each check's meaning allowance runs from its start, and the steps below must
	// finish inside it.
	e := newHeldSearchEmbedder()
	handler, database, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e})
	createSuggestionProject(t, handler, "FANO")
	document := createProjectDocument(t, handler, "FANO", "plan.md", "# Plan\n\nLedger notes for the quarter.\n")
	refreshTermStats(t, database, "FANO")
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
	checked := make(chan []decisionBlockCheck, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		checked <- srv.decisionBlockChecks(context.Background(), model.Artifact{ID: document.ID, Project: "FANO"}, blocks,
			model.Actor{Kind: "user", ID: "alice"})
	}()
	t.Cleanup(func() { <-finished })
	t.Cleanup(releaseAll)
	for range 3 {
		select {
		case text := <-e.entered:
			if !questions[text] {
				t.Fatalf("the embedder was asked for %q, want one of the edit's questions", text)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("three of the edit's questions did not reach the embedder")
		}
	}
	searched := make(chan *httptest.ResponseRecorder, 1)
	go func() { searched <- searchRequest(t, handler, "q=sextant") }()
	select {
	case text := <-e.entered:
		if text != "sextant" {
			t.Fatalf("a fourth question's meaning stage (%q) took the slot an interactive search needs", text)
		}
	case response := <-searched:
		t.Fatalf("with three of one edit's questions in the embedder, an interactive search answered %d %s instead of running",
			response.Code, response.Body)
	case <-time.After(2 * time.Second):
		t.Fatal("with three of one edit's questions in the embedder, an interactive search did not reach the embedder")
	}
	releaseAll()
	select {
	case response := <-searched:
		if response.Code != http.StatusOK {
			t.Fatalf("the interactive search answered %d %s once released, want 200", response.Code, response.Body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the interactive search did not answer once released")
	}
	var checks []decisionBlockCheck
	select {
	case checks = <-checked:
	case <-time.After(10 * time.Second):
		t.Fatal("the edit's checks did not answer")
	}
	for _, check := range checks {
		if check.Suggestions == nil || check.Suggestions.Search != relatedMeaningAndKeywords {
			t.Errorf("block %s answered %+v, want a search by meaning and keywords: its stage should wait for a place within its allowance",
				check.BlockID, check.Suggestions)
		}
	}
	awaitTermStatsRefresh(t, srv, "FANO")
}

// relatedLegQuestion is the question whose cross-project leg the two cases below follow.
const relatedLegQuestion = "astrolabe"

// crossProjectDropped marks the warning a cross-project leg writes when it ends with an error and
// so offers nothing (warningLine).
const crossProjectDropped = `msg="dispatch: the related-item check offers no answered question of another project"`

// pickedRelatedTerms is a stage 1 that has already picked its terms, so a meaning stage given it
// keeps its slot from its embedding through its meaning statement.
func pickedRelatedTerms() *relatedPick {
	pick := &relatedPick{
		ready: make(chan struct{}),
		terms: relatedTerms{Terms: []relatedTerm{{Lexeme: relatedLegQuestion, IDF: 1}}, TSQuery: "'" + relatedLegQuestion + "'"},
	}
	close(pick.ready)
	return pick
}

// concurrentReads is two reads of ctx on connection marks of their own (store.ForConcurrentRead),
// as runRelatedCheck takes them for a question's meaning stage and its cross-project leg.
func concurrentReads(t *testing.T, ctx context.Context) (stage, leg context.Context) {
	t.Helper()
	stage, err := store.ForConcurrentRead(ctx)
	if err != nil {
		t.Fatalf("mark the stage's read: %v", err)
	}
	leg, err = store.ForConcurrentRead(ctx)
	if err != nil {
		t.Fatalf("mark the leg's read: %v", err)
	}
	return stage, leg
}

// placeIsQueued uses the pinned x/sync semaphore's refusal to bypass an earlier waiter,
// even when the new request asks for zero places.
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

// requireMeaningSlotsFree fails the test unless every meaning slot and every internal place is
// free; after says what has ended by then.
func requireMeaningSlotsFree(t *testing.T, srv *server, after string) {
	t.Helper()
	slots := srv.meaningSearchSlots()
	if !allPlacesFree(slots.shared, meaningSearchLimit) {
		t.Fatalf("a meaning slot was still held once %s", after)
	}
	if !allPlacesFree(slots.relatedWork, meaningSearchLimit-1) {
		t.Fatalf("a related place was still held once %s", after)
	}
}

// One edit's questions take the internal places in the order they ask for them, and a question's
// cross-project leg asks only once its stage's embedding has answered, so it waits behind the
// stages of the edit's later questions. Here two places the case holds stand for two earlier
// questions' stages, the question's stage takes the third, and a later question asks for a place
// before that stage's embedding answers. The stage answers by meaning and its place goes to the
// later question, so its leg is still waiting for a slot when its grace ends: the check takes
// nothing from it, and the leg's warning says it waited for a meaning-search slot, not that its
// read failed or did not answer. Once the check ends the leg, every slot and place is free.
func TestRelatedLegQueuedBehindLaterQuestionsSaysItWaitedForASlot(t *testing.T) {
	// Not parallel: captureLog swaps the default logger.
	embedding := make(chan struct{})
	e := newHeldSearchEmbedder()
	e.gates = map[string]chan struct{}{relatedLegQuestion: embedding}
	handler, _, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e})
	createSuggestionProject(t, handler, "QUEUE")
	logged := captureLog(t)
	places := srv.meaningSearchSlots().relatedWork
	if err := places.Acquire(t.Context(), 2); err != nil {
		t.Fatalf("hold two internal places for the earlier questions: %v", err)
	}
	meaning, endMeaning := context.WithCancel(t.Context())
	defer endMeaning()
	stageRead, legRead := concurrentReads(t, meaning)
	var running sync.WaitGroup
	// t.Context() ends before this runs, which ends whatever still waits.
	t.Cleanup(running.Wait)
	answered := make(chan relatedStage, 1)
	running.Go(func() {
		answered <- srv.relatedMeaningStage(stageRead, legRead, "QUEUE", relatedLegQuestion, pickedRelatedTerms(), nil)
	})
	requireEntered(t, e, "the question's embedding, in the last internal place", relatedLegQuestion)
	later := make(chan error, 1)
	running.Go(func() { later <- places.Acquire(t.Context(), 1) })
	waitUntil(t, "the later question to wait for a place", func() bool { return placeIsQueued(places) })
	close(embedding)

	stage := testwait.Receive(t, "the question's meaning stage", answered)
	if stage.reason != "" || stage.cross == nil {
		t.Fatalf("the stage answered reason %q, leg started %t, want its meaning statement's answer and its leg started",
			stage.reason, stage.cross != nil)
	}
	if err := testwait.Receive(t, "the later question's place", later); err != nil {
		t.Fatalf("the later question took no place once the stage gave its own back: %v", err)
	}
	// Every place is held now, by the case's three, so only the leg can be waiting.
	waitUntil(t, "the leg to wait for a place", func() bool { return placeIsQueued(places) })
	if results := srv.awaitCrossProject(meaning, stage.cross); results != nil {
		t.Fatalf("the check took %d results from a leg that never had a slot", len(results))
	}
	endMeaning()
	if results := testwait.Receive(t, "the leg to end once the check ended it", stage.cross); len(results) != 0 {
		t.Fatalf("the leg that never had a slot answered %d results", len(results))
	}
	if warning := warningLine(logged.String(), crossProjectDropped); !strings.Contains(warning, `reason="waited for a meaning-search slot"`) {
		t.Errorf("the leg that never had a slot warned %q, want it to say it waited for a meaning-search slot", warning)
	}
	places.Release(3)
	requireMeaningSlotsFree(t, srv, "the check had ended the leg and the other questions gave their places back")
}

// A leg that has its slot and is still reading when its grace ends is told apart from one that
// waited for a slot. Its read here is held (server.beforeCrossProjectRead) until the check ends
// the leg's context, as a statement still running is: while it reads it holds a place of its
// own, the check takes nothing from it, its warning says the check stopped waiting before the
// read answered and not that it waited for a slot, and its place comes back.
func TestRelatedLegCutInItsReadSaysItsReadDidNotAnswer(t *testing.T) {
	// Not parallel: captureLog swaps the default logger.
	e := newHeldSearchEmbedder()
	e.pass = relatedLegQuestion
	handler, _, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e})
	createSuggestionProject(t, handler, "READ")
	reading := make(chan struct{}, 1)
	srv.beforeCrossProjectRead = func(ctx context.Context) error {
		reading <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	logged := captureLog(t)
	meaning, endMeaning := context.WithCancel(t.Context())
	defer endMeaning()
	stageRead, legRead := concurrentReads(t, meaning)

	stage := srv.relatedMeaningStage(stageRead, legRead, "READ", relatedLegQuestion, pickedRelatedTerms(), nil)
	if stage.reason != "" || stage.cross == nil {
		t.Fatalf("the stage answered reason %q, leg started %t, want its meaning statement's answer and its leg started",
			stage.reason, stage.cross != nil)
	}
	testwait.Receive(t, "the leg to come to its read", reading)
	// The stage has given its place back, so a free place for each of the three is a leg that
	// reads without one.
	if allPlacesFree(srv.meaningSearchSlots().relatedWork, meaningSearchLimit-1) {
		t.Errorf("the leg held no internal place while it read, as a statement it stands for does")
	}
	if results := srv.awaitCrossProject(meaning, stage.cross); results != nil {
		t.Fatalf("the check took %d results from a leg whose read never answered", len(results))
	}
	endMeaning()
	testwait.Receive(t, "the leg to end once the check ended it", stage.cross)
	warning := warningLine(logged.String(), crossProjectDropped)
	if !strings.Contains(warning, `reason="the check stopped waiting before the read answered"`) ||
		strings.Contains(warning, "waited for a meaning-search slot") {
		t.Errorf("the leg cut in its read warned %q, want it to say the check stopped waiting before the read answered", warning)
	}
	requireMeaningSlotsFree(t, srv, "the check had ended the leg")
}
