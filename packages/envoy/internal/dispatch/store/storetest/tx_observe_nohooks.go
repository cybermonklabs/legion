//go:build !testhooks

package storetest

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// InnerConn answers tx.Conn(): the production build's store has no way to reach the connection a
// store transaction hides (store.InnerConnForTest is the testhooks build's alone), so a store
// transaction refuses it here as it refuses any caller, with a panic that names the tag.
func InnerConn(tx pgx.Tx) *pgx.Conn {
	defer needsTestHooks("InnerConn")
	return tx.Conn()
}

// CopyFromText copies through tx.Conn() unrecorded: the production build's store records no
// fixture's COPY (store.CopyFromTextForTest is the testhooks build's alone), and a store
// transaction refuses it with a panic that names the tag.
func CopyFromText(ctx context.Context, tx pgx.Tx, source io.Reader, sql string) (pgconn.CommandTag, error) {
	defer needsTestHooks("CopyFromText")
	return tx.Conn().PgConn().CopyFrom(ctx, source, sql)
}

// needsTestHooks turns a store transaction's refusal of Conn (store.RefusedMethodError) into a
// panic that names the build whose helper reaches the connection, so an untagged go test says how
// to run it. Any other panic, a refusal at a cut among them, goes on as it was.
func needsTestHooks(helper string) {
	refused := recover()
	if err, ok := refused.(error); ok && errors.As(err, new(*store.RefusedMethodError)) {
		panic(fmt.Sprintf("storetest.%s reaches a store transaction's connection only in the testhooks build: run the test with -tags testhooks (%v)", helper, err))
	}
	if refused != nil {
		panic(refused)
	}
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
