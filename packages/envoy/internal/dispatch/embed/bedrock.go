package embed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/retry"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/smithy-go/logging"

	"github.com/sjawhar/envoy/awsbody"
	"github.com/sjawhar/envoy/internal/dispatch/files"
)

const (
	// BedrockModel is the Bedrock model a BedrockClient calls unless WithModel says otherwise:
	// Cohere Embed v4 through the US cross-region inference profile - the exact model and region
	// LEGION-386's benchmark measured (searchbench-results.md, linear-parity-plan.md "Who we
	// call") - reached through the AWS SDK's default credential chain (Dispatch's task role in
	// production, the devbox's instance role locally) and bedrock:InvokeModel, never Cohere's own
	// API, a shared API key, a hand-seeded secret or a one-off admin apply. It is also the identity
	// every Bedrock vector already stored carries, so a deployment that keeps Bedrock never re-embeds.
	BedrockModel = "us.cohere.embed-v4:0"
	// BedrockMaxBatchTexts is the most texts one Bedrock call sends: Cohere Embed v4's texts
	// input accepts up to 96, on Bedrock as through Cohere's own API.
	BedrockMaxBatchTexts             = 96
	bedrockBackgroundTokensPerMinute = 200_000
	bedrockMaxBatchBytes             = azureMaxBatchBytes
)

// BedrockClient calls Cohere Embed v4 on AWS Bedrock (InvokeModel).
type BedrockClient struct {
	bedrock  *bedrockruntime.Client
	model    string
	endpoint string
}

// BedrockOption configures a BedrockClient beyond its AWS configuration.
type BedrockOption func(*BedrockClient)

// WithModel overrides the Bedrock model id; a test points it at a fake endpoint's model id. The
// client's Identity follows it, so a vector records the model that actually embedded it.
func WithModel(model string) BedrockOption {
	return func(c *BedrockClient) { c.model = model }
}

// WithBaseEndpoint overrides Bedrock's regional endpoint; a test points it at a local server
// that stands in for Bedrock's InvokeModel API (the AWS SDK still signs every request against
// whatever credentials the client's config carries, which a test's static, fake credentials
// satisfy - nothing before Bedrock's own side verifies the signature).
func WithBaseEndpoint(url string) BedrockOption {
	return func(c *BedrockClient) { c.endpoint = url }
}

// NewBedrock loads the AWS SDK's default configuration (the environment, the shared config files,
// and the instance/task credential chain - nothing this package reads directly) and returns a
// BedrockClient. It returns an error if no region is configured - the one failure
// LoadDefaultConfig would otherwise accept silently and only fail on the first call - or if
// loading the configuration itself fails. Either is meaning search unavailable (LEGION-549's
// degraded mode): a caller logs it and runs with a nil Embedder, not a reason to refuse to boot -
// a CI job or a devbox with no AWS_REGION set must still start Dispatch and answer search,
// keyword-only.
func NewBedrock(ctx context.Context, opts ...BedrockOption) (*BedrockClient, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithLogger(logging.LoggerFunc(files.LogSDK)))
	if err != nil {
		return nil, fmt.Errorf("embed: load AWS configuration: %w", err)
	}
	if cfg.Region == "" {
		return nil, errors.New("embed: needs an AWS region: set AWS_REGION, or a region in the shared AWS config")
	}
	return NewBedrockWithConfig(cfg, opts...), nil
}

// NewBedrockWithConfig builds a BedrockClient directly from an already-loaded AWS configuration,
// skipping NewBedrock's region check and credential-chain loading - a test supplies its own
// static, fake credentials and WithBaseEndpoint rather than touching the real AWS SDK default
// chain. Its HTTP client goes through awsbody.Client, so an answered InvokeModel over HTTP/1.1 is
// not failed by smithy-go closing the request body before net/http has finished with it (package
// awsbody). Bedrock's own endpoint answered over HTTP/2, which that failure does not reach; a
// stand-in over plain HTTP, as the queue's tests use, is HTTP/1.1.
func NewBedrockWithConfig(cfg aws.Config, opts ...BedrockOption) *BedrockClient {
	c := &BedrockClient{model: BedrockModel}
	for _, opt := range opts {
		opt(c)
	}
	c.bedrock = bedrockruntime.NewFromConfig(cfg, func(o *bedrockruntime.Options) {
		if c.endpoint != "" {
			o.BaseEndpoint = aws.String(c.endpoint)
		}
		o.HTTPClient = awsbody.Client(o.HTTPClient)
	})
	return c
}

