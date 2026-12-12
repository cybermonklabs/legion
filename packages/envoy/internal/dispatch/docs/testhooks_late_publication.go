package docs

import "context"

type versionPublicationForTest struct{}

// StampLateReferencesWithVersionEventForTest makes a late pass use the indexed version's
// event as its publication position. It leaves the pass's event, rows and tuple causes intact.
func StampLateReferencesWithVersionEventForTest(ctx context.Context) context.Context {
	return context.WithValue(ctx, versionPublicationForTest{}, true)
}
