// Package docs is the document service, whose documentRooms no longer takes its SQL from its
// callers and whose releaseConditionalEdit is gone.
package docs

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Service struct{ pool *store.Pool }

func (s *Service) documentRooms(ctx context.Context) error {
	return s.pool.Query(ctx, "select id from rooms")
}

func (s *Service) failRoomLocked(ctx context.Context) {
	go func() { _ = s.pool.Begin(ctx) }()
}

// Settle reads the rooms and fails one.
func (s *Service) Settle(ctx context.Context) {
	_ = s.documentRooms(ctx)
	s.failRoomLocked(ctx)
}
