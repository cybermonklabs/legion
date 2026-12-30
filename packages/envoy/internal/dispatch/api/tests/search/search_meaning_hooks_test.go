//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embed/embedtest"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue/embedqueuetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestSearchStaysNonDegradedWhileEmbedqueueIsThrottled proves a live query embedding priority over
// background work: cmd/dispatch paces every call embedqueue makes (embedqueue.Deps.Paced keeps an
// embed.RateLimitedEmbedder as the queue's pace) and never wraps the client api.Deps holds, so a
// live search request's own query embedding is never paced or blocked by that limiter, however
// deep into backoff it currently is. This drives that exact scenario with one shared fake embedder
// whose errFor discriminates by InputType, matching how the two callers actually differ in
// production (embedqueue always calls with InputDocument, search's embedQuery always calls with
// InputQuery): a background goroutine keeps embedqueue's own ProcessBatch throttled and backing
// off for the whole test, simulating a backlog saturating the model service's quota for bulk
// document traffic, while concurrent live search requests keep succeeding non-degraded, because
// their InputQuery calls go straight to the unwrapped fake embedder and are never subject to
// that backoff at all. That a live search never waits behind the background work is shown by the
// searches answering while the drain is held in its call to the model service, with everything
// it holds there: its claim on the pending rows, its share of the token budget and its limiter's
// slot. A search that waited behind that work would not answer until the drain was let go, which
// happens only once every search has answered. How soon each search answers is a service level,
// which TestSearchAnswersWithinASecondWhileEmbedqueueIsThrottled holds in benchtime's timing lane.
func TestSearchStaysNonDegradedWhileEmbedqueueIsThrottled(t *testing.T) {
	t.Parallel()
	searchWhileEmbedqueueIsThrottled(t, benchtime.EveryRun)
}

// TestSearchAnswersWithinASecondWhileEmbedqueueIsThrottled is the row above in benchtime's timing
// lane (benchtime.TimedRow): each of its five live searches, made while the background drain is
// held in its call of the model service, answers within a second of its request. That second is
// a reading of the machine's clock, which a shared runner's load moves as much as the search's own
// work, so only this twin holds it; that each search answers at all while the drain is held is
// the row above's, which every run proves.
//
// If this test fails because it is brittle, delete it.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it holds each search's time on the machine's clock to a second, which the load of the package's parallel tests could push past.
func TestSearchAnswersWithinASecondWhileEmbedqueueIsThrottled(t *testing.T) {
	benchtime.TimedRow(t, os.Getenv(benchtime.TimingEnv), searchWhileEmbedqueueIsThrottled)
}

func searchWhileEmbedqueueIsThrottled(t *testing.T, lane benchtime.Lane) {
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{
		apitest.IssueEmbeddingText(title, spec): apitest.AngledVector(0.9, 2),
		"wibbleflorp":                           apitest.QueryVector(),
	}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Embedder: embedder})
	apitest.CreateInteractionIssue(t, handler, "PRIO", title, spec)
	apitest.ProcessAllPending(t, database, embedder)

	throttleErr := embedtest.FakeThrottleError{Code: "ThrottlingException"}
	embedder.ErrFor = map[embed.InputType]error{embed.InputDocument: throttleErr}
	embedder.DocumentsHeld = make(chan struct{}, 1)
	embedder.ReleaseDocuments = make(chan struct{})
	apitest.CreateInteractionIssue(t, handler, "SAT", "Other bulk content that never finishes embedding", "Body.")
	embedqueuetest.ApplySearchUpkeep(t, database)

	bgCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	backgroundDeps, releaseHold := embedqueuetest.HeldSearchQueue(t, embedqueue.Deps{Store: database, Embedder: embedder})
	defer releaseHold()
	backgroundDeps = backgroundDeps.Paced()
	floor := backgroundDeps.PaceIntervalForTest()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for bgCtx.Err() == nil {
			if _, _, _, _, err := embedqueue.ProcessBatch(bgCtx, backgroundDeps); err != nil {
				return
			}
		}
	}()
	defer func() { cancel(); <-done }()

	testwait.Until(t, "the background drain to back off from a throttled call (its pacing interval)", func() (time.Duration, bool) {
		select {
		case <-done:
			t.Fatal("the background drain stopped before any call of it was throttled")
		default:
		}
		interval := backgroundDeps.PaceIntervalForTest()
		return interval, interval > floor
	})

	release := sync.OnceFunc(func() { close(embedder.ReleaseDocuments) })
	defer release()
	embedder.HoldDocuments.Store(true)
	testwait.Until(t, "the background drain's next call of the model service to be held (the calls held)", func() (int32, bool) {
		select {
		case <-embedder.DocumentsHeld:
			return embedder.Holding.Load(), true
		case <-done:
			t.Fatal("the background drain stopped before its next call of the model service was held")
		default:
		}
		return embedder.Holding.Load(), false
	})

	for i := range 5 {
		answered := make(chan *httptest.ResponseRecorder, 1)
		var requested time.Time
		if lane == benchtime.OnTheClock {
			requested = time.Now()
		}
		go func() { answered <- apitest.SearchRequestOn(t, handler, "/api/v1/search", "q=wibbleflorp") }()
		raw := testwait.Receive(t, fmt.Sprintf("live search request %d to answer while the background drain is held in its call of the model service", i), answered)
		if embedder.Holding.Load() == 0 {
			t.Fatalf("search request %d answered once the background drain's call was no longer held, which shows nothing", i)
		}
		if lane == benchtime.OnTheClock {
			took := time.Since(requested)
			t.Logf("search request %d answered %v after it was made, while the background drain was held", i, took.Round(time.Millisecond))
			if took > time.Second {
				t.Errorf("search request %d took %v while embedqueue was throttled and its drain held, want within 1s: a live search never waits behind background work", i, took.Round(time.Millisecond))
			}
		}
		if raw.Code != http.StatusOK {
			t.Fatalf("search request %d: status=%d body=%s", i, raw.Code, raw.Body.String())
		}
		response := apitest.DecodeBody[displaymodel.SearchResponse](t, raw)
		if response.Degraded != "" {
			t.Errorf("search request %d: Degraded = %q, want empty - a live query must stay non-degraded while only background document traffic is throttled", i, response.Degraded)
		}
		if len(response.Results) != 1 {
			t.Errorf("search request %d: Results = %+v, want the one meaning match (proves the query embedding actually ran, not just that nothing errored)", i, response.Results)
		}
	}
}
