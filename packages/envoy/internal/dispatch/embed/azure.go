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
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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
	// callBound), whatever the place, and renews its claim on the rows a call carries first when
	// the call could otherwise outlive it, so a hung background call never outlives that claim.
	azureRequestTimeout = 60 * time.Second
	// azureErrorBodyLimit bounds how much of a failed response is read for its error code.
	azureErrorBodyLimit = 64 << 10
	// azureResponseBodyLimit bounds how much of a successful response Embed decodes. The largest
	// answer is azureMaxBatchTexts vectors of Dimension floats: 96 x 1536 floats at up to about 25
	// JSON bytes each is under 4 MB, so 16 MiB is generous for any answer Azure means, and a body
	// past it is a fault the call refuses rather than reads without end.
	azureResponseBodyLimit = 16 << 20
)

// errAzureCallPanicked is the error a call's record ends with where its exchange panicked (send),
// so the call is listed failed, unless its caller's context had ended, while the panic goes on to
// its caller.
var errAzureCallPanicked = errors.New("embed: azure call panicked")

// TokenSource hands AzureClient a bearer token for each call. EntraTokenSource is the one
// Dispatch uses; it caches, so calling Token once per Embed costs nothing between exchanges.
type TokenSource interface {
	Token(ctx context.Context) (string, error)
}

// AzureConfig configures an AzureClient. Exactly one of APIKey and Tokens is set.
type AzureConfig struct {
	// Endpoint is the absolute base URL the route is appended to.
	Endpoint string
	// Deployment is the Azure deployment's name, sent as the request's model.
	Deployment string
	// TokensPerMinute is the deployment's quota; background work gets two thirds of it.
	TokensPerMinute int
	// APIKey is the key form of credential, sent as the api-key header.
	APIKey string
	// Tokens is the keyless form of credential, each token sent as a bearer.
	Tokens TokenSource
	// HTTPClient replaces http.DefaultClient; a test injects one. It is never mutated: the
	// client this one calls on is a copy of it that refuses redirects (redirects.Refused).
	HTTPClient *http.Client
	// Clock is what the client times each call on, for the CallLog that lists it and its host's
	// idle time (endpointActivity); nil is clock.Real().
	Clock CallClock
}

// AzureClient calls Cohere Embed v4 deployed on Azure AI Foundry, over plain net/http: one POST
// per batch does not need the Azure SDK.
type AzureClient struct {
	// endpoint is the configured endpoint, and url the route the client posts to; a transport
	// failure is printed through redact.CauseAt over both.
	endpoint   string
	url        string
	host       string
	identity   string
	deployment string
	// callDeployment is deployment as a Call lists it (Call.Deployment), cut once here rather than
	// on every call.
	callDeployment string
	limits         Limits
	apiKey         string
	tokens         TokenSource
	http           *http.Client
	// activity is when this process's calls to the endpoint's host ran, which every client
	// ForDeployment makes of this one shares.
	activity *endpointActivity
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
	host := strings.ToLower(endpoint.Host)
	return &AzureClient{
		endpoint:       cfg.Endpoint,
		url:            target.String(),
		host:           host,
		identity:       azureIdentityPrefix + host + "/" + cfg.Deployment,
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
		apiKey:   cfg.APIKey,
		tokens:   cfg.Tokens,
		http:     client,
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
	other.identity = azureIdentityPrefix + c.host + "/" + deployment
	return &other
}

// callDeploymentOf is deployment as a Call lists it: made storable UTF-8 and cut to
// CallDeploymentMax bytes at a whole character.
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
	body, err := c.requestBody(texts, inputType)
	if err != nil || body == nil {
		return nil, err
	}
	vectors, err := c.send(ctx, body, len(texts))
	if timedOut(ctx, err) {
		return nil, &outageError{err: err}
	}
	return vectors, err
}

// requestBody is the body of the call that embeds texts as inputType, each text truncated as
// boundBatch truncates it; nil, nil for no texts, which sends no call.
func (c *AzureClient) requestBody(texts []string, inputType InputType) ([]byte, error) {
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
	return body, nil
}

