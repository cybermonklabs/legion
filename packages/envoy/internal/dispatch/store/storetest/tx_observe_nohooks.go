//go:build !testhooks

package storetest

import (
	"context"
	"errors"
	"io"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// InnerConn answers tx.Conn(): the production build's store has no way to reach the connection a
// store transaction hides (store.InnerConnForTest is the testhooks build's alone), so a store
// transaction refuses it here as it refuses any caller.
func InnerConn(tx pgx.Tx) *pgx.Conn { return tx.Conn() }

// CopyFromText copies through tx.Conn() unrecorded: the production build's store records no
// fixture's COPY (store.CopyFromTextForTest is the testhooks build's alone).
func CopyFromText(ctx context.Context, tx pgx.Tx, source io.Reader, sql string) (pgconn.CommandTag, error) {
	return tx.Conn().PgConn().CopyFrom(ctx, source, sql)
}

// SerializationFailure arms nothing and answers why: the production build's store has no conflict
// fault to arm (store.Attempt.SetConflictFault is the testhooks build's alone).
func SerializationFailure(context.Context, interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}) error {
	return errors.New("storetest: a serialization failure is armed through the store's conflict fault, which only the testhooks build holds")
}

// observeTransactions installs nothing, and its finisher answers the test binary's code as it is:
// the production build's store takes no commit oracle and no statement census.
func observeTransactions() func(int) int { return func(code int) int { return code } }
