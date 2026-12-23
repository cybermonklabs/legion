package embed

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
	"time"

	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/redirects"
)

const (
	azureEmbeddingsRoute = "/embeddings"
	azureAPIVersion      = "2024-05-01-preview"
)

const (
	azureMaxBatchTexts     = 96
	azureMaxBatchBytes     = 320_000
	azureRequestTimeout    = 60 * time.Second
	azureErrorBodyLimit    = 64 << 10
	azureResponseBodyLimit = 16 << 20
)

// TokenSource hands AzureClient a bearer token for each call. EntraTokenSource is the one
// Dispatch uses; it caches, so calling Token once per Embed costs nothing between exchanges.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// AzureConfig configures an AzureClient. Exactly one of APIKey and Tokens is set.
type AzureConfig struct {
	Endpoint        string
	Deployment      string
	TokensPerMinute int
	APIKey          string
	Tokens          TokenSource
	HTTPClient      *http.Client
}

// AzureClient calls Cohere Embed v4 deployed on Azure AI Foundry, over plain net/http: one POST
// per batch does not need the Azure SDK.
type AzureClient struct {
	endpoint   string
	url        string
	identity   string
	deployment string
	limits     Limits
	apiKey     string
	tokens     TokenSource
	http       *http.Client
}

// NewAzure checks cfg's shape and returns an AzureClient; it makes no call, so a model service
// that is down at boot never refuses boot. It does not require https: the boot settings refuse a
// plain-http endpoint, and a test points this client at a local http server.
func NewAzure(cfg AzureConfig) (*AzureClient, error) {
	endpoint, err := url.Parse(cfg.Endpoint)
	if err != nil {
		return nil, fmt.Errorf("embed: azure endpoint: %w", err)
	}
	if !endpoint.IsAbs() || endpoint.Host == "" {
		return nil, errors.New("embed: azure endpoint must be an absolute URL with a host")
	}
	if endpoint.RawQuery != "" || endpoint.Fragment != "" {
		return nil, errors.New("embed: azure endpoint must carry no query or fragment: the route is appended to it")
	}
	if cfg.Deployment == "" {
		return nil, errors.New("embed: azure needs a deployment name")
	}
	if cfg.TokensPerMinute <= 0 {
		return nil, errors.New("embed: azure needs a positive tokens-per-minute quota")
	}
	if (cfg.APIKey == "") == (cfg.Tokens == nil) {
		return nil, errors.New("embed: azure needs exactly one credential: an API key or a token source")
	}
	client := redirects.Refused(cmp.Or(cfg.HTTPClient, http.DefaultClient))
	target := *endpoint
	target.Path = strings.TrimRight(endpoint.Path, "/") + azureEmbeddingsRoute
	target.RawPath = ""
	target.RawQuery = url.Values{"api-version": {azureAPIVersion}}.Encode()
	return &AzureClient{
		endpoint:   cfg.Endpoint,
		url:        target.String(),
		identity:   azureIdentityPrefix + strings.ToLower(endpoint.Host) + "/" + cfg.Deployment,
		deployment: cfg.Deployment,
		limits: Limits{
			MaxBatchTexts:             azureMaxBatchTexts,
			MaxBatchBytes:             azureMaxBatchBytes,
			BackgroundTokensPerMinute: max(cfg.TokensPerMinute*2/3, 1),
		},
		apiKey: cfg.APIKey,
		tokens: cfg.Tokens,
		http:   client,
	}, nil
}

// Identity is "azure:<endpoint host>/<deployment>": the place belongs in the identity, so a
// vector embedded by another resource or deployment is never compared with this one's queries.
func (c *AzureClient) Identity() string { return c.identity }

// Limits reports Azure's batch limits and two thirds of the configured quota.
func (c *AzureClient) Limits() Limits { return c.limits }

type azureEmbedRequest struct {
	Model          string   `json:"model"`
	Input          []string `json:"input"`
	InputType      string   `json:"input_type"`
	Dimensions     int      `json:"dimensions"`
	EncodingFormat string   `json:"encoding_format"`
}

