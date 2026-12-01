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

// The route and api-version AzureClient posts to, held here alone because INFRA-399's live probe
// may move them: Microsoft's Get Embeddings reference documents this route as the one that
// carries input_type and dimensions, appended to the configured endpoint (for an AI Foundry
// resource, https://<resource>.services.ai.azure.com/models).
const (
	azureEmbeddingsRoute = "/embeddings"
	azureAPIVersion      = "2024-05-01-preview"
)

const (
	// azureMaxBatchTexts is Cohere Embed v4's own batch limit, the same 96 texts Bedrock
	// accepts; INFRA-399's probe confirms or corrects it for the Azure deployment. The client
	// holds every deployment to it, whichever model the deployment serves.
	azureMaxBatchTexts = 96
	// azureMaxBatchBytes is Limits().MaxBatchBytes: the most bytes of text (BoundedBytes) one
	// background call carries, so it finishes well inside azureRequestTimeout. A Cohere token is
	// at least one byte, so 320,000 bytes is at most 320,000 tokens; at the slowest rate the
	// deployment was measured embedding (40 dense CJK bodies, 1,049,910 tokens in 65 s, about
	// 16,000 tokens/s) that is about 20 s, a third of the timeout. Measured: 320,000 bytes of hex
	// (281,740 tokens, the densest text measured) took 8.6 s, and 288,000 of random CJK 5.8 s.
	azureMaxBatchBytes = 320_000
	// azureRequestTimeout bounds one Embed call, sign-in included, for every caller: a live
	// search's query embedding and the embedding queue's background calls alike. The queue also
	// ends each of its own calls at the same 60 s through the call's context (embedqueue's
	// callBound), whatever the place, and renews its claim on the rows a call carries first when
	// the call could otherwise outlive it, so a hung background call never outlives that claim.
	azureRequestTimeout = 60 * time.Second
	// azureErrorBodyLimit bounds how much of a failed response is read for its error code.
	azureErrorBodyLimit = 64 << 10
	// azureResponseBodyLimit bounds how much of a successful response Embed decodes. The largest
	// answer is azureMaxBatchTexts vectors of the client's size, at most the 2,000 dimensions a
	// vector set holds: 96 x 2,000 floats at up to about 25 JSON bytes each is under 5 MB, so
	// 16 MiB is generous for any answer Azure means, and a body past it is a fault the call
	// refuses rather than reads without end.
	azureResponseBodyLimit = 16 << 20
)

// TokenSource hands AzureClient a bearer token for each call. EntraTokenSource is the one
// Dispatch uses; it caches, so calling Token once per Embed costs nothing between exchanges.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// AzureConfig configures an AzureClient. Exactly one of APIKey and Tokens is set.
type AzureConfig struct {
	// Endpoint is the absolute base URL the route is appended to.
	Endpoint string
	// Deployment is the Azure deployment's name, sent as the model of each passage's request
	// (InputDocument), and the one the client's identity names.
	Deployment string
	// QueryDeployment is the deployment of the same resource that each search query
	// (InputQuery) is embedded through, sent as that request's model; "" sends queries to
	// Deployment. It serves only a model that shares Deployment's space, as Cohere Embed v5 Fast
	// shares Embed v5 Pro's, so the identity stays Deployment's.
	QueryDeployment string
	// Dimensions is the size each vector is asked at (the request's dimensions) and must come
	// back at: the size of the vector set the client fills. 0 is DefaultDimension.
	Dimensions int
	// TokensPerMinute is the deployment's quota; background work gets two thirds of it.
	TokensPerMinute int
	// APIKey is the key form of credential, sent as the api-key header.
	APIKey string
	// Tokens is the keyless form of credential, each token sent as a bearer.
	Tokens TokenSource
	// HTTPClient replaces http.DefaultClient; a test injects one. It is never mutated: the
	// client this one calls on is a copy of it that refuses redirects (redirects.Refused).
	HTTPClient *http.Client
}

