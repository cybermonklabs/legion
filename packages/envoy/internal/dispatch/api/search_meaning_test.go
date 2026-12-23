package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embed/embedtest"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fakeEmbedder is a deterministic, text-keyed stand-in for Cohere (LEGION-549's tests use a fake
// embedder, never the real API): Embed looks every text up in vectors and answers its mapped
// vector, or defaultVector() (cosine 0 with every query this file embeds, well below
// searchMeaningFloor) for a text it does not recognize, so a test controls exactly which pairs of
// texts cosine-match without depending on any real model. err, when set, is returned instead, for
// the keyword-only fallback tests.
type fakeEmbedder struct {
	vectors map[string][]float32
	err     error
	// errFor, when set, returns err only for a call of the matching InputType and succeeds for
	// every other type - models the queue's own background document traffic (the coverage pass
	// and embedqueue's scan draining a backlog) throttling while unrelated, low-volume query
	// traffic still gets through
	// (TestSearchStaysNonDegradedWhileEmbedqueueIsThrottled). vectors/err/errFor are set up
	// before a test's concurrent goroutines start and never mutated after, so they need no lock;
	// callsMu guards calls, the one field tests mutate concurrently.
	errFor map[embed.InputType]error
	// holdDocuments, once set, holds every InputDocument call before it answers: the call is
	// counted in holding, says so on documentsHeld (without waiting for a reader), and waits until
	// releaseDocuments is closed or its context ends, then answers as it would have. It models
	// background work held in its call to the model service. A test makes the two channels before
	// any call can reach them, and sets holdDocuments after.
	holdDocuments    atomic.Bool
	documentsHeld    chan struct{}
	releaseDocuments chan struct{}
	holding          atomic.Int32

	callsMu sync.Mutex
	calls   int
}

func (f *fakeEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	f.callsMu.Lock()
	f.calls++
	f.callsMu.Unlock()
	if inputType == embed.InputDocument && f.holdDocuments.Load() {
		f.holding.Add(1)
		select {
		case f.documentsHeld <- struct{}{}:
		default:
		}
		select {
		case <-f.releaseDocuments:
		case <-ctx.Done():
		}
		f.holding.Add(-1)
	}
	err := f.err
	if e, ok := f.errFor[inputType]; ok {
		err = e
	}
	if err != nil {
		return nil, err
	}
	out := make([][]float32, len(texts))
	for i, text := range texts {
		if v, ok := f.vectors[text]; ok {
			out[i] = v
		} else {
			out[i] = defaultVector()
		}
	}
	return out, nil
}

// Identity and Limits are Bedrock's: the identity embedqueue records today for the vectors these
// tests embed.
func (f *fakeEmbedder) Identity() string     { return embed.BedrockModel }
func (f *fakeEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

// angledVector returns a unit vector in the plane spanned by dimension 0 and axis, whose cosine
// similarity with queryVector() (dimension 0's own unit vector) is exactly similarity - computed
// from the angle, not approximated from noisy components, so a test's expected fused score (which
// depends on exact rank position, and now also on searchMeaningFloor) is exact rather than a
// vector-math guess. axis must differ across every vector a test embeds in the same query's
// results, or two "unrelated" vectors would accidentally correlate with each other (never with
// the query itself, which only ever compares against dimension 0).
func angledVector(similarity float64, axis int) []float32 {
	v := make([]float32, embed.Dimension)
	v[0] = float32(similarity)
	v[axis] = float32(math.Sqrt(1 - similarity*similarity))
	return v
}

// queryVector is every test query's own embedding: the pure dimension-0 unit vector, so
// angledVector(similarity, axis)'s cosine similarity with it is similarity by construction.
func queryVector() []float32 { return angledVector(1, 1) }

// defaultVector stands in for unrelated content this file never explicitly maps: cosine 0 with
// queryVector(), comfortably below searchMeaningFloor.
func defaultVector() []float32 { return angledVector(0, 1) }

// issueEmbeddingText is the text an issue created with a one-paragraph spec embeds (0140's
// issue_embedding_text): its title, a blank line and its spec as the primary document stores it,
// serialized markdown ending in a newline. A test keys an issue's vector by this, not by the title
// alone.
func issueEmbeddingText(title, spec string) string { return title + "\n\n" + spec + "\n" }

func processAllPending(t *testing.T, database *store.Store, embedder embed.Embedder) {
	t.Helper()
	deps := embedqueue.Deps{Store: database, Embedder: embedder}
	for {
		succeeded, failed, blocked, _, err := embedqueue.ProcessBatch(context.Background(), deps)
		if err != nil {
			t.Fatalf("process pending embeddings: %v", err)
		}
		if succeeded+failed == 0 || blocked {
			return
		}
	}
}

// windowTexts is the text each window of the owner whose key is ownerKey holds, of kind kind, by
// the window's id suffix: the first block it covers, or "<block id>/p<n>" for one piece of a
// block too long to hold in one window. A test reads what the writers of windows built
// (itemblocks.Windows: the owner's context, then its blocks' text) rather than spelling it out,
// and maps the text it finds to the vector the fake embedder should answer for it.
//
// It windows every item the block-index tick's window arm is owed first (windowOwedItems): a
// write records an item's blocks and leaves their windows to that tick (INFRA-988), so a test
// reading an item's windows straight after the write stands where the tick has not yet run.
func windowTexts(t *testing.T, database *store.Store, kind, ownerKey string) map[string]string {
	t.Helper()
	windowOwedItems(t, database)
	rows, err := database.Pool.Query(context.Background(),
		`select id, text_snapshot from embeddings where kind = $1 and split_part(id, '#', 1) = $2`, kind, ownerKey)
	if err != nil {
		t.Fatalf("read the windows of %s %s: %v", kind, ownerKey, err)
	}
	defer rows.Close()
	texts := map[string]string{}
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			t.Fatalf("scan a window of %s %s: %v", kind, ownerKey, err)
		}
		texts[strings.TrimPrefix(id, ownerKey+"#")] = text
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the windows of %s %s: %v", kind, ownerKey, err)
	}
	if len(texts) == 0 {
		t.Fatalf("%s %s holds no window; its blocks are not indexed", kind, ownerKey)
	}
	return texts
}

// windowOwedItems writes the windows of every comment, message and ask the block-index tick's
// window arm is owed, as that arm writes them (docs.windowItem, refs.WriteItemWindows), each
// in a transaction of its own. A write of an item records its blocks alone and leaves the
// windows that stand for them to the tick (INFRA-988); a test that reads those windows is
// standing after a tick, and this is that tick's window arm over the items.
func windowOwedItems(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	for _, kind := range []refs.ItemKind{refs.ItemComment, refs.ItemMessage, refs.ItemAsk} {
		owed, err := refs.ItemsOwedWindows(ctx, database.Pool, kind, "", 500)
		if err != nil {
			t.Fatalf("list the %ss owed their windows: %v", kind, err)
		}
		for _, id := range owed {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the window arm's transaction: %v", err)
			}
			written, err := refs.WriteItemWindows(ctx, tx, kind, id)
			if err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("window %s %s: %v", kind, id, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the window arm's transaction: %v", err)
			}
			if !written {
				t.Fatalf("the window arm wrote no window for %s %s", kind, id)
			}
		}
	}
}

// windowOwedOwners runs the block-index tick until its window arm is owed nothing, which is
// what gives every owner the windows no write writes any more (INFRA-988): an item's and a
// document's alike, the latter needing the document service the arm reads the stored version
// through (docs.windowDocument). A test whose subject is what meaning search finds after a
// write stands one tick after that write, and this is the tick.
func windowOwedOwners(t *testing.T, deps Deps) {
	t.Helper()
	service, ok := deps.Docs.(*docs.Service)
	if !ok {
		t.Fatal("the test server holds no document service to run the block-index tick with")
	}
	for range 10 {
		tick, err := service.ReconcileBlockIndex(context.Background(), docs.BlockIndexCursors{}, nil)
		if err != nil {
			t.Fatalf("one pass of the block-index reconciliation: %v", err)
		}
		if tick.Windows == 0 {
			return
		}
	}
	t.Fatal("ten passes of the block-index reconciliation still had owners to window")
}

// embedWindowsAs maps every window of owner ownerKey to vector, so the fake embedder answers it
// for each of them once the queue drains.
func embedWindowsAs(t *testing.T, database *store.Store, embedder *fakeEmbedder, kind, ownerKey string, vector []float32) {
	t.Helper()
	for _, text := range windowTexts(t, database, kind, ownerKey) {
		embedder.vectors[text] = vector
	}
}

// TestSearchFindsAMeaningOnlyMatch is LEGION-549's acceptance criterion: a query sharing no word
// with the right issue, that means the same thing, finds it - here via a fake embedder's
// deterministic cosine match, since keyword search (websearch_to_tsquery) cannot match a query
// term absent from the corpus at all.
func TestSearchFindsAMeaningOnlyMatch(t *testing.T) {
	t.Parallel()
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		"wibbleflorp":                   queryVector(),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "MEAN", title, spec)
	processAllPending(t, database, embedder)

	// Sanity: the keyword leg alone finds nothing for this query in this test's own corpus, so
	// any hit below can only have come from the meaning leg.
	requireNoKeywordHit(t, handler, "q=wibbleflorp")

	response := searchResponse(t, handler, "q=wibbleflorp")
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the embedder is configured and did not fail", response.Degraded)
	}
	// Exactly one result: the issue, at 0.9 cosine similarity. Its own auto-created spec
	// document's body ("Routine upkeep notes.") is never mapped, so it defaults to cosine 0 with
	// the query - below searchMeaningFloor, and does not appear at all.
	if len(response.Results) != 1 || response.Results[0].ID != issue.Key {
		t.Fatalf("Results = %+v, want exactly one result: the issue %q", response.Results, issue.Key)
	}
}

// TestSearchAskStateRidesAMeaningMatch proves an ask hit the meaning query serves
// (searchQueryMeaning, the response not degraded) carries where the ask stands, as a keyword hit
// does, and names the part of the ask it matched. The query shares no word with the ask; the
// window of the ask's parts - its question as the context, then the question, the two options
// and the answer - cosine-matches it, and no part of it shares a term with the query, so the
// block the hit names is the first the window covers, the question.
func TestSearchAskStateRidesAMeaningMatch(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "MEAN", "Bearing upkeep", "Routine upkeep notes.")
	askID := createSearchAsk(t, handler, issue.Key, "Which lubricant for the bearings?", "Clock oil", "Grease")
	given := answerSearchAsk(t, handler, askID, map[string]any{"text": "Clock oil, sparingly."})
	embedWindowsAs(t, database, embedder, "ask_part", "ask/"+askID, angledVector(0.9, 2))
	processAllPending(t, database, embedder)

	response := searchRequest(t, handler, "q=wibbleflorp")
	if degraded := decodeBody[displaymodel.SearchResponse](t, response).Degraded; degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the embedder is configured and did not fail", degraded)
	}
	hit := rawSearchHit(t, rawSearchResults(t, response), "ask", askID)
	ask := rawHitAsk(t, hit)
	if state := rawString(t, ask["state"]); state != "answered" {
		t.Fatalf("state = %q, want answered", state)
	}
	answer := rawAnswer(t, ask)
	if answer.User != "alice" || !answer.At.Equal(given.At) || answer.Text == nil || *answer.Text != "Clock oil, sparingly." {
		t.Fatalf("answer = %#v, want alice's answer %#v", answer, given)
	}
	if block := rawString(t, hit["block_id"]); block != askPartID(t, database, askID, 0) {
		t.Fatalf("block_id = %q, want the ask's question part %q", block, askPartID(t, database, askID, 0))
	}
}

// askPartID is the id of the ask's part at position (AskParts' order: the question, then each
// option, then the answer).
func askPartID(t *testing.T, database *store.Store, askID string, position int) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(context.Background(),
		`select block_id from ask_blocks where ask_id = $1::uuid and position = $2`, askID, position).Scan(&id); err != nil {
		t.Fatalf("read part %d of ask %s: %v", position, askID, err)
	}
	return id
}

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
//nolint:paralleltest // it holds each search's time on the machine's clock to a second, which the load of the package's parallel tests could push past.
func TestSearchAnswersWithinASecondWhileEmbedqueueIsThrottled(t *testing.T) {
	benchtime.TimedRow(t, os.Getenv(benchtime.TimingEnv), searchWhileEmbedqueueIsThrottled)
}

