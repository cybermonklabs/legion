package api

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// heldSearchEmbedder holds each query embedding until release is closed or receives a value,
// which lets one held call answer, and with it the query embedding that sent it (embed.FirstOf
// takes the first answer and ends the other call). entered receives the text of each call as it
// starts: a query embedding sends queryEmbeddingCalls calls at once (queryEmbedders), so each
// embedding is reported that many times. A call is reported whenever entered has room, even one
// whose context FirstOf has already ended, so the count per embedding is exact; only with entered
// full does a call wait, for the test to read or for its context to end. A text equal to pass is
// reported on entered and answers at once, and a text gates names waits for its own gate instead
// of release.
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
	return e.fakeEmbedder.Embed(ctx, texts, kind)
}

// newHeldSearchEmbedder is a heldSearchEmbedder with room on entered for every call a test of
// this file starts, so none waits for the test to read it.
func newHeldSearchEmbedder() *heldSearchEmbedder {
	return &heldSearchEmbedder{
		fakeEmbedder: fakeEmbedder{vectors: map[string][]float32{"sextant": queryVector()}},
		entered:      make(chan string, 64),
		release:      make(chan struct{}),
	}
}

// requireEntered fails the test unless the next query embedding to start is of want: its
// queryEmbeddingCalls calls are the next on entered, each of want. Its one bound is the test
// binary's deadline (testwait.Receive).
func requireEntered(t *testing.T, e *heldSearchEmbedder, what, want string) {
	t.Helper()
	for range queryEmbeddingCalls {
		if text := testwait.Receive(t, what+": a call of the embedding of "+want+" to start", e.entered); text != want {
			t.Fatalf("%s: the embedder was asked for %q, want %q", what, text, want)
		}
	}
}

