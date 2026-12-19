package rerank

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const testToken = "test-entra-token-never-in-errors"

var _ Reranker = (*AzureClient)(nil)

type staticTokens struct {
	token string
	err   error
}

func (s staticTokens) Token(context.Context) (string, error) { return s.token, s.err }

// contextTokens signs in only when the caller's context carries signInKey, so a client that
// signs in with any other context fails.
type contextTokens struct{}

type signInKey struct{}

func (contextTokens) Token(ctx context.Context) (string, error) {
	if ctx.Value(signInKey{}) != "the caller's" {
		return "", errors.New("sign-in got a context other than the caller's")
	}
	return testToken, nil
}

// testAzureClient builds an AzureClient against server, signed in with testToken unless cfg sets
// its own token source.
func testAzureClient(t *testing.T, server *httptest.Server, cfg AzureConfig) *AzureClient {
	t.Helper()
	cfg.Endpoint = server.URL
	if cfg.Deployment == "" {
		cfg.Deployment = "Cohere-rerank-v4.0-pro"
	}
	if cfg.Tokens == nil {
		cfg.Tokens = staticTokens{token: testToken}
	}
	cfg.HTTPClient = server.Client()
	client, err := NewAzure(cfg)
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	return client
}

// rerankAnswer renders Cohere's rerank response with one result per index, best first in the
// order given. It runs inside a test server's handler, so it takes no *testing.T: encoding ints
// and finite floats cannot fail.
func rerankAnswer(indices ...int) []byte {
	type result struct {
		Index          int     `json:"index"`
		RelevanceScore float64 `json:"relevance_score"`
	}
	results := make([]result, len(indices))
	for i, index := range indices {
		results[i] = result{Index: index, RelevanceScore: 1 / float64(i+2)}
	}
	body, _ := json.Marshal(map[string]any{
		"id":      "a3c5e2f0-rerank",
		"results": results,
		"meta":    map[string]any{"billed_units": map[string]any{"search_units": 1}},
	})
	return body
}

// fourInputs are four hits, enough for an order to leave some out.
func fourInputs(text string) []Input {
	return []Input{
		{Kind: "issue", OwnerKey: "INFRA-1", OwnerTitle: "one", Text: text},
		{Kind: "issue", OwnerKey: "INFRA-2", OwnerTitle: "two", Text: text},
		{Kind: "comment", OwnerKey: "INFRA-3", OwnerTitle: "three", Text: text},
		{Kind: "document", OwnerKey: "INFRA-4", OwnerTitle: "four", DocumentName: "spec.md", Text: text},
	}
}

// TestSelectedProviderRequestAndCredentials checks the request field by field: POST to the route with
// no query, the bearer from the token source signed in with the caller's context, JSON in and out,
// the deployment as model, the query as typed, one document per input built from its head and
// text, top_n of every input, and nothing else in the body.
func TestSelectedProviderRequestAndCredentials(t *testing.T) {
	var gotMethod, gotPath, gotQuery, gotContentType, gotAccept, gotAuthorization, gotKey string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
		gotContentType, gotAccept = r.Header.Get("Content-Type"), r.Header.Get("Accept")
		gotAuthorization, gotKey = r.Header.Get("Authorization"), r.Header.Get("api-key")
		if err := json.NewDecoder(r.Body).Decode(&gotBody); err != nil {
			t.Errorf("decode request body: %v", err)
		}
		_, _ = w.Write(rerankAnswer(0, 1, 2, 3, 4))
	}))
	defer server.Close()

	long := "two  spaces,\ta tab, and " + strings.Repeat("é", 650)
	inputs := []Input{
		{Kind: "issue", OwnerKey: "INFRA-5540", OwnerTitle: "Dispatch search reranker", Text: "Rerank the top 50 hits."},
		{Kind: "ask", OwnerKey: "INFRA-77", OwnerTitle: "An issue", DocumentName: "spec.md", Text: "An ask on a spec keeps the spec's name."},
		{Kind: "document", OwnerKey: "INFRA-5540", OwnerTitle: "Dispatch search reranker", DocumentName: "spec.md", Text: `The "spec" says <this> & that.`},
		{Kind: "document", OwnerKey: "INFRA", OwnerTitle: "roadmap.md", DocumentName: "roadmap.md", Text: "A project document names its project."},
		{Kind: "comment", Text: long},
	}
	client := testAzureClient(t, server, AzureConfig{Deployment: "my-rerank-deployment", Tokens: contextTokens{}})
	order, err := client.Rerank(context.WithValue(t.Context(), signInKey{}, "the caller's"), "reranker timeout", inputs)
	if err != nil {
		t.Fatalf("Rerank: %v", err)
	}
	if !reflect.DeepEqual(order, []int{0, 1, 2, 3, 4}) {
		t.Errorf("order = %v, want [0 1 2 3 4]", order)
	}
	if gotMethod != http.MethodPost || gotPath != "/models/v1/rerank" || gotQuery != "" {
		t.Errorf("request = %s %s?%s, want POST /models/v1/rerank with no query", gotMethod, gotPath, gotQuery)
	}
	if gotContentType != "application/json" || gotAccept != "application/json" {
		t.Errorf("Content-Type = %q, Accept = %q; want application/json for both", gotContentType, gotAccept)
	}
	if gotAuthorization != "Bearer "+testToken || gotKey != "" {
		t.Errorf("Authorization = %q, api-key = %q; want the bearer and no api-key", gotAuthorization, gotKey)
	}
	want := map[string]any{
		"model": "my-rerank-deployment",
		"query": "reranker timeout",
		"documents": []any{
			"issue · INFRA-5540: Dispatch search reranker\nRerank the top 50 hits.",
			"ask · INFRA-77: An issue · spec.md\nAn ask on a spec keeps the spec's name.",
			"document · INFRA-5540: Dispatch search reranker · spec.md\n" + `The "spec" says <this> & that.`,
			"document · INFRA: roadmap.md · roadmap.md\nA project document names its project.",
			"comment\n" + long,
		},
		"top_n": float64(5),
	}
	if !reflect.DeepEqual(gotBody, want) {
		t.Errorf("request body = %#v, want %#v", gotBody, want)
	}
}

