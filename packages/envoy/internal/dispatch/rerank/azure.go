package rerank

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
)

// azureRerankRoute is Cohere's rerank route on an Azure AI Foundry resource, appended to the
// resource's base URL. It takes no api-version query: the route answers without one.
const azureRerankRoute = "/models/v1/rerank"

// azureResponseBodyLimit bounds the JSON the client decodes, as embed's limit does: a decode that
// reaches it is refused. Fifty results of an index and a score take a few kilobytes, so an order
// this long is a fault of the endpoint. What follows a decoded order is read only by the drain.
const azureResponseBodyLimit = 1 << 20

// azureDrainLimit is how much of an answer the client reads past its JSON before it closes the
// body, so the connection goes back to the pool for the next search.
const azureDrainLimit = 64 << 10

// AzureConfig configures an AzureClient.
type AzureConfig struct {
	// Endpoint is the resource's absolute base URL, such as
	// https://<resource>.services.ai.azure.com, which the route is appended to.
	Endpoint string
	// Deployment is the Azure deployment's name, sent as the request's model.
	Deployment string
	// Tokens hands each call its bearer. It is the only credential: an API key, such as the
	// embedder's, never authenticates reranking.
	Tokens embed.TokenSource
	// HTTPClient replaces http.DefaultClient; a test injects one. It is never mutated: the client
	// this one calls on is a copy of it that refuses redirects (redirects.Refused).
	HTTPClient *http.Client
}

// AzureClient calls Cohere Rerank deployed on Azure AI Foundry, over plain net/http: one POST per
// search does not need the Azure SDK.
type AzureClient struct {
	// endpoint is the configured endpoint, and url the route the client posts to; a transport
	// failure is printed through redact.CauseAt over both.
	endpoint   string
	url        string
	identity   string
	deployment string
	tokens     embed.TokenSource
	http       *http.Client
}

// NewAzure checks cfg's shape and returns an AzureClient; it makes no call, so a model service
// that is down at boot never refuses boot. It does not require https, as embed.NewAzure does not,
// so a test can point it at a local http server. The setting that builds it for Dispatch must
// refuse a plain-http endpoint, as the embedder's boot settings do.
func NewAzure(cfg AzureConfig) (*AzureClient, error) {
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil {
		return nil, fmt.Errorf("rerank: azure endpoint: %w", err)
	}
	if !endpoint.IsAbs() || endpoint.Host == "" {
		return nil, errors.New("rerank: azure endpoint must be an absolute URL with a host")
	}
	if endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, errors.New("rerank: azure endpoint must carry no query or fragment: the route is appended to it")
	}
	if cfg.Deployment == "" {
		return nil, errors.New("rerank: azure needs a deployment name")
	}
	if cfg.Tokens == nil {
		return nil, errors.New("rerank: azure needs a token source")
	}
	target := *endpoint
	target.Path = strings.TrimRight(endpoint.Path, "/") + azureRerankRoute
	target.RawPath = ""
	return &AzureClient{
		endpoint:   cfg.Endpoint,
		url:        target.String(),
		identity:   embed.PlaceAzure + ":" + strings.ToLower(endpoint.Host) + "/" + cfg.Deployment,
		deployment: cfg.Deployment,
		tokens:     cfg.Tokens,
		http:       redirects.Refused(cmp.Or(cfg.HTTPClient, http.DefaultClient)),
	}, nil
}

// Identity is "azure:<endpoint host>/<deployment>", as embed.AzureClient's is.
func (c *AzureClient) Identity() string { return c.identity }

type azureRerankRequest struct {
	Model     string   `json:"model"`
	Query     string   `json:"query"`
	Documents []string `json:"documents"`
	TopN      int      `json:"top_n"`
}

type azureRerankResponse struct {
	Results []struct {
		// Index is a pointer so a result that leaves it out is told apart from index 0.
		Index *int `json:"index"`
	} `json:"results"`
}

// Rerank asks the deployment to order every input for query, and returns its order as Reranker
// says. It sets no deadline of its own: the caller bounds the call through ctx. A failed status
// names the HTTP status alone, and no failure names the query, a text, the answer's body or the
// token.
func (c *AzureClient) Rerank(ctx context.Context, query string, inputs []Input) ([]int, error) {
	if len(inputs) == 0 {
		return []int{}, nil
	}
	documents := make([]string, len(inputs))
	for i, in := range inputs {
		documents[i] = document(in)
	}
	body, err := json.Marshal(azureRerankRequest{Model: c.deployment, Query: query, Documents: documents, TopN: len(inputs)})
	if err != nil {
		return nil, fmt.Errorf("rerank: encode request: %w", err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("rerank: azure build request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("rerank: azure sign-in: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := c.http.Do(request)
	if err != nil {
		// net/http's error quotes the request URL with only a password masked. CauseAt prints the
		// failure without that quote, and its class alone where the URL is not this client's own
		// clean one.
		return nil, fmt.Errorf("rerank: azure rerank: %w", redact.CauseAt(err, c.endpoint, c.url))
	}
	defer func() {
		// Read what is left of the answer, up to a bound, so the connection is reused.
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, azureDrainLimit))
		response.Body.Close()
	}()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, fmt.Errorf("rerank: azure rerank: HTTP %s", response.Status)
	}
	limited := &io.LimitedReader{R: response.Body, N: azureResponseBodyLimit + 1}
	var decoded azureRerankResponse
	err = json.NewDecoder(limited).Decode(&decoded)
	if limited.N == 0 {
		return nil, fmt.Errorf("rerank: azure answered more than %d bytes", azureResponseBodyLimit)
	}
	if err != nil {
		return nil, fmt.Errorf("rerank: azure decode response: %w", err)
	}
	return azureOrder(decoded, len(inputs))
}

// azureOrder makes the deployment's results, best first, a permutation of the n inputs: the
// results' indexes in their order, then every index they left out, in input order. An answer with
// no results field, a result with no index, and an index outside the inputs or given twice are
// errors; an empty results list keeps the input order.
func azureOrder(decoded azureRerankResponse, n int) ([]int, error) {
	if decoded.Results == nil {
		return nil, errors.New("rerank: azure answered no results")
	}
	order := make([]int, 0, n)
	placed := make([]bool, n)
	for _, result := range decoded.Results {
		if result.Index == nil {
			return nil, errors.New("rerank: azure answered a result with no index")
		}
		index := *result.Index
		if index < 0 || index >= n {
			return nil, fmt.Errorf("rerank: azure answered index %d for %d documents", index, n)
		}
		if placed[index] {
			return nil, fmt.Errorf("rerank: azure answered index %d twice", index)
		}
		placed[index] = true
		order = append(order, index)
	}
	for index, done := range placed {
		if !done {
			order = append(order, index)
		}
	}
	return order, nil
}
