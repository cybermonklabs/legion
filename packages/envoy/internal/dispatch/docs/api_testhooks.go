//go:build testhooks

package docs

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type hookAPI interface {
	InjectSchemaInvalidForTest(ctx context.Context, artifactID string) error
	InjectUnknownElementForTest(ctx context.Context, artifactID string) error
	InjectEmptiedTaskForTest(ctx context.Context, artifactID string) error
	SeedStoredVersionForTest(ctx context.Context, artifactID, markdown string, tree []byte, progress SeedTaskProgress) (model.Version, error)
	Quiesce(ctx context.Context) error
}