// TestSelectedProviderResponsePermutationAndFailures: an answer becomes a permutation of every input, the model's
// order first and the inputs it left out after it in input order; every failure is an error and
// no order, and no error carries the token, the query, a text or the answer's body.
func TestSelectedProviderResponsePermutationAndFailures(t *testing.T) {
	const secret = "secret-text-of-a-hit"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   []int
		err    string
	}{
		{name: "a complete order", status: http.StatusOK, body: string(rerankAnswer(2, 0, 3, 1)), want: []int{2, 0, 3, 1}},
		{name: "a partial order", status: http.StatusOK, body: string(rerankAnswer(3, 1)), want: []int{3, 1, 0, 2}},
		{name: "an empty results list", status: http.StatusOK, body: `{"results":[]}`, want: []int{0, 1, 2, 3}},
		{name: "a duplicate index", status: http.StatusOK, body: string(rerankAnswer(1, 0, 1)), err: "index 1 twice"},
		{name: "an index past the inputs", status: http.StatusOK, body: string(rerankAnswer(0, 4)), err: "index 4 for 4 documents"},
		{name: "a negative index", status: http.StatusOK, body: string(rerankAnswer(-1)), err: "index -1 for 4 documents"},
		{name: "a result with no index", status: http.StatusOK, body: `{"results":[{"relevance_score":0.5}]}`, err: "no index"},
		{name: "no results field", status: http.StatusOK, body: `{"id":"x","meta":{}}`, err: "no results"},
		{name: "an answer past the bound", status: http.StatusOK,
			body: `{"results":[{"index":0,"pad":"` + strings.Repeat("x", azureResponseBodyLimit) + `"}]}`, err: "more than 1048576 bytes"},
		{name: "malformed JSON", status: http.StatusOK, body: `{"results":[{"index":0,`, err: "decode"},
		{name: "a body that is not JSON", status: http.StatusOK, body: "<html>" + secret + "</html>", err: "decode"},
		{name: "a 500", status: http.StatusInternalServerError, body: `{"message":"quoting ` + secret + `"}`, err: "HTTP 500"},
		{name: "a 429", status: http.StatusTooManyRequests, body: `{"message":"quoting ` + secret + `"}`, err: "HTTP 429"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			order, err := testAzureClient(t, server, AzureConfig{}).Rerank(t.Context(), "secret-query", fourInputs(secret))
			if tc.err == "" {
				if err != nil || !reflect.DeepEqual(order, tc.want) {
					t.Fatalf("Rerank = %v, %v; want %v", order, err, tc.want)
				}
				return
			}
			if err == nil || order != nil || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("Rerank = %v, %v; want no order and an error naming %q", order, err, tc.err)
			}
			for _, leak := range []string{testToken, "secret-query", secret} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("error %q carries %q", err, leak)
				}
			}
		})
	}

	t.Run("a sign-in failure", func(t *testing.T) {
		var calls atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
		defer server.Close()
		client := testAzureClient(t, server, AzureConfig{Tokens: staticTokens{err: errors.New("simulated sign-in failure")}})
		order, err := client.Rerank(t.Context(), "q", fourInputs("text"))
		if err == nil || order != nil || !strings.Contains(err.Error(), "simulated sign-in failure") {
			t.Fatalf("Rerank = %v, %v; want no order and the sign-in failure", order, err)
		}
		if n := calls.Load(); n != 0 {
			t.Errorf("Rerank called the service %d times after sign-in failed, want none", n)
		}
	})

	t.Run("no inputs", func(t *testing.T) {
		var calls atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
		defer server.Close()
		order, err := testAzureClient(t, server, AzureConfig{}).Rerank(t.Context(), "q", nil)
		if err != nil || len(order) != 0 {
			t.Fatalf("Rerank of no inputs = %v, %v; want an empty order", order, err)
		}
		if n := calls.Load(); n != 0 {
			t.Errorf("Rerank of no inputs called the service %d times, want none", n)
		}
	})

	t.Run("a captured order", func(t *testing.T) {
		// The order Cohere Rerank v4.0 Pro gave the first query of the 2026-12-19 measurement, on
		// its top 50 (ic5-pro-si-50.jsonl, query A001): indexes alone, no text.
		captured := []int{6, 32, 35, 12, 38, 25, 7, 16, 11, 34, 15, 13, 42, 44, 37, 24, 2, 46, 3, 0, 1, 39, 17, 36, 31,
			19, 20, 48, 49, 8, 18, 43, 10, 21, 9, 5, 4, 45, 41, 14, 40, 22, 47, 26, 29, 30, 23, 33, 27, 28}
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write(rerankAnswer(captured...))
		}))
		defer server.Close()
		inputs := make([]Input, len(captured))
		for i := range inputs {
			inputs[i] = Input{Kind: "issue", OwnerKey: "INFRA-1", OwnerTitle: "t", Text: "text"}
		}
		order, err := testAzureClient(t, server, AzureConfig{}).Rerank(t.Context(), "q", inputs)
		if err != nil || !reflect.DeepEqual(order, captured) {
			t.Fatalf("Rerank = %v, %v; want the captured order %v", order, err, captured)
		}
	})

	t.Run("an answer with bytes after its JSON leaves the connection to the next call", func(t *testing.T) {
		var connections atomic.Int64
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			// The order, flushed, then 16 KiB of white space in a second flush: a JSON decoder
			// stops after the order and reads at most its buffer of what follows, so a client
			// that closes the body there leaves bytes unread and loses the connection.
			_, _ = w.Write([]byte(`{"results":[{"index":1},{"index":0}]}`))
			w.(http.Flusher).Flush()
			_, _ = w.Write([]byte(strings.Repeat(" ", 16<<10) + "\n"))
		}))
		server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
			if state == http.StateNew {
				connections.Add(1)
			}
		}
		server.Start()
		defer server.Close()
		client := testAzureClient(t, server, AzureConfig{})
		for range 3 {
			order, err := client.Rerank(t.Context(), "q", fourInputs("text"))
			if err != nil || !reflect.DeepEqual(order, []int{1, 0, 2, 3}) {
				t.Fatalf("Rerank = %v, %v; want [1 0 2 3]", order, err)
			}
		}
		if n := connections.Load(); n != 1 {
			t.Errorf("three calls opened %d connections, want 1: the answer was not read to its end", n)
		}
	})
}

