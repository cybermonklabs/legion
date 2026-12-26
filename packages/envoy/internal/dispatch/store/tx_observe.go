package store

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

var writeOracle txrecord.Oracle
var classCensus *txrecord.Census

func SetWriteOracleForTest(oracle txrecord.Oracle) { writeOracle = oracle }

func SetClassCensusForTest(c *txrecord.Census) { classCensus = c }

func recordClassedText(s RanStatement) {
	if classCensus != nil && s.SQL != "" {
		classCensus.Record(s, nil)
	}
}

func observingCensus() bool { return classCensus != nil && classCensus.Sample != nil }

func releaseCensus(pool *pgxpool.Pool) {
	if observingCensus() && classCensus.Release != nil {
		classCensus.Release(pool.Config().ConnConfig)
	}
}

func recordBareTag(statement RanStatement, tag pgconn.CommandTag, err error) {
	if !observingCensus() || statement.SQL == "" {
		return
	}
	if err != nil {
		recordUnobserved(classCensus, statement, txrecord.UnobservedFailed)
		return
	}
	classCensus.Record(statement, &txrecord.Observation{Command: tag.String(), Rows: tag.RowsAffected()})
}

func recordUnobserved(census *txrecord.Census, statement RanStatement, cause txrecord.Unobserved) {
	if census != nil && census.Unobserved != nil && statement.SQL != "" {
		census.Unobserved(statement, cause)
	}
}

func bareStatement(ctx context.Context, call bareCall) (*Attempt, RanStatement, []any, error) {
	statement, err := call.check(ctx)
	if err != nil {
		if cut, atCut := asof.CutFrom(ctx); atCut {
			err = cutRefusal(call.sql, cut, err)
		}
		return nil, RanStatement{}, nil, err
	}
	attempt := AttemptFrom(ctx)
	if writes(statement.Class) {
		attempt.recordDurable("bare writing statement")
	}
	if state := attempt.takeFault(BeforeStatement, 0, call.sql); state != "" {
		return attempt, RanStatement{SQL: conflictSQL(state)}, nil, nil
	}
	recordClassedText(statement)
	return attempt, statement, call.args, nil
}

type statementObservation struct {
	census    *txrecord.Census
	sampling  context.Context
	conn      *pgx.Conn
	statement RanStatement
	before    []txrecord.Lock
	failed    bool
	end       func(error) error
}

type connectionSource interface{ Conn() *pgx.Conn }

func startObservation(ctx context.Context, conn connectionSource, statement RanStatement) *statementObservation {
	if !observingCensus() || statement.SQL == "" {
		return nil
	}
	return observeStatement(classCensus, ctx, conn, statement)
}

func observeStatement(census *txrecord.Census, ctx context.Context, conn connectionSource, statement RanStatement) *statementObservation {
	source := conn.Conn()
	s := &statementObservation{census: census, sampling: context.WithoutCancel(ctx), statement: statement}
	if source.PgConn().TxStatus() == 'T' {
		_, locks, err := census.Sample(s.sampling, source)
		if err != nil {
			s.sampleFailed("before", err)
			return s
		}
		s.conn, s.before = source, locks
	}
	return s
}

func (s *statementObservation) sampleFailed(when string, err error) {
	s.failed = true
	s.census.Failed(s.statement, fmt.Errorf("the lock sample %s the statement failed: %w", when, err))
}

func (s *statementObservation) finish(tag pgconn.CommandTag, err error) error {
	if s == nil {
		return err
	}
	if err == nil && !s.failed {
		if s.conn != nil {
			if xid, after, sampleErr := s.census.Sample(s.sampling, s.conn); sampleErr == nil {
				captureObservation(s.census, s.statement, tag, xid, s.before, after)
			} else {
				s.sampleFailed("after", sampleErr)
			}
		} else {
			recordBareTag(s.statement, tag, nil)
		}
	} else if err != nil && !s.failed {
		recordUnobserved(s.census, s.statement, txrecord.UnobservedFailed)
	}
	if s.end != nil {
		return s.end(err)
	}
	return err
}

func captureObservation(census *txrecord.Census, statement RanStatement, tag pgconn.CommandTag, xid bool, before, after []txrecord.Lock) {
	gained := slices.DeleteFunc(after, func(lock txrecord.Lock) bool { return slices.Contains(before, lock) })
	census.Record(statement, &txrecord.Observation{Command: tag.String(), Rows: tag.RowsAffected(), XID: xid, Locks: gained})
}

func canObserveBare(sql string) bool {
	return observingCensus() && runsAlikeInATransaction(sql)
}

func runsAlikeInATransaction(sql string) bool {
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

func (p *Pool) observeBare(ctx context.Context, statement RanStatement) (pgx.Tx, *statementObservation, error) {
	if !canObserveBare(statement.SQL) {
		return nil, nil, nil
	}
	tx, err := p.pgxFor(ctx).BeginTx(ctx, censusTransaction)
	if err != nil {
		recordUnobserved(classCensus, statement, txrecord.UnobservedFailed)
		return nil, nil, err
	}
	obs := startObservation(ctx, tx, statement)
	obs.end = func(err error) error { return finishObservedTransaction(ctx, tx, err) }
	return tx, obs, nil
}

func (p *Pool) queryObservedBare(ctx context.Context, statement RanStatement, args []any, attempt *Attempt) (pgx.Rows, error, bool) {
	tx, obs, err := p.observeBare(ctx, statement)
	if tx == nil {
		return nil, err, err != nil
	}
	rows, err := tx.Query(ctx, statement.SQL, args...)
	if err != nil {
		return nil, obs.finish(pgconn.CommandTag{}, err), true
	}
	return protectRows(rows, attempt, hold(ctx), obs), nil, true
}