// searchWhileEmbedqueueIsThrottled is the scene of the two rows above; lane says whether each
// search is timed and held to a second (benchtime.Lane).
func searchWhileEmbedqueueIsThrottled(t *testing.T, lane benchtime.Lane) {
	const title, spec = "Celestial navigation device maintenance", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
		"wibbleflorp":                   queryVector(),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	createInteractionIssue(t, handler, "PRIO", title, spec)
	// Embeds while nothing is throttled yet: this is the content a later query below must still
	// find - already embedded, before the saturating bulk traffic simulated next ever starts.
	processAllPending(t, database, embedder)

	// Simulate the queue's background drain (the coverage pass and embedqueue's scan working
	// through a backlog) now saturating the account: every further InputDocument call
	// throttles, forever; InputQuery (a live query's own embedding) keeps succeeding. A second
	// issue, created only now, gives embedqueue perpetual pending work to retry and back off on
	// for the rest of the test - exactly a saturating background drain in progress.
	throttleErr := embedtest.FakeThrottleError{Code: "ThrottlingException"}
	embedder.errFor = map[embed.InputType]error{embed.InputDocument: throttleErr}
	embedder.documentsHeld = make(chan struct{}, 1)
	embedder.releaseDocuments = make(chan struct{})
	createInteractionIssue(t, handler, "SAT", "Other bulk content that never finishes embedding", "Body.")

	bgCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	backgroundDeps := embedqueue.Deps{Store: database, Embedder: embedder}.Paced()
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
	// The drain runs until the searches below are done, then stops.
	defer func() { cancel(); <-done }()

	// The background drain is backing off once a call of it came back throttled, which lengthens
	// its pacing interval past the floor it starts at (RateLimitedEmbedder).
	testwait.Until(t, "the background drain to back off from a throttled call (its pacing interval)", func() (time.Duration, bool) {
		select {
		case <-done:
			t.Fatal("the background drain stopped before any call of it was throttled")
		default:
		}
		interval := backgroundDeps.PaceIntervalForTest()
		return interval, interval > floor
	})

	// The drain's next call of the model service is held there until every search has answered.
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

// TestSearchMeaningFloorExcludesWeakMatches is the regression the floor exists for: a result
// Cohere ranks closest to the query, in a kind otherwise empty of better candidates, is not the
// same thing as a relevant result. Below searchMeaningFloor the content never reaches legs at
// all; at or above it, it does.
func TestSearchMeaningFloorExcludesWeakMatches(t *testing.T) {
	t.Parallel()
	const belowFloor = 0.1 // < searchMeaningFloor (0.25)
	const atFloor = 0.25
	const weakTitle, lineTitle, spec = "Unrelated quarterly budget notes", "Right at the line", "Body text."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(weakTitle, spec): angledVector(belowFloor, 2),
		issueEmbeddingText(lineTitle, spec): angledVector(atFloor, 3),
		"wibbleflorp":                       queryVector(),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	weak := createInteractionIssue(t, handler, "WEAK", weakTitle, spec)
	line := createInteractionIssue(t, handler, "LINE", lineTitle, spec)
	processAllPending(t, database, embedder)

	response := searchResponse(t, handler, "q=wibbleflorp")
	ids := make(map[string]bool, len(response.Results))
	for _, result := range response.Results {
		ids[result.ID] = true
	}
	if ids[weak.Key] {
		t.Errorf("a %.2f-similarity match appeared in results; want it excluded below searchMeaningFloor (0.25)", belowFloor)
	}
	if !ids[line.Key] {
		t.Errorf("a %.2f-similarity match (at the floor) did not appear; want >= searchMeaningFloor included", atFloor)
	}
}

// TestSearchAnswersKeywordOnlyWhenTheEmbedderFails is the acceptance criterion "with the embedder
// down, search answers with keyword results and says it did": a request whose query embedding
// fails still returns the ordinary keyword hit, with Degraded naming why. The issue create's
// related-item check tries the embedder too, so only calls made after it answered are the
// search's.
func TestSearchAnswersKeywordOnlyWhenTheEmbedderFails(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{err: errors.New("bedrock: simulated outage")}
	handler, _, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "DEGR", "Astrolabe calibration guide", "Keyword body text.")
	embedder.callsMu.Lock()
	before := embedder.calls
	embedder.callsMu.Unlock()

	response := searchResponse(t, handler, "q=astrolabe")
	if response.Degraded != contracts.SearchDegradedEmbedderUnavailable {
		t.Fatalf("Degraded = %q, want %q", response.Degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	if len(response.Results) != 1 || response.Results[0].ID != issue.Key {
		t.Fatalf("Results = %+v, want the one keyword match for %q", response.Results, issue.Key)
	}
	embedder.callsMu.Lock()
	defer embedder.callsMu.Unlock()
	if embedder.calls == before {
		t.Error("the search never called the embedder; the fallback path should still try the query's embedding")
	}
}

// TestSearchAnswersKeywordOnlyWithNoEmbedderConfigured covers the other half of "a Dispatch
// without model-service credentials": Deps.Embedder is nil, exactly the production boot state
// when the default Bedrock client's AWS config load fails (cmd/dispatch's newEmbedder), and
// search still answers, keyword-only, saying so.
func TestSearchAnswersKeywordOnlyWithNoEmbedderConfigured(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "NOEM", "Astrolabe calibration guide", "Keyword body text.")

	response := searchResponse(t, handler, "q=astrolabe")
	if response.Degraded != contracts.SearchDegradedEmbedderUnavailable {
		t.Fatalf("Degraded = %q, want %q", response.Degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	if len(response.Results) != 1 || response.Results[0].ID != issue.Key {
		t.Fatalf("Results = %+v, want the one keyword match for %q", response.Results, issue.Key)
	}
}

// TestSearchSkipsTheEmbedderForAStopWordOnlyQuery proves runSearch's numnode check runs before
// the one model-service call it ever makes: a query whose websearch_to_tsquery is empty (pure
// stopwords) answers with no results without ever paying for a query embedding, configured
// embedder and all. The issue create's related-item check embeds its own text, so only calls
// made after it answered are the search's.
func TestSearchSkipsTheEmbedderForAStopWordOnlyQuery(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{}
	handler, _, _ := newTestServer(t, testServerOptions{embedder: embedder})
	createInteractionIssue(t, handler, "SKIP", "Astrolabe calibration guide", "Keyword body text.")
	embedder.callsMu.Lock()
	before := embedder.calls
	embedder.callsMu.Unlock()

	response := searchResponse(t, handler, "q=the")
	if len(response.Results) != 0 {
		t.Fatalf("Results = %+v, want none for a stopword-only query", response.Results)
	}
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty - a stopword-only query never reaches the embedder at all", response.Degraded)
	}
	embedder.callsMu.Lock()
	defer embedder.callsMu.Unlock()
	if searchCalls := embedder.calls - before; searchCalls != 0 {
		t.Errorf("embedder calls by the search = %d, want 0 - the numnode check must short-circuit before embedQuery", searchCalls)
	}
}

// TestSearchFusesAnItemFoundByBothListsAboveOneFoundOnlyByMeaning exercises the score
// search.go's "fused" CTE sums (grouped by (kind, id), the invariant Round 3's review of PR #1764
// flagged a second per-kind list must preserve): reciprocal rank fusion of the lists that hold a
// hit (searchBM25FusedSQL), each contributing 1/(searchFusionK + place). An
// issue the query both keyword-matches and whose embedding cosine-matches at 0.9 is first on every
// list: the body list (its title and spec hold both words), the title list (its name holds every
// word) and the meaning list, so it scores 3/61. An issue the query shares no word with (so it never
// enters a keyword list at all) and whose embedding cosine-matches at a weaker 0.4 (above
// searchMeaningFloor, so it still reaches legs) is second on the meaning list alone and scores 1/62.
// Summing the lists, rather than taking the better one, is what puts an item both halves found
// above the same item one half found - asserted here against each of its own terms.
func TestSearchFusesAnItemFoundByBothListsAboveOneFoundOnlyByMeaning(t *testing.T) {
	t.Parallel()
	const bothTitle, bothSpec = "Harbor lantern inspection report", "Body text one."
	const meaningOnlyTitle, meaningOnlySpec = "Unrelated maintenance budget request", "Body text two."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(bothTitle, bothSpec):               angledVector(0.9, 2), // keyword match and a strong cosine match: both lists
		issueEmbeddingText(meaningOnlyTitle, meaningOnlySpec): angledVector(0.4, 3), // no shared word with the query, a weaker cosine match: meaning list only
		"lantern inspection":                                  queryVector(),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	both := createInteractionIssue(t, handler, "FUSE", bothTitle, bothSpec)
	meaningOnly := createInteractionIssue(t, handler, "FUSM", meaningOnlyTitle, meaningOnlySpec)
	processAllPending(t, database, embedder)

	response := searchResponse(t, handler, "q="+url.QueryEscape("lantern inspection"))
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	var scoreBoth, scoreMeaningOnly float64
	var sawBoth, sawMeaningOnly bool
	for _, result := range response.Results {
		switch result.ID {
		case both.Key:
			scoreBoth, sawBoth = result.Rank, true
		case meaningOnly.Key:
			scoreMeaningOnly, sawMeaningOnly = result.Rank, true
		}
	}
	if !sawBoth || !sawMeaningOnly {
		t.Fatalf("expected both issues in the results; got %+v", response.Results)
	}
	// Each list's first place is worth 1/61 and its second 1/62 (searchFusionK is 60).
	first, second := 1.0/(searchFusionK+1), 1.0/(searchFusionK+2)
	keywordAlone := first + first // the body list and the title list
	meaningAlone := first
	wantBoth := keywordAlone + meaningAlone
	wantMeaningOnly := second
	if math.Abs(scoreBoth-wantBoth) > 1e-6 {
		t.Errorf("score for the both-lists issue = %v, want %v (first on the body, the title and the meaning list, 3/61)", scoreBoth, wantBoth)
	}
	if math.Abs(scoreMeaningOnly-wantMeaningOnly) > 1e-6 {
		t.Errorf("score for the meaning-only issue = %v, want %v (second on the meaning list alone, 1/62)", scoreMeaningOnly, wantMeaningOnly)
	}
	if scoreBoth <= keywordAlone || scoreBoth <= meaningAlone {
		t.Errorf("fused score for the both-lists issue = %v, want it above either leg alone (%v keyword, %v meaning)",
			scoreBoth, keywordAlone, meaningAlone)
	}
	if scoreBoth <= scoreMeaningOnly {
		t.Errorf("fused score for the both-lists issue = %v, want it greater than the meaning-only issue's %v", scoreBoth, scoreMeaningOnly)
	}
}

// TestSearchNeverRanksAVectorOfAnotherIdentity is INFRA-393's "search never compares a query with
// a vector of another identity": an issue whose vector another model or place made scores closer
// to the query than the issue embedded by the query's own embedder, and still never appears as a
// meaning hit, while the right-identity issue does. Recording the same vector under the query
// embedder's identity then ranks it first, so its absence was the identity alone.
func TestSearchNeverRanksAVectorOfAnotherIdentity(t *testing.T) {
	t.Parallel()
	const rightTitle, foreignTitle, spec = "Celestial navigation device maintenance", "Sextant mirror alignment checklist", "Routine upkeep notes."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		issueEmbeddingText(rightTitle, spec):   angledVector(0.5, 2),
		issueEmbeddingText(foreignTitle, spec): angledVector(0.95, 3),
		"wibbleflorp":                          queryVector(),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	right := createInteractionIssue(t, handler, "RGHT", rightTitle, spec)
	foreign := createInteractionIssue(t, handler, "FRGN", foreignTitle, spec)
	processAllPending(t, database, embedder)

	const otherIdentity = "azure:other.example/embed-v-4-0"
	setModel := func(identity string) {
		t.Helper()
		tag, err := database.Pool.Exec(context.Background(), "update embeddings set model = $1 where kind = 'issue' and id = $2", identity, foreign.Key)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("record issue %s's vector under %q: %v (rows %d)", foreign.Key, identity, err, tag.RowsAffected())
		}
	}
	setModel(otherIdentity)

	response := searchResponse(t, handler, "q=wibbleflorp")
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	if len(response.Results) != 1 || response.Results[0].ID != right.Key {
		t.Fatalf("Results = %+v, want exactly the right-identity issue %q, never %q's %q vector", response.Results, right.Key, foreign.Key, otherIdentity)
	}

	setModel(embedder.Identity())
	response = searchResponse(t, handler, "q=wibbleflorp")
	if len(response.Results) != 2 || response.Results[0].ID != foreign.Key || response.Results[1].ID != right.Key {
		t.Fatalf("Results = %+v, want %q (0.95) then %q (0.5) once both vectors carry the query's identity", response.Results, foreign.Key, right.Key)
	}
}

// TestSearchOnAProcessWhoseEmbedderIsNotActiveAnswersItsTextMatches: a process whose embedder's
// identity is not the active one (embedqueue's active identity) embeds the query with its own
// identity, and every stored vector is the active identity's, so it answers its text matches only,
// with no error and not degraded, as a deployment that changed its embedder does until it has
// embedded again. A meaning-only match by another identity's vector, however close, is not a hit.
func TestSearchOnAProcessWhoseEmbedderIsNotActiveAnswersItsTextMatches(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		"Astrolabe calibration guide": angledVector(0.3, 2),
		"Celestial instrument upkeep": angledVector(0.95, 3),
		"astrolabe":                   queryVector(),
	}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	keyword := createInteractionIssue(t, handler, "INAC", "Astrolabe calibration guide", "Routine upkeep notes.")
	createInteractionIssue(t, handler, "INAM", "Celestial instrument upkeep", "Routine upkeep notes.")
	processAllPending(t, database, embedder)
	if _, err := database.Pool.Exec(context.Background(), `update embeddings set model = 'azure:active.example/embed-v-4-0' where embedding is not null`); err != nil {
		t.Fatalf("record every vector under the active identity: %v", err)
	}

	response := searchResponse(t, handler, "q=astrolabe")
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the query embedded", response.Degraded)
	}
	if len(response.Results) != 1 || response.Results[0].ID != keyword.Key {
		t.Fatalf("Results = %+v, want only the text match %q", response.Results, keyword.Key)
	}
}

// recordingEmbedder is fakeEmbedder, also keeping every text it was asked to embed.
type recordingEmbedder struct {
	*fakeEmbedder
	mu    sync.Mutex
	texts []string
}

func (r *recordingEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	r.mu.Lock()
	r.texts = append(r.texts, texts...)
	r.mu.Unlock()
	return r.fakeEmbedder.Embed(ctx, texts, inputType)
}

// maxBlock is a body of one block of exactly contracts.DispatchBlockUnits characters: word
// repeated, then filler up to the bound, ending in a letter so no trimming can shorten it.
func maxBlock(word string) string {
	body := strings.Repeat(word+" ", contracts.DispatchBlockUnits/(len(word)+1))
	return body + strings.Repeat("x", contracts.DispatchBlockUnits-len(body))
}

