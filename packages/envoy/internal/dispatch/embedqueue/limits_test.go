package embedqueue

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embed/embedtest"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// azureFake stands in for an Azure AI Foundry deployment's embeddings route: it answers 429 while
// throttling is set, 404 DeploymentNotFound while missing is set (the deployment name is not one
// the resource has), the status outage names while it is set (to every request, the canary's
// included: Azure itself failing), nothing at all while hang is set (every request waits until its
// client gives up, Azure not answering in time, or until released closes), 500 to any request
// holding a text that contains poison while it is set (one text Azure fails on every time), and
// vectors otherwise, recording each request's inputs and what it answered.
type azureFake struct {
	mu         sync.Mutex
	throttling bool
	missing    bool
	outage     int
	hang       bool
	poison     string
	// released, once closed, lets go every request hang holds, so a row whose calls the client
	// never gives up on (a defect the row caught) still ends, and the server's Close, which waits
	// for every request in flight, returns. Set when the fake is made, and never after.
	released chan struct{}
	requests [][]string
	// answers is each request's answer: its status, when the request arrived and how long the
	// answer took. A call the client's own timeout cut is a failure in place of the 429, which
	// starts a bisection that logs nothing, so these are what a failure message can show of it.
	answers []string
}

func (f *azureFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	arrived := time.Now()
	status := http.StatusOK
	defer func() {
		f.mu.Lock()
		f.answers = append(f.answers, fmt.Sprintf("%d (arrived %s, answered after %s)",
			status, arrived.Format(time.RFC3339Nano), time.Since(arrived)))
		f.mu.Unlock()
	}()
	var request struct {
		Input []string `json:"input"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		status = http.StatusBadRequest
		http.Error(w, err.Error(), status)
		return
	}
	f.mu.Lock()
	f.requests = append(f.requests, request.Input)
	throttling, missing, outage, hang, poison := f.throttling, f.missing, f.outage, f.hang, f.poison
	f.mu.Unlock()
	if hang {
		// Read to the body's end, so net/http watches the connection and ends r's context once
		// the client gives up on the request.
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-f.released:
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if throttling {
		status = http.StatusTooManyRequests
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"code":"RateLimitReached","message":"Rate limit is exceeded."}}`))
		return
	}
	if missing {
		status = http.StatusNotFound
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"error":{"code":"DeploymentNotFound","message":"The API deployment for this resource does not exist."}}`))
		return
	}
	if outage != 0 {
		status = outage
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"error":{"code":"InternalServerError","message":"%s"}}`, http.StatusText(outage))
		return
	}
	for _, text := range request.Input {
		if poison != "" && strings.Contains(text, poison) {
			status = http.StatusInternalServerError
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"code":"InternalServerError","message":"The server had an error while processing your request."}}`))
			return
		}
	}
	type item struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	}
	data := make([]item, len(request.Input))
	for i := range data {
		data[i] = item{Index: i, Embedding: oneVector()}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
}

func (f *azureFake) take() [][]string {
	requests, _ := f.takeAnswered()
	return requests
}

// takeAnswered is take with each request's answer beside it.
func (f *azureFake) takeAnswered() (requests [][]string, answers []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	requests, answers = f.requests, f.answers
	f.requests, f.answers = nil, nil
	return requests, answers
}

// seen is how many requests the fake has recorded since take last emptied the record: what a row
// that ends each call to a stand-in that never answers reads to know the call has arrived.
func (f *azureFake) seen() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.requests)
}

// runOnQueueClock runs batch on a goroutine of its own and moves queueClock, the queue's clock
// (Deps.Clock), through what batch waits on there until batch returns. The pace's wait, a
// reservation's wait on the shared budget and the pause between batches are each armed nearer
// than callBound, and the earliest of them is moved to at once. A call's own bound
// (embed.Bounded) is armed callBound on and is moved to only for a stand-in that never answers:
// once calls reports that the stand-in has counted more calls than the bounds moved to so far, so
// the call the bound ends is one the stand-in saw. calls is nil for a stand-in that answers every
// call, whose calls end by themselves; a wait of callBound or longer is never moved to. batch runs
// off the test's goroutine, so it hands what it saw to variables the test reads once this
// returns, and fails nothing itself.
func runOnQueueClock(t *testing.T, queueClock *clocktest.Fake, calls func() int, batch func()) {
	t.Helper()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		batch()
	}()
	bounds := 0
	testwait.Until(t, "the batch to return, moved through its waits on the queue's clock", func() (string, bool) {
		select {
		case <-returned:
			return "returned", true
		default:
		}
		seen := 0
		if calls != nil {
			seen = calls()
		}
		ended := false
		armed, moved := queueClock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			switch {
			case len(armed) == 0:
				return time.Time{}, false
			case armed[0].Sub(now) < callBound:
				return armed[0], true
			case seen > bounds && armed[0].Equal(now.Add(callBound)):
				ended = true
				return armed[0], true
			}
			return time.Time{}, false
		})
		if ended {
			bounds++
		}
		return fmt.Sprintf("armed %v, moved %t; %d calls counted, %d ended at their bound", armed, moved, seen, bounds), false
	})
}

// processBatchOnQueueClock is ProcessBatch(deps) run through runOnQueueClock on queueClock, deps'
// own clock (Deps.Clock), with calls as runOnQueueClock takes it, and what it answered.
func processBatchOnQueueClock(t *testing.T, queueClock *clocktest.Fake, calls func() int, deps Deps) (succeeded, failed int, blocked, throttled bool, err error) {
	t.Helper()
	runOnQueueClock(t, queueClock, calls, func() {
		succeeded, failed, blocked, throttled, err = ProcessBatch(context.Background(), deps)
	})
	return succeeded, failed, blocked, throttled, err
}

// An Azure 429, through the real AzureClient, is a throttle: the whole batch is retried as one
// request - never bisected, never confirmed with a canary - however many times it recurs, and
// nothing is dead-lettered; once Azure answers, the batch is embedded under the Azure identity.
func TestAnAzureThrottleRetriesTheWholeBatchAndNeverDeadLetters(t *testing.T) {
	// Not parallel: it reads the throttled-group lines through the default logger (logtest.SetDefault).
	database := storetest.Open(t)
	ids := []string{"AZTH-1", "AZTH-2", "AZTH-3"}
	for _, id := range ids {
		seedIssue(t, database, "AZTH", id, "Title of "+id)
	}
	fake := &azureFake{throttling: true}
	server := httptest.NewServer(fake)
	defer server.Close()
	client, err := embed.NewAzure(embed.AzureConfig{
		Endpoint:        server.URL + "/models",
		Deployment:      "embed-v-4-0",
		TokensPerMinute: 300_000,
		APIKey:          "test-key",
		HTTPClient:      server.Client(),
	})
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	deps := Deps{Store: database, Embedder: client}
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)

	for cycle := range retry.DeadLetterAttempts + 2 {
		for _, id := range ids {
			forceEligible(t, database, "issue", id)
		}
		succeeded, failed, blocked, throttled, err := ProcessBatch(context.Background(), deps)
		if err != nil || blocked || !throttled || succeeded != 0 || failed != len(ids) {
			t.Fatalf("cycle %d: ProcessBatch = %d, %d, %v, %v, %v; want 0, %d, not blocked, throttled", cycle, succeeded, failed, blocked, throttled, err, len(ids))
		}
		if requests, answers := fake.takeAnswered(); len(requests) != 1 || len(requests[0]) != len(ids) {
			t.Fatalf("cycle %d: Azure saw %v, want one request carrying the whole batch; Azure answered %v", cycle, requests, answers)
		}
		// One WARN for the group at each attempt, naming its size and attempt and no text.
		lines := passRecords(records, slog.LevelWarn, throttledGroupMessage)
		if len(lines) != cycle+1 {
			t.Fatalf("cycle %d: %d throttled-group lines, want %d (one a cycle)", cycle, len(lines), cycle+1)
		}
		attrs := attrsOf(lines[cycle])
		if attrs["rows"].Int64() != int64(len(ids)) || attrs["attempt"].Int64() != int64(cycle+1) {
			t.Fatalf("cycle %d: throttled-group line %v, want rows=%d attempt=%d", cycle, attrs, len(ids), cycle+1)
		}
		for key, value := range attrs {
			if strings.Contains(value.String(), "Title of") {
				t.Fatalf("cycle %d: throttled-group line's %s carries a text: %v", cycle, key, value)
			}
		}
	}
	var dead, confirmed int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) filter (where dead), coalesce(sum(confirmed_failures), 0) from embeddings where kind = 'issue'
	`).Scan(&dead, &confirmed); err != nil {
		t.Fatalf("read rows: %v", err)
	}
	if dead != 0 || confirmed != 0 {
		t.Fatalf("%d dead rows, %d confirmed failures after a sustained throttle, want 0 and 0", dead, confirmed)
	}

	fake.mu.Lock()
	fake.throttling = false
	fake.mu.Unlock()
	for _, id := range ids {
		forceEligible(t, database, "issue", id)
	}
	succeeded, failed, _, throttled, err := ProcessBatch(context.Background(), deps)
	if err != nil || throttled || succeeded != len(ids) || failed != 0 {
		t.Fatalf("ProcessBatch once Azure answers = %d, %d, %v, %v; want %d, 0", succeeded, failed, throttled, err, len(ids))
	}
	var models []string
	if err := database.Pool.QueryRow(context.Background(), `select array_agg(distinct model) from embeddings where kind = 'issue'`).Scan(&models); err != nil {
		t.Fatalf("read models: %v", err)
	}
	if len(models) != 1 || models[0] != client.Identity() {
		t.Errorf("models %v, want only the Azure identity %q", models, client.Identity())
	}
}

