// Package indexupkeep rebuilds the HNSW indexes of the tables its setting names and cleans them up.
package indexupkeep

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type Options struct {
	Store       *store.Store
	Gauge       dbgauge.Gauge
	GaugeConfig string
	Config      Config
	Logger      *slog.Logger
}

type Upkeep struct {
	base *pgx.ConnConfig
	slot chan struct{}
}

var ErrNotBuilt = errors.New("not built")

func New(o Options) (*Upkeep, error) {
	if o.Store == nil {
		return &Upkeep{}, nil
	}
	return &Upkeep{base: o.Store.Pool.Config().ConnConfig, slot: make(chan struct{}, 1)}, nil
}

func (u *Upkeep) dial(ctx context.Context, application string, notice func(*pgconn.Notice)) (*pgx.Conn, error) {
	return pgx.ConnectConfig(ctx, u.base)
}

func (u *Upkeep) cleanupVacuumBound() time.Duration { return 0 }

func setCleanupVacuumSession(ctx context.Context, conn *pgx.Conn, bound time.Duration) error {
	return nil
}
