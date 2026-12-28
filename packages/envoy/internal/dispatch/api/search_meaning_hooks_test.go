//go:build testhooks

package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embed/embedtest"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSearchStaysNonDegradedWhileEmbedqueueIsThrottled(t *testing.T) {
	t.Parallel()
	searchWhileEmbedqueueIsThrottled(t, benchtime.EveryRun)
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it holds each search's time on the machine's clock to a second, which the load of the package's parallel tests could push past.
func TestSearchAnswersWithinASecondWhileEmbedqueueIsThrottled(t *testing.T) {
	benchtime.TimedRow(t, os.Getenv(benchtime.TimingEnv), searchWhileEmbedqueueIsThrottled)
}

func searchWhileEmbedqueueIsThrottled(t *testing.T, lane benchtime.Lane) {
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		"wibbleflorp":                   queryVector(),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	createInteractionIssue(t, handler, "PRIO", title, spec)
	processAllPending(t, database, embedder)

	throttleErr := embedtest.FakeThrottleError{Code: "ThrottlingException"}
	embedder.errFor = map[embed.InputType]error{embed.InputDocument: throttleErr}
	embedder.documentsHeld = make(chan struct{}, 1)
	embedder.releaseDocuments = make(chan struct{})
	createInteractionIssue(t, handler, "SAT", "Other bulk content that never finishes embedding", "Body.")
	applySearchUpkeep(t, database)

	bgCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	backgroundDeps, releaseHold := heldSearchQueue(t, database, embedder)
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

	release := sync.OnceFunc(func() { close(embedder.releaseDocuments) })
	defer release()
	embedder.holdDocuments.Store(true)
	testwait.Until(t, "the background drain's next call of the model service to be held (the calls held)", func() (int32, bool) {
		select {
		case <-embedder.documentsHeld:
			return embedder.holding.Load(), true
		case <-done:
			t.Fatal("the background drain stopped before its next call of the model service was held")
		default:
		}
		return embedder.holding.Load(), false
	})

	for i := range 5 {
		answered := make(chan *httptest.ResponseRecorder, 1)
		var requested time.Time
		if lane == benchtime.OnTheClock {
			requested = time.Now()
		}
		go func() { answered <- searchRequestOn(t, handler, "/api/v1/search", "q=wibbleflorp") }()
		raw := testwait.Receive(t, fmt.Sprintf("live search request %d to answer while the background drain is held in its call of the model service", i), answered)
		if embedder.holding.Load() == 0 {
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
		response := decodeBody[displaymodel.SearchResponse](t, raw)
		if response.Degraded != "" {
			t.Errorf("search request %d: Degraded = %q, want empty - a live query must stay non-degraded while only background document traffic is throttled", i, response.Degraded)
		}
		if len(response.Results) != 1 {
			t.Errorf("search request %d: Results = %+v, want the one meaning match (proves the query embedding actually ran, not just that nothing errored)", i, response.Results)
		}
	}
}
