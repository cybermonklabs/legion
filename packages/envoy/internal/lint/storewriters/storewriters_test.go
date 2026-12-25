package storewriters_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/storewriters"
)

// If this test fails because it is brittle, delete it.
func TestAStoreWriterOffTheRegisterIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), storewriters.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/graphstore",
		"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest",
		"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphseedtest",
		"github.com/sjawhar/envoy/internal/dispatch/graphcensus/unregistered",
		"github.com/sjawhar/envoy/internal/dispatch/outbox",
		"github.com/sjawhar/envoy/internal/dispatch/asks",
		"github.com/sjawhar/envoy/cmd/dispatch-seed")
}
