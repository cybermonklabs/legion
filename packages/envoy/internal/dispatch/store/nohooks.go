//go:build !testhooks

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

var observerStatements []string

type requestObservation struct{}

func newRequestObservation() requestObservation { return requestObservation{} }

func (requestObservation) observed(tx pgx.Tx, _ *txRole) pgx.Tx { return tx }

func (requestObservation) observeBatch(context.Context, *viewerSettings, []*pgx.QueuedQuery) {}

func unobserved(tx pgx.Tx) pgx.Tx { return tx }

func observeUnnamed(context.Context, pgx.Tx, *pgx.Batch) {}

// NoteMountedRoute does nothing: only a build with the test hooks has an observer of mounted routes.
func NoteMountedRoute(string) {}

func observeRequestViewer(context.Context, Queryer, string) error { return nil }

func observeViewedBatch(context.Context, string) ([]*pgx.QueuedQuery, func(pgx.BatchResults) error) {
	return nil, func(pgx.BatchResults) error { return nil }
}