// startHeldSearches starts four meaning searches, each of which answers on held, and answers
// once each has reached the embedder with both its calls: through its own admission, each holds
// a meaning slot. Its one bound is the test binary's deadline (testwait.Context).
func startHeldSearches(t *testing.T, handler http.Handler, e *heldSearchEmbedder, held chan *httptest.ResponseRecorder) {
	t.Helper()
	for range 4 {
		go func() { held <- searchRequest(t, handler, "q=sextant") }()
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

// requireBusy fails the test unless response is the refusal of a search that found every
// meaning slot held and no keyword hit: 503 SEARCH_BUSY with Retry-After: 1, whose words say the
// result is unknown rather than empty, and ask for no retry (searchBusyError).
func requireBusy(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	code, text := refusalOf(t, response)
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

// busySlotWait is the wait for a meaning slot a test of a busy search gives its server
// (testServerOptions.slotWait): short, so the row spends little on it, and raced by nothing,
// since the row holds every slot through it.
const busySlotWait = 50 * time.Millisecond

// holdEverySlot takes all four meaning slots for the test, as four searches in flight hold them,
// and answers their release, which the test's cleanup also runs. Holding the slots themselves,
// rather than four searches waiting in the embedder, keeps them held past searchEmbedTimeout.
func holdEverySlot(t *testing.T, srv *server) (release func()) {
	t.Helper()
	slots := srv.meaningSearchSlots().shared
	if err := slots.Acquire(t.Context(), meaningSearchLimit); err != nil {
		t.Fatalf("hold every meaning slot: %v", err)
	}
	release = sync.OnceFunc(func() { slots.Release(meaningSearchLimit) })
	testcleanup.Add(t, release)
	return release
}

// newPassingSearchEmbedder is a heldSearchEmbedder that holds nothing: each embedding answers at
// once and is reported on entered. A test that writes content sees the embeddings of that
// content's own checks on entered too, so it looks only for the words of its searches
// (requireNoEmbedding, requireEmbedded).
func newPassingSearchEmbedder() *heldSearchEmbedder {
	e := newHeldSearchEmbedder()
	close(e.release)
	return e
}

// requireNoEmbedding fails the test if a query embedding of words has started: a search that
// found no slot must not call the embedder. Embeddings of other texts are passed over.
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

// requireEmbedded fails the test unless a query embedding of words starts: queryEmbeddingCalls
// calls of words, all of which it takes off entered, so none is left for a later
// requireNoEmbedding to read. Calls of other texts are passed over. Its one bound is the test
// binary's deadline (testwait.Receive).
func requireEmbedded(t *testing.T, e *heldSearchEmbedder, what, words string) {
	t.Helper()
	for seen := 0; seen < queryEmbeddingCalls; {
		if testwait.Receive(t, what+": a call of the embedding of "+words+" to start", e.entered) == words {
			seen++
		}
	}
}

// requireKeywordBusyRecord fails the test unless the search whose record id is id stored a record
// of a search that waited for a slot and ran its keyword statement alone: shape keyword-busy, no
// fallback reason, a meaning_slot step that timed out and lasted at least the server's wait
// (meaningSlotWaitBound), no embedding, and the status wantStatus.
func requireKeywordBusyRecord(t *testing.T, srv *server, database *store.Store, what, id, wantStatus string) {
	t.Helper()
	srv.detached.Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", id)
	if record.Shape != searchShapeKeywordBusy || record.Status != wantStatus || record.FallbackReason != nil ||
		record.Embedder != nil || record.EmbedUS != nil {
		t.Errorf("%s: record shape=%q status=%q fallback=%q embedder=%v embed_us=%v, want shape %q, status %q, no fallback reason and no embedding",
			what, record.Shape, record.Status, deref(record.FallbackReason), record.Embedder, record.EmbedUS, searchShapeKeywordBusy, wantStatus)
	}
	var waited *searchStep
	for i := range record.Steps {
		if record.Steps[i].Name == searchStepMeaningSlot {
			waited = &record.Steps[i]
		}
		if record.Steps[i].Name == searchStepEmbed {
			t.Errorf("%s: the record lists an embedding step %+v for a search that had no slot", what, record.Steps[i])
		}
	}
	if wait := srv.meaningSlotWaitBound(); waited == nil || waited.Outcome != searchOutcomeTimedOut || time.Duration(waited.US)*time.Microsecond < wait {
		t.Errorf("%s: the meaning_slot step is %+v, want one that timed out after at least %s (steps %v)",
			what, waited, wait, searchStepNames(record.Steps))
	}
}

// With all four meaning slots held, an interactive search waits its server's wait (busySlotWait)
// in line for one, then searches by keywords alone without calling the embedder, and answers its
// hits marked degraded embedder_unavailable, on both versions of the route: the value every
// released client already reads as keyword-only, where a value of its own would be dropped by
// those clients and warn them of nothing (packages/envoy-client's search-answer.test.ts, "a busy
// search's answer prints the keyword-only warning that released clients print"). Its record tells
// it from an embedder failure by its shape, keyword-busy. The keyword-only request takes no slot:
// its record lists no wait for one. The related-item check's work waits for a slot within its own
// deadline. Once the slots are given back, a search runs by meaning again and is not marked.
//
//nolint:paralleltest // captureLog swaps the default logger.
func TestSearchWithEverySlotHeldAnswersByKeywordsMarkedKeywordOnly(t *testing.T) {
	e := newPassingSearchEmbedder()
	handler, database, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e, slotWait: busySlotWait})
	issue := createInteractionIssue(t, handler, "BUSY", "Sextant calibration", "The sextant drifts by a degree.")
	awaitBackgroundWrites(t, srv)
	release := holdEverySlot(t, srv)
	logged := captureLog(t)

	for _, path := range []string{"/api/v1/search", "/api/v2/search-results"} {
		started := time.Now()
		response := serveSearch(handler, searchAs(path+"?q=sextant", "alice", ""))
		took := time.Since(started)
		if response.Code != http.StatusOK {
			t.Fatalf("%s answered %d Retry-After=%q %s, want 200 with its keyword hits", path, response.Code, response.Header().Get("Retry-After"), response.Body)
		}
		id := searchIDOf(t, path, response)
		// /api/v1 names the hits results and /api/v2 names them items; both carry degraded.
		answer := decodeBody[struct {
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
		requireKeywordBusyRecord(t, srv, database, path, id, searchOutcomeOK)
	}
	lines := accessLines(t, logged)
	if len(lines) != 2 || !strings.Contains(lines[0], " search_shape=keyword-busy") || !strings.Contains(lines[1], " search_shape=keyword-busy") {
		t.Errorf("the two searches wrote request lines %v, want two with search_shape=keyword-busy", lines)
	}

	keywordsOnly := searchRequest(t, handler, "q=sextant&keywords_only=true")
	keywordsOnlyID := searchIDOf(t, "the keyword-only search", keywordsOnly)
	if answer := decodeBody[displaymodel.SearchResponse](t, keywordsOnly); answer.Degraded != "" {
		t.Errorf("a keyword-only search answered degraded %q, want none: it asked for the words alone", answer.Degraded)
	}
	// It took no slot, which its record's steps show rather than how long it took.
	srv.detached.Wait()
	if record := oneSearchRecord(t, database, "id = $1::uuid", keywordsOnlyID); record.Shape != searchShapeKeyword ||
		slices.Contains(searchStepNames(record.Steps), searchStepMeaningSlot) {
		t.Errorf("the keyword-only search's record has shape %q and steps %v, want shape %q and no %s step: it takes no meaning slot",
			record.Shape, searchStepNames(record.Steps), searchShapeKeyword, searchStepMeaningSlot)
	}

	// Each deadline stands in for the meaning allowance its caller gives it.
	stageDeadline, endStage := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer endStage()
	local := srv.relatedMeaningStage(stageDeadline, nil, "", "astrolabe", nil, everyProjectViewer, nil, nil, false)
	if local.reason != relatedReasonMeaningTimeout {
		t.Errorf("related stage returned %q with all four slots held until its deadline, want %q", local.reason, relatedReasonMeaningTimeout)
	}
	if warning := warningLine(logged.String(), `msg="dispatch: related-item check searches by keywords only"`); !strings.Contains(warning, "wait for a meaning-search slot") {
		t.Errorf("the stage whose deadline ended while it waited for a slot warned %q, want its error to say it waited for a meaning-search slot, "+
			"not only that its deadline ended, which a slow embedding or statement says too", warning)
	}
	legDeadline, endLeg := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer endLeg()
	if _, crossErr := srv.relatedOtherProjects(legDeadline, queryVector(), "ACME", e.Identity(), everyProjectViewer); !errors.Is(crossErr, context.DeadlineExceeded) {
		t.Errorf("cross-project related search returned %v with all four slots held until its deadline, want the deadline's end", crossErr)
	}
	requireNoEmbedding(t, e, "the related checks", "astrolabe")

	release()
	answer := searchResponse(t, handler, "q=sextant")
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
	handler, database, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e, slotWait: busySlotWait})
	createInteractionIssue(t, handler, "EMPTY", "Lighthouse roster", "The keeper logs the tide.")
	awaitBackgroundWrites(t, srv)
	holdEverySlot(t, srv)
	for _, path := range []string{"/api/v1/search", "/api/v2/search-results"} {
		response := serveSearch(handler, searchAs(path+"?q=astrolabe", "alice", ""))
		requireBusy(t, path, response)
		requireNoEmbedding(t, e, path, "astrolabe")
		srv.detached.Wait()
		record := oneSearchRecord(t, database, "words = 'astrolabe' and source = $1", path)
		requireKeywordBusyRecord(t, srv, database, path, record.ID, searchOutcomeFailed)
	}

	unembedded, _, _, plain := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, unembedded, "EMPTY", "Lighthouse roster", "The keeper logs the tide.")
	awaitBackgroundWrites(t, plain)
	for _, path := range []string{"/api/v1/search", "/api/v2/search-results"} {
		response := serveSearch(unembedded, searchAs(path+"?q=astrolabe", "alice", ""))
		if response.Code != http.StatusOK {
			t.Fatalf("%s with no embedder answered %d %s, want 200 with an empty page: only a busy search refuses SEARCH_BUSY", path, response.Code, response.Body)
		}
		answer := decodeBody[struct {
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
	handler, database, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e, slotWait: pastTheRun})
	createInteractionIssue(t, handler, "FREE", "Sextant calibration", "The sextant drifts by a degree.")
	awaitBackgroundWrites(t, srv)
	// The test holds the slots itself rather than through holdEverySlot, since it gives one back
	// midway; the server is the test's own, so a slot left held on failure harms no other test.
	slots := srv.meaningSearchSlots().shared
	if err := slots.Acquire(t.Context(), meaningSearchLimit); err != nil {
		t.Fatalf("hold every meaning slot: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- serveSearch(handler, searchAs("/api/v1/search?q=sextant", "alice", "")) }()
	waitUntil(t, "the search to wait in line for a slot", func() bool { return placeIsQueued(slots) })
	requireNoEmbedding(t, e, "a search waiting in line", "sextant")
	slots.Release(1)
	requireEmbedded(t, e, "the search once a slot came free", "sextant")
	response := testwait.Receive(t, "the search that took the freed slot", answered)
	id := searchIDOf(t, "the search that took the freed slot", response)
	if answer := decodeBody[displaymodel.SearchResponse](t, response); answer.Degraded != "" {
		t.Errorf("the search that took a freed slot answered degraded %q, want a meaning search", answer.Degraded)
	}
	srv.detached.Wait()
	record := oneSearchRecord(t, database, "id = $1::uuid", id)
	names := searchStepNames(record.Steps)
	slot, embed := slices.Index(names, searchStepMeaningSlot), slices.Index(names, searchStepEmbed)
	if slot < 0 || embed < slot || record.Steps[slot].Outcome != searchOutcomeOK || record.Shape != searchShapeMeaningEvery {
		t.Errorf("the record's steps are %+v and its shape %q, want a meaning_slot step ended ok before the embedding, and the shape %q",
			record.Steps, record.Shape, searchShapeMeaningEvery)
	}
	slots.Release(meaningSearchLimit - 1)
	requireMeaningSlotsFree(t, srv, "the search that took the freed slot had answered and the test gave back its three")
}

// A search whose client goes away while it waits in line for a slot leaves the line holding
// nothing, and runs no statement: once the test gives its own slots back, every slot is free. Its
// server waits pastTheRun, so the search answers before the test binary's deadline only because
// its client left, and the line it leaves is empty once it has answered.
func TestSearchWhoseClientLeavesWhileWaitingHoldsNoSlot(t *testing.T) {
	t.Parallel()
	e := newPassingSearchEmbedder()
	handler, _, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e, slotWait: pastTheRun})
	slots := srv.meaningSearchSlots().shared
	release := holdEverySlot(t, srv)
	client, leave := context.WithCancel(t.Context())
	defer leave()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- serveSearch(handler, searchAs("/api/v1/search?q=sextant", "alice", "").WithContext(client))
	}()
	waitUntil(t, "the search to wait in line for a slot", func() bool { return placeIsQueued(slots) })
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
// searches gives its slot back. A search of the present gives its slot back by itself once its
// wait for the embedding ends, its budget after the embedding began (queryEmbedBudget); the
// server's budget is pastTheRun (testServerOptions.embedBudget), since its timer runs on a held
// fake clock that reads the wall clock, where a search whose read outlasted production's budget
// (searchEmbedBudget) on a loaded machine would end its wait as it began it. So the four searches
// keep their slots until the test releases their embeddings, and each answers by meaning.
func TestRelatedCheckHoldsNoSlotWhileItsTermsWait(t *testing.T) {
	t.Parallel()
	e := newHeldSearchEmbedder()
	e.pass = "astrolabe"
	handler, _, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e, clock: clocktest.Held(), embedBudget: pastTheRun})
	createSuggestionProject(t, handler, "SLOT")
	slots := srv.meaningSearchSlots().shared
	pick := &relatedPick{ready: make(chan struct{}), matched: make(chan struct{})}
	answered := make(chan relatedStage, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		answered <- srv.relatedMeaningStage(t.Context(), nil, "SLOT", "astrolabe", nil, everyProjectViewer, pick, nil, false)
	}()
	releaseAll := sync.OnceFunc(func() { close(e.release) })
	// t.Context() ends before these run, which ends a stage still waiting; releaseAll runs first.
	testcleanup.Add(t, func() { <-stopped })
	testcleanup.Add(t, releaseAll)
	requireEntered(t, e, "the stage's embedding", "astrolabe")

	// The embedding has answered and stage 1 has picked nothing: all four slots come free only
	// once the stage gives its slot back.
	if err := slots.Acquire(testwait.Context(t), 4); err != nil {
		t.Fatalf("the meaning stage kept its slot while it waited for the terms: %v", err)
	}
	slots.Release(4)
	held := make(chan *httptest.ResponseRecorder, 4)
	startHeldSearches(t, handler, e, held)

	pick.terms = relatedTerms{Terms: []relatedTerm{{Lexeme: "astrolabe", IDF: 1}}, TSQuery: "'astrolabe'"}
	close(pick.ready)
	pick.found(relatedMatches{}, nil)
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
	// The send stays on this goroutine, so nothing sends after releaseAll closes the channel.
	select {
	case e.release <- struct{}{}:
	case <-testwait.Context(t).Done():
		t.Fatal("no held search took the release of one embedding before the test binary's deadline")
	}
	if stage := testwait.Receive(t, "the stage to answer once a slot came free", answered); stage.reason != "" {
		t.Errorf("once a slot came free, the stage answered reason %q, want its meaning statement's answer", stage.reason)
	}
	releaseAll()
	for range 4 {
		response := testwait.Receive(t, "a held search to answer once released", held)
		if response.Code != http.StatusOK {
			t.Fatalf("a held search answered %d %s, want 200", response.Code, response.Body)
		}
		// A held search that answered by keywords gave its slot back before the test released its
		// embedding, so the stage's wait above was for a slot nobody held.
		if degraded := decodeBody[displaymodel.SearchResponse](t, response).Degraded; degraded != "" {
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
	handler, _, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e, clock: clocktest.Held()})
	srv.writeSearchBudget = pastTheRun
	createSuggestionProject(t, handler, "FANO")
	document := createProjectDocument(t, handler, "FANO", "plan.md", "# Plan\n\nLedger notes for the quarter.\n")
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
		checked <- srv.decisionBlockChecks(t.Context(), model.Artifact{ID: document.ID, Project: "FANO"}, blocks,
			model.Actor{Kind: "user", ID: "alice"}, srv.clock().Now(), func(ctx context.Context) (model.Viewer, error) {
				return srv.viewerOf(ctx, model.BrowserActor("alice"))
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
	go func() { searched <- searchRequest(t, handler, "q=sextant") }()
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
		if check.Suggestions == nil || check.Suggestions.Search != relatedMeaningAndKeywords {
			t.Errorf("block %s answered %+v, want a search by meaning and keywords: its stage should wait for a place within its allowance",
				check.BlockID, check.Suggestions)
		}
	}
}

