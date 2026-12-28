//go:build testhooks

package docs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type marginWriter func(ctx context.Context, s *Service, artifactID, markID string, record MarkRecord, actor model.Actor) error
