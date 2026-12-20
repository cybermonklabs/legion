// Package docs is the document service, whose documentRooms no longer takes its SQL from its
// callers.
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

func (s *Service) releaseConditionalEdit(ctx context.Context) {
	_ = s.pool.Exec(ctx, "update edit_queue set count = count - 1")
}

type PgVersioned struct{ pool *store.Pool }

func (p *PgVersioned) RaiseReadFloor(ctx context.Context) {
	_ = p.pool.Exec(ctx, "insert into document_read_floors (artifact_id, read_version) values ($1, $2)")
}

// Settle reads the rooms and fails one.
func (s *Service) Settle(ctx context.Context) {
	_ = s.documentRooms(ctx)
	s.failRoomLocked(ctx)
	s.releaseConditionalEdit(ctx)
}
