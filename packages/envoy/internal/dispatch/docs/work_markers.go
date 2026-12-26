package docs

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func readWorkMarkers(ctx context.Context, q store.Queryer, read func(store.Queryer) error) error {
	switch q.(type) {
	case *pgxpool.Pool, *pgxpool.Conn:
		return read(q)
	default:
		return store.AsOwnerIn(ctx, q, store.OwnerMaintainsDocumentWork, read)
	}
}

func queueWorkMarker(b *store.WriteBatch, what, sql string, args ...any) {
	store.QueueAsOwner(b, store.OwnerMaintainsDocumentWork, func(b *store.WriteBatch) {
		b.Queue(what, sql, args...)
	})
}