// throttledGroupMessage is handleGroupFailure's line for a group the model service throttled.
const throttledGroupMessage = "dispatch embedqueue: the model service throttled a group; it is retried whole, counted against no row"

// recordHook hands each record to onRecord, then to the handler it wraps.
type recordHook struct {
	slog.Handler
	onRecord func(slog.Record)
}

func (h recordHook) Handle(ctx context.Context, record slog.Record) error {
	h.onRecord(record)
	return h.Handler.Handle(ctx, record)
}

// A throttled group's WARN is written once its retry is: at the moment the line is written the row
// already holds the attempt the line names and falls due the line's retryIn after the write. A
// retry write that fails writes no WARN, since no retry was scheduled; the failed write's ERROR
// says so instead. Written before the write, the line named a retry the first cycle never
// scheduled, and the row still held its old attempt count when the second cycle's line was written.
// The retry is counted from the queue's clock (Deps.Clock, retryRows), a fake that never moves
// here, so the row falls due exactly retryIn past the fake's moment.
func TestAThrottledGroupsWarningComesOnceItsRetryIsWritten(t *testing.T) {
	// Not parallel: it reads the throttled-group warning through the default logger (logtest.SetDefault).
	database := storetest.Open(t)
	seedIssue(t, database, "THWR", "THWR-1", "Title of THWR-1")
	queueClock := newQueueClock(t, database)
	deps := Deps{Store: database, Embedder: &fakeEmbedder{err: embedtest.FakeThrottleError{Code: "ThrottlingException"}}, Clock: queueClock}
	type stored struct {
		attempts int
		due      time.Time
	}
	var atWarning []stored
	records := &logtest.Recorder{}
	logtest.SetDefault(t, recordHook{Handler: records, onRecord: func(record slog.Record) {
		if record.Message != throttledGroupMessage {
			return
		}
		var row stored
		if err := database.Pool.QueryRow(context.Background(),
			`select attempt_count, next_attempt_at from embeddings where kind = 'issue' and id = 'THWR-1'`,
		).Scan(&row.attempts, &row.due); err != nil {
			t.Errorf("read THWR-1 as its WARN is written: %v", err)
		}
		atWarning = append(atWarning, row)
	}})

	mustExec(t, database.Pool, `create function refuse_retry() returns trigger language plpgsql as $$
		begin raise exception 'the test refuses every retry write'; end $$`)
	mustExec(t, database.Pool, `create trigger refuse_retry before update of attempt_count on embeddings
		for each row execute function refuse_retry()`)
	_, failed, blocked, throttled, err := ProcessBatch(context.Background(), deps)
	if err != nil || !blocked || !throttled || failed != 1 {
		t.Fatalf("ProcessBatch with the retry write refused = %d failed, %v, %v, %v; want 1, blocked, throttled", failed, blocked, throttled, err)
	}
	if scheduleErrors := passRecords(records, slog.LevelError, "dispatch embedqueue: schedule retry"); len(scheduleErrors) != 1 {
		t.Fatalf("%d schedule-retry ERROR lines, want 1: the refused write is the case under test", len(scheduleErrors))
	}
	if lines := passRecords(records, slog.LevelWarn, throttledGroupMessage); len(lines) != 0 {
		t.Errorf("a refused retry write left %d throttled-group WARN lines (%v), want none: no retry was scheduled", len(lines), attrsOf(lines[0]))
	}

	mustExec(t, database.Pool, `drop trigger refuse_retry on embeddings`)
	forceEligible(t, database, "issue", "THWR-1")
	if _, _, blocked, throttled, err := ProcessBatch(context.Background(), deps); err != nil || blocked || !throttled {
		t.Fatalf("ProcessBatch with the retry write allowed = %v, %v, %v; want not blocked, throttled", blocked, throttled, err)
	}
	lines := passRecords(records, slog.LevelWarn, throttledGroupMessage)
	if len(lines) == 0 || len(atWarning) != len(lines) {
		t.Fatalf("%d throttled-group WARN lines, %d rows read as they were written; want the second cycle's line, read once", len(lines), len(atWarning))
	}
	line, row := attrsOf(lines[len(lines)-1]), atWarning[len(atWarning)-1]
	attempt, retryIn := line["attempt"].Int64(), line["retryIn"].Duration()
	if attempt != 1 || retryIn != retry.Delay(1) {
		t.Errorf("the WARN names attempt %d, retryIn %v; want 1 and %v", attempt, retryIn, retry.Delay(1))
	}
	if row.attempts != int(attempt) {
		t.Errorf("as the WARN naming attempt %d was written THWR-1 held attempt %d: the line came before its retry was written", attempt, row.attempts)
	}
	if want := queueClock.Now().Add(retryIn); !row.due.Equal(want) {
		t.Errorf("as the WARN naming retryIn %v was written THWR-1 fell due at %v, want %v: retryIn past the queue's clock", retryIn, row.due, want)
	}
}

