package docs

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestATextInBothSpellingsIsTheSameDocument(t *testing.T) {
	t.Parallel()
	const (
		bare          = "First [one] paragraph.\n\nSecond [two] paragraph.\n\nThird paragraph.\n"
		bothSpellings = "First \\[one] paragraph.\n\nSecond [two] paragraph.\n\nThird paragraph.\n"
	)
	for name, writer := range map[string]int{"the editor wrote last": doctext.EditorWriter, "the Go code wrote last": pmdoc.RendererVersion} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, bare)
			settleCurrentGeneration(t, service, artifactID)
			approved := respellLatestVersion(t, service.store, artifactID, bothSpellings, writer)
			approveStoredVersion(t, service.store, artifactID, approved, "alice")

			editLiveTree(t, service, artifactID, replaceRun("Third paragraph", "Third paragraph, typed"))
			editLiveTree(t, service, artifactID, replaceRun("Third paragraph, typed", "Third paragraph"))
			settleCurrentGeneration(t, service, artifactID)
			if stored := latestVersionMarkdown(t, service, artifactID); stored != bothSpellings {
				t.Errorf("an edit typed and undone left the latest version at %q, want it as it was stored", stored)
			}
			requireApprovedAt(t, service, artifactID, approved)

			editLiveTree(t, service, artifactID, replaceRun("Third paragraph", "Third paragraph, edited"))
			settleCurrentGeneration(t, service, artifactID)
			if latest := latestVersionNumber(t, service, artifactID); latest != approved+1 {
				t.Errorf("settling an edit that stays left the document at version %d, want %d", latest, approved+1)
			}
		})
	}
}
