//go:build testhooks

package searchkit

import (
	apicontext "context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func RelatedEmbeddingDoneForTest(v *RelatedEmbedding) chan struct{} { return v.done }

func RelatedEmbeddingErrForTest(v *RelatedEmbedding) error { return v.err }

var ServerRetryRecordForTest = func(s *core.Server, request apicontext.Context, err error, write func(apicontext.Context) error, message string, attrs ...any) {
	Of(s).RetryRecord(request, err, write, message, attrs...)
}

var ServerStartRelatedEmbeddingForTest = func(s *core.Server, ctx apicontext.Context, text string) *RelatedEmbedding {
	return Of(s).StartRelatedEmbedding(ctx, text)
}

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