// AzureClient calls the embedding model that a deployment of Azure AI Foundry serves, over plain
// net/http: one POST per batch does not need the Azure SDK. The deployment that Dispatch's
// settings name by default, embed-v-4-0, is a Cohere Embed v4 deployment. The client sends one
// form of request to whichever model its deployment serves: Cohere's input type for a passage or
// a query, and the size of the vector set the client fills (AzureConfig.Dimensions). It embeds
// each passage through its deployment and each query through its query deployment, where one is
// configured (AzureConfig.QueryDeployment).
type AzureClient struct {
	// endpoint is the configured endpoint, and url the route the client posts to; a transport
	// failure is printed through redact.CauseAt over both.
	endpoint        string
	url             string
	identity        string
	deployment      string
	queryDeployment string
	dimensions      int
	limits          Limits
	apiKey          string
	tokens          TokenSource
	http            *http.Client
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
	if cfg.Dimensions < 0 {
		return nil, errors.New("embed: azure needs a positive size, or 0 for the default")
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
		endpoint:        cfg.Endpoint,
		url:             target.String(),
		identity:        azureIdentityPrefix + strings.ToLower(endpoint.Host) + "/" + cfg.Deployment,
		deployment:      cfg.Deployment,
		queryDeployment: cfg.QueryDeployment,
		dimensions:      cmp.Or(cfg.Dimensions, DefaultDimension),
		limits: Limits{
			MaxBatchTexts: azureMaxBatchTexts,
			MaxBatchBytes: azureMaxBatchBytes,
			// Two thirds of the quota, the ratio Bedrock's budget keeps, floored at one token so
			// a tiny quota still paces background work instead of stopping it. The queue paces in
			// EstimateTokens' tokens, which under-count dense text (hex, CJK) about 3.5x and more,
			// so background work on such text can pass the deployment's quota; Azure then answers
			// 429, which the queue treats as a throttle and retries. That is accepted.
			BackgroundTokensPerMinute: max(cfg.TokensPerMinute*2/3, 1),
		},
		apiKey: cfg.APIKey,
		tokens: cfg.Tokens,
		http:   client,
	}, nil
}

// Identity is "azure:<endpoint host>/<deployment>": the place belongs in the identity, so a
// vector embedded by another resource or deployment is never compared with this one's queries.
// It names the passage deployment alone: a query deployment embeds into that deployment's space.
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
		// Index is a pointer so a response that leaves it out is told apart from index 0.
		Index     *int      `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
}

type azureErrorResponse struct {
	Error struct {
		Code string `json:"code"`
	} `json:"error"`
}

// azureInputType maps this package's InputType (Bedrock's names) to Azure's.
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
// Azure answers with, not by its position in the response. A passage (InputDocument) goes to the
// deployment and a query (InputQuery) to the query deployment where one is configured, each asked
// for the client's size. It sends whatever bytes it is given:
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

// embed is Embed but for marking a call that ran out of time.
func (c *AzureClient) embed(ctx context.Context, texts []string, inputType InputType) ([][]float32, error) {
	bounded, err := boundBatch(texts, azureMaxBatchTexts)
	if err != nil || bounded == nil {
		return nil, err
	}
	azureType, err := azureInputType(inputType)
	if err != nil {
		return nil, err
	}
	model := c.deployment
	if inputType == InputQuery && c.queryDeployment != "" {
		model = c.queryDeployment
	}
	body, err := json.Marshal(azureEmbedRequest{
		Model:          model,
		Input:          bounded,
		InputType:      azureType,
		Dimensions:     c.dimensions,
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
		// net/http's error quotes the request URL with only a password masked. CauseAt prints the
		// failure without that quote: its own text when the endpoint is a clean http(s) URL and the
		// URL net/http names is this client's own (a refused dial's address, a TLS failure's x509
		// cause), and its class alone otherwise, a redirect's target or an endpoint holding a
		// credential among them (boot refuses one).
		return nil, fmt.Errorf("embed: azure embeddings: %w", redact.CauseAt(err, c.endpoint, c.url))
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, azureStatusError(response)
	}
	// One byte past the cap is read, so a body that fills the cap exactly is told apart from one
	// that runs past it, which is refused rather than decoded as far as the cap allows.
	limited := &io.LimitedReader{R: response.Body, N: azureResponseBodyLimit + 1}
	var decoded azureEmbedResponse
	decodeErr := json.NewDecoder(limited).Decode(&decoded)
	if limited.N == 0 {
		return nil, fmt.Errorf("embed: azure response exceeds %d bytes", azureResponseBodyLimit)
	}
	if decodeErr != nil {
		return nil, fmt.Errorf("embed: azure decode response: %w", decodeErr)
	}
	return placeAzureVectors(decoded, len(texts), c.dimensions)
}

// azureStatusError describes a non-2xx answer by its status and Azure's error code, and marks a
// throttle (azureThrottled) for IsThrottled and any other outage status (httpoutage.Is: a 408, or a
// 5xx but the 503) for IsOutage: Azure failing to answer now, which unlike a throttle may be one
// text Azure fails on every time, so it stays a failure embedqueue bisects and confirms with its
// canary.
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

// azureThrottled reports whether an HTTP status is Azure telling the caller to back off: 429 (the
// deployment's rate limit) and 503 (the service's capacity). Neither says anything about the
// texts, so embedqueue retries the batch whole on either and never counts it against a row.
func azureThrottled(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable
}

// placeAzureVectors puts each vector at the index Azure gave it, refusing an answer that does not
// carry exactly one vector of width floats, the size the client asked for, for each of the n texts.
func placeAzureVectors(decoded azureEmbedResponse, n, width int) ([][]float32, error) {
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
		if len(item.Embedding) != width {
			return nil, fmt.Errorf("embed: azure returned a %d-wide embedding at index %d, want %d", len(item.Embedding), i, width)
		}
		vectors[i] = item.Embedding
	}
	return vectors, nil
}
