//go:build testhooks

package graphcensus_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// copyTicksBound is the most ticks CopyBlockTextsToTheEnd runs before it fails the test.
const copyTicksBound = 100

// The copy arm that the block-history sizing tests run (graphcensus.CopyBlockTextsToTheEnd): the
// copy of docs' block-index reconciliation alone (docs.Service.CopyBlockTextsToTheEndForTest), on
// a document service of the test's own, until no document is owed and both of the copy's sweeps
// have ended. The fixture's documents are owed a block index the reconciliation's other arms would
// write again, so the copy runs alone.
func init() {
	graphcensus.CopyBlockTextsToTheEnd = func(t *testing.T, s *store.Store) {
		t.Helper()
		ctx := context.Background()
		service := docs.New(docs.Deps{Store: s, Origins: text.NewOrigins("https://dispatch.example")})
		defer func() {
			if err := service.Shutdown(ctx); err != nil {
				t.Errorf("shut the document service down: %v", err)
			}
		}()
		if err := service.CopyBlockTextsToTheEndForTest(ctx, copyTicksBound); err != nil {
			t.Fatalf("copy the block texts: %v", err)
		}
	}
}