// TestACommentAndMessageOfOneLongestBlockReachTheEmbedderWhole: a comment and a message of one
// block at DISPATCH_BLOCK_UNITS, written through the API, reach the embedder whole once the
// queue drains. A block longer than one window's budget is embedded as the pieces that cover it
// (itemblocks.Windows), so "whole" is now across those pieces rather than in one text: every
// stretch of the block stands in a piece the embedder was given, and no tail of a block the
// server accepted goes unsearched. Before windows the block reached the embedder as one text,
// which held because the block bound and the embedder's input bound (embed.MaxInputRunes)
// agree; a block past either bound had no vector for its tail at all, which is what windows fix.
func TestACommentAndMessageOfOneLongestBlockReachTheEmbedderWhole(t *testing.T) {
	t.Parallel()
	embedder := &recordingEmbedder{fakeEmbedder: &fakeEmbedder{}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "LONG", "Longest bodies", "Body text.")
	commentBody, messageBody := maxBlock("astrolabe"), maxBlock("sextant")
	comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": commentBody}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", comment.Code, comment.Body.String())
	}
	message := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": messageBody}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("create message: status=%d body=%s", message.Code, message.Body.String())
	}
	// The writes record the blocks; the tick's window arm writes the windows the embedder is
	// given (INFRA-988).
	windowOwedOwners(t, deps)
	processAllPending(t, database, embedder)

	embedder.mu.Lock()
	embedded := make([]string, len(embedder.texts))
	copy(embedded, embedder.texts)
	embedder.mu.Unlock()
	bodies := map[string]string{
		"comment/" + decodeBody[model.Comment](t, comment).ID: commentBody,
		"message/" + decodeBody[model.Message](t, message).ID: messageBody,
	}
	for owner, body := range bodies {
		if len(body) != contracts.DispatchBlockUnits {
			t.Fatalf("%s body is %d characters, want %d", owner, len(body), contracts.DispatchBlockUnits)
		}
		requireEveryStretchEmbedded(t, owner, body, embedded)
	}
	var notCurrent int
	if err := database.Pool.QueryRow(context.Background(),
		"select count(*) from embeddings where kind in ('comment_block', 'message_block') and (embedding is null or embedded_hash is distinct from content_hash)").Scan(&notCurrent); err != nil {
		t.Fatalf("count unembedded rows: %v", err)
	}
	if notCurrent != 0 {
		t.Errorf("%d comment or message windows are not embedded at their text after the queue drained", notCurrent)
	}
}

// requireEveryStretchEmbedded fails unless every stretch of body stands whole in one of the
// texts the embedder was given: body is cut into the lengths one window holds (embed's own
// windowTextChars, read here as the longest stretch the pieces are built from), and each cut
// must be a substring of some embedded text. A piece that dropped a stretch, or cut one in two
// with no piece holding it whole, fails.
func requireEveryStretchEmbedded(t *testing.T, owner, body string, embedded []string) {
	t.Helper()
	const stretch = 1200 // embed.windowTextChars, the most block text one window holds
	runes := []rune(body)
	for start := 0; start < len(runes); start += stretch {
		want := string(runes[start:min(start+stretch, len(runes))])
		if !slices.ContainsFunc(embedded, func(text string) bool { return strings.Contains(text, want) }) {
			t.Errorf("the %d characters of %s from %d reached no window the embedder was given", len(want), owner, start)
			return
		}
	}
}

