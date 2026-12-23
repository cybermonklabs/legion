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

const azureRerankRoute = "/models/v1/rerank"

const azureResponseBodyLimit = 1 << 20

const azureDrainLimit = 64 << 10

// AzureConfig configures an AzureClient.
type AzureConfig struct {
	Endpoint   string
	Deployment string
	Tokens     embed.TokenSource
	HTTPClient *http.Client
}

// AzureClient calls Cohere Rerank deployed on Azure AI Foundry, over plain net/http: one POST per
// search does not need the Azure SDK.
type AzureClient struct {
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
		return nil, fmt.Errorf("rerank: azure rerank: %w", redact.CauseAt(err, c.endpoint, c.url))
	}
	defer func() {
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