// azureClientFor is a real AzureClient that calls server.
func azureClientFor(t *testing.T, server *httptest.Server) *embed.AzureClient {
	t.Helper()
	client, err := embed.NewAzure(embed.AzureConfig{
		Endpoint:        server.URL + "/models",
		Deployment:      "embed-v-4-0",
		TokensPerMinute: 300_000,
		APIKey:          strings.Repeat("k", 8),
		HTTPClient:      server.Client(),
	})
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	return client
}

// bedrockClientFor is a real BedrockClient that calls server, from a test's fake AWS configuration
// (embedtest.BedrockConfig).
func bedrockClientFor(server *httptest.Server) *embed.BedrockClient {
	return embed.NewBedrockWithConfig(embedtest.BedrockConfig(), embed.WithBaseEndpoint(server.URL))
}

// embeddingStates is each issue row's id with whether it is embedded, its confirmed failures and
// whether it is dead.
func embeddingStates(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, embedded_hash is not distinct from content_hash, confirmed_failures, dead
		from embeddings where kind = 'issue'`)
	if err != nil {
		t.Fatalf("read rows: %v", err)
	}
	defer rows.Close()
	states := map[string]string{}
	for rows.Next() {
		var id string
		var embedded, dead bool
		var confirmed int
		if err := rows.Scan(&id, &embedded, &confirmed, &dead); err != nil {
			t.Fatalf("scan row: %v", err)
		}
		states[id] = fmt.Sprintf("embedded=%v confirmed=%d dead=%v", embedded, confirmed, dead)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read rows: %v", err)
	}
	return states
}

// A text Azure answers 500 for every time, through the real AzureClient, holds up no other text:
// its batch is bisected, so the two texts beside it embed in the first cycle, and its own failure
// is confirmed by the canary Azure answers, one confirmed failure a cycle, until it is dead at
// retry.DeadLetterAttempts. The failing halves of the bisection leave the shared pace where it
// was, since Azure is answering (the pace cmd/dispatch asks for, Deps.Paced, for the first
// cycle). Read as a throttle, the three were retried whole together, in step, and none ever
// embedded. The first cycle's pace waits run on the queue's clock (Deps.Clock), which the row
// moves through them (runOnQueueClock).
func TestATextAzureFailsOnEveryTimeHoldsUpNoOtherText(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, id := range []string{"AZPO-1", "AZPO-2", "AZPO-3"} {
		seedIssue(t, database, "AZPO", id, "Title of "+id)
	}
	fake := &azureFake{poison: "AZPO-1"}
	server := httptest.NewServer(fake)
	defer server.Close()
	client := azureClientFor(t, server)
	queueClock := newQueueClock(t, database)
	deps := Deps{Store: database, Embedder: client, Clock: queueClock}.Paced()
	pace := deps.pace.Interval()

	succeeded, failed, blocked, throttled, err := processBatchOnQueueClock(t, queueClock, nil, deps)
	if err != nil || blocked || throttled || succeeded != 2 || failed != 1 {
		t.Fatalf("cycle 0: ProcessBatch = %d, %d, %v, %v, %v; want 2, 1, not blocked, not throttled", succeeded, failed, blocked, throttled, err)
	}
	if got := deps.pace.Interval(); got != pace {
		t.Fatalf("cycle 0 moved the pace from %v to %v, want it where it was", pace, got)
	}
	deps = Deps{Store: database, Embedder: client} // the later cycles' pace is the limiter's own rows'; unpaced, they wait nothing
	if requests := fake.take(); len(requests) != 4 || len(requests[0]) != 3 || requests[2][0] != embedCanary {
		t.Fatalf("cycle 0: Azure saw %v, want the batch, the poison alone, the canary and the other two", requests)
	}
	want := map[string]string{
		"AZPO-1": "embedded=false confirmed=1 dead=false",
		"AZPO-2": "embedded=true confirmed=0 dead=false",
		"AZPO-3": "embedded=true confirmed=0 dead=false",
	}
	if got := embeddingStates(t, database); !maps.Equal(got, want) {
		t.Fatalf("after cycle 0: %v, want %v", got, want)
	}
	for cycle := 1; cycle < retry.DeadLetterAttempts; cycle++ {
		forceEligible(t, database, "issue", "AZPO-1")
		if _, _, _, _, err := ProcessBatch(context.Background(), deps); err != nil {
			t.Fatalf("cycle %d: ProcessBatch: %v", cycle, err)
		}
	}
	want["AZPO-1"] = fmt.Sprintf("embedded=false confirmed=%d dead=true", retry.DeadLetterAttempts)
	if got := embeddingStates(t, database); !maps.Equal(got, want) {
		t.Fatalf("after %d cycles: %v, want %v", retry.DeadLetterAttempts, got, want)
	}
}

// Azure itself failing - a 408, a 500, a 502 or a 504 to every request, the canary's included, or
// no answer to any of them in the call's time - through the real AzureClient, is counted against
// no row however long it lasts: each row's failure is met by a canary that fails too, so nothing
// is confirmed and nothing dead-letters. Each such canary backs the shared pace off
// (RateLimitedEmbedder.BackOff, on the pace Deps.Paced gives one last cycle), so a cycle that
// bisects two rows and sends two canaries leaves it four times slower. Read as untroubled, as they
// once were, the calls that ran out of time raised the rate, and their canaries did not back it off.
//
// Each call's bound (embed.Bounded, callBound) and the paced cycle's waits run on the queue's
// clock (Deps.Clock), which the row moves through them (runOnQueueClock): a call Azure never
// answers ends at callBound, the most one call of the queue may take, once the stand-in has
// counted it, and the AzureClient's own timeout is not what ends it. That a call its client's own
// timeout ends is an outage too is embed's TestAzureEmbedMarksACallThatRanOutOfTimeAnOutage.
func TestAnAzureWideOutageCountsAgainstNoRow(t *testing.T) {
	t.Parallel()
	for i, tc := range []struct {
		name   string
		outage int
		hang   bool
	}{
		{http.StatusText(http.StatusRequestTimeout), http.StatusRequestTimeout, false},
		{http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError, false},
		{http.StatusText(http.StatusBadGateway), http.StatusBadGateway, false},
		{http.StatusText(http.StatusGatewayTimeout), http.StatusGatewayTimeout, false},
		{"no answer in the call's time", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			database := storetest.Open(t)
			ids := []string{fmt.Sprintf("AZOU-%d1", i+1), fmt.Sprintf("AZOU-%d2", i+1)}
			for _, id := range ids {
				seedIssue(t, database, "AZOU", id, "Title of "+id)
			}
			fake := &azureFake{outage: tc.outage, hang: tc.hang, released: make(chan struct{})}
			server := httptest.NewServer(fake)
			defer server.Close()
			defer close(fake.released)
			client := azureClientFor(t, server)
			queueClock := newQueueClock(t, database)
			var calls func() int
			if tc.hang {
				calls = fake.seen
			}
			deps := Deps{Store: database, Embedder: client, Clock: queueClock}
			for cycle := range retry.DeadLetterAttempts + 2 {
				for _, id := range ids {
					forceEligible(t, database, "issue", id)
				}
				succeeded, failed, blocked, throttled, err := processBatchOnQueueClock(t, queueClock, calls, deps)
				if err != nil || blocked || throttled || succeeded != 0 || failed != 2 {
					t.Fatalf("cycle %d: ProcessBatch = %d, %d, %v, %v, %v; want 0, 2, not blocked, not throttled", cycle, succeeded, failed, blocked, throttled, err)
				}
				canaries := 0
				requests := fake.take()
				for _, request := range requests {
					if len(request) == 1 && request[0] == embedCanary {
						canaries++
					}
				}
				if len(requests) != 5 || canaries != 2 {
					t.Fatalf("cycle %d: Azure saw %v, want the batch, then each row and a canary after it", cycle, requests)
				}
			}
			states := embeddingStates(t, database)
			if len(states) != len(ids) {
				t.Fatalf("read %d rows, want %d: %v", len(states), len(ids), states)
			}
			for id, state := range states {
				if state != "embedded=false confirmed=0 dead=false" {
					t.Fatalf("%s after a sustained %s: %s, want nothing confirmed and nothing dead", id, tc.name, state)
				}
			}
			deps = deps.Paced()
			pace := deps.pace.Interval()
			for _, id := range ids {
				forceEligible(t, database, "issue", id)
			}
			if _, _, _, _, err := processBatchOnQueueClock(t, queueClock, calls, deps); err != nil {
				t.Fatalf("the paced cycle: ProcessBatch: %v", err)
			}
			if got := deps.pace.Interval(); got != 4*pace {
				t.Fatalf("the paced cycle's two failing canaries took the pace from %v to %v, want %v", pace, got, 4*pace)
			}
		})
	}
}

// A batch is at most the embedder's own MaxBatchTexts, and its token ceiling is the embedder's
// own BackgroundTokensPerMinute: two rows whose estimates together pass it go in separate calls,
// and the shared bucket is capped at it. The waits on the shared bucket and the pause between
// batches run on the queue's clock (Deps.Clock), which the row moves through them
// (runOnQueueClock).
func TestBatchSizeAndTokenCeilingFollowTheEmbeddersLimits(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	// 30,400 characters is 7,600 estimated tokens: one fits under a 15,000 ceiling, two do not.
	long := strings.Repeat("x", 30_400)
	for i := range 2 {
		seedIssue(t, database, "LIMT", fmt.Sprintf("LIMT-%d", i+1), fmt.Sprintf("%d%s", i, long[1:]))
	}
	for i := range 3 {
		seedIssue(t, database, "LIMT", fmt.Sprintf("LIMT-%d", i+3), fmt.Sprintf("Short %d", i))
	}
	embedder := newPlaceEmbedder(configuredIdentity)
	embedder.limits = embed.Limits{MaxBatchTexts: 2, BackgroundTokensPerMinute: 15_000}
	queueClock := newQueueClock(t, database)
	deps := Deps{Store: database, Embedder: embedder, Clock: queueClock}

	succeeded, failed, _, _, err := processBatchOnQueueClock(t, queueClock, nil, deps)
	if err != nil || succeeded != 2 || failed != 0 {
		t.Fatalf("first ProcessBatch = %d, %d, %v; want the two long rows", succeeded, failed, err)
	}
	if len(embedder.calls) != 2 || len(embedder.calls[0]) != 1 || len(embedder.calls[1]) != 1 {
		t.Fatalf("calls %d of sizes %v, want two calls of one long row each: together they pass the ceiling", len(embedder.calls), callSizes(embedder.calls))
	}
	var available float64
	if err := database.Pool.QueryRow(ctx, `select tokens_available from embeddings_rate_limit`).Scan(&available); err != nil {
		t.Fatalf("read the bucket: %v", err)
	}
	if available > 15_000 {
		t.Errorf("tokens_available = %v, want at most the embedder's 15,000 ceiling", available)
	}

	runOnQueueClock(t, queueClock, nil, func() { scan(ctx, deps) })
	if sizes := callSizes(embedder.calls[2:]); len(sizes) != 2 || sizes[0] != 2 || sizes[1] != 1 {
		t.Errorf("the short rows went in calls of sizes %v, want [2 1]: MaxBatchTexts is 2", sizes)
	}
	if got := pendingCount(t, database); got != 0 {
		t.Errorf("pending after the scan = %d, want 0", got)
	}
}

// denseCJK is n runes of CJK ideographs (3 UTF-8 bytes each, 96,000 bytes at maxInputChars),
// varied by seed: text Azure counts at well over EstimateTokens' 4 characters a token, the kind
// that timed out a 40-text call.
func denseCJK(n, seed int) string {
	var b strings.Builder
	b.Grow(3 * n)
	for i := range n {
		b.WriteRune(rune(0x4E00 + (i*7919+seed*104729)%0x5000))
	}
	return b.String()
}

// azureLimits are the real AzureClient's limits at a 300,000 tokens-a-minute quota.
func azureLimits(t *testing.T) embed.Limits {
	t.Helper()
	client, err := embed.NewAzure(embed.AzureConfig{
		Endpoint:        "https://example.services.ai.azure.com/models",
		Deployment:      "embed-v-4-0",
		TokensPerMinute: 300_000,
		APIKey:          "k",
	})
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	return client.Limits()
}

func batchBytes(texts []string) int {
	total := 0
	for _, text := range texts {
		total += embed.BoundedBytes(text)
	}
	return total
}

// With Azure's limits, a full batch of 96 maxInputChars CJK texts (96,000 bytes each) splits into
// groups of three, each at most Azure's 320,000-byte budget, every row in exactly one group and in
// order; the token ceiling alone (MaxBatchBytes 0) groups the same rows 25 at a time, as before.
func TestChunkForBudgetKeepsEachCallWithinTheByteBudget(t *testing.T) {
	t.Parallel()
	limits := azureLimits(t)
	if limits.MaxBatchBytes != 320_000 || limits.MaxBatchTexts != 96 {
		t.Fatalf("Azure limits = %+v, want 96 texts and 320,000 bytes", limits)
	}
	rows := make([]pendingRow, limits.MaxBatchTexts)
	for i := range rows {
		rows[i] = pendingRow{kind: "comment", id: fmt.Sprint(i), text: denseCJK(32_000, i)}
	}
	threes := make([]int, 32)
	for i := range threes {
		threes[i] = 3
	}
	requireGroups(t, rows, limits, threes)
	limits.MaxBatchBytes = 0
	requireGroups(t, rows, limits, []int{25, 25, 25, 21})
}

// requireGroups requires chunkForBudget to group rows under limits in groups of wantSizes: every
// row in exactly one group, whole and in order, and no group past limits' byte budget (when it has
// one) or token ceiling.
func requireGroups(t *testing.T, rows []pendingRow, limits embed.Limits, wantSizes []int) {
	t.Helper()
	groups := chunkForBudget(rows, limits)
	sizes := make([]int, len(groups))
	next := 0
	for g, group := range groups {
		sizes[g] = len(group.rows)
		texts := make([]string, len(group.rows))
		tokens := 0
		for i, row := range group.rows {
			if row.id != rows[next].id || row.text != rows[next].text {
				t.Fatalf("group %d row %d is %s, want %s whole: every row once, whole and in order", g, i, row.id, rows[next].id)
			}
			texts[i] = row.text
			tokens += embed.EstimateTokens([]string{row.text})
			next++
		}
		if limits.MaxBatchBytes > 0 && batchBytes(texts) > limits.MaxBatchBytes {
			t.Errorf("group %d carries %d bytes, over the %d budget", g, batchBytes(texts), limits.MaxBatchBytes)
		}
		if group.tokens != tokens || group.tokens > limits.BackgroundTokensPerMinute {
			t.Errorf("group %d tokens = %d, want its rows' estimates' sum %d, at most %d", g, group.tokens, tokens, limits.BackgroundTokensPerMinute)
		}
	}
	if next != len(rows) {
		t.Fatalf("groups hold %d rows, want all %d", next, len(rows))
	}
	if fmt.Sprint(sizes) != fmt.Sprint(wantSizes) {
		t.Errorf("group sizes = %v, want %v", sizes, wantSizes)
	}
}

// fullText is a MaxInputRunes-long ASCII text, 32,000 bytes as sent, told apart from the others by
// i.
func fullText(i int) string {
	return fmt.Sprintf("%05d", i) + strings.Repeat("x", embed.MaxInputRunes-5)
}

// With Bedrock's limits, a group whose bytes reach the 320,000-byte budget exactly is one call, and
// the row that would take a group past it starts the next group whole, however far past the edge it
// would have reached: no row is cut to fit or left out, and no group carries more than the budget.
// The last case is the largest group Bedrock's token ceiling alone allows, 25 full texts (800,000
// bytes), which goes in three.
func TestABedrockGroupAtItsByteBudgetIsSplitNotCutOff(t *testing.T) {
	t.Parallel()
	limits := new(embed.BedrockClient).Limits()
	if limits.MaxBatchBytes != 320_000 {
		t.Fatalf("Bedrock limits = %+v, want a 320,000-byte budget", limits)
	}
	full := func(n int) []pendingRow {
		rows := make([]pendingRow, n)
		for i := range rows {
			rows[i] = pendingRow{kind: "comment", id: fmt.Sprint(i), text: fullText(i)}
		}
		return rows
	}
	for _, tc := range []struct {
		name      string
		rows      []pendingRow
		wantSizes []int
	}{
		{"ten full texts fill the budget exactly", full(10), []int{10}},
		{"one byte past it starts a second group", append(full(10), pendingRow{kind: "comment", id: "byte", text: "y"}), []int{10, 1}},
		{"a text that would cross the edge starts the next group whole", append(full(9),
			// 10,667 runes of three bytes: 32,001 bytes, one past the room the nine leave.
			pendingRow{kind: "comment", id: "cross", text: denseCJK(10_667, 0)},
			pendingRow{kind: "comment", id: "after", text: "y"}), []int{9, 2}},
		{"the token ceiling's largest group goes in three", full(25), []int{10, 10, 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireGroups(t, tc.rows, limits, tc.wantSizes)
		})
	}
}

// bedrockFake stands in for Bedrock's InvokeModel route: it answers each request one vector per
// text, in Bedrock's shape (embeddings.float), and records each request's texts as the client sent
// them.
type bedrockFake struct {
	mu       sync.Mutex
	requests [][]string
}

func (f *bedrockFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Texts []string `json:"texts"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	f.requests = append(f.requests, request.Texts)
	f.mu.Unlock()
	var response struct {
		Embeddings struct {
			Float [][]float32 `json:"float"`
		} `json:"embeddings"`
	}
	response.Embeddings.Float = fakeVectors(len(request.Texts))
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

// callErrors is the embedder it holds, writing to the test's log the error of each call that
// fails. A test that counts the calls a stand-in saw then names what failed when the count is off:
// the queue answers a failed call of a group by sending its halves (bisectSplit) and logs the
// failure nowhere.
type callErrors struct {
	embed.Embedder
	t *testing.T
}

func (c callErrors) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	vectors, err := c.Embedder.Embed(ctx, texts, inputType)
	if err != nil {
		c.t.Logf("a call of %d texts failed: %v", len(texts), err)
	}
	return vectors, err
}

