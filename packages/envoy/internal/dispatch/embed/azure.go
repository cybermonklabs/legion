package embed

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/httpoutage"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/azurefoundry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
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
	// accepts; INFRA-399's probe confirms or corrects it for the Azure deployment.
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
	// callBound), whatever the place.
	azureRequestTimeout = 60 * time.Second
	// azureResponseBodyLimit bounds how much of a successful response Embed decodes. The largest
	// answer is azureMaxBatchTexts vectors of Dimension floats: 96 x 1536 floats at up to about 25
	// JSON bytes each is under 4 MB, so 16 MiB is generous for any answer Azure means, and a body
	// past it is a fault the call refuses rather than reads without end.
	azureResponseBodyLimit = 16 << 20
)

var errAzureCallPanicked = errors.New("embed: azure call panicked")

// AzureConfig configures an AzureClient. Endpoint, APIKey, Tokens and HTTPClient are the
// azurefoundry.Config of its Poster.
type AzureConfig struct {
	Endpoint string
	// Deployment is the Azure deployment's name, sent as the request's model.
	Deployment string
	// TokensPerMinute is the deployment's quota; background work gets two thirds of it.
	TokensPerMinute int
	APIKey          string
	Tokens          azurefoundry.TokenSource
	HTTPClient      *http.Client
	// Clock is what the client times each call on, for the CallLog that lists it and its host's
	// idle time (endpointActivity); nil is clock.Real().
	Clock CallClock
}

// AzureClient calls Cohere Embed v4 deployed on Azure AI Foundry, over plain net/http: one POST
// per batch does not need the Azure SDK.
type AzureClient struct {
	poster         *azurefoundry.Poster
	identity       string
	deployment     string
	callDeployment string
	limits         Limits
	activity       *endpointActivity
}

// NewAzure checks cfg's shape, as azurefoundry.New does, and returns an AzureClient; it makes no call.
func NewAzure(cfg AzureConfig) (*AzureClient, error) {
	if cfg.Deployment == "" {
		return nil, errors.New("embed: azure needs a deployment name")
	}
	if cfg.TokensPerMinute <= 0 {
		return nil, errors.New("embed: azure needs a positive tokens-per-minute quota")
	}
	poster, err := azurefoundry.New(azurefoundry.Config{
		Name:        "embed: azure embeddings",
		Endpoint:    cfg.Endpoint,
		Route:       azureEmbeddingsRoute,
		Query:       url.Values{"api-version": {azureAPIVersion}},
		APIKey:      cfg.APIKey,
		Tokens:      cfg.Tokens,
		HTTPClient:  cfg.HTTPClient,
		AnswerLimit: azureResponseBodyLimit,
	})
	if err != nil {
		return nil, err
	}
	return &AzureClient{
		poster:         poster,
		identity:       azureIdentityPrefix + poster.Host() + "/" + cfg.Deployment,
		deployment:     cfg.Deployment,
		callDeployment: callDeploymentOf(cfg.Deployment),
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
		activity: &endpointActivity{clock: cmp.Or[CallClock](cfg.Clock, clock.Real())},
	}, nil
}

// ForDeployment is c calling deployment in place of its own: the same endpoint, credential, HTTP
// client and clock, and the same record of the host's calls, so a call of either counts in the
// other's idle time. Its identity names deployment, and its Limits are c's. Search sends a query's
// second call through one (DISPATCH_AZURE_EMBED_HEDGE_DEPLOYMENT).
func (c *AzureClient) ForDeployment(deployment string) *AzureClient {
	other := *c
	other.deployment = deployment
	other.callDeployment = callDeploymentOf(deployment)
	other.identity = azureIdentityPrefix + c.poster.Host() + "/" + deployment
	return &other
}

