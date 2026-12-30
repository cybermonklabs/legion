//go:build !testhooks

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

var observerStatements []string

type requestObservation struct{}

func newRequestObservation() requestObservation { return requestObservation{} }

func (requestObservation) observed(tx pgx.Tx, _ *viewerSettings) pgx.Tx { return tx }

func (requestObservation) observer(*viewerSettings, *txRole) txObserver { return txObserver{} }

type txObserver struct{}

func (txObserver) see(context.Context, string, []any) {}

func (txObserver) seeBatch(context.Context, *pgx.Batch) {}

func seenBatch(_ context.Context, _ pgx.Tx, batch *pgx.Batch) *pgx.Batch { return batch }

func (requestObservation) observeBatch(context.Context, *viewerSettings, []*pgx.QueuedQuery) {}

// NoteMountedRoute does nothing: only a build with the test hooks has an observer of mounted routes.
func NoteMountedRoute(string) {}

func observeRequestViewer(context.Context, Queryer, string) error { return nil }

func observeViewedBatch(context.Context, string) ([]*pgx.QueuedQuery, func(pgx.BatchResults) error) {
	return nil, func(pgx.BatchResults) error { return nil }
}
