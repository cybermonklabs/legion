//go:build testhooks

package searchkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ServerRetryRecordForTest = func(s *core.Server, request context.Context, err error, write func(context.Context) error, message string, attrs ...any) {
	Of(s).RetryRecord(request, err, write, message, attrs...)
}

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
