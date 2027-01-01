package rerank

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const testToken = "test-entra-token-never-in-errors"

var _ Reranker = (*AzureClient)(nil)

type staticTokens struct {
	token string
	err   error
}

func (s staticTokens) Token(context.Context) (string, error) { return s.token, s.err }

type contextTokens struct{}

type signInKey struct{}

func (contextTokens) Token(ctx context.Context) (string, error) {
	if ctx.Value(signInKey{}) != "the caller's" {
		return "", errors.New("sign-in got a context other than the caller's")
	}
	return testToken, nil
}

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

func fourInputs(text string) []Input {
	return []Input{
		{Kind: "issue", OwnerKey: "INFRA-1", OwnerTitle: "one", Text: text},
		{Kind: "issue", OwnerKey: "INFRA-2", OwnerTitle: "two", Text: text},
		{Kind: "comment", OwnerKey: "INFRA-3", OwnerTitle: "three", Text: text},
		{Kind: "document", OwnerKey: "INFRA-4", OwnerTitle: "four", DocumentName: "spec.md", Text: text},
	}
}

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
		{name: "an empty results list", status: http.StatusOK, body: `{"results":[]}`, err: "no results"},
		{name: "a duplicate index", status: http.StatusOK, body: string(rerankAnswer(1, 0, 1)), err: "index 1 twice"},
		{name: "an index past the inputs", status: http.StatusOK, body: string(rerankAnswer(0, 4)), err: "index 4 for 4 documents"},
		{name: "a negative index", status: http.StatusOK, body: string(rerankAnswer(-1)), err: "index -1 for 4 documents"},
		{name: "a result with no index", status: http.StatusOK, body: `{"results":[{"relevance_score":0.5}]}`, err: "no index"},
		{name: "no results field", status: http.StatusOK, body: `{"id":"x","meta":{}}`, err: "no results"},
		{name: "an answer past the bound", status: http.StatusOK,
			body: `{"results":[{"index":0,"pad":"` + strings.Repeat("x", azureResponseBodyLimit) + `"}]}`, err: "more than 1048576 bytes"},
		{name: "malformed JSON", status: http.StatusOK, body: `{"results":[{"index":0,`, err: "decode"},
		{name: "a body that is not JSON", status: http.StatusOK, body: "<html>" + secret + "</html>", err: "decode"},
		{name: "a second JSON value after the answer", status: http.StatusOK, body: string(rerankAnswer(2, 0, 3, 1)) + string(rerankAnswer(0, 1, 2, 3)), err: "decode"},
		{name: "bytes after the answer", status: http.StatusOK, body: string(rerankAnswer(2, 0, 3, 1)) + "\n<html>" + secret + "</html>", err: "decode"},
		{name: "white space after the answer", status: http.StatusOK, body: string(rerankAnswer(2, 0, 3, 1)) + " \r\n\t ", want: []int{2, 0, 3, 1}},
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