// The largest group Bedrock's token ceiling alone allows, 25 pending full texts (800,000 bytes),
// goes through ProcessBatch and the paced Bedrock client cmd/dispatch builds, over HTTP to a
// stand-in Bedrock, as three calls of 10, 10 and 5 texts: two exactly at the 320,000-byte budget
// and none past it, every text sent once (nothing was bisected), and every row current. The pace's
// waits run on the queue's clock (Deps.Clock), which the row moves through them
// (runOnQueueClock).
func TestNoBedrockCallCarriesMoreThanItsByteBudget(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedManyIssues(t, database, "BYTE", 25, fullText)
	fake := &bedrockFake{}
	server := httptest.NewServer(fake)
	defer server.Close()
	client := callErrors{Embedder: bedrockClientFor(server), t: t}
	const budget = 320_000 // Bedrock's MaxBatchBytes, which TestABedrockGroupAtItsByteBudgetIsSplitNotCutOff checks

	queueClock := newQueueClock(t, database)
	succeeded, failed, blocked, throttled, err := processBatchOnQueueClock(t, queueClock, nil, Deps{Store: database, Embedder: client, Clock: queueClock}.Paced())
	if err != nil || succeeded != 25 || failed != 0 || blocked || throttled {
		t.Fatalf("ProcessBatch = %d, %d, %v, %v, %v; want all 25 committed", succeeded, failed, blocked, throttled, err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	sizes := callSizes(fake.requests)
	carried, distinct := requireCallsWithinBudget(t, fake.requests, budget)
	if fmt.Sprint(sizes) != "[10 10 5]" || fmt.Sprint(carried) != "[320000 320000 160000]" || distinct != 25 {
		t.Errorf("calls of %v texts and %v bytes carrying %d distinct texts, want [10 10 5] and [320000 320000 160000], all 25", sizes, carried, distinct)
	}
	if got := pendingCount(t, database); got != 0 {
		t.Errorf("pending after the batch = %d, want 0", got)
	}
}

// Azure sends one call for each group chunkForBudget makes (RC5 of dispatch://INFRA-5538, which
// holds whatever model is chosen): 25 pending full texts, 800,000 bytes and the largest batch the
// token ceiling of a 300,000 quota allows, go through ProcessBatch and the paced Azure client
// cmd/dispatch builds, over HTTP to a stand-in deployment (azureFake), and chunkForBudget cuts them
// at Azure's 320,000-byte budget into three groups. Exactly three calls reach the stand-in, each
// holding one group whole and in order: the client splits no group into calls of its own and joins
// no two groups into one. The pace's waits run on the queue's clock (Deps.Clock), which the row
// moves through them (runOnQueueClock).
func TestAzureSendsOneCallForEachChunkForBudgetGroup(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedManyIssues(t, database, "AZGR", 25, fullText)
	fake := &azureFake{}
	server := httptest.NewServer(fake)
	defer server.Close()
	client := callErrors{Embedder: azureClientFor(t, server), t: t}

	// The rows the queue will carry, read from the database before it runs: the comparison below
	// holds the calls to the rows that were seeded, not to the texts the calls themselves carried.
	// The order the queue claims them in is the order its UPDATE returns them, which the planner
	// chooses and this statement's `order by` does not fix, so the rows are compared as a set and
	// the groups are cut over the order the calls came in.
	seeded := pendingInQueueOrder(t, database)
	if len(seeded) != 25 {
		t.Fatalf("the queue holds %d pending rows, want the 25 that were seeded", len(seeded))
	}

	queueClock := newQueueClock(t, database)
	succeeded, failed, blocked, throttled, err := processBatchOnQueueClock(t, queueClock, nil, Deps{Store: database, Embedder: client, Clock: queueClock}.Paced())
	if err != nil || succeeded != 25 || failed != 0 || blocked || throttled {
		t.Fatalf("ProcessBatch = %d, %d, %v, %v, %v; want all 25 committed", succeeded, failed, blocked, throttled, err)
	}
	calls, answers := fake.takeAnswered()
	var batch []pendingRow
	var carried []string
	for _, call := range calls {
		for _, text := range call {
			batch = append(batch, pendingRow{kind: "issue", id: fmt.Sprint(len(batch)), text: text})
			carried = append(carried, text)
		}
	}
	want := make([]string, len(seeded))
	for index, row := range seeded {
		want[index] = row.text
	}
	slices.Sort(carried)
	slices.Sort(want)
	if !slices.Equal(carried, want) {
		t.Fatalf("the calls carried %d texts, and the queue held %d seeded rows; want each seeded row's text once", len(carried), len(want))
	}
	groups := chunkForBudget(batch, client.Limits())
	if len(groups) != 3 {
		t.Fatalf("chunkForBudget cuts the 25 carried rows into %d groups; want three", len(groups))
	}
	if len(calls) != len(groups) {
		t.Fatalf("Azure saw %d calls of %v texts for chunkForBudget's %d groups; want one call for each group; Azure answered %v", len(calls), callSizes(calls), len(groups), answers)
	}
	for i, group := range groups {
		texts := make([]string, len(group.rows))
		for j, row := range group.rows {
			texts[j] = row.text
		}
		if !slices.Equal(calls[i], texts) {
			t.Errorf("call %d carried %d texts, want group %d's %d, whole and in order", i, len(calls[i]), i, len(texts))
		}
	}
	if got := pendingCount(t, database); got != 0 {
		t.Errorf("pending after the batch = %d, want 0", got)
	}
}

// pendingInQueueOrder is every row of embeddings that is pending now, in the order scanPending
// claims them (next_attempt_at, kind, id), as the rows a batch would carry. A test that reads it
// before ProcessBatch holds the calls to the rows that were seeded.
func pendingInQueueOrder(t *testing.T, database *store.Store) []pendingRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select kind, id, text_snapshot from embeddings
		 where embedded_hash is distinct from content_hash and next_attempt_at <= now() and not dead
		 order by next_attempt_at, kind, id`)
	if err != nil {
		t.Fatalf("read the pending rows: %v", err)
	}
	pending, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pendingRow, error) {
		var read pendingRow
		return read, row.Scan(&read.kind, &read.id, &read.text)
	})
	if err != nil {
		t.Fatalf("read the pending rows: %v", err)
	}
	return pending
}

// timeoutEmbedder answers like a place whose request timeout a call over its byte budget passes:
// such a call fails, not throttled, as Azure's client does when the 60 s run out; any other call
// embeds. It records every call.
type timeoutEmbedder struct {
	placeEmbedder
}

func (e *timeoutEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	if size := batchBytes(texts); size > e.limits.MaxBatchBytes {
		e.calls = append(e.calls, append([]string(nil), texts...))
		return nil, fmt.Errorf("embed: azure call: %d bytes: %w", size, context.DeadlineExceeded)
	}
	return e.placeEmbedder.Embed(ctx, texts, inputType)
}

// A full batch of 96 pending maxInputChars CJK rows, through ProcessBatch, under an embedder whose
// call over its byte budget would time out: every call stays within the budget and succeeds the
// first time, so nothing is bisected or sent twice, and every row is current.
func TestAFullBatchOfDenseTextIsEmbeddedWithinTheByteBudgetWithoutBisection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	limits := azureLimits(t)
	// The token pace is not under test: a ceiling this high never waits.
	limits.BackgroundTokensPerMinute = 100_000_000
	seedManyIssues(t, database, "DENS", limits.MaxBatchTexts, func(i int) string { return denseCJK(32_000, i) })
	embedder := &timeoutEmbedder{placeEmbedder{identity: configuredIdentity, limits: limits}}

	succeeded, failed, blocked, throttled, err := ProcessBatch(context.Background(), Deps{Store: database, Embedder: embedder})
	if err != nil || succeeded != 96 || failed != 0 || blocked || throttled {
		t.Fatalf("ProcessBatch = %d, %d, %v, %v, %v; want all 96 committed", succeeded, failed, blocked, throttled, err)
	}
	_, distinct := requireCallsWithinBudget(t, embedder.calls, limits.MaxBatchBytes)
	if len(embedder.calls) != 32 || distinct != 96 {
		t.Errorf("%d calls carrying %d distinct texts, want 32 calls of three: the fewest the budget allows", len(embedder.calls), distinct)
	}
	if got := pendingCount(t, database); got != 0 {
		t.Errorf("pending after the batch = %d, want 0", got)
	}
}

// requireCallsWithinBudget requires each of calls to carry at most budget bytes, and no text a call
// before it carried (a call that failed and was bisected sends its texts again), and returns each
// call's bytes and how many distinct texts the calls carried.
func requireCallsWithinBudget(t *testing.T, calls [][]string, budget int) (carried []int, distinct int) {
	t.Helper()
	carried = make([]int, len(calls))
	seen := map[string]bool{}
	for i, call := range calls {
		carried[i] = batchBytes(call)
		if carried[i] > budget {
			t.Errorf("call %d carried %d bytes, over the %d budget", i, carried[i], budget)
		}
		for _, text := range call {
			if seen[text] {
				t.Errorf("call %d sent a text a second time: a call failed and was bisected", i)
			}
			seen[text] = true
		}
	}
	return carried, len(seen)
}

func callSizes(calls [][]string) []int {
	sizes := make([]int, len(calls))
	for i, call := range calls {
		sizes[i] = len(call)
	}
	return sizes
}