// relatedLegQuestion is the question whose cross-project leg the two cases below follow.
const relatedLegQuestion = "astrolabe"

// crossProjectDropped marks the warning a cross-project leg writes when it ends with an error and
// so offers nothing (warningLine).
const crossProjectDropped = `msg="dispatch: the related-item check offers no answered question of another project"`

// pickedRelatedTerms is a stage 1 that has already picked its terms and matched no row, so a
// meaning stage given it keeps its slot from its embedding through its meaning statement.
func pickedRelatedTerms() *relatedPick {
	pick := &relatedPick{
		ready:   make(chan struct{}),
		matched: make(chan struct{}),
		terms:   relatedTerms{Terms: []relatedTerm{{Lexeme: relatedLegQuestion, IDF: 1}}, TSQuery: "'" + relatedLegQuestion + "'"},
	}
	close(pick.ready)
	pick.found(relatedMatches{}, nil)
	return pick
}

// concurrentReads is two reads of ctx on connection marks of their own (poolguard.ForConcurrentRead),
// as runRelatedCheck takes them for a question's meaning stage and its cross-project leg.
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
	t.Parallel()
	embedding := make(chan struct{})
	e := newHeldSearchEmbedder()
	e.gates = map[string]chan struct{}{relatedLegQuestion: embedding}
	logged, logger := serverLog()
	handler, _, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e, logger: logger})
	createSuggestionProject(t, handler, "QUEUE")
	mark := logged.Len()
	places := srv.meaningSearchSlots().relatedWork
	if err := places.Acquire(t.Context(), 2); err != nil {
		t.Fatalf("hold two internal places for the earlier questions: %v", err)
	}
	meaning, endMeaning := context.WithCancel(t.Context())
	defer endMeaning()
	stageRead, legRead := concurrentReads(t, meaning)
	var running sync.WaitGroup
	// t.Context() ends before this runs, which ends whatever still waits.
	testcleanup.Add(t, running.Wait)
	answered := make(chan relatedStage, 1)
	running.Go(func() {
		answered <- srv.relatedMeaningStage(stageRead, legRead, "QUEUE", relatedLegQuestion, nil, everyProjectViewer, pickedRelatedTerms(), nil, false)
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
	if warning := warningLine(logged.String()[mark:], crossProjectDropped); !strings.Contains(warning, `reason="waited for a meaning-search slot"`) {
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
	t.Parallel()
	e := newHeldSearchEmbedder()
	e.pass = relatedLegQuestion
	logged, logger := serverLog()
	handler, _, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e, logger: logger})
	createSuggestionProject(t, handler, "READ")
	reading := make(chan struct{}, 1)
	srv.beforeCrossProjectRead = func(ctx context.Context) error {
		reading <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	mark := logged.Len()
	meaning, endMeaning := context.WithCancel(t.Context())
	defer endMeaning()
	stageRead, legRead := concurrentReads(t, meaning)

	stage := srv.relatedMeaningStage(stageRead, legRead, "READ", relatedLegQuestion, nil, everyProjectViewer, pickedRelatedTerms(), nil, false)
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
	warning := warningLine(logged.String()[mark:], crossProjectDropped)
	if !strings.Contains(warning, `reason="the check stopped waiting before the read answered"`) ||
		strings.Contains(warning, "waited for a meaning-search slot") {
		t.Errorf("the leg cut in its read warned %q, want it to say the check stopped waiting before the read answered", warning)
	}
	requireMeaningSlotsFree(t, srv, "the check had ended the leg")
}
