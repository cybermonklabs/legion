//go:build testhooks

package search_test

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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const hedgeDeployment = "eval-embed-v-4-0"

const searchedWords = "sextant"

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
			answer.Data = append(answer.Data, item{Index: index, Embedding: apitest.QueryVector()})
		}
		w.Header().Set("apim-request-id", "00000000-0000-0000-0000-000000000000")
		w.Header().Set("x-ms-region", "East US 2")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	testcleanup.Add(t, standIn.server.Close)
	return standIn
}

func azureClientOf(t *testing.T, server *httptest.Server, clock embed.CallClock) *embed.AzureClient {
	t.Helper()
	client, err := embed.NewAzure(embed.AzureConfig{
		Endpoint: server.URL + "/models", Deployment: "embed-v-4-0", TokensPerMinute: 300_000, APIKey: "k",
		HTTPClient: server.Client(), Clock: clock,
	})
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	return client
}

type recordedEmbedCalls struct {
	Items []struct {
		ID    string `json:"id"`
		Steps []struct {
			Name  string                             `json:"name"`
			Calls []searchkit.SearchEmbedCallForTest `json:"calls"`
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
			options := testserver.TestServerOptions{
				SearchTestOptions: apitest.SearchTestOptions{Embedder: primary},
				Clock:             fake,
			}
			if tc.hedge != "" {
				options.HedgeEmbedder = primary.ForDeployment(tc.hedge)
			}
			handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
			apitest.CreateInteractionIssue(t, handler, "CALLS", "Sextant calibration", "The sextant drifts by a degree.")
			testserver.AwaitBackgroundWrites(t, served)
			from := time.Now().UTC().Add(-time.Minute)
			response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?q="+searchedWords, "alice", ""))
			id := apitest.SearchIDOf(t, "the search", response)
			api.ServerDetachedForTest(served).Wait()

			models := []string{
				testwait.Receive(t, "one call of the query's embedding to reach the stand-in", standIn.queries),
				testwait.Receive(t, "the other call of the query's embedding to reach the stand-in", standIn.queries),
			}
			slices.Sort(models)
			if !slices.Equal(models, tc.want) {
				t.Errorf("the query's two calls named %v, want %v", models, tc.want)
			}

			record := oneSearchRecord(t, database, "id = $1::uuid", id)
			at := slices.IndexFunc(record.Steps, func(step searchkit.SearchStepForTest) bool { return step.Name == searchkit.SearchStepEmbedForTest })
			if at < 0 {
				t.Fatalf("the record lists the steps %v, with no embed step", searchStepNames(record.Steps))
			}
			requireEmbedCalls(t, "the stored record", record.Steps[at].Calls, tc.want)

			to := time.Now().UTC().Add(time.Minute)
			window := url.Values{"from": {from.Format(time.RFC3339Nano)}, "to": {to.Format(time.RFC3339Nano)}}.Encode()
			for _, route := range []string{"/api/v1/search-records", "/api/v2/search-records"} {
				read := apitest.DispatchRequest(t, handler, http.MethodGet, route+"?"+window, nil, "alice")
				if read.Code != http.StatusOK {
					t.Fatalf("GET %s answered %d %s", route, read.Code, read.Body.String())
				}
				answer := apitest.DecodeBody[recordedEmbedCalls](t, read)
				found := false
				for _, item := range answer.Items {
					for _, step := range item.Steps {
						if item.ID == id && step.Name == searchkit.SearchStepEmbedForTest {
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

func requireEmbedCalls(t *testing.T, what string, calls []searchkit.SearchEmbedCallForTest, deployments []string) {
	t.Helper()
	if len(calls) != 2 {
		t.Fatalf("%s lists %d calls in the embed step, want 2: %+v", what, len(calls), calls)
	}
	listed := []string{calls[0].Deployment, calls[1].Deployment}
	slices.Sort(listed)
	if !slices.Equal(listed, deployments) {
		t.Errorf("%s lists calls to %v, want %v", what, listed, deployments)
	}
	took := slices.IndexFunc(calls, func(call searchkit.SearchEmbedCallForTest) bool { return call.Taken })
	if took < 0 || slices.ContainsFunc(calls[took+1:], func(call searchkit.SearchEmbedCallForTest) bool { return call.Taken }) {
		t.Fatalf("%s marks %+v taken, want exactly one", what, calls)
	}
	taken, ended := calls[took], calls[1-took]
	if taken.Outcome != core.SearchOutcomeOKForTest || taken.Headers["apim-request-id"] != "00000000-0000-0000-0000-000000000000" || taken.Headers["x-ms-region"] != "East US 2" {
		t.Errorf("%s lists the taken call %+v, want it ok with the stand-in's headers", what, taken)
	}
	if !slices.Contains(taken.OtherHeaders, "content-type") || !slices.Contains(taken.OtherHeaders, "date") || !slices.IsSorted(taken.OtherHeaders) ||
		slices.Contains(taken.OtherHeaders, "apim-request-id") {
		t.Errorf("%s lists the taken call's other headers %v, want the sorted names of content-type, date and the rest, and no kept header", what, taken.OtherHeaders)
	}
	if ended.Outcome != searchkit.SearchOutcomeCanceledForTest || ended.Headers != nil || ended.OtherHeaders != nil {
		t.Errorf("%s lists the call not taken %+v, want it canceled with no headers", what, ended)
	}
	idle := func(call searchkit.SearchEmbedCallForTest) string {
		if call.IdleUS == nil {
			return "null"
		}
		return fmt.Sprint(*call.IdleUS)
	}
	if calls[0].IdleUS == nil || idle(calls[0]) != idle(calls[1]) {
		t.Errorf("%s lists the idle times %s and %s µs, want one time for both, the host's when their embedding began", what, idle(calls[0]), idle(calls[1]))
	}
}

type scriptedHedge struct {
	apitest.FakeEmbedder
	fails atomic.Bool
}

func (h *scriptedHedge) Embed(ctx context.Context, texts []string, kind embed.InputType) ([][]float32, error) {
	if h.fails.Load() {
		return nil, errors.New(`embed: azure embeddings: HTTP 404 Not Found, error code "DeploymentNotFound"`)
	}
	return h.FakeEmbedder.Embed(ctx, texts, kind)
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
	logged, logger := apitest.ServerLog()
	hedge := &scriptedHedge{FakeEmbedder: apitest.FakeEmbedder{Vectors: map[string][]float32{searchedWords: apitest.QueryVector()}}}
	served := testserver.DirectServer(core.Deps{
		Embedder:   &scriptedEmbedder{queries: map[string]func(context.Context) ([][]float32, error){searchedWords: embeddingFails}},
		SearchDeps: core.SearchDeps{HedgeEmbedder: hedge},
		Logger:     logger,
	})
	warnings := func() []string {
		var lines []string
		for line := range strings.Lines(logged.String()) {
			if strings.Contains(line, "level=WARN") && strings.Contains(line, searchkit.HedgeCallFailedLineForTest) {
				lines = append(lines, line)
			}
		}
		return lines
	}
	embedOnce := func(what string, wantErr bool) {
		t.Helper()
		if _, _, err := searchkit.ServerEmbedQueryBoundedForTest(served.Server, t.Context(), searchedWords); (err != nil) != wantErr {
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
