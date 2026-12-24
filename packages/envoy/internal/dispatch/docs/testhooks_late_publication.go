//go:build testhooks

package docs

import "context"

// StampLateReferencesWithVersionEventForTest makes a late pass use the indexed version's
// event as its publication position. It leaves the pass's event, rows and tuple causes intact.
func StampLateReferencesWithVersionEventForTest(ctx context.Context) context.Context {
	return context.WithValue(ctx, versionPublicationForTest{}, true)
}

type versionPublicationForTest struct{}

func stampsVersionEvent(ctx context.Context) bool {
	control, _ := ctx.Value(versionPublicationForTest{}).(bool)
	return control
}
