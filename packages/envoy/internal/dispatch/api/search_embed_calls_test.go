package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/testwait"
)

// hedgeDeployment is the second deployment these tests' hedge calls, as production's
// eval-embed-v-4-0 serves the model and version embed-v-4-0 does.
const hedgeDeployment = "eval-embed-v-4-0"

// searchedWords is the query the tests' searches embed; the related-item check that a write runs
// embeds the issue's own text, which no test here holds.
const searchedWords = "sextant"

// azureStandIn stands in for Azure's embeddings route. It holds the first call for the query
// embedding of searchedWords until the call's request ends, as a call in production's slow group
// runs long, and answers every other call at once with one vector a text and two routing headers.
// It sends the deployment each call for that query names on queries.
type azureStandIn struct {
	server  *httptest.Server
	queries chan string
	held    atomic.Int32
}

func newAzureStandIn(t *testing.T) *azureStandIn {
	t.Helper()
	standIn := &azureStandIn{queries: make(chan string, 16)}
	standIn.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model     string   `json:"model"`
			Input     []string `json:"input"`
			InputType string   `json:"input_type"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.InputType == "query" && slices.Equal(body.Input, []string{searchedWords}) {
			standIn.queries <- body.Model
			if standIn.held.Add(1) == 1 {
				<-r.Context().Done()
				return
			}
		}
		type item struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		}
		answer := struct {
			Data []item `json:"data"`
		}{}
		for index := range body.Input {
			answer.Data = append(answer.Data, item{Index: index, Embedding: queryVector()})
		}
		w.Header().Set("apim-request-id", "6c975de6-d65d-4dba-9bb6-c98af4d2af6f")
		w.Header().Set("x-ms-region", "East US 2")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(standIn.server.Close)
	return standIn
}

// azureClientOf is an AzureClient of deployment embed-v-4-0 on server, timing its calls on clock.
func azureClientOf(t *testing.T, server *httptest.Server, clock embed.CallClock) *embed.AzureClient {
	t.Helper()
	client, err := embed.NewAzure(embed.AzureConfig{
		Endpoint: server.URL + "/models", Deployment: "embed-v-4-0", TokensPerMinute: 300_000, APIKey: "azure-key",
		HTTPClient: server.Client(), Clock: clock,
	})
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	return client
}

// recordedEmbedCalls is the embed step's calls in a search-records answer, as a client reads them.
type recordedEmbedCalls struct {
	Items []struct {
		ID    string `json:"id"`
		Steps []struct {
			Name  string            `json:"name"`
			Calls []searchEmbedCall `json:"calls"`
		} `json:"steps"`
	} `json:"items"`
}

// A search's record lists, in its embed step, each call its query embedding sent: the deployment,
// its time, its outcome, whether its answer was the one taken, its idle time and the routing
// headers of Azure's answer. Here the stand-in holds the first call until the search ends it and
// answers the second, so one call is listed ok and taken, with its headers, and the other canceled
// and not taken, with none. With a hedge deployment the two calls' bodies name the two
// deployments; with none, both name the primary's. Both calls list one idle time, the host's when
// the embedding began, after the issue's related-item check had called it. Both search-records
// routes answer the calls.
func TestASearchRecordListsEachCallOfItsQueryEmbeddingAndTheOneItTook(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		hedge string
		want  []string
	}{
		"to the hedge deployment":  {hedge: hedgeDeployment, want: []string{"embed-v-4-0", hedgeDeployment}},
		"with no hedge deployment": {want: []string{"embed-v-4-0", "embed-v-4-0"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.Held()
			standIn := newAzureStandIn(t)
			primary := azureClientOf(t, standIn.server, fake)
			options := testServerOptions{embedder: primary, clock: fake}
			if tc.hedge != "" {
				options.hedgeEmbedder = primary.ForDeployment(tc.hedge)
			}
			handler, database, _, served := newRegisteredTestServer(t, options)
			createInteractionIssue(t, handler, "CALLS", "Sextant calibration", "The sextant drifts by a degree.")
			awaitBackgroundWrites(t, served)
			from := time.Now().UTC().Add(-time.Minute)
			response := serveSearch(handler, searchAs("/api/v1/search?q="+searchedWords, "alice", ""))
			id := searchIDOf(t, "the search", response)
			served.detached.Wait()

			models := []string{
				testwait.Receive(t, "one call of the query's embedding to reach the stand-in", standIn.queries),
				testwait.Receive(t, "the other call of the query's embedding to reach the stand-in", standIn.queries),
			}
			slices.Sort(models)
			if !slices.Equal(models, tc.want) {
				t.Errorf("the query's two calls named %v, want %v", models, tc.want)
			}

			record := oneSearchRecord(t, database, "id = $1::uuid", id)
			at := slices.IndexFunc(record.Steps, func(step searchStep) bool { return step.Name == searchStepEmbed })
			if at < 0 {
				t.Fatalf("the record lists the steps %v, with no embed step", searchStepNames(record.Steps))
			}
			requireEmbedCalls(t, "the stored record", record.Steps[at].Calls, tc.want)

			to := time.Now().UTC().Add(time.Minute)
			window := url.Values{"from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}}.Encode()
			for _, route := range []string{"/api/v1/search-records", "/api/v2/search-records"} {
				read := dispatchRequest(t, handler, http.MethodGet, route+"?"+window, nil, "alice")
				if read.Code != http.StatusOK {
					t.Fatalf("GET %s answered %d %s", route, read.Code, read.Body.String())
				}
				answer := decodeBody[recordedEmbedCalls](t, read)
				found := false
				for _, item := range answer.Items {
					for _, step := range item.Steps {
						if item.ID == id && step.Name == searchStepEmbed {
							found = true
							requireEmbedCalls(t, "GET "+route, step.Calls, tc.want)
						}
					}
				}
				if !found {
					t.Errorf("GET %s answered no embed step of the search %s: %s", route, id, read.Body.String())
				}
			}
		})
	}
}

// requireEmbedCalls fails t unless calls are the two of a query embedding whose first call the
// stand-in held: one to each of deployments, one ok and taken with the stand-in's headers, the
// other canceled and not taken with none, and both with the one idle time of the host when their
// embedding began, though one began while the other was in flight.
func requireEmbedCalls(t *testing.T, what string, calls []searchEmbedCall, deployments []string) {
	t.Helper()
	if len(calls) != 2 {
		t.Fatalf("%s lists %d calls in the embed step, want 2: %+v", what, len(calls), calls)
	}
	listed := []string{calls[0].Deployment, calls[1].Deployment}
	slices.Sort(listed)
	if !slices.Equal(listed, deployments) {
		t.Errorf("%s lists calls to %v, want %v", what, listed, deployments)
	}
	took := slices.IndexFunc(calls, func(call searchEmbedCall) bool { return call.Taken })
	if took < 0 || slices.ContainsFunc(calls[took+1:], func(call searchEmbedCall) bool { return call.Taken }) {
		t.Fatalf("%s marks %+v taken, want exactly one", what, calls)
	}
	taken, ended := calls[took], calls[1-took]
	if taken.Outcome != searchOutcomeOK || taken.Headers["apim-request-id"] != "6c975de6-d65d-4dba-9bb6-c98af4d2af6f" || taken.Headers["x-ms-region"] != "East US 2" {
		t.Errorf("%s lists the taken call %+v, want it ok with the stand-in's headers", what, taken)
	}
	// The stand-in's answer carries content-type and date beside the two kept headers, which net/http
	// sets; their names alone are listed, sorted.
	if !slices.Contains(taken.OtherHeaders, "content-type") || !slices.Contains(taken.OtherHeaders, "date") || !slices.IsSorted(taken.OtherHeaders) ||
		slices.Contains(taken.OtherHeaders, "apim-request-id") {
		t.Errorf("%s lists the taken call's other headers %v, want the sorted names of content-type, date and the rest, and no kept header", what, taken.OtherHeaders)
	}
	if ended.Outcome != searchOutcomeCanceled || ended.Headers != nil || ended.OtherHeaders != nil {
		t.Errorf("%s lists the call not taken %+v, want it canceled with no headers", what, ended)
	}
	idle := func(call searchEmbedCall) string {
		if call.IdleUS == nil {
			return "null"
		}
		return fmt.Sprint(*call.IdleUS)
	}
	if calls[0].IdleUS == nil || idle(calls[0]) != idle(calls[1]) {
		t.Errorf("%s lists the idle times %s and %s µs, want one time for both, the host's when their embedding began", what, idle(calls[0]), idle(calls[1]))
	}
}

// The keep-warm runs on the server's clock for the server's lifetime. On, it calls the one
// deployment its target's client calls whenever the endpoint's host has had no call for the
// interval: in warm-same the primary, and in warm-other the hedge deployment, the other deployment
// the server holds never called. Those calls are no search, so the server stores no search record
// of them. Off, which is the default, the server starts no keep-warm, and the stand-in has no call
// however far the clock moves.
func TestTheKeepWarmCallsItsOneDeploymentOnTheServersClockAndIsNoSearch(t *testing.T) {
	t.Parallel()
	const interval = 30 * time.Second
	for _, arm := range []string{"warm-same", "warm-other", "off"} {
		t.Run(arm, func(t *testing.T) {
			t.Parallel()
			start := time.Now().UTC().Truncate(time.Second)
			fake := clocktest.New(start)
			called := make(chan string, 16)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Model string `json:"model"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				called <- body.Model
				_ = json.NewEncoder(w).Encode(map[string]any{"data": []map[string]any{{"index": 0, "embedding": queryVector()}}})
			}))
			t.Cleanup(server.Close)
			primary := azureClientOf(t, server, fake)
			hedge := primary.ForDeployment(hedgeDeployment)
			options := testServerOptions{embedder: primary, hedgeEmbedder: hedge, clock: fake}
			target := "embed-v-4-0"
			switch arm {
			case "warm-same":
				options.embedKeepWarmInterval, options.embedKeepWarmTarget = interval, primary
			case "warm-other":
				options.embedKeepWarmInterval, options.embedKeepWarmTarget, target = interval, hedge, hedgeDeployment
			}
			_, database, _, served := newRegisteredTestServer(t, options)
			if arm == "off" {
				if served.embedKeepWarm != nil {
					t.Fatal("the server started a keep-warm with no interval set")
				}
				for range 20 {
					fake.Advance(interval)
				}
				if len(called) != 0 {
					t.Fatalf("with no keep-warm the stand-in had %d calls, want none", len(called))
				}
				return
			}
			for round := 1; round <= 2; round++ {
				due := start.Add(time.Duration(round) * interval)
				fake.AwaitArmedAt(t, "the keep-warm's wait for an idle interval", due)
				fake.Set(due)
				if got := testwait.Receive(t, "the keep-warm call", called); got != target {
					t.Errorf("idle interval %d's keep-warm call named %s, want %s alone", round, got, target)
				}
			}
			fake.AwaitArmedAt(t, "the keep-warm's wait once its calls ended", start.Add(3*interval))
			if len(called) != 0 {
				t.Errorf("over two idle intervals the stand-in had %d calls beside one keep-warm call each, want none", len(called))
			}
			served.detached.Wait()
			if records := searchRecordsWhere(t, database, "true"); len(records) != 0 {
				t.Errorf("the keep-warm stored %d search records, want none: %+v", len(records), records)
			}
		})
	}
}

