package sqltest

import (
	"context"
	"math"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type FakeEmbedder struct {
	Vectors          map[string][]float32
	Err              error
	ErrFor           map[embed.InputType]error
	HoldDocuments    atomic.Bool
	DocumentsHeld    chan struct{}
	ReleaseDocuments chan struct{}
	Holding          atomic.Int32

	CallsMu sync.Mutex
	Calls   int
}

func (f *FakeEmbedder) Embed(ctx context.Context, texts []string, inputType embed.InputType) ([][]float32, error) {
	f.CallsMu.Lock()
	f.Calls++
	f.CallsMu.Unlock()
	if inputType == embed.InputDocument && f.HoldDocuments.Load() {
		f.Holding.Add(1)
		select {
		case f.DocumentsHeld <- struct{}{}:
		default:
		}
		select {
		case <-f.ReleaseDocuments:
		case <-ctx.Done():
		}
		f.Holding.Add(-1)
	}
	err := f.Err
	if e, ok := f.ErrFor[inputType]; ok {
		err = e
	}
	if err != nil {
		return nil, err
	}
	out := make([][]float32, len(texts))
	for i, text := range texts {
		if v, ok := f.Vectors[text]; ok {
			out[i] = v
		} else {
			out[i] = DefaultVector()
		}
	}
	return out, nil
}

// Identity and Limits are Bedrock's: the identity embedqueue records today for the vectors these
// tests embed.
func (f *FakeEmbedder) Identity() string     { return embed.BedrockModel }

func (f *FakeEmbedder) Limits() embed.Limits { return new(embed.BedrockClient).Limits() }

func AngledVector(similarity float64, axis int) []float32 {
	v := make([]float32, embed.Dimension)
	v[0] = float32(similarity)
	v[axis] = float32(math.Sqrt(1 - similarity*similarity))
	return v
}

func QueryVector() []float32 { return AngledVector(1, 1) }

func DefaultVector() []float32 { return AngledVector(0, 1) }

func RecordEmbeddingProjectKeyFill(t *testing.T, database *store.Store, done bool) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		"update embeddings_project_key_backfill set done = $1", done); err != nil {
		t.Fatalf("record the embeddings project_key fill as done=%v: %v", done, err)
	}
}
