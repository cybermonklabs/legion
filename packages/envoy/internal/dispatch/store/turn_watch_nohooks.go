//go:build !testhooks

package store

import "github.com/jackc/pgx/v5"

func watchOpened(tx pgx.Tx) pgx.Tx { return tx }

func unwatched(tx pgx.Tx) pgx.Tx { return tx }

func watchOpening(pgx.Tx, bool) {}

func watchInTurn(*Pool) {}

func watchLocks(any, []Owner) {}

// WatchDocument watches nothing in a build without test hooks.
func WatchDocument(pgx.Tx, string) {}

func watchWaits(any, []*pgx.QueuedQuery) {}

type queuedLocks struct{}

func (*queuedLocks) add(...Owner) {}

func (*queuedLocks) sent(pgx.Tx) {}
