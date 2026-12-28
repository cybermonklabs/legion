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

	"github.com/cybermonklabs/legion/packages/envoy/awsbody"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
)

const (
	BedrockModel                     = "us.cohere.embed-v4:0"
	BedrockMaxBatchTexts             = 96
	bedrockBackgroundTokensPerMinute = 200_000
	bedrockMaxBatchBytes             = azureMaxBatchBytes
)

type BedrockClient struct {
	bedrock  *bedrockruntime.Client
	model    string
	endpoint string
}

type BedrockOption func(*BedrockClient)

func WithModel(model string) BedrockOption {
	return func(c *BedrockClient) { c.model = model }
}

func WithBaseEndpoint(url string) BedrockOption {
	return func(c *BedrockClient) { c.endpoint = url }
}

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

func (c *BedrockClient) Identity() string { return c.model }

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
