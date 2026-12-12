//go:build testhooks

package docs

import "context"

type versionPublicationForTest struct{}

// StampLateReferencesWithVersionEventForTest makes a late pass use the indexed version's
// event as its publication position. It leaves the pass's event, rows and tuple causes intact.
func StampLateReferencesWithVersionEventForTest(ctx context.Context) context.Context {
	return context.WithValue(ctx, versionPublicationForTest{}, true)
}

// latePublicationStamped reports whether a test forces the indexed version's event as the
// publication position. The production twin always answers false.
func latePublicationStamped(ctx context.Context) bool {
	stamped, _ := ctx.Value(versionPublicationForTest{}).(bool)
	return stamped
}