// Identity is the Bedrock model id this client calls: BedrockModel unless WithModel overrode it.
func (c *BedrockClient) Identity() string { return c.model }

// Limits reports Bedrock's batch limit, the background share of the account's quota and the byte
// budget each background call keeps to (bedrockMaxBatchBytes).
func (c *BedrockClient) Limits() Limits {
	return Limits{
		MaxBatchTexts:             BedrockMaxBatchTexts,
		MaxBatchBytes:             bedrockMaxBatchBytes,
		BackgroundTokensPerMinute: bedrockBackgroundTokensPerMinute,
	}
}

type bedrockEmbedRequest struct {
	InputType       InputType `json:"input_type"`
	Texts           []string  `json:"texts"`
	EmbeddingTypes  []string  `json:"embedding_types"`
	OutputDimension int       `json:"output_dimension"`
}

type bedrockEmbedResponse struct {
	Embeddings struct {
		Float [][]float32 `json:"float"`
	} `json:"embeddings"`
}

// Embed calls Bedrock once for up to BedrockMaxBatchTexts texts; a caller with more batches it
// itself (embedqueue does, one batch at a time). A throttle comes back marked for IsThrottled, and
// an outage code (bedrockOutageErrorCodes) or a call that ran out of time while ctx was live
// (timedOut: the AWS SDK's HTTP client's own timeout) for IsOutage. It sets no time bound of its
// own: its caller bounds the call through ctx (embedqueue's callBound, search's
// searchEmbedTimeout).
func (c *BedrockClient) Embed(ctx context.Context, texts []string, inputType InputType) ([][]float32, error) {
	bounded, err := boundBatch(texts, BedrockMaxBatchTexts)
	if err != nil || bounded == nil {
		return nil, err
	}
	body, err := json.Marshal(bedrockEmbedRequest{
		InputType:       inputType,
		Texts:           bounded,
		EmbeddingTypes:  []string{"float"},
		OutputDimension: Dimension,
	})
	if err != nil {
		return nil, fmt.Errorf("embed: encode request: %w", err)
	}
	contentType := aws.String("application/json")
	out, err := c.bedrock.InvokeModel(ctx, &bedrockruntime.InvokeModelInput{
		ModelId:     aws.String(c.model),
		Body:        body,
		ContentType: contentType,
		Accept:      contentType,
	})
	if err != nil {
		err = fmt.Errorf("embed: bedrock invoke model: %w", err)
		switch {
		case bedrockThrottled(err):
			return nil, &throttleError{err: err}
		case bedrockOutage(err), timedOut(ctx, err):
			return nil, &outageError{err: err}
		}
		return nil, err
	}
	var decoded bedrockEmbedResponse
	if err := json.Unmarshal(out.Body, &decoded); err != nil {
		return nil, fmt.Errorf("embed: decode response: %w", err)
	}
	if len(decoded.Embeddings.Float) != len(texts) {
		return nil, fmt.Errorf("embed: bedrock returned %d embeddings for %d texts", len(decoded.Embeddings.Float), len(texts))
	}
	return decoded.Embeddings.Float, nil
}

var bedrockThrottleErrorCodes = func() map[string]struct{} {
	codes := make(map[string]struct{}, len(retry.DefaultThrottleErrorCodes)+2)
	for code := range retry.DefaultThrottleErrorCodes {
		codes[code] = struct{}{}
	}
	codes["ServiceUnavailableException"] = struct{}{}
	codes["ModelNotReadyException"] = struct{}{}
	return codes
}()

var bedrockThrottles = retry.IsErrorThrottles{retry.ThrottleErrorCode{Codes: bedrockThrottleErrorCodes}}

func bedrockThrottled(err error) bool {
	return bedrockThrottles.IsErrorThrottle(err) == aws.TrueTernary
}

var bedrockOutageErrorCodes = map[string]struct{}{"ModelTimeoutException": {}, "InternalServerException": {}}

func bedrockOutage(err error) bool {
	var coded interface{ ErrorCode() string }
	if !errors.As(err, &coded) {
		return false
	}
	_, ok := bedrockOutageErrorCodes[coded.ErrorCode()]
	return ok
}