// TestSearchAndWritesRideOutAnAzureOutage drives the real embed.AzureClient against a stand-in
// Azure endpoint. While it answers 500, search answers its keyword hits and says it is
// degraded, a message is still written, and the queue keeps the message's row pending rather
// than dead-lettering it (the canary call fails too, so the failure is never the row's own).
// Once the endpoint answers 200 and the queue runs again, the message is embedded under the
// Azure identity, the coverage report says so, and search ranks it by meaning, not degraded.
// The post is a message because the present's meaning search reads message windows and finds no
// comment by meaning alone (searchMeaningUnindexedKinds).
func TestSearchAndWritesRideOutAnAzureOutage(t *testing.T) {
	t.Parallel()
	const messageBody = "Recalibrate the theodolite before the survey."
	var healthy atomic.Bool
	azure := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !healthy.Load() {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"code":"InternalServerError"}}`))
			return
		}
		var request struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		data := make([]item, len(request.Input))
		for i, text := range request.Input {
			// The message's own text reaches this endpoint inside the window of its blocks: the
			// issue's title, which gives the block its context, and then the block.
			vector := defaultVector()
			switch {
			case strings.Contains(text, messageBody):
				vector = angledVector(0.9, 2)
			case text == "wibbleflorp":
				vector = queryVector()
			}
			data[i] = item{Index: i, Embedding: vector}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	testcleanup.Add(t, azure.Close)
	client, err := embed.NewAzure(embed.AzureConfig{
		Endpoint: azure.URL + "/models", Deployment: "embed-v-4-0", TokensPerMinute: 300_000,
		APIKey: "test-key", HTTPClient: azure.Client(),
	})
	if err != nil {
		t.Fatalf("build the Azure client: %v", err)
	}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: client})
	issue := createInteractionIssue(t, handler, "AZUR", "Astrolabe calibration guide", "Keyword body text.")

	degraded := searchResponse(t, handler, "q=astrolabe")
	if degraded.Degraded != contracts.SearchDegradedEmbedderUnavailable {
		t.Fatalf("Degraded = %q while Azure answers 500, want %q", degraded.Degraded, contracts.SearchDegradedEmbedderUnavailable)
	}
	if len(degraded.Results) != 1 || degraded.Results[0].ID != issue.Key {
		t.Fatalf("Results = %+v while Azure answers 500, want the one keyword match %q", degraded.Results, issue.Key)
	}
	message := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": messageBody}, "alice")
	if message.Code != http.StatusCreated {
		t.Fatalf("create message while Azure answers 500: status=%d body=%s", message.Code, message.Body.String())
	}
	messageID := decodeBody[model.Message](t, message).ID

	ctx := context.Background()
	// The message's windows are the tick's to write, and it writes them while Azure is down:
	// a window is a row, not a vector.
	windowOwedOwners(t, deps)
	fillCoverageCounts(t, database)
	processAllPending(t, database, client)
	var embeddedDuringOutage, dead bool
	messageWindow := "select %s from embeddings where kind = 'message_block' and split_part(id, '#', 1) = 'message/' || $1"
	if err := database.Pool.QueryRow(ctx, fmt.Sprintf(messageWindow, "embedding is not null, dead"), messageID).Scan(&embeddedDuringOutage, &dead); err != nil {
		t.Fatalf("read the window of the message's blocks: %v", err)
	}
	if embeddedDuringOutage || dead {
		t.Fatalf("message row embedded=%v dead=%v while Azure answers 500, want pending: not embedded, not dead", embeddedDuringOutage, dead)
	}

	// The outage put every row into retry backoff; bring their next attempt to now rather than
	// wait it out, as the queue's own scan would once the backoff passed.
	if _, err := database.Pool.Exec(ctx, "update embeddings set next_attempt_at = now() where embedded_hash is distinct from content_hash"); err != nil {
		t.Fatalf("end the retry backoff: %v", err)
	}
	healthy.Store(true)
	processAllPending(t, database, client)

	var identity string
	var current bool
	if err := database.Pool.QueryRow(ctx, fmt.Sprintf(messageWindow, "coalesce(model, ''), embedding is not null and embedded_hash = content_hash"), messageID).Scan(&identity, &current); err != nil {
		t.Fatalf("read the window of the message's blocks: %v", err)
	}
	if !current || identity != client.Identity() {
		t.Fatalf("the message's window current=%v model=%q once Azure answers 200, want current under %q", current, identity, client.Identity())
	}
	report := searchCoverageResponse(t, handler)
	requireCoverageIdentity(t, report, client.Identity(), "azure", "embed-v-4-0")
	if report.Kinds.MessageBlock.Current != 1 || report.Kinds.MessageBlock.Lacking != 0 {
		t.Errorf("message_block coverage = %+v, want the message's one window current", report.Kinds.MessageBlock)
	}

	recovered := searchResponse(t, handler, "q=wibbleflorp")
	if recovered.Degraded != "" {
		t.Fatalf("Degraded = %q once Azure answers 200, want empty", recovered.Degraded)
	}
	if len(recovered.Results) != 1 || recovered.Results[0].Kind != "message" || recovered.Results[0].ID != messageID {
		t.Fatalf("Results = %+v once Azure answers 200, want the message %q as a meaning hit", recovered.Results, messageID)
	}
}

// searchHit is the one result of kind and id, failing the test when the page lacks it.
func searchHit(t *testing.T, response displaymodel.SearchResponse, kind, id string) displaymodel.SearchResult {
	t.Helper()
	for _, result := range response.Results {
		if result.Kind == kind && result.ID == id {
			return result
		}
	}
	t.Fatalf("results = %+v, want a %s hit %q", response.Results, kind, id)
	return displaymodel.SearchResult{}
}

// requireNoKeywordHit fails unless the keyword leg alone (?keywords_only=true) finds nothing for
// the query in the corpus handler serves, so a hit the test then asserts on that same handler can
// only have come from the meaning leg.
func requireNoKeywordHit(t *testing.T, handler http.Handler, query string) {
	t.Helper()
	if keywordOnly := searchResponse(t, handler, query+"&keywords_only=true"); len(keywordOnly.Results) != 0 {
		t.Fatalf("the keyword leg alone found %d results for %s, want none: %+v",
			len(keywordOnly.Results), query, keywordOnly.Results)
	}
}

// TestMeaningSearchFindsAMessageByItsBestBlock: a message of three paragraphs is embedded as one
// window over all three, and a hit on that window names the block whose own text ranks highest
// for the query, not the message's first block. A message keeps no block texts of its own, so
// each covered block is ranked on the excerpt its row holds (searchPageAndTailReading), which
// for paragraphs this short is the whole paragraph.
func TestMeaningSearchFindsAMessageByItsBestBlock(t *testing.T) {
	t.Parallel()
	const query = "theodolite recalibration"
	embedder := &fakeEmbedder{vectors: map[string][]float32{query: queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "BEST", "Survey gear", "Body text.")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Alpha notes on the mounting bracket.\n\nBeta notes on the tripod legs.\n\nThe theodolite needs recalibration before the survey.",
	}, "alice")
	windows := windowTexts(t, database, "message_block", "message/"+message.ID)
	if len(windows) != 1 || windows["b1"] == "" {
		t.Fatalf("the message's windows = %v, want one window named for its first block", windows)
	}
	embedWindowsAs(t, database, embedder, "message_block", "message/"+message.ID, angledVector(0.9, 2))
	processAllPending(t, database, embedder)

	response := searchResponse(t, handler, "q="+url.QueryEscape(query))
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	hit := searchHit(t, response, "message", message.ID)
	if hit.BlockID == nil || *hit.BlockID != "b3" {
		t.Fatalf("block_id = %v, want b3, the block holding the query's words", hit.BlockID)
	}
}

// TestALongBlocksTailIsFoundByMeaning is what windows are for: one message block of the most
// text a block may hold (contracts.DispatchBlockUnits), many times what one window holds, whose
// only distinctive passage is at its end. The block is embedded as the pieces that cover it
// (itemblocks.Windows), and the piece holding its tail is the only one this query matches. The
// query shares no term with the message, so no keyword leg can find it, and the hit names the
// long block. The block is a message's because the present finds no document or comment by
// meaning alone (searchMeaningUnindexedKinds).
func TestALongBlocksTailIsFoundByMeaning(t *testing.T) {
	t.Parallel()
	const tail = "Vernier scales are read against the limb."
	const line = "Routine survey notes repeated at length. "
	embedder := &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "TAIL", "Long block", "Body text.")
	body := strings.Repeat(line, (contracts.DispatchBlockUnits-len(tail))/len(line)) + tail
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": body}, "alice")

	// The piece holding the tail is the only window mapped to a match: it is a later piece of
	// one block, so the passage it holds is past the block's first window.
	block := embedLongBlocksTail(t, database, embedder, "message_block", "message/"+message.ID, tail)
	processAllPending(t, database, embedder)

	requireNoKeywordHit(t, handler, "q=wibbleflorp")
	response := searchResponse(t, handler, "q=wibbleflorp")
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	hit := searchHit(t, response, "message", message.ID)
	if hit.BlockID == nil || *hit.BlockID != block {
		t.Fatalf("block_id = %v, want the long block %q", hit.BlockID, block)
	}
}

// embedLongBlocksTail maps the one window of ownerKey's windows of kind that holds tail to a
// vector near the query, fails t unless that window is a piece of one long block past its first
// (itemblocks' pieces, `<block>/p<n>`), and answers that block's id.
func embedLongBlocksTail(t *testing.T, database *store.Store, embedder *fakeEmbedder, kind, ownerKey, tail string) string {
	t.Helper()
	windows := windowTexts(t, database, kind, ownerKey)
	piece := ""
	for suffix, held := range windows {
		if strings.Contains(held, tail) {
			piece = suffix
			embedder.vectors[held] = angledVector(0.9, 2)
		}
	}
	if piece == "" || strings.HasSuffix(piece, "/p1") || !strings.Contains(piece, "/p") {
		t.Fatalf("the window holding the tail is %q of %d windows, want a piece of the long block past its first", piece, len(windows))
	}
	return strings.Split(piece, "/p")[0]
}

// TestAnOptionIsTheHitThroughTheWindowHoldingItsQuestion: an ask's parts stand in one window,
// named for the question that gives them their context, and a search for the one line of an
// option finds the ask through that window and names the option's own part - not the question,
// which the window is named for and whose text is its context.
func TestAnOptionIsTheHitThroughTheWindowHoldingItsQuestion(t *testing.T) {
	t.Parallel()
	const query = "graphite powder"
	embedder := &fakeEmbedder{vectors: map[string][]float32{query: queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "OPTS", "Lubricant choice", "Body text.")
	askID := createSearchAsk(t, handler, issue.Key, "Which lubricant for the bearings?", "Clock oil", "Graphite powder")
	question, option := askPartID(t, database, askID, 0), askPartID(t, database, askID, 2)
	windows := windowTexts(t, database, "ask_part", "ask/"+askID)
	if len(windows) != 1 || windows[question] == "" {
		t.Fatalf("the ask's windows = %v, want one window named for its question part %q", windows, question)
	}
	embedWindowsAs(t, database, embedder, "ask_part", "ask/"+askID, angledVector(0.9, 2))
	processAllPending(t, database, embedder)

	response := searchResponse(t, handler, "q="+url.QueryEscape(query))
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	hit := searchHit(t, response, "ask", askID)
	if hit.BlockID == nil || *hit.BlockID != option {
		t.Fatalf("block_id = %v, want the option's part %q rather than the question's %q", hit.BlockID, option, question)
	}
}

// uploadSearchDocument uploads one markdown document to the issue and answers its artifact.
func uploadSearchDocument(t *testing.T, handler http.Handler, issueKey, name, body string) model.Artifact {
	t.Helper()
	uploaded := multipartRequest(t, handler, "/api/v1/issues/"+issueKey+"/artifacts", map[string]string{"name": name},
		"body.md", "text/markdown", []byte(body), "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload %s: status=%d body=%.200s", name, uploaded.Code, uploaded.Body.String())
	}
	return decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact
}

// TestMeaningSearchFindsOtherItemsPastOneLongMessagesWindows is why a window arm takes
// searchWindowCandidates candidates rather than the contracts.SearchKindDepth items it keeps.
// One message of more than that many windows, every one of them matching the query more
// closely than anything else, fills the message arm on its own; the arm's `distinct on (id)`
// then yields that one message, and every other message the query matches by meaning is lost.
// An ask, whose arm is its own, stands beside them as the rest of the page.
//
// The message arm reads an exact order here with no index dropped: its walk of the message
// windows' own index (searchMeaningCandidates) finds fewer rows than its limit in a corpus this
// small, so the arm takes the exact sort of the same rows instead, and only the candidate depth
// decides which items survive.
func TestMeaningSearchFindsOtherItemsPastOneLongMessagesWindows(t *testing.T) {
	t.Parallel()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, "CROWD", "Crowded windows", "Body text.")
	// One block per window: a block of exactly the most block text a window holds
	// (embed's windowTextChars) leaves no room for the one after it.
	const windowChars = 1200
	paragraphs := make([]string, contracts.SearchKindDepth+1)
	for index := range paragraphs {
		line := fmt.Sprintf("Passage %04d of the long message. ", index)
		paragraphs[index] = strings.Repeat(line, 1+windowChars/len(line))[:windowChars]
	}
	long := createIssueMessage(t, handler, issue.Key, map[string]any{"body": strings.Join(paragraphs, "\n\n")}, "alice")
	short := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "A short note on the same subject."}, "alice")
	ask := createIssueAsk(t, handler, issue.Key, "One question on the same subject?")

	// The posts record their blocks; windowTexts writes the windows the tick owes them first.
	windows := windowTexts(t, database, "message_block", "message/"+long.ID)
	if len(windows) <= contracts.SearchKindDepth {
		t.Fatalf("the long message holds %d windows, want more than the %d items an arm keeps", len(windows), contracts.SearchKindDepth)
	}
	// The long message's windows are the nearest rows of the message arm, so at a candidate
	// depth of SearchKindDepth they are all of it. Each window has a vector of its own, a hair
	// apart from the next and every one nearer the query than the short message's, so the exact
	// order below has one total order. The lowest of them, 0.9 - 0.0001 x the window count, stays
	// far above the short message's 0.5.
	for index, id := range slices.Sorted(maps.Keys(windows)) {
		embedder.vectors[windows[id]] = angledVector(0.9-float64(index)*0.0001, 10+index)
	}
	embedWindowsAs(t, database, embedder, "message_block", "message/"+short.ID, angledVector(0.5, 3))
	embedWindowsAs(t, database, embedder, "ask_part", "ask/"+ask, angledVector(0.5, 4))
	processAllPending(t, database, embedder)

	requireNoKeywordHit(t, handler, "q=wibbleflorp")
	response := searchResponse(t, handler, "q=wibbleflorp")
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	searchHit(t, response, "message", long.ID)
	searchHit(t, response, "message", short.ID)
	searchHit(t, response, "ask", ask)
}

// TestProjectScopedSearchFindsItsMessagesPastMoreNearerWindowsThanTheArmTakes holds a window
// arm's project predicate inside its candidate limit. The arm takes searchWindowCandidates
// windows through its index. A project filter above that limit would let the windows of every
// project fill the candidate set, and would then keep whichever of them belong to the project
// that asked, so a small project's windows lose to a larger project's nearer ones. The message
// arm reads the project on the window row itself (meaningProjectScope.candidateProject) inside
// its candidate select, so the limit is spent on that project alone.
//
// The fill's row is recorded done, because this is the world the column's own predicate is
// read in: every row here was written by this release's writers and carries its project
// already, and a deployment reaches that state at the boot after the pass finishes
// (meaningStatementFor). Until it does, a scoped search reads the owner each arm joins, which
// the test below and TestAProjectScopedSearchAnswersWhileTheFillIsStillLabelling stand on.
func TestProjectScopedSearchFindsItsMessagesPastMoreNearerWindowsThanTheArmTakes(t *testing.T) {
	t.Parallel()
	requireMessagesPastAnotherProjectsCrowd(t, true)
}

// TestProjectScopedSearchFindsItsMessagesPastThatCrowdWhileTheFillIsStillLabelling is the test
// above in the one state it does not cover: the fill window, where meaningStatementFor serves
// the joined statement because the progress row does not read done yet. The joined message arm
// reads the project off the message's issue (i.project_key) inside its candidate select, as the
// scoped arm reads the row's own column there, so the other project's crowd takes none of the
// arm's candidates in that window either.
func TestProjectScopedSearchFindsItsMessagesPastThatCrowdWhileTheFillIsStillLabelling(t *testing.T) {
	t.Parallel()
	requireMessagesPastAnotherProjectsCrowd(t, false)
}

// requireMessagesPastAnotherProjectsCrowd is the two tests above, with the fill's progress row
// recorded as filled says. Project MINE holds three messages at cosine 0.5, and project LOUD a
// crowd one window more than the message arm takes, every one of them nearer to the query than
// anything MINE owns. A search scoped to MINE finds all three of its messages.
//
// The crowd is windows of one real message of LOUD (crowdOneItemsWindows): the message arm joins
// each window to its message inside the candidate select, so a window of no message would be
// dropped before the limit and crowd nothing. The control is the same query with no project:
// unscoped, the arm's whole candidate set is the crowd, and MINE's messages are returned by nothing,
// which makes the scoped assertion a test of the predicate's place rather than of the fixture.
func requireMessagesPastAnotherProjectsCrowd(t *testing.T, filled bool) {
	t.Helper()
	embedder := &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	loud := createInteractionIssue(t, handler, "LOUD", "Another project's issue", "Body text.")
	mine := createInteractionIssue(t, handler, "MINE", "This project's issue", "Body text.")

	own := make([]string, 0, 3)
	for index := range cap(own) {
		message := createIssueMessage(t, handler, mine.Key,
			map[string]any{"body": fmt.Sprintf("Message %d this project wants back.", index)}, "alice")
		own = append(own, message.ID)
		embedWindowsAs(t, database, embedder, "message_block", "message/"+message.ID, angledVector(0.5, 2+index))
	}
	crowd := createIssueMessage(t, handler, loud.Key, map[string]any{"body": "A message of another project."}, "alice")
	crowdOneItemsWindows(t, database, embedder, "message", refs.ItemMessage.WindowOwnerKey(crowd.ID), "LOUD",
		searchWindowCandidates+1, angledVector(0.9, 1))
	processAllPending(t, database, embedder)
	recordEmbeddingProjectKeyFill(t, database, filled)
	if done := embeddingProjectKeyFillIsDone(t, database); done != filled {
		t.Fatalf("the progress row reads done=%t, want %t, so this fixture is not the state it is written for", done, filled)
	}

	requireNoKeywordHit(t, handler, "q=wibbleflorp&project=MINE")
	response := searchResponse(t, handler, "q=wibbleflorp&project=MINE")
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty", response.Degraded)
	}
	for _, id := range own {
		searchHit(t, response, "message", id)
	}

	// The control: with no project named, the crowd is the whole candidate set and none of this
	// project's messages is reachable at all.
	unscoped := searchResponse(t, handler, "q=wibbleflorp")
	searchHit(t, unscoped, "message", crowd.ID)
	for _, result := range unscoped.Results {
		if result.Kind == "message" && slices.Contains(own, result.ID) {
			t.Fatalf("the unscoped search returned %s, so the crowd of %d windows does not fill the arm's %d candidates and this test proves nothing",
				result.ID, searchWindowCandidates+1, searchWindowCandidates)
		}
	}
}

// TestAFilteredMeaningSearchFindsTheMessageItsFiltersKeep holds q's own three filters
// (searchRowFilters) inside a window arm's candidate limit. The route says ?status=, ?author= and
// ?updated_since= narrow every leg of the search (the route files of GET /api/v1/search), and the
// message arm applies all three inside its ordered, limited candidate select
// (buildSearchMeaningBody), in every project scope. A filter applied above that limit would let
// one crowd of windows the filter cuts fill the candidate set, and the message the filter keeps
// would be answered by nothing at all. A filtered search runs the joined statement whatever
// project it names (meaningStatementFor), so there is a case here for each filter, unscoped and
// scoped.
//
// The fixture is the crowd test's above with one filter's other side on every row of the crowd:
// searchWindowCandidates+1 windows, one more than the arm takes and every one of them nearer to
// the query than the message under test, of one real message - of bob rather than alice, on an
// issue in todo rather than in triage, written before the watermark rather than after it. Real,
// because each filter reads the message's own row and its issue, and a window of no message is
// dropped by the arm's own join instead, which would hold nothing about the filters. The crowd is
// of the same project as the message, so a project predicate cannot be what cuts it in the scoped
// case either. The control is the same search with no filter, unscoped and scoped: there the crowd
// is the arm's whole candidate set, so the message under test is not found, and what finds it in
// each case is the filter.
//
// The fill's row reads done, so the unfiltered scoped control runs the statement a deployment
// past the fill runs, which reads the project on the window row (meaningStatementFor).
func TestAFilteredMeaningSearchFindsTheMessageItsFiltersKeep(t *testing.T) {
	t.Parallel()
	const project = "FLTR"
	embedder := &fakeEmbedder{vectors: map[string][]float32{"wibbleflorp": queryVector()}}
	handler, database, _ := newTestServer(t, testServerOptions{embedder: embedder})
	loud := createInteractionIssue(t, handler, project, "The issue every filter cuts", "Body text.")
	crowd := createIssueMessage(t, handler, loud.Key,
		map[string]any{"body": "A message every filter cuts."}, "bob")
	if patch := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+loud.Key,
		map[string]any{"status": "todo"}, "alice"); patch.Code != http.StatusOK {
		t.Fatalf("move the crowd's issue to todo: status=%d body=%s", patch.Code, patch.Body.String())
	}

	// The watermark is the database's own clock, the clock every row's time is written by, read
	// between the two messages: the crowd's is behind it and the message under test ahead of it.
	var cut time.Time
	if err := database.Pool.QueryRow(context.Background(), "select now()").Scan(&cut); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}

	// The project is the first issue's, so the second is created in it rather than with it
	// (createSearchIssue): both messages have to be of one project for the scoped case to turn
	// on the filter rather than on the project predicate.
	mine := createSearchIssue(t, handler, project, "The issue every filter keeps", "Body text.")
	kept := createIssueMessage(t, handler, mine,
		map[string]any{"body": "A message this search wants back."}, "alice")
	embedWindowsAs(t, database, embedder, "message_block", "message/"+kept.ID, angledVector(0.5, 2))
	crowdOneItemsWindows(t, database, embedder, "message", refs.ItemMessage.WindowOwnerKey(crowd.ID), project,
		searchWindowCandidates+1, angledVector(0.9, 1))
	processAllPending(t, database, embedder)
	recordEmbeddingProjectKeyFill(t, database, true)

	// One baseline for the three queries: the word is in no row of the corpus, so every hit
	// below came from the meaning leg, and each filter only narrows that further.
	requireNoKeywordHit(t, handler, "q=wibbleflorp")
	scopes := []struct{ name, project string }{{"unscoped", ""}, {"scoped", project}}
	for _, scope := range scopes {
		query := url.Values{"q": {"wibbleflorp"}}
		if scope.project != "" {
			query.Set("project", scope.project)
		}
		unfiltered := searchResponse(t, handler, query.Encode())
		searchHit(t, unfiltered, "message", crowd.ID)
		if hit := searchResultOf(unfiltered, "message", kept.ID); hit != nil {
			t.Fatalf("the unfiltered %s search found the message %s, so the crowd of %d windows does not fill the arm's %d candidates and the filters' cases prove nothing",
				scope.name, kept.ID, searchWindowCandidates+1, searchWindowCandidates)
		}
	}
	// Each case's name is the parameter's own name, which is what the query binds it under.
	for _, filter := range []struct{ name, value string }{
		{"author", "alice"},
		{"status", model.IssueStatusTriage},
		{"updated_since", cut.Format(time.RFC3339Nano)},
	} {
		for _, scope := range scopes {
			t.Run(filter.name+" "+scope.name, func(t *testing.T) {
				query := url.Values{"q": {"wibbleflorp"}, filter.name: {filter.value}}
				if scope.project != "" {
					query.Set("project", scope.project)
				}
				response := searchResponse(t, handler, query.Encode())
				if response.Degraded != "" {
					t.Fatalf("Degraded = %q, want empty", response.Degraded)
				}
				searchHit(t, response, "message", kept.ID)
			})
		}
	}
}

// crowdOneItemsWindows writes rows windows of the item of kind whose windows' owner key is owner
// (cutItem.owner: a post's `<kind>/<id>`, a document's id), all embedded at vector, of the window
// kind its arm reads (searchMeaningArmKinds). Its windows join a real item, so status, author, date
// and visibility tests can reject them. The "#c<n>" suffix avoids the "#b<n>" windows the block
// index writes for that item.
func crowdOneItemsWindows(
	t *testing.T, database *store.Store, embedder embed.Embedder, kind, owner, project string, rows int, vector []float32,
) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers, project_key)
		select $6, $5 || '#c' || n, 'another window of one item',
		       md5(n::text), md5(n::text), $1, $2::vector, now(), array['b1'], $3
		from generate_series(1, $4) n
	`, embedder.Identity(), embed.Literal(vector), project, rows, owner, searchMeaningArmKinds[kind]); err != nil {
		t.Fatalf("write %d windows of %s %s: %v", rows, kind, owner, err)
	}
}