// send signs in and posts body, the call for n texts, under azureRequestTimeout, and answers its n
// vectors; it does not mark a call that ran out of time (Embed does).
func (c *AzureClient) send(ctx context.Context, body []byte, n int) ([][]float32, error) {
	bounded, cancel := context.WithTimeout(ctx, azureRequestTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(bounded, http.MethodPost, c.url, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("embed: azure build request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	if c.tokens != nil {
		token, err := c.tokens.Token(bounded)
		if err != nil {
			return nil, fmt.Errorf("embed: azure sign-in: %w", err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
	} else {
		request.Header.Set("api-key", c.apiKey)
	}
	// The call ends in a defer, so a panic of the transport or of the answer's decoding still ends
	// it, as failed, or canceled or timed_out where its caller's context had already ended
	// (callOutcome): otherwise the host's record would count it in flight for good, which holds the
	// keep-warm off and every later idle_us at 0, and the search record would list it with no
	// outcome.
	call := c.begin(ctx)
	var header http.Header
	err = errAzureCallPanicked
	defer func() { call.end(ctx, err, header) }()
	var vectors [][]float32
	vectors, header, err = c.exchange(request, n)
	return vectors, err
}

// exchange posts request, the call for n texts, and answers its n vectors and the headers of
// Azure's answer, nil where none came.
func (c *AzureClient) exchange(request *http.Request, n int) ([][]float32, http.Header, error) {
	response, err := c.http.Do(request)
	if err != nil {
		// net/http's error quotes the request URL with only a password masked. CauseAt prints the
		// failure without that quote: its own text when the endpoint is a clean http(s) URL and the
		// URL net/http names is this client's own (a refused dial's address, a TLS failure's x509
		// cause), and its class alone otherwise, a redirect's target or an endpoint holding a
		// credential among them (boot refuses one).
		return nil, nil, fmt.Errorf("embed: azure embeddings: %w", redact.CauseAt(err, c.endpoint, c.url))
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode > 299 {
		return nil, response.Header, azureStatusError(response)
	}
	// One byte past the cap is read, so a body that fills the cap exactly is told apart from one
	// that runs past it, which is refused rather than decoded as far as the cap allows.
	limited := &io.LimitedReader{R: response.Body, N: azureResponseBodyLimit + 1}
	var decoded azureEmbedResponse
	decodeErr := json.NewDecoder(limited).Decode(&decoded)
	if limited.N == 0 {
		return nil, response.Header, fmt.Errorf("embed: azure response exceeds %d bytes", azureResponseBodyLimit)
	}
	if decodeErr != nil {
		return nil, response.Header, fmt.Errorf("embed: azure decode response: %w", decodeErr)
	}
	vectors, err := placeAzureVectors(decoded, n)
	return vectors, response.Header, err
}

// azureCall is one call an AzureClient is sending, as its host's record and the CallLog of the
// caller's context, if any, list it.
type azureCall struct {
	client  *AzureClient
	log     *CallLog
	at      int
	started time.Time
}

// begin records a call that begins now in c's host's record and in the CallLog ctx carries, under
// one hold of the host's lock (endpointActivity.begin), and writes its place there to the callSlot
// ctx carries from FirstOf.
func (c *AzureClient) begin(ctx context.Context) azureCall {
	log := callLogOf(ctx)
	started, at := c.activity.begin(log, c.callDeployment)
	if slot := callSlotOf(ctx); slot != nil && log != nil {
		slot.at = at
	}
	return azureCall{client: c, log: log, at: at, started: started}
}

// end records that the call ended now with err on ctx, its caller's context, and header, the
// headers of Azure's answer.
func (call azureCall) end(ctx context.Context, err error, header http.Header) {
	ended := call.client.activity.end()
	if call.log != nil {
		headers, others := callHeadersOf(header)
		call.log.end(call.at, ended.Sub(call.started), callOutcome(ctx, err), headers, others)
	}
}

// callOutcome is the outcome of a call that answered err on ctx, its caller's context: timed_out
// where a deadline ended it, ctx's or the client's own while ctx was live (timedOut).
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
