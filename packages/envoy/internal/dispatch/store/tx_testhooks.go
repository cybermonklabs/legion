//go:build testhooks

package store

import (
	"context"
	"io"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

// testWriteOracle and testClassCensus are a test binary's commit oracle and statement census,
// which only storetest installs.
var (
	testWriteOracle txrecord.Oracle
	testClassCensus *txrecord.Census
)

// SetWriteOracleForTest installs the commit oracle. Only storetest's TestMain setup may call it.
func SetWriteOracleForTest(oracle txrecord.Oracle) { testWriteOracle = oracle }

// SetClassCensusForTest installs the statement census for the lifetime of a test binary.
func SetClassCensusForTest(c *txrecord.Census) { testClassCensus = c }

// writeOracle is the commit oracle storetest installed, or nil.
func writeOracle() txrecord.Oracle { return testWriteOracle }

// classCensus is the statement census storetest installed, or nil.
func classCensus() *txrecord.Census { return testClassCensus }

// InnerConnForTest gives a test fixture the connection hidden by the transaction type.
// Only tests and test helpers may call it. It deliberately does not unwrap a cut.
func InnerConnForTest(tx pgx.Tx) *pgx.Conn {
	if tx, ok := tx.(*classedTx); ok {
		return tx.InnerConnForTest()
	}
	return tx.Conn()
}

// InnerConnForTest serves test helpers that cannot import store.
func (t *classedTx) InnerConnForTest() *pgx.Conn {
	if t.state.atCut {
		return t.Conn()
	}
	return t.inner.Conn()
}

// CopyFromTextForTest records a fixture's text-protocol COPY, which pgx.Tx.CopyFrom
// cannot express. Only storetest and tests may call it.
func CopyFromTextForTest(ctx context.Context, tx pgx.Tx, source io.Reader, sql string) (pgconn.CommandTag, error) {
	if t, ok := tx.(*classedTx); ok {
		if t.state.atCut || t.state.snapshot {
			return pgconn.CommandTag{}, t.refuse("Tx.CopyFrom")
		}
		statement := RanStatement{SQL: sql, Class: Copy}
		t.state.record(statement)
		obs := startObservation(ctx, t.inner, statement)
		tag, err := t.inner.Conn().PgConn().CopyFrom(ctx, source, sql)
		obs.finish(tag, err)
		return tag, err
	}
	return tx.Conn().PgConn().CopyFrom(ctx, source, sql)
}