// scriptedHedge is a hedge deployment's embedder that refuses each query while fails is set, and
// otherwise answers it.
type scriptedHedge struct {
	fakeEmbedder
	fails atomic.Bool
}

func (h *scriptedHedge) Embed(ctx context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if h.fails.Load() {
		return nil, errors.New(`embed: azure embeddings: HTTP 404 Not Found, error code "DeploymentNotFound"`)
	}
	return h.fakeEmbedder.Embed(ctx, texts, kind)
}

func (h *scriptedHedge) Identity() string { return "azure:embed.example/" + hedgeDeployment }

// A call to the hedge deployment that fails while its embedding still waits for it is logged at
// WARN, naming the deployment, once until a call to it answers again: the primary's call answers
// such a query on its own, so its search answers as before and the hedge's failure is otherwise
// only in the records' calls, while a line per failure would be one per query embedding. Here the
// primary refuses every query, so no call is ended by the other's answer: three embeddings whose
// hedge call fails log one line, one whose hedge call answers logs none, and the next failure logs
// a second.
func TestAFailingHedgeCallWarnsOnceUntilTheHedgeAnswersAgain(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	hedge := &scriptedHedge{fakeEmbedder: fakeEmbedder{vectors: map[string][]float32{searchedWords: queryVector()}}}
	served := directServer(Deps{
		Embedder:      &scriptedEmbedder{queries: map[string]func(context.Context) ([][]float32, error){searchedWords: embeddingFails}},
		HedgeEmbedder: hedge,
		Logger:        logger,
	})
	warnings := func() []string {
		var lines []string
		for line := range strings.Lines(logged.String()) {
			if strings.Contains(line, "level=WARN") && strings.Contains(line, hedgeCallFailedLine) {
				lines = append(lines, line)
			}
		}
		return lines
	}
	embedOnce := func(what string, wantErr bool) {
		t.Helper()
		if _, _, err := served.embedQueryBounded(t.Context(), searchedWords); (err != nil) != wantErr {
			t.Fatalf("%s: the embedding answered %v, want an error %t", what, err, wantErr)
		}
	}
	hedge.fails.Store(true)
	for range 3 {
		embedOnce("an embedding whose two calls fail", true)
	}
	lines := warnings()
	if len(lines) != 1 || !strings.Contains(lines[0], hedge.Identity()) || !strings.Contains(lines[0], "DeploymentNotFound") {
		t.Fatalf("three failed hedge calls logged %q, want one WARN line naming %s and its error", lines, hedge.Identity())
	}
	hedge.fails.Store(false)
	embedOnce("an embedding whose hedge call answers", false)
	if got := len(warnings()); got != 1 {
		t.Fatalf("a hedge call that answered left %d WARN lines, want the one before it", got)
	}
	hedge.fails.Store(true)
	embedOnce("an embedding whose two calls fail again", true)
	if got := len(warnings()); got != 2 {
		t.Errorf("a hedge call that failed after one answered left %d WARN lines, want a second", got)
	}
}
