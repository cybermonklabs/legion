//go:build testhooks

package rerank

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/azurefoundry"
)

const testToken = "test-entra-token-never-in-errors"

var _ Reranker = (*AzureClient)(nil)

func testAzureClient(t *testing.T, server *httptest.Server, cfg AzureConfig) *AzureClient {
	t.Helper()
	cfg.Endpoint = server.URL
	if cfg.Deployment == "" {
		cfg.Deployment = "Cohere-rerank-v4.0-pro"
	}
	if cfg.Tokens == nil {
		cfg.Tokens = azurefoundry.TokensForTest{Value: testToken}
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
	var gotMethod, gotPath, gotQuery, gotAuthorization, gotKey string
	var gotBody map[string]any
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotQuery = r.Method, r.URL.Path, r.URL.RawQuery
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
	client := testAzureClient(t, server, AzureConfig{Deployment: "my-rerank-deployment"})
	order, err := client.Rerank(t.Context(), "reranker timeout", inputs)
	if err != nil {
		t.Fatalf("Rerank: %v", err)
	}
	if !reflect.DeepEqual(order, []int{0, 1, 2, 3, 4}) {
		t.Errorf("order = %v, want [0 1 2 3 4]", order)
	}
	if gotMethod != http.MethodPost || gotPath != "/models/v1/rerank" || gotQuery != "" {
		t.Errorf("request = %s %s?%s, want POST /models/v1/rerank with no query", gotMethod, gotPath, gotQuery)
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
		name, body string
		want       []int
		err        string
	}{
		{name: "a complete order", body: string(rerankAnswer(2, 0, 3, 1)), want: []int{2, 0, 3, 1}},
		{name: "a partial order", body: string(rerankAnswer(3, 1)), want: []int{3, 1, 0, 2}},
		{name: "an empty results list", body: `{"results":[]}`, err: "no results"},
		{name: "a duplicate index", body: string(rerankAnswer(1, 0, 1)), err: "index 1 twice"},
		{name: "an index past the inputs", body: string(rerankAnswer(0, 4)), err: "index 4 for 4 documents"},
		{name: "a negative index", body: string(rerankAnswer(-1)), err: "index -1 for 4 documents"},
		{name: "a result with no index", body: `{"results":[{"relevance_score":0.5}]}`, err: "no index"},
		{name: "no results field", body: `{"id":"x","meta":{}}`, err: "no results"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
			var failed *azurefoundry.Error
			if order != nil || !errors.As(err, &failed) || failed.Kind != azurefoundry.KindAnswer || !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("Rerank = %v, %#v; want no order and an error of kind %s naming %q", order, err, azurefoundry.KindAnswer, tc.err)
			}
			for _, leak := range []string{testToken, "secret-query", secret} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("error %q carries %q", err, leak)
				}
			}
		})
	}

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

	t.Run("an answer past the reranker's cap", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"results":[],"pad":"` + strings.Repeat("x", azureResponseBodyLimit) + `"}`))
		}))
		defer server.Close()
		_, err := testAzureClient(t, server, AzureConfig{}).Rerank(t.Context(), "q", fourInputs("text"))
		if err == nil || err.Error() != "rerank: azure rerank: answer exceeds 1048576 bytes" {
			t.Fatalf("Rerank = %v, want the poster's refusal past 1 MiB, named for the reranker", err)
		}
	})

	t.Run("a sign-in that fails", func(t *testing.T) {
		var calls atomic.Int64
		server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
		defer server.Close()
		signIn := errors.New("simulated sign-in failure")
		order, err := testAzureClient(t, server, AzureConfig{Tokens: azurefoundry.TokensForTest{Err: signIn}}).Rerank(t.Context(), "q", fourInputs("text"))
		var failed *azurefoundry.Error
		if order != nil || !errors.As(err, &failed) || failed.Kind != "sign_in" || !errors.Is(err, signIn) || calls.Load() != 0 {
			t.Fatalf("Rerank = %v, %v after %d calls; want no order, a sign_in error that wraps the failure, and no call", order, err, calls.Load())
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
}

func TestNewAzureRefusesAMisshapenConfig(t *testing.T) {
	valid := AzureConfig{Endpoint: "https://example-rerank.services.ai.azure.com", Deployment: "Cohere-rerank-v4.0-pro", Tokens: azurefoundry.TokensForTest{Value: "t"}}
	if _, err := NewAzure(valid); err != nil {
		t.Fatalf("NewAzure(a valid config): %v", err)
	}
	for want, cfg := range map[string]AzureConfig{
		"rerank: azure needs a deployment name": {Endpoint: valid.Endpoint, Tokens: valid.Tokens},
		"rerank: azure needs a token source":    {Endpoint: valid.Endpoint, Deployment: valid.Deployment},
	} {
		if client, err := NewAzure(cfg); err == nil || err.Error() != want {
			t.Errorf("NewAzure(%+v) = %+v, %v; want %q", cfg, client, err, want)
		}
	}
}

func TestAzureIdentityAndRoute(t *testing.T) {
	client, err := NewAzure(AzureConfig{
		Endpoint:   "https://Example-Rerank.services.ai.azure.com/",
		Deployment: "Cohere-rerank-v4.0-pro",
		Tokens:     azurefoundry.TokensForTest{Value: "t"},
	})
	if err != nil {
		t.Fatalf("NewAzure: %v", err)
	}
	if got, want := client.Identity(), "azure:example-rerank.services.ai.azure.com/Cohere-rerank-v4.0-pro"; got != want {
		t.Errorf("Identity() = %q, want %q", got, want)
	}
	for endpoint, want := range map[string]string{
		"https://Gateway.example/rerank-a":  "azure:gateway.example/rerank-a/Cohere-rerank-v4.0-pro",
		"https://Gateway.example/rerank-a/": "azure:gateway.example/rerank-a/Cohere-rerank-v4.0-pro",
		"https://Gateway.example/rerank-b":  "azure:gateway.example/rerank-b/Cohere-rerank-v4.0-pro",
	} {
		client, err := NewAzure(AzureConfig{Endpoint: endpoint, Deployment: "Cohere-rerank-v4.0-pro", Tokens: azurefoundry.TokensForTest{Value: "t"}})
		if err != nil {
			t.Fatalf("NewAzure(%s): %v", endpoint, err)
		}
		if got := client.Identity(); got != want {
			t.Errorf("the identity of %s is %q, want %q", endpoint, got, want)
		}
	}
}
