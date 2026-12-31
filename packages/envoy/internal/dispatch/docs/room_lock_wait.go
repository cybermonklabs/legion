package docs

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roomwork"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (r *roomReread) underLock(ctx context.Context, lock func(ctx context.Context, tx pgx.Tx) error, held func(tx pgx.Tx) error) error {
	return roomwork.Wait(ctx, func() error {
		tx, err := r.service.store.Pool.BeginInTurn(store.WithoutTurnRequest(ctx), lock)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		return held(tx)
	})
}

func (s *Service) waitRoomSettlement(ctx context.Context, room string) error {
	return s.roomReread.underLock(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return lockDocumentRoom(ctx, tx, room)
	}, func(pgx.Tx) error { return nil })
}