// TestSelectedProviderCancellationAndRedirectRefusal: the caller's cancel ends the request in flight, and
// a redirect is not followed, so the bearer never reaches a host the client was not configured
// with.
func TestSelectedProviderCancellationAndRedirectRefusal(t *testing.T) {
	t.Run("a cancel ends the request in flight", func(t *testing.T) {
		arrived, ended, released := make(chan struct{}), make(chan struct{}), make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			// Reading the body whole lets net/http watch the connection and end r's context when
			// the client gives up.
			_, _ = io.Copy(io.Discard, r.Body)
			close(arrived)
			select {
			case <-r.Context().Done():
				close(ended)
			case <-released:
			}
		}))
		t.Cleanup(func() {
			close(released)
			server.Close()
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go func() {
			select {
			case <-arrived:
				cancel()
			case <-ctx.Done():
			}
		}()
		order, err := testAzureClient(t, server, AzureConfig{}).Rerank(ctx, "q", fourInputs("text"))
		if !errors.Is(err, context.Canceled) || order != nil {
			t.Fatalf("Rerank = %v, %v; want no order and context.Canceled", order, err)
		}
		testwait.Receive(t, "the end of the server's request context, which the cancel ends", ended)
	})

	t.Run("a redirect is refused", func(t *testing.T) {
		var calls atomic.Int64
		var gotAuthorization atomic.Value
		other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			gotAuthorization.Store(r.Header.Get("Authorization"))
			_, _ = w.Write(rerankAnswer(0, 1, 2, 3))
		}))
		defer other.Close()
		redirecting := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other.URL+"/models/v1/rerank", http.StatusTemporaryRedirect)
		}))
		defer redirecting.Close()
		order, err := testAzureClient(t, redirecting, AzureConfig{}).Rerank(t.Context(), "q", fourInputs("text"))
		if n := calls.Load(); n != 0 {
			t.Fatalf("the redirect's target served %d calls (Authorization %q), want none", n, gotAuthorization.Load())
		}
		if err == nil || order != nil || !strings.Contains(err.Error(), "HTTP 307") {
			t.Fatalf("Rerank = %v, %v; want no order and the 307 refused", order, err)
		}
	})
}

