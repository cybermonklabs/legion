//go:build testhooks

package docs

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

//nolint:paralleltest // it stages a block in pmdoc's schema manifest for the whole process (pmdoc.UseStagedBlockForTest).
func TestARebuildFromAVersionHoldingAnElementThisBuildCannotCreateRestoresIt(t *testing.T) {
	restore, err := pmdoc.UseStagedBlockForTest("future", false)
	if err != nil {
		t.Fatalf("stage the future block as not creatable: %v", err)
	}
	testcleanup.Add(t, restore)
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	staged := "before\n\n:::future{#future-1}\nBody.\n:::\n"
	service := storeLatestVersion(t, database, artifactID, staged)
	if _, _, err := rebuildDocument(t, service, artifactID, nil); err != nil {
		t.Fatalf("rebuild from a version holding an element this build cannot create: %v", err)
	}
	if text, err := service.Text(context.Background(), artifactID); err != nil || text != staged {
		t.Fatalf("the rebuilt document reads %q (%v), want the version's %q", text, err, staged)
	}
}
