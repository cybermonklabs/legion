//go:build !testhooks

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

func watchOpened(_ context.Context, tx pgx.Tx, _ pgx.TxOptions) pgx.Tx { return tx }

func unwatched(tx pgx.Tx) pgx.Tx { return tx }

func watchOpening(pgx.Tx, bool) {}

func watchInTurn(*Pool) {}

func watchLocks(any, []Owner) {}

func watchWaits(any, []*pgx.QueuedQuery) {}

type queuedLocks struct{}

func (*queuedLocks) add(...Owner) {}

func (*queuedLocks) sent(pgx.Tx) {}
