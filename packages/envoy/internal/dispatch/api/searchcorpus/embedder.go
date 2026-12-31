package searchcorpus

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
)

// Embedder is the embedder of the builder's servers: it answers each text the vector the api
// package's tests' fakeEmbedder answers a text it was given no vector for, under Bedrock's
// identity and limits, which embedqueue records for those tests' vectors.
type Embedder struct{}

func (Embedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index := range texts {
		vector := make([]float32, embed.Dimension)
		vector[1] = 1
		out[index] = vector
	}
	return out, nil
}

func (Embedder) Identity() string     { return embed.BedrockModel }
func (Embedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }
