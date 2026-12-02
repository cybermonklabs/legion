//go:build testhooks

package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A stored task item can pass the tree validator while the renderer rejects it: a checked task
// whose empty first paragraph precedes a heading has no markdown representation the browser reads
// back as a task. It remains repairable instead of failing room creation.
func TestStoredRenderOnlySchemaViolationLoadsForRepair(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "")
	if err := AppendRenderOnlySchemaViolationForTest(context.Background(), database, artifactID); err != nil {
		t.Fatal(err)
	}
	service := newSchemaRepairService(database)
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), service); err != nil {
			t.Errorf("shutdown render-only service: %v", err)
		}
	})
	for _, read := range []struct {
		name string
		read func() error
	}{
		{"text", func() error {
			_, err := service.Text(context.Background(), artifactID)
			return err
		}},
		{"text with token", func() error {
			_, _, err := service.TextWithToken(context.Background(), artifactID)
			return err
		}},
		{"text with blocks", func() error {
			_, _, err := service.TextWithBlocks(context.Background(), artifactID)
			return err
		}},
		{"blocks", func() error {
			_, err := service.Blocks(context.Background(), artifactID)
			return err
		}},
	} {
		// One after another: the reads share one service, and each reads that nothing was cached.
		t.Run("cold/"+read.name, func(t *testing.T) {
			if err := read.read(); !errors.Is(err, ErrDocOutsideSchema) {
				t.Fatalf("cold read render-only violation: %v, want ErrDocOutsideSchema", err)
			}
			if cacheHas(service, artifactID) {
				t.Fatal("a document the renderer refuses was cached")
			}
			if service.srv.GetDoc(artifactID) != nil {
				t.Fatal("a cold schema read loaded the document room")
			}
		})
	}
	if _, err := service.BlockPath(context.Background(), artifactID, "absent"); !errors.Is(err, pmdoc.ErrTargetNotFound) {
		t.Fatalf("cold path for absent block: %v, want ErrTargetNotFound", err)
	}
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load render-only violation for repair: %v", err)
	}
	if _, _, err := service.TextWithBlocks(context.Background(), artifactID); !errors.Is(err, ErrDocOutsideSchema) {
		t.Fatalf("read render-only violation: %v, want ErrDocOutsideSchema", err)
	}
}