func TestSelectedProviderCancellationAndRedirectRefusal(t *testing.T) {
	t.Run("a cancel ends the request in flight", func(t *testing.T) {
		arrived, ended, released := make(chan struct{}), make(chan struct{}), make(chan struct{})
		server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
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

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestASignInSlowerThanTheTimeoutIsSharedAndServesTheLaterSearches(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("assertion"), 0o600); err != nil {
		t.Fatal(err)
	}
	const timeout, signIn = 200 * time.Millisecond, 300 * time.Millisecond
	for _, tc := range []struct {
		name          string
		refused, want int64
		next          []string
	}{
		{"the sign-in succeeds", 0, 1, nil},
		{"the first sign-in is refused", 1, 2, []string{"HTTP 503", "context deadline exceeded"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var exchanges, calls atomic.Int64
				service := &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
					status, body := http.StatusOK, rerankAnswer(1, 0, 2, 3)
					if strings.HasSuffix(r.URL.Path, "/oauth2/v2.0/token") {
						n := exchanges.Add(1)
						select {
						case <-time.After(signIn):
						case <-r.Context().Done():
							return nil, r.Context().Err()
						}
						body = []byte(`{"access_token":"` + testToken + `","expires_in":3600}`)
						if n <= tc.refused {
							status, body = http.StatusServiceUnavailable, nil
						}
					} else {
						calls.Add(1)
						if got := r.Header.Get("Authorization"); got != "Bearer "+testToken {
							t.Errorf("Authorization = %q, want the exchanged token", got)
						}
					}
					return &http.Response{StatusCode: status, Status: strconv.Itoa(status), Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
				})}
				tokens, err := embed.NewEntraTokenSource(embed.EntraConfig{
					TenantID: "test-tenant", ClientID: "test-client", TokenFile: tokenFile, Scope: embed.DefaultEntraScope, HTTPClient: service,
				})
				if err != nil {
					t.Fatal(err)
				}
				client, err := NewAzure(AzureConfig{Endpoint: "https://rerank.example.com", Deployment: "example-rerank", Tokens: tokens, HTTPClient: service})
				if err != nil {
					t.Fatal(err)
				}
				search := func() ([]int, error) {
					ctx, cancel := context.WithTimeout(t.Context(), timeout)
					defer cancel()
					return client.Rerank(ctx, "q", fourInputs("text"))
				}
				var early sync.WaitGroup
				for range 5 {
					early.Go(func() {
						began := time.Now()
						order, err := search()
						if waited := time.Since(began); !errors.Is(err, context.DeadlineExceeded) || order != nil || waited != timeout {
							t.Errorf("a search during the sign-in = %v, %v after %s; want no order and its deadline after %s", order, err, waited, timeout)
						}
					})
				}
				early.Wait()
				for i, want := range tc.next {
					if order, err := search(); err == nil || order != nil || !strings.Contains(err.Error(), want) {
						t.Errorf("search %d after the refusal = %v, %v; want no order and %q", i+1, order, err, want)
					}
				}
				for i := range 3 {
					if order, err := search(); err != nil || !reflect.DeepEqual(order, []int{1, 0, 2, 3}) {
						t.Errorf("later search %d = %v, %v; want [1 0 2 3]", i+1, order, err)
					}
				}
				if e, c := exchanges.Load(), calls.Load(); e != tc.want || c != 3 {
					t.Errorf("%d sign-ins and %d rerank calls, want %d and 3", e, c, tc.want)
				}
			})
		})
	}
}

func TestAzureRerankPrintsNoTokenOfTheEndpointOnAFailedCall(t *testing.T) {
	const token = "madeUpRerankToken0123"
	client, err := NewAzure(AzureConfig{
		Endpoint:   "http://" + token + "@" + testport.Refused(t),
		Deployment: "Cohere-rerank-v4.0-pro",
		Tokens:     staticTokens{token: testToken},
	})
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	order, err := client.Rerank(t.Context(), "q", fourInputs("text"))
	if err == nil || order != nil || err.Error() != "rerank: azure rerank: connection refused" {
		t.Fatalf("Rerank = %v, %v; want no order and the failed call's class alone", order, err)
	}
	if strings.Contains(err.Error(), token[:10]) {
		t.Errorf("Rerank = %q, which holds part of the token", err)
	}
}

