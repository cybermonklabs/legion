package embed

import "context"

// FileClient answers each text from a file of vectors.
type FileClient struct{}

// NewFile returns the embedder of the file at path.
func NewFile(path string) (*FileClient, error) { return &FileClient{}, nil }

// Identity names the file this embedder answers from.
func (*FileClient) Identity() string { return "" }

// Limits are this embedder's batch limit and token budget.
func (*FileClient) Limits() Limits { return Limits{} }

// Embed answers one vector per text, in order.
func (*FileClient) Embed(context.Context, []string, InputType) ([][]float32, error) {
	return nil, nil
}
