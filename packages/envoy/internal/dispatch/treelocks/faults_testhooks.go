//go:build testhooks

package treelocks

import (
	"context"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
)

type sharedTreesKey struct{}

// WithTreeShared makes a write under the context it answers take the tree of issue shared where the
// write asks for it exclusive, so a test can show what the exclusive lock prevents.
func WithTreeShared(ctx context.Context, issue string) context.Context {
	before, _ := ctx.Value(sharedTreesKey{}).([]string)
	return context.WithValue(ctx, sharedTreesKey{}, append(slices.Clone(before), issue))
}

func modeUnderFault(ctx context.Context, issue string, mode advisorystore.Mode) advisorystore.Mode {
	if faulty, _ := ctx.Value(sharedTreesKey{}).([]string); slices.Contains(faulty, issue) {
		return advisorystore.Shared
	}
	return mode
}