// recordEmbeddingProjectKeyFill writes the one row of embeddings_project_key_backfill the read
// path switches on, and embeddingProjectKeyFillIsDone reads it back. A test stands either side
// of the fill by writing that row rather than by running the pass, which would label the very
// rows a test of an unlabelled corpus needs left null.
func recordEmbeddingProjectKeyFill(t *testing.T, database *store.Store, done bool) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		"update embeddings_project_key_backfill set done = $1", done); err != nil {
		t.Fatalf("record the embeddings project_key fill as done=%v: %v", done, err)
	}
}

func embeddingProjectKeyFillIsDone(t *testing.T, database *store.Store) bool {
	t.Helper()
	var done bool
	if err := database.Pool.QueryRow(context.Background(),
		"select done from embeddings_project_key_backfill").Scan(&done); err != nil {
		t.Fatalf("read the embeddings project_key fill's progress: %v", err)
	}
	return done
}

// resultProject is the project a search result belongs to, read off the page as a person
// reading it would: an issue-owned hit from its issue's key, a document-owned one from the
// owner's own project. It is how the test below filters an unscoped page by hand.
func resultProject(result displaymodel.SearchResult) string {
	if result.Owner.Kind == "issue" {
		project, _, _ := strings.Cut(result.Owner.Key, "-")
		return project
	}
	return result.Owner.Project
}

// searchResultKeys is a page as a set of "<kind>/<id>" in one order, for comparing two pages by
// what they hold rather than by the order fusion ranked them in.
func searchResultKeys(results []displaymodel.SearchResult) []string {
	keys := make([]string, 0, len(results))
	for _, result := range results {
		keys = append(keys, result.Kind+"/"+result.ID)
	}
	slices.Sort(keys)
	return keys
}

// TestAProjectScopedSearchAnswersWhileTheFillIsStillLabelling is the second half of INFRA-988's
// defect. project_key is nullable, every row stored before migration 20261109120000 carries
// null until store.FillEmbeddingProjectKeys labels it - 31 m 41 s for 1,109,536 rows on a clone
// of the load-test database, longer in production - and `null = $2` is unknown in SQL, so while
// that pass runs a predicate on the column alone hides every row it has not reached. A
// deployment that had taken the migration and not the pass answered a project-scoped meaning
// search from the labelled part of its corpus and nothing else, which is strictly worse than
// the release before it: the read path serves the predicate on the owner each arm joins until
// the fill's own row reads done (meaningStatementFor, meaningProjectScope).
//
// The fixture is one row of each kind a window arm is written for - an issue, a comment, a
// message, an ask and a document - in one project, each embedded to a word the corpus does not
// hold, so only the meaning leg can answer at all (requireNoKeywordHit). The distance is cosine
// 0.9, well clear of searchMeaningFloor rather than near it: a row at the floor itself is one
// rounding away from being cut by the floor, and a test that lost a row that way would read
// as this defect. The rows are then unlabelled the only way a test can unlabel them, as the
// fill's own test does (embedding_project_key_test.go), and the fill's row is left not done:
// that pair is a database the migrations have reached and the pass has not.
//
// What it asserts is the scoped page against the unscoped page filtered by hand to this project
// - the answer that does not depend on the column at all - and by name each of the three items
// the present's meaning statement reads, the issue, the message and the ask, so a fixture that
// quietly stopped embedding one of them fails here rather than passing on two short pages. The
// comment and the document are in neither page: the present finds no comment or document by
// meaning alone (searchMeaningUnindexedKinds), and neither shares a word with the
// query for its keyword arm to find. The issue's own auto-created spec document is a sixth
// embeddings row and is in neither page for the same reason, which is why three rather than six
// is the whole answer.
func TestAProjectScopedSearchAnswersWhileTheFillIsStillLabelling(t *testing.T) {
	t.Parallel()
	const project, title, spec = "UNFL", "An unlabelled subject", "Body text."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		"wibbleflorp":                   queryVector(),
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
	}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder})
	issue := createInteractionIssue(t, handler, project, title, spec)
	comment := createThreadComment(t, handler, issue.Key, map[string]any{"body": "A remark to find."}, "alice")
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message to find."}, "alice")
	ask := createIssueAsk(t, handler, issue.Key, "A question to find?")
	document := uploadSearchDocument(t, handler, issue.Key, "notes.md", "A document to find.\n")
	windowOwedOwners(t, deps)
	// A distinct axis each, as angledVector requires of vectors answering one query.
	embedWindowsAs(t, database, embedder, "comment_block", "comment/"+comment.ID, angledVector(0.9, 3))
	embedWindowsAs(t, database, embedder, "message_block", "message/"+message.ID, angledVector(0.9, 4))
	embedWindowsAs(t, database, embedder, "ask_part", "ask/"+ask, angledVector(0.9, 5))
	embedWindowsAs(t, database, embedder, "document_block", document.ID, angledVector(0.9, 6))
	processAllPending(t, database, embedder)

	if _, err := database.Pool.Exec(context.Background(), "update embeddings set project_key = null"); err != nil {
		t.Fatalf("unlabel the stored rows: %v", err)
	}
	// Both halves of "the pass has not run". Without either, the scoped search below would be
	// answered by the column's own predicate and this test would prove nothing.
	if labelled := countRows(t, database, "select count(*) from embeddings where project_key is not null"); labelled != 0 {
		t.Fatalf("%d embeddings rows are still labelled, so this is not the database a fill has yet to reach", labelled)
	}
	if embeddingProjectKeyFillIsDone(t, database) {
		t.Fatal("the fill's row reads done, so this test stands after the pass rather than during it")
	}

	requireNoKeywordHit(t, handler, "q=wibbleflorp&project="+project)
	scoped := searchResponse(t, handler, "q=wibbleflorp&project="+project)
	if scoped.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the embedder is configured and did not fail", scoped.Degraded)
	}
	for _, want := range []struct{ kind, id string }{
		{"issue", issue.Key},
		{"message", message.ID},
		{"ask", ask},
	} {
		searchHit(t, scoped, want.kind, want.id)
	}
	for _, unread := range []struct{ kind, id string }{
		{"comment", comment.ID},
		{"document", document.ID},
	} {
		if hit := searchResultOf(scoped, unread.kind, unread.id); hit != nil {
			t.Fatalf("the scoped search found the %s %s, want none: the present's meaning statement reads no %s window", unread.kind, unread.id, unread.kind)
		}
	}

	unscoped := searchResponse(t, handler, "q=wibbleflorp")
	owned := make([]displaymodel.SearchResult, 0, len(unscoped.Results))
	for _, result := range unscoped.Results {
		if resultProject(result) == project {
			owned = append(owned, result)
		}
	}
	if len(owned) != 3 {
		t.Fatalf("the unscoped search found %d rows of %s, want the fixture's three the present reads by meaning; this test compares the two pages, so an unscoped page missing one proves nothing: %+v",
			len(owned), project, unscoped.Results)
	}
	if got, want := searchResultKeys(scoped.Results), searchResultKeys(owned); !slices.Equal(got, want) {
		t.Errorf("the scoped search returned %v, want %v: what the unscoped search found of %s, which no project_key predicate filtered",
			got, want, project)
	}
}

// unlabelledFillWindow is the fixture the three tests below stand on: one project holding an
// issue and a message, each embedded to a word the corpus does not hold, with every embeddings
// row set back to unlabelled. That is a database the migrations have reached and the fill has
// not, which is the one state in which what a scoped search finds turns on the read of the
// fill's progress row: the joined statement answers from the owner each arm joins, and the
// column's own predicate would answer nothing at all. It answers the handler, the store, the
// server's dependencies, and the two items a scoped search has to come back with. The post is a
// message because the present finds no comment by meaning alone
// (searchMeaningUnindexedKinds).
func unlabelledFillWindow(t *testing.T, project string) (http.Handler, *store.Store, Deps, string, string) {
	t.Helper()
	return unlabelledFillWindowLoggingTo(t, project, nil)
}

// unlabelledFillWindowLoggingTo is unlabelledFillWindow on a server that writes its lines to
// logger (testServerOptions.logger; nil is the default logger).
func unlabelledFillWindowLoggingTo(t *testing.T, project string, logger *slog.Logger) (http.Handler, *store.Store, Deps, string, string) {
	t.Helper()
	const title, spec = "A subject no fill has labelled", "Body text."
	embedder := &fakeEmbedder{vectors: map[string][]float32{
		"wibbleflorp":                   queryVector(),
		issueEmbeddingText(title, spec): angledVector(0.9, 2),
	}}
	handler, database, deps := newTestServer(t, testServerOptions{embedder: embedder, logger: logger})
	issue := createInteractionIssue(t, handler, project, title, spec)
	message := createIssueMessage(t, handler, issue.Key, map[string]any{"body": "A message to find."}, "alice")
	embedWindowsAs(t, database, embedder, "message_block", "message/"+message.ID, angledVector(0.9, 3))
	processAllPending(t, database, embedder)
	if _, err := database.Pool.Exec(context.Background(), "update embeddings set project_key = null"); err != nil {
		t.Fatalf("unlabel the stored rows: %v", err)
	}
	if labelled := countRows(t, database, "select count(*) from embeddings where project_key is not null"); labelled != 0 {
		t.Fatalf("%d embeddings rows are still labelled, so this is not the database a fill has yet to reach", labelled)
	}
	return handler, database, deps, issue.Key, message.ID
}

// A progress row this process cannot read serves the joined statement and a complete page, and
// that promise is the whole of why the read may fail at all (embeddingProjectKeysFilled). It is
// kept only if the failure leaves the search's own transaction usable, since the meaning
// statement runs on that transaction next.
//
// Here the table is not there: a binary newer than its database, which is reachable, since the
// server migrates before it serves and a database somebody repaired by hand has whatever it
// has. Measured at this change's head, every project-scoped meaning search answered 500 for as
// long as that lasted, where the release before it answered from the owner each arm joins
// (INFRA-988).
func TestAProjectScopedSearchAnswersWhenTheFillsProgressTableIsMissing(t *testing.T) {
	t.Parallel()
	const project = "NOTB"
	handler, database, _, issueKey, messageID := unlabelledFillWindow(t, project)
	if _, err := database.Pool.Exec(context.Background(), "drop table embeddings_project_key_backfill"); err != nil {
		t.Fatalf("drop the fill's progress table: %v", err)
	}

	requireNoKeywordHit(t, handler, "q=wibbleflorp&project="+project)
	response := searchResponse(t, handler, "q=wibbleflorp&project="+project)
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the embedder is configured and did not fail", response.Degraded)
	}
	searchHit(t, response, "issue", issueKey)
	searchHit(t, response, "message", messageID)
}

// The same promise, broken the other way the round measured: the row is there and holds a value
// this process cannot scan. The first scoped search on each pooled connection answered 500 with
// SQLSTATE 0A000, `cached plan must not change result type`, which Postgres raises when the
// cached plan of a prepared statement no longer describes the row it reads and which pgx does
// not retry inside a transaction; every later search on that connection degraded as promised.
// So the search this test drives is the first one on a connection that holds such a plan, which
// is the one that failed.
func TestAProjectScopedSearchAnswersWhenTheFillsProgressRowCannotBeScanned(t *testing.T) {
	t.Parallel()
	const project = "BADV"
	handler, database, deps, issueKey, messageID := unlabelledFillWindow(t, project)
	// The search runs on a store of one connection, so the connection that holds the cached
	// plan is the connection it searches on (storetest.SingleConnection, as the issue read's
	// own prepared-statement test uses it). Preparing the read on every connection of the
	// shared pool (store.sharedPoolSize) instead means holding all its connections at once,
	// which a busy server refuses with SQLSTATE 53300.
	deps.Store = storetest.SingleConnection(t, database)
	served := directServer(deps)
	cacheTheProgressRead(t, deps.Store)
	for _, statement := range []string{
		"alter table embeddings_project_key_backfill alter column done drop default",
		"alter table embeddings_project_key_backfill alter column done type text using 'labelling'",
	} {
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	// The keyword check goes through the fixture's handler, whose store is the shared pool and
	// not the one connection above, so the search below is still the first on that connection. The
	// search runs past every route, so its context holds the viewer its parameters name for its
	// transaction to read (snapshotViewerOf).
	requireNoKeywordHit(t, handler, "q=wibbleflorp&project="+project)
	response, err := served.runSearch(withHeldViewer(context.Background(), everyProjectViewer), directSearchOrigin(),
		searchParameters{text: "wibbleflorp", project: project, limit: searchDefaultLimit, viewer: everyProjectViewer})
	// The search's record is stored on the direct server's own background work, which no cleanup
	// waits for.
	served.detached.Wait()
	if err != nil {
		t.Fatalf("the first scoped search on the connection holding that plan: %v, want the joined statement's page", err)
	}
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the embedder is configured and did not fail", response.Degraded)
	}
	searchHit(t, response, "issue", issueKey)
	searchHit(t, response, "message", messageID)
}