func TestNewAzureRefusesAMisshapenConfig(t *testing.T) {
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
		{"a relative endpoint", func(c *AzureConfig) { c.Endpoint = "example-rerank.services.ai.azure.com" }},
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

func TestAzureIdentityAndRoute(t *testing.T) {
	client, err := NewAzure(AzureConfig{
		Endpoint:   "https://Example-Rerank.services.ai.azure.com/",
		Deployment: "Cohere-rerank-v4.0-pro",
		Tokens:     staticTokens{token: "t"},
	})
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	if got, want := client.Identity(), "azure:example-rerank.services.ai.azure.com/Cohere-rerank-v4.0-pro"; got != want {
		t.Errorf("Identity() = %q, want %q", got, want)
	}
	if got, want := client.url, "https://Example-Rerank.services.ai.azure.com/models/v1/rerank"; got != want {
		t.Errorf("request URL = %q, want %q", got, want)
	}
	// The identity names the endpoint's path: a proxy can serve two models under one host.
	for endpoint, want := range map[string]string{
		"https://Gateway.example/rerank-a":  "azure:gateway.example/rerank-a/Cohere-rerank-v4.0-pro",
		"https://Gateway.example/rerank-a/": "azure:gateway.example/rerank-a/Cohere-rerank-v4.0-pro",
		"https://Gateway.example/rerank-b":  "azure:gateway.example/rerank-b/Cohere-rerank-v4.0-pro",
	} {
		client, err := NewAzure(AzureConfig{Endpoint: endpoint, Deployment: "Cohere-rerank-v4.0-pro", Tokens: staticTokens{token: "t"}})
		if err != nil {
			t.Fatalf("NewAzure(%s): %v", endpoint, err)
		}
		if got := client.Identity(); got != want {
			t.Errorf("the identity of %s is %q, want %q", endpoint, got, want)
		}
	}
}

// A failed call is an *Error that names its kind, and the status where the service answered one
// outside 2xx: words a log line may hold in place of the error's text, which can hold the service's.
func TestAFailedCallNamesItsKindAndStatus(t *testing.T) {
	const planted = "planted-secret-word"
	for _, tc := range []struct {
		name, body string
		status     int
		tokens     staticTokens
		kind       Failure
		want       int
	}{
		{name: "a 500", status: http.StatusInternalServerError, body: planted, kind: FailureHTTP, want: http.StatusInternalServerError},
		{name: "a 429", status: http.StatusTooManyRequests, body: `{"message":"` + planted + `"}`, kind: FailureHTTP, want: http.StatusTooManyRequests},
		{name: "a body that is not JSON", status: http.StatusOK, body: planted, kind: FailureDecode},
		{name: "bytes after the answer", status: http.StatusOK, body: `{"results":[{"index":0}]}` + planted, kind: FailureDecode},
		{name: "an answer past the bound", status: http.StatusOK,
			body: `{"results":[{"index":0,"pad":"` + strings.Repeat(planted, azureResponseBodyLimit/len(planted)+1) + `"}]}`, kind: FailureTooLarge},
		{name: "an order of no result", status: http.StatusOK, body: `{"results":[],"note":"` + planted + `"}`, kind: FailureAnswer},
		{name: "a sign-in failure", tokens: staticTokens{err: errors.New("sign-in refused")}, kind: FailureSignIn},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			cfg := AzureConfig{}
			if tc.tokens.err != nil {
				cfg.Tokens = tc.tokens
			}
			order, err := testAzureClient(t, server, cfg).Rerank(t.Context(), "q", fourInputs("text"))
			var failed *Error
			if order != nil || !errors.As(err, &failed) || failed.Kind != tc.kind || failed.Status != tc.want {
				t.Fatalf("Rerank = %v, %#v; want no order and an *Error of kind %s and status %d", order, err, tc.kind, tc.want)
			}
			if strings.Contains(err.Error(), planted) {
				t.Errorf("the error %q holds the service's words", err)
			}
		})
	}
	t.Run("a call that reaches no service", func(t *testing.T) {
		client, err := NewAzure(AzureConfig{Endpoint: "http://" + testport.Refused(t), Deployment: "example-rerank", Tokens: staticTokens{token: testToken}})
		if err != nil {
			t.Fatal(err)
		}
		var failed *Error
		if _, err := client.Rerank(t.Context(), "q", fourInputs("text")); !errors.As(err, &failed) || failed.Kind != FailureTransport || failed.Status != 0 {
			t.Fatalf("Rerank = %#v; want an *Error of kind %s and no status", err, FailureTransport)
		}
	})
}
