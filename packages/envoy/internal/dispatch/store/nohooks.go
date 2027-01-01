//go:build !testhooks

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var observerStatements []string

func observeRequestViewer(context.Context, Queryer, string) error { return nil }

func observeViewedBatch(context.Context, string) ([]*pgx.QueuedQuery, func(pgx.BatchResults) error) {
	return nil, func(pgx.BatchResults) error { return nil }
}

type openHooks struct{}

func (openHooks) sizes(sizes effectivePoolSizes) (effectivePoolSizes, error) { return sizes, nil }

func (openHooks) configure(*pgxpool.Config) {}