// The third way the progress read can go wrong, and the one that costs a search time rather
// than rows: the row is there, readable, and locked. The read then waits for the lock, and
// behind an ACCESS EXCLUSIVE one it waited out the whole bound the server holds on a meaning
// statement (searchStatementBound, 15 s) before degrading to the joined statement -
// 15,002 ms measured at this change's head against 202 ms with a lock_timeout of 200 ms
// (INFRA-988). A search whose answer is the same either way must not spend a quarter of a
// minute learning that, so the savepoint bounds its own wait
// (embeddingProjectKeysFilledLockWait).
//
// The page is asserted too, because a short answer that lost the project's rows would be no
// better than a slow one. Which bound ended the read is the one the read's own failure names: a
// read that gave up at its lock bound fails with lock_not_available (SQLSTATE 55P03), and one that
// waited the statement bound out with query_canceled (57014), however loaded the server is. How
// soon the search answers is a service level, which
// TestAProjectScopedSearchBehindALockedProgressRowAnswersInsideItsLockBound holds in benchtime's
// timing lane.
func TestAProjectScopedSearchDoesNotWaitOutTheStatementBoundForALockedProgressRow(t *testing.T) {
	t.Parallel()
	scopedSearchBehindALockedProgressRow(t, benchtime.EveryRun)
}

// TestAProjectScopedSearchBehindALockedProgressRowAnswersInsideItsLockBound is the row above in
// benchtime's timing lane (benchtime.TimedRow): the scoped search behind the ACCESS EXCLUSIVE lock
// answers within 5 s on the machine's clock, which a search that waits out the 15 s statement
// bound cannot. That reading is a shared runner's load as much as the search's own work, so only
// this twin holds it; which bound ended the read is the row above's, which every run checks.
//
//nolint:paralleltest // it holds the search's time on the machine's clock to 5 s, which the load of the package's parallel tests could push past.
func TestAProjectScopedSearchBehindALockedProgressRowAnswersInsideItsLockBound(t *testing.T) {
	benchtime.TimedRow(t, os.Getenv(benchtime.TimingEnv), scopedSearchBehindALockedProgressRow)
}

// scopedSearchBehindALockedProgressRow is the scene of the two rows above; lane says whether the
// search is timed and held to 5 s (benchtime.Lane).
func scopedSearchBehindALockedProgressRow(t *testing.T, lane benchtime.Lane) {
	const project = "LCKD"
	records := &logtest.Recorder{}
	handler, database, _, issueKey, messageID := unlabelledFillWindowLoggingTo(t, project, slog.New(records))
	ctx := context.Background()
	// The lock is held for the search and released with this transaction, which is rolled back
	// whatever the test does next: a lock left on that table would stall every later test of
	// this database.
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the lock: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, "lock table embeddings_project_key_backfill in access exclusive mode"); err != nil {
		t.Fatalf("lock the fill's progress row: %v", err)
	}

	requireNoKeywordHit(t, handler, "q=wibbleflorp&project="+project)
	// The scoped search's reads are the records from here on, not the keyword search's before it.
	before := len(records.Records())
	var searched time.Time
	if lane == benchtime.OnTheClock {
		searched = time.Now()
	}
	response := searchResponse(t, handler, "q=wibbleflorp&project="+project)
	if lane == benchtime.OnTheClock {
		took := time.Since(searched)
		t.Logf("the scoped search behind the lock on the fill's progress row answered in %v", took.Round(time.Millisecond))
		if took > 5*time.Second {
			t.Errorf("the scoped search behind an ACCESS EXCLUSIVE lock on the fill's progress row took %v, want within 5s",
				took.Round(time.Millisecond))
		}
	}
	var ended []string
	for _, record := range records.Records()[before:] {
		if !strings.HasPrefix(record.Message, "dispatch: a project-scoped meaning search could not read the embeddings project_key fill's progress") {
			continue
		}
		record.Attrs(func(attr slog.Attr) bool {
			if attr.Key != "error" {
				return true
			}
			err, _ := attr.Value.Any().(error)
			if failure := store.ReadSQLState(err).PgError(); failure != nil {
				ended = append(ended, failure.Code)
			} else {
				ended = append(ended, attr.Value.String())
			}
			return true
		})
	}
	if len(ended) == 0 || slices.ContainsFunc(ended, func(code string) bool { return !store.SQLStateOf(code).Is(pgerrcode.LockNotAvailable) }) {
		t.Errorf("the scoped search's reads of the fill's progress row behind an ACCESS EXCLUSIVE lock ended with %q, want each to end at its own lock bound (embeddingProjectKeysFilledLockWait), lock_not_available (%s): a read the statement bound ends (%s) waited out the 15 s the server allows a meaning statement",
			ended, pgerrcode.LockNotAvailable, pgerrcode.QueryCanceled)
	}
	if response.Degraded != "" {
		t.Fatalf("Degraded = %q, want empty: the embedder is configured and did not fail", response.Degraded)
	}
	searchHit(t, response, "issue", issueKey)
	searchHit(t, response, "message", messageID)
}

// cacheTheProgressRead reads the fill's progress row once on database's connection, which leaves
// it holding a prepared plan for that read (pgx's QueryExecModeCacheStatement, the pool's own
// default). A deployment's connections hold such a plan after one search apiece; a database a
// test has just opened holds none, and the failure
// TestAProjectScopedSearchAnswersWhenTheFillsProgressRowCannotBeScanned covers is only raised
// on a connection that does. The read's one bound is the test's own context, which ends only with
// the test.
func cacheTheProgressRead(t *testing.T, database *store.Store) {
	t.Helper()
	var done bool
	if err := database.Pool.QueryRow(t.Context(), embeddingProjectKeysFilledQuery).Scan(&done); err != nil {
		t.Fatalf("read the fill's progress to prepare its plan: %v", err)
	}
}

// The progress read hands the search's transaction back at the level it took it: the read's
// savepoint is gone once embeddingProjectKeysFilled returns, whether the read answered done, not
// done, or failed, so what the search runs after it - its keyword read and its meaning statement -
// runs in the transaction itself and not in a subtransaction of it. pg_export_snapshot is the
// probe: Postgres refuses it inside a subtransaction with SQLSTATE 25001 ("cannot export a
// snapshot from a subtransaction") and exports the snapshot otherwise. A savepoint that is only
// rolled back to stays open, which is what pgx's nested Rollback sends (ROLLBACK TO SAVEPOINT).
//
// The read's lock bound is held to the savepoint too: lock_timeout reads after the read what it
// read before it, so a release that kept the read's `set local` would fail here, and the
// statements after the read would give up on any lock they wait for after 200 ms.
//
// Each transaction is the one each caller opens - a meaning search of the present, one at a cut,
// a related-item check - and each is read with the fill done, still labelling, and behind a lock
// that ends the read with 55P03. That last one records the fill done first, so the false it
// answers is the failed read's and not the row's.
func TestTheFillsProgressReadLeavesNoSavepointOpen(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	served := directServer(deps)
	present := testwait.Context(t)
	cut := databaseCut(t, database)
	atCut := asof.WithCut(present, cut)
	for _, caller := range []struct {
		name  string
		ctx   context.Context
		begin func(context.Context) (pgx.Tx, error)
	}{
		{"meaning search of the present", present, func(ctx context.Context) (pgx.Tx, error) {
			bound, _ := served.searchBounds(ctx)
			return served.beginMeaningRead(ctx, searchParameters{text: "orrery", project: "ORRERY", limit: searchDefaultLimit, viewer: everyProjectViewer}, bound)
		}},
		{"meaning search at a cut", atCut, func(ctx context.Context) (pgx.Tx, error) {
			return served.beginMeaningRead(ctx, searchParameters{text: "orrery", project: "ORRERY", limit: searchDefaultLimit, viewer: everyProjectViewer,
				versions: &store.TextVersions{Cut: cut.Time()}}, searchStatementBound)
		}},
		{"related-item check", present, func(ctx context.Context) (pgx.Tx, error) { return served.beginMeaningScan(ctx) }},
	} {
		for _, read := range []struct {
			name   string
			done   bool
			locked bool
			want   bool
		}{
			{"the fill is done", true, false, true},
			{"the fill is still labelling", false, false, false},
			{"the read fails behind a lock", true, true, false},
		} {
			// Not parallel: the subtests share this test's one progress row and its lock.
			t.Run(caller.name+"/"+read.name, func(t *testing.T) {
				recordEmbeddingProjectKeyFill(t, database, read.done)
				if read.locked {
					defer holdLock(t, database, "lock table embeddings_project_key_backfill in access exclusive mode")()
				}
				ctx := caller.ctx
				tx, err := caller.begin(ctx)
				if err != nil {
					t.Fatalf("begin the caller's transaction: %v", err)
				}
				defer func() { _ = tx.Rollback(present) }()
				var before string
				if err := tx.QueryRow(ctx, "show lock_timeout").Scan(&before); err != nil {
					t.Fatalf("read lock_timeout before the progress read: %v", err)
				}

				filled, err := served.embeddingProjectKeysFilled(ctx, tx)
				if err != nil {
					t.Fatalf("embeddingProjectKeysFilled: %v", err)
				}
				if filled != read.want {
					t.Fatalf("embeddingProjectKeysFilled = %v, want %v", filled, read.want)
				}

				var after string
				if err := tx.QueryRow(ctx, "show lock_timeout").Scan(&after); err != nil {
					t.Fatalf("read lock_timeout after the progress read: %v", err)
				}
				if after != before {
					t.Errorf("lock_timeout = %q after the progress read, want the transaction's own %q: the read's bound outlived its savepoint",
						after, before)
				}
				var snapshot string
				err = tx.QueryRow(ctx, "select pg_export_snapshot()").Scan(&snapshot)
				switch refused := store.ReadSQLState(err); {
				case refused.Is(pgerrcode.ActiveSQLTransaction):
					t.Errorf("pg_export_snapshot() after the progress read failed with SQLSTATE %s (%s): the transaction is still inside the read's savepoint",
						refused.PgError().Code, refused.PgError().Message)
				case err != nil:
					t.Fatalf("pg_export_snapshot() after the progress read: %v", err)
				}
			})
		}
	}
}

