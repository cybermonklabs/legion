package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/processes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type identityDB interface {
	duty.Holds
	store.Queryer
}

func activeIdentity(ctx context.Context, pool identityDB, own string) (string, error) {
	for range 3 {
		var active string
		err := pool.QueryRow(ctx, `select identity from embedder_active`).Scan(&active)
		if errors.Is(err, pgx.ErrNoRows) {
			if _, err := pool.Exec(ctx, `insert into embedder_active (identity) values ($1) on conflict (one) do nothing`, own); err != nil {
				return "", fmt.Errorf("record the active embedder identity: %w", err)
			}
			continue
		}
		if err != nil {
			return "", fmt.Errorf("read the active embedder identity: %w", err)
		}
		live, err := processes.Live(ctx, pool)
		if err != nil {
			return "", err
		}
		successor := ""
		for _, process := range live {
			if process.EmbedderIdentity == active {
				return active, nil
			}
			if successor == "" && process.EmbedderIdentity != "" {
				successor = process.EmbedderIdentity
			}
		}
		if successor == "" {
			successor = own
		}
		if successor == active {
			return active, nil
		}
		tag, err := pool.Exec(ctx, `update embedder_active set identity = $2, since = now() where identity = $1`, active, successor)
		if err != nil {
			return "", fmt.Errorf("change the active embedder identity: %w", err)
		}
		if tag.RowsAffected() == 1 {
			slog.Info("dispatch embedqueue: the active embedder identity changed: no live server process carried the one before",
				"before", active, "active", successor)
			return successor, nil
		}
	}
	return "", errors.New("decide the active embedder identity: it changed under every read")
}

func (d Deps) embedderActive(ctx context.Context) (bool, string, error) {
	own := d.Embedder.Identity()
	active, err := activeIdentity(ctx, d.Store.Pool, own)
	if err != nil {
		return false, "", err
	}
	return active == own, active, nil
}