func callDeploymentOf(deployment string) string {
	cut, _ := text.HeadBytes(text.StorableReplacement(deployment), CallDeploymentMax)
	return cut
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
		// Index is a pointer so a response that leaves it out is told apart from index 0.
		Index     *int      `json:"index"`
		Embedding []float32 `json:"embedding"`
	} `json:"data"`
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
// Azure answers with, not by its position in the response. It sends whatever bytes it is given:
// embedqueue keeps each background call within Limits().MaxBatchBytes, which is what lets the call
// finish inside azureRequestTimeout, and a search query is one short text. A 429 or 503 comes back
// marked for IsThrottled, and a 408 or any other 5xx for IsOutage, as does a call that ran out of
// time while ctx was live (timedOut: azureRequestTimeout, or the HTTP client's own timeout, its
// sign-in included). A failed status names the HTTP status and Azure's error code, and no failure
// names the texts or the credential.
//
// Each call it posts counts in its host's record (endpointActivity), and is listed in the CallLog
// ctx carries, if any, with the routing headers of Azure's answer; a call that failed to sign in
// posted nothing, and is neither.
func (c *AzureClient) Embed(ctx context.Context, texts []string, inputType InputType) ([][]float32, error) {
	payload, err := c.embedRequest(texts, inputType)
	if err != nil || payload == nil {
		return nil, err
	}
	vectors, err := c.send(ctx, payload, len(texts))
	if timedOut(ctx, err) {
		return nil, &outageError{err: err}
	}
	return vectors, err
}

func (c *AzureClient) embedRequest(texts []string, inputType InputType) (*azureEmbedRequest, error) {
	bounded, err := boundBatch(texts, azureMaxBatchTexts)
	if err != nil || bounded == nil {
		return nil, err
	}
	azureType, err := azureInputType(inputType)
	if err != nil {
		return nil, err
	}
	return &azureEmbedRequest{
		Model:          c.deployment,
		Input:          bounded,
		InputType:      azureType,
		Dimensions:     Dimension,
		EncodingFormat: "float",
	}, nil
}

func (c *AzureClient) send(ctx context.Context, payload *azureEmbedRequest, n int) (vectors [][]float32, err error) {
	bounded, cancel := context.WithTimeout(ctx, azureRequestTimeout)
	defer cancel()
	request, err := c.poster.Request(bounded, payload)
	if err != nil {
		return nil, err
	}
	call := c.begin(ctx)
	var header http.Header
	err = errAzureCallPanicked
	defer func() { call.end(ctx, err, header) }()
	var decoded azureEmbedResponse
	header, failed := c.poster.Do(request, &decoded)
	if failed != nil {
		return nil, azureMarked(failed)
	}
	return placeAzureVectors(decoded, n)
}

type azureCall struct {
	client  *AzureClient
	log     *CallLog
	at      int
	started time.Time
}

func (c *AzureClient) begin(ctx context.Context) azureCall {
	log := callLogOf(ctx)
	started, at := c.activity.begin(log, c.callDeployment)
	if slot := callSlotOf(ctx); slot != nil && log != nil {
		slot.at = at
	}
	return azureCall{client: c, log: log, at: at, started: started}
}

func (call azureCall) end(ctx context.Context, err error, header http.Header) {
	ended := call.client.activity.end()
	if call.log != nil {
		headers, others := callHeadersOf(header)
		call.log.end(call.at, ended.Sub(call.started), callOutcome(ctx, err), headers, others)
	}
}

func callOutcome(ctx context.Context, err error) string {
	switch {
	case err == nil:
		return CallOK
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || timedOut(ctx, err):
		return CallTimedOut
	case ctx.Err() != nil:
		return CallCanceled
	}
	return CallFailed
}

func azureMarked(err error) error {
	var failed *azurefoundry.Error
	switch {
	case !errors.As(err, &failed) || failed.Kind != azurefoundry.KindHTTP:
		return err
	case azureThrottled(failed.Status):
		return &throttleError{err: err}
	case httpoutage.Is(failed.Status):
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
// carry exactly one vector of Dimension floats for each of the n texts.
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
