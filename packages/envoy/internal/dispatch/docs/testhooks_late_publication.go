//go:build testhooks

package docs

import "context"

func StampLateReferencesWithVersionEventForTest(ctx context.Context) context.Context {
	return context.WithValue(ctx, versionPublicationForTest{}, true)
}

type versionPublicationForTest struct{}

func stampsVersionEvent(ctx context.Context) bool {
	control, _ := ctx.Value(versionPublicationForTest{}).(bool)
	return control
}