type azureEmbedResponse struct {
	Data []struct {
		Index     *int      `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
}

type azureErrorResponse struct {
	Error struct {
		Code string `json:"code"`
	} `json:"error"`
}

func azureInputType(inputType InputType) (string, error) {
	switch inputType {
	case InputDocument:
		return "document", nil
	case InputQuery:
		return "query", nil
	}
	return "", fmt.Errorf("embed: azure has no input type for %q", inputType)
}

// Embed calls Azure once for up to azureMaxBatchTexts texts and places each vector by the index
// Azure answers with, not by its position in the response. It sends whatever bytes it is given:
// embedqueue keeps each background call within Limits().MaxBatchBytes, which is what lets the call
// finish inside azureRequestTimeout, and a search query is one short text. A 429 or 503 comes back
// marked for IsThrottled, and a 408 or any other 5xx for IsOutage, as does a call that ran out of
// time while ctx was live (timedOut: azureRequestTimeout, or the HTTP client's own timeout, its
// sign-in included). A failed status names the HTTP status and Azure's error code, and no failure
// names the texts or the credential.
func (c *AzureClient) Embed(ctx context.Context, texts []string, inputType InputType) ([][]float32, error) {
	vectors, err := c.embed(ctx, texts, inputType)
	if timedOut(ctx, err) {
		return nil, &outageError{err: err}
	}
	return vectors, err
}

func (c *AzureClient) embed(ctx context.Context, texts []string, inputType InputType) ([][]float32, error) {
	bounded, err := boundBatch(texts, azureMaxBatchTexts)
	if err != nil || bounded == nil {
		return nil, err
	}
	azureType, err := azureInputType(inputType)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(azureEmbedRequest{
		Model:          c.deployment,
		Input:          bounded,
		InputType:      azureType,
		Dimensions:     Dimension,
		EncodingFormat: "float",
	})
	if err != nil {
		return nil, fmt.Errorf("embed: encode request: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, azureRequestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("embed: azure build request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	if c.tokens != nil {
		token, err := c.tokens.Token(ctx)
		if err != nil {
			return nil, fmt.Errorf("embed: azure sign-in: %w", err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
	} else {
		request.Header.Set("api-key", c.apiKey)
	}
	response, err := c.http.Do(request)
	if err != nil {
		return nil, fmt.Errorf("embed: azure embeddings: %w", redact.CauseAt(err, c.endpoint, c.url))
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, azureStatusError(response)
	}
	limited := &io.LimitedReader{R: response.Body, N: azureResponseBodyLimit + 1}
	var decoded azureEmbedResponse
	decodeErr := json.NewDecoder(limited).Decode(&decoded)
	if limited.N == 0 {
		return nil, fmt.Errorf("embed: azure response exceeds %d bytes", azureResponseBodyLimit)
	}
	if decodeErr != nil {
		return nil, fmt.Errorf("embed: azure decode response: %w", decodeErr)
	}
	return placeAzureVectors(decoded, len(texts))
}

func azureStatusError(response *http.Response) error {
	var decoded azureErrorResponse
	body, _ := io.ReadAll(io.LimitReader(response.Body, azureErrorBodyLimit))
	_ = json.Unmarshal(body, &decoded)
	err := fmt.Errorf("embed: azure embeddings: HTTP %s", response.Status)
	if decoded.Error.Code != "" {
		err = fmt.Errorf("embed: azure embeddings: HTTP %s, error code %q", response.Status, decoded.Error.Code)
	}
	switch {
	case azureThrottled(response.StatusCode):
		return &throttleError{err: err}
	case httpoutage.Is(response.StatusCode):
		return &outageError{err: err}
	}
	return err
}

func azureThrottled(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
}

func placeAzureVectors(decoded azureEmbedResponse, n int) ([][]float32, error) {
	if len(decoded.Data) != n {
		return nil, fmt.Errorf("embed: azure returned %d embeddings for %d texts", len(decoded.Data), n)
	}
	vectors := make([][]float32, n)
	for _, item := range decoded.Data {
		if item.Index == nil {
			return nil, errors.New("embed: azure returned an embedding with no index")
		}
		i := *item.Index
		if i < 0 || i >= n {
			return nil, fmt.Errorf("embed: azure returned index %d for %d texts", i, n)
		}
		if vectors[i] != nil {
			return nil, fmt.Errorf("embed: azure returned index %d twice", i)
		}
		if len(item.Embedding) != Dimension {
			return nil, fmt.Errorf("embed: azure returned a %d-wide embedding at index %d, want %d", len(item.Embedding), i, Dimension)
		}
		vectors[i] = item.Embedding
	}
	return vectors, nil
}