func TestDocumentHead(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input Input
		want  string
	}{
		{"an issue", Input{Kind: "issue", OwnerKey: "INFRA-5540", OwnerTitle: "Dispatch search reranker"}, "issue · INFRA-5540: Dispatch search reranker"},
		{"a document of an issue", Input{Kind: "document", OwnerKey: "INFRA-1", OwnerTitle: "t", DocumentName: "spec.md"}, "document · INFRA-1: t · spec.md"},
		{"an ask on an issue's document", Input{Kind: "ask", OwnerKey: "INFRA-1", OwnerTitle: "t", DocumentName: "spec.md"}, "ask · INFRA-1: t · spec.md"},
		{"a comment on an issue's document", Input{Kind: "comment", OwnerKey: "INFRA-1", OwnerTitle: "t", DocumentName: "plan.md"}, "comment · INFRA-1: t · plan.md"},
		{"a document of a project", Input{Kind: "document", OwnerKey: "INFRA", OwnerTitle: "log.md", DocumentName: "log.md"}, "document · INFRA: log.md · log.md"},
		{"a comment on a document of no owner key", Input{Kind: "comment", DocumentName: "log.md"}, "comment · log.md"},
		{"a document with no name", Input{Kind: "document", OwnerKey: "INFRA-1", OwnerTitle: "t"}, "document · INFRA-1: t"},
		{"a comment", Input{Kind: "comment", OwnerKey: "INFRA-1", OwnerTitle: "t"}, "comment · INFRA-1: t"},
		{"a title with no owner key", Input{Kind: "comment", OwnerTitle: "t"}, "comment"},
		{"an owner key with no title", Input{Kind: "issue", OwnerKey: "INFRA-1"}, "issue · INFRA-1: "},
		{"no kind", Input{OwnerKey: "INFRA-1", OwnerTitle: "t"}, "INFRA-1: t"},
		{"nothing", Input{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := documentHead(tc.input); got != tc.want {
				t.Errorf("documentHead(%+v) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestNewAzureRefusesABadEndpoint(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer server.Close()
	valid := AzureConfig{Endpoint: server.URL, Deployment: "Cohere-rerank-v4.0-pro", Tokens: staticTokens{token: "t"}, HTTPClient: server.Client()}
	if _, err := NewAzure(valid); err != nil {
		t.Fatalf("NewAzure(a valid config): %v", err)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("NewAzure called the service %d times, want none", n)
	}
	for _, tc := range []struct {
		name   string
		change func(*AzureConfig)
	}{
		{"no endpoint", func(c *AzureConfig) { c.Endpoint = "" }},
		{"a relative endpoint", func(c *AzureConfig) { c.Endpoint = "theorem-dispatch-models-rerank.services.ai.azure.com" }},
		{"an endpoint with no host", func(c *AzureConfig) { c.Endpoint = "https:///models" }},
		{"an unparsable endpoint", func(c *AzureConfig) { c.Endpoint = "https://exa mple/%zz" }},
		{"an endpoint with a query", func(c *AzureConfig) { c.Endpoint += "?api-version=2024-05-01-preview" }},
		{"an endpoint with a fragment", func(c *AzureConfig) { c.Endpoint += "#rerank" }},
		{"no deployment", func(c *AzureConfig) { c.Deployment = "" }},
		{"no token source", func(c *AzureConfig) { c.Tokens = nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			tc.change(&cfg)
			if client, err := NewAzure(cfg); err == nil {
				t.Errorf("NewAzure(%s) = %+v, want an error", tc.name, client)
			}
		})
	}
}

// TestAzureIdentityAndRoute: the identity names the resource's host in lower case and the
// deployment, and the route is appended to the endpoint whatever its trailing slash.
func TestAzureIdentityAndRoute(t *testing.T) {
	client, err := NewAzure(AzureConfig{
		Endpoint:   "https://Theorem-Dispatch-Models-Rerank.services.ai.azure.com/",
		Deployment: "Cohere-rerank-v4.0-pro",
		Tokens:     staticTokens{token: "t"},
	})
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	if got, want := client.Identity(), "azure:theorem-dispatch-models-rerank.services.ai.azure.com/Cohere-rerank-v4.0-pro"; got != want {
		t.Errorf("Identity() = %q, want %q", got, want)
	}
	if got, want := client.url, "https://Theorem-Dispatch-Models-Rerank.services.ai.azure.com/models/v1/rerank"; got != want {
		t.Errorf("request URL = %q, want %q", got, want)
	}
}
