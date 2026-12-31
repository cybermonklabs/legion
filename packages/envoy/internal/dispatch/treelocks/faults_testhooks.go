//go:build testhooks

package treelocks

import (
	"context"
	"slices"
)

type sharedTreesKey struct{}

// WithTreeShared makes a write under the context it answers take the tree of issue shared where the
// write asks for it exclusive, so a test can show what the exclusive lock prevents.
func WithTreeShared(ctx context.Context, issue string) context.Context {
	before, _ := ctx.Value(sharedTreesKey{}).([]string)
	return context.WithValue(ctx, sharedTreesKey{}, append(slices.Clone(before), issue))
}

func sharedByFault(ctx context.Context, issue string) bool {
	faulty, _ := ctx.Value(sharedTreesKey{}).([]string)
	return slices.Contains(faulty, issue)
}
