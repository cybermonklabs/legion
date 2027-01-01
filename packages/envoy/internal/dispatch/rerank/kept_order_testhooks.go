//go:build testhooks

package rerank

import "context"

// KeptOrder is a Reranker for tests: it keeps the inputs in their order.
type KeptOrder struct{}

func (KeptOrder) Identity() string { return "kept-order" }

func (KeptOrder) Rerank(_ context.Context, _ string, in []Input) ([]int, error) {
	order := make([]int, len(in))
	for i := range order {
		order[i] = i
	}
	return order, nil
}
