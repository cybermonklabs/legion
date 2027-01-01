//go:build testhooks

package store

import (
	"context"
	"sync/atomic"

	"github.com/jackc/pgx/v5"
)

// RecordedStatement is a statement that a transaction sent, with the class that its record took.
type RecordedStatement struct {
	SQL   string
	Class Class
}

// WriteOracle judges a transaction of a Pool before it commits, ahead of its steps: conn is its
// connection, recorded is whether its record holds a write, and statements is what it sent. An
// error rolls the transaction back.
type WriteOracle func(ctx context.Context, conn *pgx.Conn, recorded bool, statements []RecordedStatement) error

var writeOracle atomic.Pointer[WriteOracle]

// SetWriteOracleForTest has oracle judge each transaction from now on, or none where it is nil.
// restore puts back the oracle that stood before.
func SetWriteOracleForTest(oracle WriteOracle) (restore func()) {
	var next *WriteOracle
	if oracle != nil {
		next = &oracle
	}
	before := writeOracle.Swap(next)
	return func() { writeOracle.Store(before) }
}

type oracleStatements struct{ sent []RecordedStatement }

func (s *oracleStatements) add(sql string, class Class) {
	if writeOracle.Load() != nil {
		s.sent = append(s.sent, RecordedStatement{SQL: sql, Class: class})
	}
}

func (s *oracleStatements) judge(ctx context.Context, conn *pgx.Conn, recorded bool) error {
	oracle := writeOracle.Load()
	if oracle == nil {
		return nil
	}
	return (*oracle)(ctx, conn, recorded, s.sent)
}
