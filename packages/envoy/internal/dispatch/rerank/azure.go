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

type AzureConfig struct {
	Endpoint   string
	Deployment string
	Tokens     embed.TokenSource
	HTTPClient *http.Client
}

type AzureClient struct {
	endpoint   string
	url        string
	identity   string
	deployment string
	tokens     embed.TokenSource
	http       *http.Client
}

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
	path := strings.TrimRight(endpoint.Path, "/")
	target := *endpoint
	target.Path = path + azureRerankRoute
	target.RawPath = ""
	return &AzureClient{
		endpoint:   cfg.Endpoint,
		url:        target.String(),
		identity:   embed.PlaceAzure + ":" + strings.ToLower(endpoint.Host) + path + "/" + cfg.Deployment,
		deployment: cfg.Deployment,
		tokens:     cfg.Tokens,
		http:       redirects.Refused(cmp.Or(cfg.HTTPClient, http.DefaultClient)),
	}, nil
}

// Identity is "azure:<endpoint host><endpoint path>/<deployment>", the path with no last slash: two
// endpoints that differ only in path can serve two models, so each gives a pipeline version of its own.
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

func (c *AzureClient) Rerank(ctx context.Context, query string, inputs []Input) ([]int, error) {
	if len(inputs) == 0 {
		return []int{}, nil
	}
	documents := make([]string, 0, 2*len(inputs))
	owners := make([]int, 0, 2*len(inputs))
	for i, in := range inputs {
		documents, owners = append(documents, document(in, in.Text)), append(owners, i)
		if in.Passage != "" {
			documents, owners = append(documents, document(in, in.Passage)), append(owners, i)
		}
	}
	body, err := json.Marshal(azureRerankRequest{Model: c.deployment, Query: query, Documents: documents, TopN: len(documents)})
	if err != nil {
		return nil, failure(FailureRequest, fmt.Errorf("rerank: encode request: %w", err))
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, failure(FailureRequest, fmt.Errorf("rerank: azure build request: %w", err))
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return nil, failure(FailureSignIn, fmt.Errorf("rerank: azure sign-in: %w", err))
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := c.http.Do(request)
	if err != nil {
		return nil, failure(FailureTransport, fmt.Errorf("rerank: azure rerank: %w", redact.CauseAt(err, c.endpoint, c.url)))
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, azureDrainLimit))
		response.Body.Close()
	}()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, &Error{Kind: FailureHTTP, Status: response.StatusCode, err: fmt.Errorf("rerank: azure rerank: HTTP %d", response.StatusCode)}
	}
	limited := &io.LimitedReader{R: response.Body, N: azureResponseBodyLimit + 1}
	var decoded azureRerankResponse
	decoder := json.NewDecoder(limited)
	err = decoder.Decode(&decoded)
	if err == nil {
		// One JSON value is the whole answer: white space may follow it, nothing else. An answer
		// with a second value or other bytes after its first is refused, not ordered by its first.
		if _, next := decoder.Token(); next != io.EOF {
			err = errors.New("bytes after the answer's JSON value")
		}
	}
	if limited.N == 0 {
		return nil, failure(FailureTooLarge, fmt.Errorf("rerank: azure answered more than %d bytes", azureResponseBodyLimit))
	}
	if err != nil {
		return nil, failure(FailureDecode, fmt.Errorf("rerank: azure decode response: %w", err))
	}
	order, err := azureOrder(decoded, len(documents))
	if err != nil {
		return nil, failure(FailureAnswer, err)
	}
	return ownerOrder(order, owners, len(inputs)), nil
}

func ownerOrder(order, owners []int, n int) []int {
	placed := make([]bool, n)
	ranked := make([]int, 0, n)
	for _, index := range order {
		if owner := owners[index]; !placed[owner] {
			placed[owner] = true
			ranked = append(ranked, owner)
		}
	}
	return ranked
}

func azureOrder(decoded azureRerankResponse, n int) ([]int, error) {
	if len(decoded.Results) == 0 {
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
