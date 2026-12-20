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

// Settle reads the rooms, fails one and reserves a live write.
func (s *Service) Settle(ctx context.Context) {
	_ = s.documentRooms(ctx)
	s.failRoomLocked(ctx)
	s.releaseConditionalEdit(ctx)
	_ = (&LiveWriteReservation{pool: s.pool}).flushAndReserve(ctx)
}

func (s *Service) runGuardMoves(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *Service) rebuildAhead(ctx context.Context) { _ = s.pool.Begin(ctx) }

func (s *Service) runSupersededDeletes(ctx context.Context) { _ = s.pool.Begin(ctx) }

// LiveWriteReservation is a live document write's slot.
type LiveWriteReservation struct{ pool *store.Pool }

func (r *LiveWriteReservation) flushAndReserve(ctx context.Context) error { return r.pool.Begin(ctx) }
