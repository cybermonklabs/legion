package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// busyRefusalTarget is the time within which c-busy says a search refused for a full process
// answers (dispatch://INFRA-6526/artifact/verification-md, c-busy).
const busyRefusalTarget = 50 * time.Millisecond

// heldSearchEmbedder holds each query embedding until release is closed or receives a value,
// which lets one held embedding answer. entered receives each query embedding's text as it
// starts. A text equal to pass is reported on entered and answers at once.
type heldSearchEmbedder struct {
	fakeEmbedder
	entered chan string
	release chan struct{}
	pass    string
}

func (e *heldSearchEmbedder) Embed(ctx context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if kind == embed.InputQuery {
		select {
		case e.entered <- texts[0]:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if texts[0] != e.pass {
			select {
			case <-e.release:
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
type heldSearches struct {
	embedder   *heldSearchEmbedder
	handler    http.Handler
	srv        *server
	held       chan *httptest.ResponseRecorder
	releaseAll func()
}

// holdMeaningSlots starts four meaning searches and answers once each has reached the embedder.
func holdMeaningSlots(t *testing.T) heldSearches {
	t.Helper()
	e := newHeldSearchEmbedder()
	handler, _, _, srv := newRegisteredTestServer(t, testServerOptions{embedder: e})
	hold := heldSearches{
		embedder:   e,
		handler:    handler,
		srv:        srv,
		held:       make(chan *httptest.ResponseRecorder, 5),
		releaseAll: sync.OnceFunc(func() { close(e.release) }),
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

// requireBusy fails the test unless response is the refusal of a full process: 503 SEARCH_BUSY
// with Retry-After: 1.
func requireBusy(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	code, _ := refusalOf(t, response)
	if response.Code != http.StatusServiceUnavailable || code != "SEARCH_BUSY" || response.Header().Get("Retry-After") != "1" {
		t.Fatalf("%s answered %d Retry-After=%q %s, want 503 SEARCH_BUSY with Retry-After: 1",
			what, response.Code, response.Header().Get("Retry-After"), response.Body)
	}
}

// With four meaning searches held in the embedder, a fifth is refused without waiting: its
// answer arrives while the four still hold their slots, and within c-busy's target. The
// related-item check's work waits for a slot instead, within its own deadline.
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
		t.Fatal("fifth search started a meaning request instead of returning SEARCH_BUSY")
	case answer := <-fifth:
		requireBusy(t, "the fifth search", answer.response)
		// None of the four has answered, so each still held its slot when the fifth was refused:
		// the refusal is the limit's, not the end of a held search's embedding timeout.
		select {
		case response := <-hold.held:
			t.Fatalf("a held search answered %d before the refusal was read, so the four slots were not all held", response.Code)
		default:
		}
		t.Logf("the fifth search was refused in %s, c-busy's target being %s", answer.took, busyRefusalTarget)
		if answer.took > busyRefusalTarget {
			t.Errorf("the fifth search was refused in %s, past c-busy's %s", answer.took, busyRefusalTarget)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fifth search waited instead of returning SEARCH_BUSY")
	}
	logged := captureLog(t)
	requireBusy(t, "the v2 search", searchRequestOn(t, hold.handler, "/api/v2/search-results", "q=sextant"))
	lines := accessLines(t, logged)
	if len(lines) != 1 || !strings.Contains(lines[0], "search_shape=busy") {
		t.Errorf("v2 busy search wrote request lines %v, want one with search_shape=busy", lines)
	}
	// Each deadline stands in for the meaning allowance its caller gives it.
	stageDeadline, endStage := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer endStage()
	local := hold.srv.relatedMeaningStage(stageDeadline, nil, "", "astrolabe", nil, nil, false)
	if local.reason != relatedReasonMeaningTimeout {
		t.Errorf("related stage returned %q with all four slots held until its deadline, want %q", local.reason, relatedReasonMeaningTimeout)
	}
	select {
	case text := <-hold.embedder.entered:
		t.Errorf("with all four slots held, the related stage asked the embedder for %q without a slot", text)
	default:
	}
	legDeadline, endLeg := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer endLeg()
	if _, crossErr := hold.srv.relatedOtherProjects(legDeadline, queryVector(), "ACME", hold.embedder.Identity(), nil); !errors.Is(crossErr, context.DeadlineExceeded) {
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
}

// A search that ends gives back its own slot and no other: with three searches still held, the
// next meaning search reaches the embedder, and the one after it is refused again.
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
	requireBusy(t, "with four searches held again, a search", searchRequest(t, hold.handler, "q=sextant"))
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
	slots := srv.meaningSearchSlots()
	pick := &relatedPick{ready: make(chan struct{})}
	answered := make(chan relatedStage, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		answered <- srv.relatedMeaningStage(t.Context(), nil, "SLOT", "astrolabe", pick, nil, false)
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
		if srv.internalMeaningSearches.TryAcquire(3) {
			srv.internalMeaningSearches.Release(3)
			return false
		}
		return true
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
	if !slots.TryAcquire(4) {
		t.Fatal("a meaning slot was still held once every search and the stage had answered")
	}
	slots.Release(4)
	if !srv.internalMeaningSearches.TryAcquire(3) {
		t.Fatal("an internal place was still held once the stage had answered")
	}
	srv.internalMeaningSearches.Release(3)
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
			model.Actor{Kind: "user", ID: "alice"}, false)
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
