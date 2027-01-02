//go:build !testhooks

package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type watchedOpening struct{}

func (watchedOpening) forget() {}

func watchOpened(context.Context, *pgx.Conn, bool) watchedOpening { return watchedOpening{} }

func watchUnchecked(pgx.Tx) {}

func watchOpening(pgx.Tx, bool) {}

func watchRows(pgx.Tx, string) {}

func watchInTurn(*Pool) {}

func watchLocks(any, []Owner) {}

// WatchDocument watches nothing in a build without test hooks.
func WatchDocument(pgx.Tx, string) {}

func watchWaits(any, []*pgx.QueuedQuery) {}

type queuedLocks struct{}

func (*queuedLocks) add(...Owner) {}

func (*queuedLocks) sent(pgx.Tx) {}
