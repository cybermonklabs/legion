package refs

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func TestReferencesChangedKindsAreNotAuthorOnly(t *testing.T) {
	t.Parallel()
	admitted := graphstore.AuthorOnlyKinds()
	if len(admitted) == 0 {
		t.Fatal("graphstore.AuthorOnlyKinds() is empty: refs registry did not populate author-only kinds")
	}
	for _, kind := range countedKinds {
		if slices.Contains(admitted, kind) {
			t.Errorf("references_changed kind %q is in graphstore.AuthorOnlyKinds() (%v): event projection must look up references_changed even when every project is public instead of skipping under access.SeesEveryRow", kind, admitted)
		}
	}
}
