package docs

import "context"

type versionPublicationForTest struct{}

func StampLateReferencesWithVersionEventForTest(ctx context.Context) context.Context {
	return context.WithValue(ctx, versionPublicationForTest{}, true)
}
