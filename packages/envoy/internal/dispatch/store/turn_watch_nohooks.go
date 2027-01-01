//go:build !testhooks

package store

import (
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func watchOpened(*pgconn.PgConn) (forget func()) { return nil }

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
