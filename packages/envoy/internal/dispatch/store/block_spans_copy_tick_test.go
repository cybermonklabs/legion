package store_test

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const copyTicksBound = 100

func init() {
	store.CopyBlockTextsToTheEnd = func(t *testing.T, s *store.Store) {
		t.Helper()
		ctx := context.Background()
		service := docs.New(docs.Deps{Store: s, Origins: text.NewOrigins("https://dispatch.example")})
		defer func() {
			if err := service.Shutdown(ctx); err != nil {
				t.Errorf("shut the document service down: %v", err)
			}
		}()
		var cursors docs.BlockIndexCursors
		for range copyTicksBound {
			tick, err := service.ReconcileBlockIndex(ctx, cursors, nil)
			if err != nil {
				t.Fatalf("block index tick: %v", err)
			}
			cursors = tick.Cursor
			if copied := tick.BlockTexts; copied.LeftToCopy == 0 && !copied.Sweeping && !copied.Verifying {
				return
			}
		}
		t.Fatalf("the block texts copy did not end in %d ticks", copyTicksBound)
	}
}
