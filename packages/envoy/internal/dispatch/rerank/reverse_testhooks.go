//go:build testhooks

package rerank

import "context"

// Reverse is a Reranker for tests: it puts the inputs in the reverse order.
type Reverse struct{}

func (Reverse) Identity() string { return "reverse" }

func (Reverse) Rerank(_ context.Context, _ string, in []Input) ([]int, error) {
	order := make([]int, len(in))
	for i := range order {
		order[i] = len(order) - 1 - i
	}
	return order, nil
}