// TestEachStatementOfASearchTransactionAnswersItsBound holds the statement contract
// (searchEndedUnder), a row for each of its rows. Each row ends exactly one statement of a
// search's transaction and asserts what the search answers for it: whether that is a timeout
// (errSearchTimedOut), the bound its 503 SEARCH_TIMEOUT names (statementBound where the error
// carries none of its own, as searchAnswer reads it), whether the search's one deadline is spent,
// whether a meaning search goes on to its keyword fallback (meaningTimeoutFallsBack), and, where
// the progress read's savepoint has ended, that the transaction is usable.
//
// No row ends a statement with a bound shorter than production's, so no row waits on the wall
// clock or on load:
//   - the stand-in (boundEndsOneStatementTx) answers a `set`, the read of the snapshot's grants,
//     the savepoint, the lock bound's set or a statement that ends the savepoint with the bound's
//     57014, unsent;
//   - the stand-in sends, in place of the progress read, a statement that cancels its own backend
//     (statementCancellingItself), so Postgres raises a real 57014 on that one statement
//     inside the savepoint, and the row requires the read itself to have got that 57014;
//   - the meaning and the keyword statement wait on a table the row locks, which nothing else
//     the search runs reads, and the row cancels their backend once it is queued behind that lock
//     (cancelOnceQueued);
//   - the begin runs on a context the search's own deadline has already ended, so pgx sends none.
//
// Which bound the meaning statement runs under, its share or what is left of the deadline, depends
// on how long the search ran before the statement's setting, so each meaning row runs on a server
// whose bounds decide it (cutBoundsOf): a whole bound past any run with a 9 s share keeps the share
// in force however slow the setup, and a keyword budget below the 200 ms the progress read then
// waits out its lock bound (embeddingProjectKeysFilledLockWait) leaves less than the share, so what
// is left is in force however fast the machine is. Each runs the meaning search through
// runMeaningSearch, so the label is the one its setting's answer gives (searchLeftOf).
//
// A statement no test can end for real, such as a begin an operator's cancel ends while the
// search's deadline has not passed, is the labelling function's own row with that input. The fill
// is recorded done, so a progress read that went on answers true.
//
// The fallback's row and queryWithin's are at the end. The two choices that read how much time is
// left are pure functions with tests of their own (TestTheStatementsSettingNamesTheShareOrTheDeadline,
// TestTheFallbackTakesWhatIsLeftOfTheDeadline).
func TestEachStatementOfASearchTransactionAnswersItsBound(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{embedder: &fakeEmbedder{vectors: map[string][]float32{}}})
	served := directServer(deps)
	present := testwait.Context(t)
	cut := databaseCut(t, database)
	atCut := asof.WithCut(present, cut)
	// The direct searches run past every route, so their context holds the viewer their
	// transactions read (snapshotViewerOf), held for no credential.
	searchedAtCut := withHeldViewer(atCut, everyProjectViewer)
	recordEmbeddingProjectKeyFill(t, database, true)
	whole, bound := served.cutBound(), served.statementBound()
	share, _ := served.searchBounds(atCut)
	parametersOn := func(ctx context.Context) searchParameters {
		parameters := searchParameters{text: "orrery", project: "ORRERY", limit: searchDefaultLimit, viewer: everyProjectViewer}
		if _, atCut := asof.CutFrom(ctx); atCut {
			parameters.versions = &store.TextVersions{Cut: cut.Time()}
		}
		return parameters
	}
	keywordsAtCut := parametersOn(atCut)
	keywordsAtCut.keywordsOnly = true
	ended := boundEndedTheStatement()
	refused := &pgconn.PgError{Code: pgerrcode.InsufficientPrivilege, Message: "permission denied"}
	// pastItsDeadline is a context the search's own deadline has ended (searchDeadline's cause).
	pastItsDeadline := func(t *testing.T) context.Context {
		ctx, cancel := context.WithDeadlineCause(atCut, time.Now().Add(-time.Second), errSearchDeadline)
		testcleanup.Add(t, cancel)
		return ctx
	}
	callerGone, leave := context.WithCancel(atCut)
	leave()
	beginRead := func(t *testing.T, ctx context.Context) pgx.Tx {
		t.Helper()
		opened := bound
		if _, atCut := asof.CutFrom(ctx); atCut {
			opened = whole
		}
		tx, err := served.beginMeaningRead(ctx, parametersOn(ctx), opened)
		if err != nil {
			t.Fatalf("begin the search's transaction: %v", err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(present) })
		return tx
	}
	// readProgress answers the progress read's error as runMeaningSearch answers it: as
	// embeddingProjectKeysFilled returns it at a cut, where it labels its own errors, and under the
	// statement's bound at the present.
	readProgress := func(t *testing.T, ctx context.Context, standIn *boundEndsOneStatementTx) statementEnded {
		t.Helper()
		standIn.Tx = beginRead(t, ctx)
		filled, err := served.embeddingProjectKeysFilled(ctx, standIn)
		if _, atCut := asof.CutFrom(ctx); !atCut {
			err = served.searchEndedUnder(ctx, err, searchShare(bound))
		}
		return statementEnded{err: err, tx: standIn, filled: filled}
	}
	inTheSettings := func(t *testing.T, statement string) statementEnded {
		tx, err := database.Pool.Begin(atCut)
		if err != nil {
			t.Fatalf("begin a transaction at the cut: %v", err)
		}
		testcleanup.Add(t, func() { _ = tx.Rollback(present) })
		return statementEnded{err: served.setSearchScanAtACut(atCut, &boundEndsOneStatementTx{Tx: tx, statement: statement},
			parametersOn(atCut).readScan(searchMeaningScan), whole)}
	}
	// inTheGrantsRead reads alice's grants on the search's transaction at the cut as a search reads
	// them (searchSnapshotRead), with the meaning statement's share as runMeaningSearch passes it.
	// alice is a request's caller (withRequestViewer): the read of a viewer held for no credential
	// (withHeldViewer), as searchedAtCut carries, sends no statement (snapshotViewerOf).
	inTheGrantsRead := func(t *testing.T, statement string) statementEnded {
		standIn := &boundEndsOneStatementTx{Tx: beginRead(t, atCut), statement: statement}
		_, _, err := served.searchSnapshotRead(withRequestViewer(atCut, model.BrowserActor("alice")), standIn, share)
		return statementEnded{err: err}
	}
	inTheProgressRead := func(ctx context.Context) func(*testing.T, string) statementEnded {
		return func(t *testing.T, statement string) statementEnded {
			return readProgress(t, ctx, &boundEndsOneStatementTx{statement: statement})
		}
	}
	progressReadCancelsItself := func(ctx context.Context) func(*testing.T, string) statementEnded {
		return func(t *testing.T, statement string) statementEnded {
			standIn := &boundEndsOneStatementTx{statement: statement, substitute: statementCancellingItself}
			got := readProgress(t, ctx, standIn)
			if read := store.ReadSQLState(standIn.got); !read.Is(pgerrcode.QueryCanceled) || read.PgError().Message != "canceling statement due to user request" {
				t.Fatalf("the progress read got %v, want the 57014 of its own cancel (canceling statement due to user request)", standIn.got)
			}
			return got
		}
	}
	// cancelledOnceQueued runs search while lock holds the one table of the statement that nothing
	// before it reads, and cancels the statement's backend once it is queued behind that lock.
	cancelledOnceQueued := func(lock string, search func() error) func(*testing.T, string) statementEnded {
		return func(t *testing.T, _ string) statementEnded {
			return statementEnded{err: cancelOnceQueued(t, database, lock, search)}
		}
	}
	underItsShare := cutBoundsOf(deps, pastTheRun+share, pastTheRun)
	belowItsShare := cutBoundsOf(deps, pastTheRun, 100*time.Millisecond)
	meaningSearchOn := func(served *server) func() error {
		return func() error {
			_, err := served.runMeaningSearch(searchedAtCut, parametersOn(atCut), readyEmbedding(queryVector()))
			return err
		}
	}
	labelled := func(ctx func(*testing.T) context.Context, err error, under searchBound) func(*testing.T, string) statementEnded {
		return func(t *testing.T, _ string) statementEnded {
			return statementEnded{err: served.searchEndedUnder(ctx(t), err, under)}
		}
	}
	on := func(ctx context.Context) func(*testing.T) context.Context {
		return func(*testing.T) context.Context { return ctx }
	}
	list := embeddingProjectKeysFilledUndo + "; " + embeddingProjectKeysFilledRelease

	for _, row := range []struct {
		name string
		// caller is the context of the search's caller, which searchFailed reads for its leaving.
		caller context.Context
		// ends is the statement the row ends, which end ends, answering what the search answers.
		ends string
		end  func(*testing.T, string) statementEnded
		// fails is whether the search answers an error for it, and timeout whether that error is
		// the bound's (errSearchTimedOut).
		fails, timeout bool
		// bound is the bound the 503 names, zero for none of its own (statementBound), and spent
		// whether that is the search's one deadline.
		bound time.Duration
		spent bool
		// fallback is whether a meaning search goes on to its keyword fallback.
		fallback bool
		// usable is whether the transaction is usable after it: the savepoint's end ran.
		usable bool
	}{
		{name: "at a cut, the begin the search's own deadline ended", caller: atCut, ends: "the begin",
			end: func(t *testing.T, _ string) statementEnded {
				_, err := served.runMeaningSearch(pastItsDeadline(t), parametersOn(atCut), readyEmbedding(queryVector()))
				return statementEnded{err: err}
			},
			fails: true, timeout: true, bound: whole, spent: true},
		{name: "at a cut, the begin or the first set an operator's cancel or a role's default ended", caller: atCut, ends: "the begin",
			end:   labelled(on(atCut), ended, searchSessionDefault),
			fails: true, timeout: true, fallback: true},
		{name: "at a cut, the first set", caller: atCut, ends: store.StatementTimeoutSetting(whole), end: inTheSettings,
			fails: true, timeout: true, fallback: true},
		{name: "at a cut, the deadline record", caller: atCut, ends: searchDeadlineSetting(whole), end: inTheSettings,
			fails: true, timeout: true, bound: whole, spent: true},
		{name: "at a cut, a scan setting", caller: atCut, ends: searchMeaningScan[1], end: inTheSettings,
			fails: true, timeout: true, bound: whole, spent: true},
		{name: "at a cut, the read of the snapshot's grants", caller: atCut, ends: access.VisibleProjectsSQL, end: inTheGrantsRead,
			fails: true, timeout: true, bound: whole, spent: true},
		{name: "at a cut, the progress read's savepoint", caller: atCut, ends: embeddingProjectKeysFilledSavepoint, end: inTheProgressRead(atCut),
			fails: true, timeout: true, bound: whole, spent: true},
		{name: "at a cut, the progress read's lock bound", caller: atCut, ends: embeddingProjectKeysFilledLockWait, end: inTheProgressRead(atCut),
			fails: true, timeout: true, bound: whole, spent: true, usable: true},
		{name: "at a cut, the progress read", caller: atCut, ends: embeddingProjectKeysFilledQuery, end: progressReadCancelsItself(atCut),
			fails: true, timeout: true, bound: whole, spent: true, usable: true},
		{name: "at a cut, the savepoint's ROLLBACK TO", caller: atCut, ends: embeddingProjectKeysFilledUndo, end: inTheProgressRead(atCut),
			fails: true, timeout: true, bound: whole, spent: true},
		{name: "at a cut, the savepoint's RELEASE", caller: atCut, ends: embeddingProjectKeysFilledRelease, end: inTheProgressRead(atCut),
			fails: true, timeout: true, bound: whole, spent: true},
		{name: "at a cut, the meaning statement under its share", caller: atCut, ends: "the meaning statement, queued behind embeddings",
			end:   cancelledOnceQueued("lock table embeddings in access exclusive mode", meaningSearchOn(underItsShare)),
			fails: true, timeout: true, bound: share, fallback: true},
		{name: "at a cut, the meaning statement under what is left of the deadline", caller: atCut,
			ends: "the meaning statement, queued behind embeddings once the progress read waited out its lock bound",
			end: func(t *testing.T, ends string) statementEnded {
				defer holdLock(t, database, "lock table embeddings_project_key_backfill in access exclusive mode")()
				return cancelledOnceQueued("lock table embeddings in access exclusive mode", meaningSearchOn(belowItsShare))(t, ends)
			},
			fails: true, timeout: true, bound: pastTheRun, spent: true},
		{name: "at a cut, the meaning statement's rows once its share was in force", caller: atCut, ends: "the statement's rows",
			end:   labelled(on(atCut), ended, served.searchLeftOf(share, share)),
			fails: true, timeout: true, bound: share, fallback: true},
		{name: "at a cut, the keyword statement", caller: atCut, ends: "the keyword statement, queued behind message_blocks",
			end: cancelledOnceQueued("lock table message_blocks in access exclusive mode", func() error {
				_, err := served.runKeywordSearch(searchedAtCut, keywordsAtCut, whole)
				return err
			}),
			fails: true, timeout: true, bound: whole, spent: true},
		{name: "at a cut, any statement the search's own deadline ended", caller: atCut, ends: "the statement",
			end:   labelled(pastItsDeadline, ended, searchShare(share)),
			fails: true, timeout: true, bound: whole, spent: true},
		{name: "at a cut, any statement whose context the search's own deadline ended", caller: atCut, ends: "the statement",
			end:   labelled(pastItsDeadline, context.DeadlineExceeded, searchShare(share)),
			fails: true, timeout: true, bound: whole, spent: true},
		{name: "at a cut, a statement whose caller had left", caller: callerGone, ends: "the statement",
			end:   labelled(on(callerGone), ended, searchShare(share)),
			fails: true},
		{name: "at a cut, a statement Postgres refused", caller: atCut, ends: "a statement after the deadline record",
			end:   labelled(on(atCut), refused, served.searchDeadlineAtACut()),
			fails: true},
		{name: "at the present, the progress read", caller: present, ends: embeddingProjectKeysFilledQuery, end: progressReadCancelsItself(present),
			usable: true},
		{name: "at the present, the progress read's lock bound", caller: present, ends: embeddingProjectKeysFilledLockWait, end: inTheProgressRead(present),
			usable: true},
		{name: "at the present, the savepoint's end", caller: present, ends: list, end: inTheProgressRead(present),
			fails: true, timeout: true, fallback: true, bound: bound},
		{name: "at the present, the savepoint's end after a read that failed behind a lock", caller: present, ends: list,
			end: func(t *testing.T, statement string) statementEnded {
				defer holdLock(t, database, "lock table embeddings_project_key_backfill in access exclusive mode")()
				got := readProgress(t, present, &boundEndsOneStatementTx{statement: statement})
				var codes []string
				var joined interface{ Unwrap() []error }
				if errors.As(got.err, &joined) {
					for _, each := range joined.Unwrap() {
						if failure, ok := errors.AsType[*pgconn.PgError](each); ok {
							codes = append(codes, failure.Code)
						}
					}
				}
				if slices.Sort(codes); !slices.Equal(codes, []string{"55P03", "57014"}) {
					t.Errorf("the progress read answered %v, SQLSTATEs %q, want the read's lock bound (55P03) and the end's bound (57014) both", got.err, codes)
				}
				return got
			},
			fails: true, timeout: true, fallback: true, bound: bound},
		{name: "at the present, a setting", caller: present, ends: "a setting",
			end:   labelled(on(present), ended, searchShare(bound)),
			fails: true, timeout: true, bound: bound, fallback: true},
		{name: "at the present, a statement Postgres refused", caller: present, ends: "a setting",
			end:   labelled(on(present), refused, searchShare(bound)),
			fails: true},
	} {
		// Not parallel: the rows lock tables of the one database every row reads.
		t.Run(row.name, func(t *testing.T) {
			got := row.end(t, row.ends)
			if (got.err != nil) != row.fails || got.filled {
				t.Fatalf("once %.80q ended the search answered %v with the fill read as done: %t; want an error: %t, and the fill not read as done",
					row.ends, got.err, got.filled, row.fails)
			}
			if timeout := errors.Is(searchFailed(row.caller, got.err), errSearchTimedOut); timeout != row.timeout {
				t.Fatalf("once %.80q ended the search answered %v, a timeout: %t, want %t", row.ends, got.err, timeout, row.timeout)
			}
			named, spent := bound, false
			if on, ok := errors.AsType[*endedSearchStatement](got.err); ok {
				named, spent = cmp.Or(on.under.bound, bound), on.under.spent
			}
			if want := cmp.Or(row.bound, bound); row.timeout && (named != want || spent != row.spent) {
				t.Fatalf("once %.80q ended the search's 503 names %s, spent %t; want %s, spent %t", row.ends, named, spent, want, row.spent)
			}
			if falls := meaningTimeoutFallsBack(row.caller, got.err, &queryEmbedding{}); falls != row.fallback {
				t.Fatalf("once %.80q ended a meaning search goes on to its keyword fallback: %t, want %t", row.ends, falls, row.fallback)
			}
			if !row.usable {
				return
			}
			if _, err := got.tx.Exec(row.caller, "select 1"); err != nil {
				t.Fatalf("the search's transaction once %.80q ended: %v, want it usable: the progress read's savepoint ended", row.ends, err)
			}
		})
	}

	// The fallback's row: a search at a cut on a server that gives its keyword fallback 14 s of
	// production's 15 s, so its meaning statement has a 1 s share. The meaning statement waits on
	// embeddings until its share ends it, and before that, once the meaning transaction's deadline
	// record has answered, the server's clock, which the search's one deadline runs on
	// (searchDeadline), reads a second ahead of the wall clock (deadlineRecords). The fallback's
	// transaction records its own deadline from the bound it takes: what the one deadline left it,
	// at most 13 s less the search's setup, where a fresh budget records 13,999 or 14,000 ms. The row
	// rests on a margin: a share, a setup and a cleanup that took the 14 s the move leaves would
	// leave no fallback.
	t.Run("at a cut, the fallback's transaction", func(t *testing.T) {
		began := time.Now()
		records := &deadlineRecords{moveAt: searchDeadlineSetting(SearchStatementBound)}
		w := newSearchAtCutWorldWith(t, testServerOptions{tracer: records, clock: records.clock(), searchCutKeywordBudget: 14 * time.Second},
			"CUTLEFT", "Tend the herb garden", "The gardener's notes.")
		comment := w.comment(t, "The marigold bed needs water.")
		cut := w.cut(t)
		w.fill(t, cut)
		if meaning, keyword := w.served.searchBounds(asof.WithCut(present, cut)); meaning != time.Second || keyword != 14*time.Second {
			t.Fatalf("the server's shares at a cut are %s and %s, want 1s for the meaning statement and 14s for its fallback", meaning, keyword)
		}
		release := holdMeaningStatements(t, w.database)
		query := url.Values{"q": {"marigold"}, asOfParameter: {cut.String()}}.Encode()
		searched := time.Now()
		answered := searchBeforeTheBinaryDeadline(t, w.handler, aliceSearch(present, "/api/v1/search/results", query))
		release()
		if answered.Code != http.StatusOK {
			t.Fatalf("the search at the cut whose meaning statement its share ended answered %d %s, want 200 from its fallback", answered.Code, answered.Body.String())
		}
		if at := (searchAnswer{SearchResponse: decodeBody[displaymodel.SearchResponse](t, answered)}); at.Degraded != contracts.SearchDegradedMeaningTimeout || at.hit("comment", comment) == nil {
			t.Fatalf("the search at the cut answered %+v (degraded %q), want the comment %s marked %q", at.Results, at.Degraded, comment, contracts.SearchDegradedMeaningTimeout)
		}
		moved, fallback, found := records.read()
		if !moved || !found {
			t.Fatalf("the server's clock moved ahead at the meaning transaction's deadline record: %t, and the fallback's transaction recorded a deadline: %t; want both", moved, found)
		}
		if fallback >= 13*time.Second {
			t.Errorf("the fallback's transaction recorded its deadline %s past its begin, want under 13s: it takes what the one deadline left, not a fresh %s",
				fallback, w.served.searchCutKeywordBudget)
		}
		fallbackAt, statement := records.times()
		t.Logf("measured: the fallback's deadline record ran %s after the search was sent; the fallback recorded a bound of %s; "+
			"its keyword statement took %s from the start of its own setting to the end of its pipeline; the subtest took %s with its setup",
			fallbackAt.Sub(searched).Round(time.Millisecond), fallback, statement.Round(time.Millisecond), time.Since(began).Round(time.Millisecond))
	})

	// queryWithin answers the setting of the pipeline its statement failed in, not the lone one
	// before that pipeline. The row's setting adds a millisecond to the statement_timeout in force,
	// so the two answer apart, and the stand-in sends in place of the statement one that cancels its
	// own backend, so the statement fails as it runs, after the pipeline's setting.
	t.Run("at a cut, a statement that failed in its pipeline answers that pipeline's setting", func(t *testing.T) {
		const statement, inForce = `select 'the statement'`, `extract(epoch from current_setting('statement_timeout')::interval) * 1000`
		standIn := &boundEndsOneStatementTx{Tx: beginRead(t, atCut), statement: statement, substitute: statementCancellingItself}
		var before float64
		if err := standIn.QueryRow(atCut, "select "+inForce).Scan(&before); err != nil {
			t.Fatalf("read the statement_timeout in force: %v", err)
		}
		answered, err := queryWithin(atCut, standIn, searchLeftSetting(inForce+" + 1"), func(pgx.Rows) error { return nil }, statement)
		if ended := store.ReadSQLState(err); !ended.Is(pgerrcode.QueryCanceled) || ended.PgError().Message != "canceling statement due to user request" {
			t.Fatalf("queryWithin = %v, want the 57014 of the statement's own cancel", err)
		}
		if want := time.Duration(before+2) * time.Millisecond; answered != want {
			t.Fatalf("queryWithin answered %s in force, want %s, what the setting of the statement's own pipeline set, not the lone setting's %s",
				answered, want, want-time.Millisecond)
		}
	})
}

