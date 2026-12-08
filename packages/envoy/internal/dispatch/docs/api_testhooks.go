//go:build testhooks

package docs

import "context"

// hookAPI is the part of API that only Dispatch's test hooks call: the crafted elements a hook
// writes into a live document (testhooks.go) and the quiesce between browser-test scenarios
// (Quiesce). The production build's hookAPI is empty.
type hookAPI interface {
	InjectSchemaInvalidForTest(ctx context.Context, artifactID string) error
	InjectUnknownElementForTest(ctx context.Context, artifactID string) error
	InjectEmptiedTaskForTest(ctx context.Context, artifactID string) error
	Quiesce(ctx context.Context) error
}
