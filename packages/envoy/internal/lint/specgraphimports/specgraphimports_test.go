package specgraphimports_test

import (
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/specgraphimports"
)

// An import of a non-test file of specgraph that reaches a refused package is reported, naming
// what it brings in: a package below api directly, graphstore (blank) with the pgx package it
// imports, and a package that is none of them but imports a package below store (the plant's
// shape, a reach through the closure); the standard library, a package that reaches none, a path
// that only starts like store or api, and a test file's import of pgx are not. Each package but a
// main package exports the refused packages it reaches as its fact; a main package that reaches
// store exports none.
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
