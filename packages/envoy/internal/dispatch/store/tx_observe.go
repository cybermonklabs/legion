package store

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

var writeOracle txrecord.Oracle
var classCensus *txrecord.Census

// SetWriteOracleForTest installs the commit oracle. Only storetest's TestMain setup may call it.
func SetWriteOracleForTest(oracle txrecord.Oracle) { writeOracle = oracle }

// SetClassCensusForTest installs the statement census for the lifetime of a test binary.
func SetClassCensusForTest(c *txrecord.Census) { classCensus = c }

func recordClassedText(s RanStatement) {
	if classCensus != nil && s.SQL != "" {
		classCensus.Record(s, nil)
	}
}

func observingCensus() bool { return classCensus != nil && classCensus.Sample != nil }

func recordBareTag(sql string, tag pgconn.CommandTag, err error) {
	if observingCensus() && err == nil && sql != "" {
		classCensus.Record(RanStatement{SQL: sql}, &txrecord.Observation{Command: tag.String(), Rows: tag.RowsAffected()})
	}
}

func bareStatement(ctx context.Context, sql string, args []any) (*Attempt, string, []any, error) {
	class, err := checkedClass(sql, args, false)
	if err != nil {
		if cut, atCut := asof.CutFrom(ctx); atCut {
			err = cutRefusal(sql, cut, err)
		}
		return nil, "", nil, err
	}
	attempt := AttemptFrom(ctx)
	if writes(class) {
		attempt.recordDurable("bare writing statement")
	}
	if state := attempt.takeFault(BeforeStatement, 0, sql); state != "" {
		return attempt, conflictSQL(state), nil, nil
	}
	recordClassedText(RanStatement{SQL: sql, Class: class})
	return attempt, sql, args, nil
}

type statementObservation struct {
	ctx       context.Context
	conn      *pgx.Conn
	statement RanStatement
	before    []txrecord.Lock
	end       func(error) error
	batchEnd  func(pgconn.CommandTag, error) error
}

type connectionSource interface{ Conn() *pgx.Conn }

func startObservation(ctx context.Context, conn connectionSource, statement RanStatement) *statementObservation {
	if !observingCensus() || statement.SQL == "" {
		return nil
	}
	source := conn.Conn()
	s := &statementObservation{ctx: ctx, statement: statement}
	if source.PgConn().TxStatus() == 'T' {
		if _, locks, err := classCensus.Sample(ctx, source); err == nil {
			s.conn, s.before = source, locks
		}
	}
	return s
}

func (s *statementObservation) finish(tag pgconn.CommandTag, err error) error {
	if s == nil {
		return err
	}
	if s.batchEnd != nil {
		return s.batchEnd(tag, err)
	}
	if err == nil {
		if s.conn != nil {
			if xid, after, sampleErr := classCensus.Sample(s.ctx, s.conn); sampleErr == nil {
				captureObservation(s.statement, tag, xid, s.before, after)
			}
		} else {
			recordBareTag(s.statement.SQL, tag, nil)
		}
	}
	if s.end != nil {
		return s.end(err)
	}
	return err
}

func captureObservation(statement RanStatement, tag pgconn.CommandTag, xid bool, before, after []txrecord.Lock) {
	gained := slices.DeleteFunc(after, func(lock txrecord.Lock) bool { return slices.Contains(before, lock) })
	classCensus.Record(statement, &txrecord.Observation{Command: tag.String(), Rows: tag.RowsAffected(), XID: xid, Locks: gained})
}

// A bare command frees its statement's locks and XID as it answers. In census mode, keep
// the transaction open until it is sampled for commands whose behavior is the same in a
// transaction. Commands that require autocommit (such as VACUUM) stay on their normal path.
func canObserveBare(sql string) bool {
	if !observingCensus() {
		return false
	}
	tokens := asof.Tokens(sql)
	head := tokens.Next()
	switch strings.ToLower(sql[head.Start:head.End]) {
	case "select", "with", "show", "values", "table", "insert", "update", "delete", "merge", "truncate", "copy":
		return true
	}
	return false
}

func finishObservedTransaction(ctx context.Context, tx pgx.Tx, err error) error {
	if err != nil {
		endRead(ctx, tx)
		return err
	}
	return tx.Commit(ctx)
}

func (p *Pool) observeBare(ctx context.Context, sql string) (pgx.Tx, *statementObservation, error) {
	if !canObserveBare(sql) {
		return nil, nil, nil
	}
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{
		BeginQuery: txrecord.CensusComment + " begin", CommitQuery: txrecord.CensusComment + " commit",
	})
	if err != nil {
		return nil, nil, err
	}
	obs := startObservation(ctx, tx, RanStatement{SQL: sql})
	obs.end = func(err error) error { return finishObservedTransaction(ctx, tx, err) }
	return tx, obs, nil
}

func (p *Pool) queryObservedBare(ctx context.Context, sql string, args []any, attempt *Attempt) (pgx.Rows, error, bool) {
	tx, obs, err := p.observeBare(ctx, sql)
	if tx == nil {
		return nil, err, err != nil
	}
	rows, err := tx.Query(ctx, sql, args...)
	if err != nil {
		return nil, obs.finish(pgconn.CommandTag{}, err), true
	}
	return protectRows(rows, attempt, hold(ctx), obs), nil, true
}