// TestTheStatementsSettingNamesTheShareOrTheDeadline holds searchLeftOf: a statement at a cut whose
// setting answered less than its share ran under what was left of the deadline, and one whose
// setting answered the share or more ran under the share.
func TestTheStatementsSettingNamesTheShareOrTheDeadline(t *testing.T) {
	t.Parallel()
	served := &server{}
	share, _ := served.searchBounds(asof.WithCut(context.Background(), asof.CutAt(time.Now())))
	deadline, shared := served.searchDeadlineAtACut(), searchShare(share)
	for _, left := range []struct {
		name string
		left time.Duration
		want searchBound
	}{
		{"no setting ran before the statement's error", 0, deadline},
		{"what was left was at the floor of 1 ms", time.Millisecond, deadline},
		{"what was left was a millisecond short of the share", share - time.Millisecond, deadline},
		{"what was left was the share", share, shared},
		{"what was left was a millisecond past the share", share + time.Millisecond, shared},
	} {
		t.Run(left.name, func(t *testing.T) {
			if got := served.searchLeftOf(share, left.left); got != left.want {
				t.Fatalf("searchLeftOf(%s, %s) = %+v, want %+v", share, left.left, got, left.want)
			}
		})
	}
}

// TestTheFallbackTakesWhatIsLeftOfTheDeadline holds searchFallbackBound: a keyword fallback at a
// cut takes what is left of the deadline, its budget at most, and does not start with under a
// millisecond.
func TestTheFallbackTakesWhatIsLeftOfTheDeadline(t *testing.T) {
	t.Parallel()
	const budget = 6 * time.Second
	for _, left := range []struct {
		name   string
		left   time.Duration
		bound  time.Duration
		starts bool
	}{
		{"a millisecond short of the budget", budget - time.Millisecond, budget - time.Millisecond, true},
		{"the budget", budget, budget, true},
		{"a millisecond past the budget", budget + time.Millisecond, budget, true},
		{"a millisecond", time.Millisecond, time.Millisecond, true},
		{"under a millisecond", time.Millisecond - time.Microsecond, time.Millisecond - time.Microsecond, false},
		{"none", 0, 0, false},
		{"a second past the deadline", -time.Second, -time.Second, false},
	} {
		t.Run(left.name, func(t *testing.T) {
			if bound, starts := searchFallbackBound(budget, left.left); bound != left.bound || starts != left.starts {
				t.Fatalf("searchFallbackBound(%s, %s) = %s, %t; want %s, %t", budget, left.left, bound, starts, left.bound, left.starts)
			}
		})
	}
}

// statementEnded is what a search answers once a row of
// TestEachStatementOfASearchTransactionAnswersItsBound ended one of its statements: its error,
// the transaction it ran in, and what the progress read answered where it ran.
type statementEnded struct {
	err    error
	tx     pgx.Tx
	filled bool
}

// statementCancellingItself stands in for one statement of a search's transaction, the progress
// read (embeddingProjectKeysFilledQuery) or the statement of a pipeline (queryWithin): its backend
// cancels itself before it sleeps, so Postgres ends this one statement with 57014 as it would end
// the statement at its bound, and the sleep only bounds a cancel that never came.
const statementCancellingItself = `select case when pg_cancel_backend(pg_backend_pid()) then pg_sleep(5) end`

// deadlineRecords is a tracer whose clock, the server's, reads a second ahead of the wall clock once
// the deadline record moveAt names has answered (its batch's statement, TraceBatchQuery), and that
// keeps the bound of the last deadline record of another bound that a batch answered: the
// fallback's, after the meaning transaction's. The clock keeps the real clock's waits, so nothing
// in the search waits on it, and no wall-clock time passes for the move. It also keeps when that
// record answered, and how long the keyword statement after it took, from the start of the lone
// setting before it (queryWithin) to the end of its pipeline on the same connection.
type deadlineRecords struct {
	moveAt string
	ahead  atomic.Int64

	mu         sync.Mutex
	moved      bool
	fallback   time.Duration
	found      bool
	fallbackAt time.Time
	statement  *pgx.Conn
	started    time.Time
	took       time.Duration
}

// clock is the server's clock for the move: the real clock, read a second ahead once the record
// moveAt names has answered.
func (d *deadlineRecords) clock() clock.Clock {
	return clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(time.Duration(d.ahead.Load())) })
}

func (d *deadlineRecords) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.found && d.statement == nil && data.SQL == searchStatementLeft {
		d.statement, d.started = conn, time.Now()
	}
	return ctx
}

func (d *deadlineRecords) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (d *deadlineRecords) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (d *deadlineRecords) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	recorded, isRecord := renderedValue(searchDeadlineSetting, data.SQL)
	if !isRecord {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	switch {
	case data.SQL != d.moveAt:
		d.fallback, d.found, d.fallbackAt = recorded, true, time.Now()
	case !d.moved:
		d.moved = true
		d.ahead.Store(int64(time.Second))
	}
}

func (d *deadlineRecords) TraceBatchEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if conn == d.statement && d.took == 0 {
		d.took = time.Since(d.started)
	}
}

// read answers whether the clock moved and the bound of the last other deadline record.
func (d *deadlineRecords) read() (moved bool, fallback time.Duration, found bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.moved, d.fallback, d.found
}

// times answers when the fallback's deadline record answered and how long its keyword statement
// took.
func (d *deadlineRecords) times() (fallbackAt time.Time, took time.Duration) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fallbackAt, d.took
}

// boundEndsOneStatementTx stands in for Postgres ending one statement of a search's transaction,
// however the transaction sends it: by Exec, by QueryRow, or in a batch (store.Pipeline, which
// sends a batch on any transaction but the store's own at a cut through its SendBatch). It answers
// statement with the error Postgres raises for a statement its bound ended, SQLSTATE 57014,
// without sending it, or, where substitute is set, sends substitute in its place and records the
// error statement got (got), so Postgres ends that one statement itself. Every other statement goes
// to the transaction it wraps: a batch's statements before statement in order, through
// store.Pipeline, and none after it, as a pipeline stops at its failed statement.
type boundEndsOneStatementTx struct {
	pgx.Tx
	statement  string
	substitute string
	got        error
}

func boundEndedTheStatement() error {
	return &pgconn.PgError{Code: pgerrcode.QueryCanceled, Message: "canceling statement due to statement timeout"}
}

func (tx *boundEndsOneStatementTx) Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error) {
	if sql == tx.statement {
		return pgconn.CommandTag{}, boundEndedTheStatement()
	}
	return tx.Tx.Exec(ctx, sql, arguments...)
}

func (tx *boundEndsOneStatementTx) QueryRow(ctx context.Context, sql string, arguments ...any) pgx.Row {
	switch {
	case sql != tx.statement:
		return tx.Tx.QueryRow(ctx, sql, arguments...)
	case tx.substitute == "":
		return pgx.FailedBatchResults(&pgx.Batch{}, boundEndedTheStatement()).QueryRow()
	}
	return substitutedRow{row: tx.Tx.QueryRow(ctx, tx.substitute, arguments...), got: &tx.got}
}

func (tx *boundEndsOneStatementTx) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	sent := &pgx.Batch{}
	for _, queued := range batch.QueuedQueries {
		if queued.SQL != tx.statement {
			sent.Queue(queued.SQL, queued.Arguments...).Fn = queued.Fn
			continue
		}
		if tx.substitute != "" {
			fn := queued.Fn
			sent.Queue(tx.substitute, queued.Arguments...).Fn = func(results pgx.BatchResults) error {
				if fn == nil {
					_, tx.got = results.Exec()
				} else {
					tx.got = fn(results)
				}
				return tx.got
			}
			return sentBatch{err: store.Pipeline(ctx, tx.Tx, sent)}
		}
		err := store.Pipeline(ctx, tx.Tx, sent)
		if err == nil {
			err = boundEndedTheStatement()
			if queued.Fn != nil {
				err = queued.Fn(pgx.FailedBatchResults(&pgx.Batch{}, err))
			}
		}
		return sentBatch{err: err}
	}
	return sentBatch{err: store.Pipeline(ctx, tx.Tx, sent)}
}

// substitutedRow is the row of boundEndsOneStatementTx's substitute, which records the error its
// Scan answers.
type substitutedRow struct {
	row pgx.Row
	got *error
}

func (r substitutedRow) Scan(dest ...any) error {
	*r.got = r.row.Scan(dest...)
	return *r.got
}

// sentBatch is a batch boundEndsOneStatementTx has already sent, whose Close answers its first
// error, the one method store.Pipeline reads.
type sentBatch struct {
	pgx.BatchResults
	err error
}

func (b sentBatch) Close() error { return b.err }
