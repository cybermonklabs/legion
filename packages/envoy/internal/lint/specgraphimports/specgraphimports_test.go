package specgraphimports_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/specgraphimports"
)

// If this test fails because it is brittle, delete it.
func TestAnImportThatReachesAStoreIsReported(t *testing.T) {
	t.Parallel()
	analysistest.Run(t, analysistest.TestData(), specgraphimports.Analyzer,
		"github.com/sjawhar/envoy/internal/dispatch/specgraph",
		"github.com/sjawhar/envoy/internal/dispatch/specgraph/middle",
		"github.com/sjawhar/envoy/internal/dispatch/store",
		"github.com/sjawhar/envoy/internal/dispatch/store/storetest",
		"github.com/sjawhar/envoy/internal/dispatch/storefront",
		"github.com/sjawhar/envoy/cmd/specgraphcheck",
		"github.com/jackc/pgx/v5")
}
