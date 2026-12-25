package graphcensus_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const copyTicksBound = 100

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
