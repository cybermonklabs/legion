//go:build testhooks

package docs

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

func storeLatestVersion(t *testing.T, database *store.Store, artifactID, markdown string) *Service {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `update artifact_versions set markdown = $2 where artifact_id = $1`, artifactID, markdown); err != nil {
		t.Fatalf("store the latest version: %v", err)
	}
	service := New(Deps{Store: database, Persistence: &rebuildCaptureStore{VersionedStore: NewPgVersioned(database), invalid: true}})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	return service
}

// If this test fails because it is brittle, delete it.
func TestARebuildFromAVersionHoldingNewerContentIsRefusedAsNewerContent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before\n")
	newer := "before\n\n:::" + UnknownElementForTest + "{#newer-1}\nWritten by a newer build.\n:::\n"
	service := storeLatestVersion(t, database, artifactID, newer)
	_, _, err := rebuildDocument(t, service, artifactID, nil)
	if !errors.Is(err, ErrDocNewerContent) || errors.Is(err, ErrInvalidMarkdown) {
		t.Fatalf("rebuild from a version holding newer content: %v, want ErrDocNewerContent and not ErrInvalidMarkdown", err)
	}
	if !strings.Contains(err.Error(), UnknownElementForTest) {
		t.Errorf("the refusal %q does not name the element %q", err, UnknownElementForTest)
	}
}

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
