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

// releaseCensus has the census close its own connection to pool's database, so a pool's close
// leaves the database with no session of the census's either.
func releaseCensus(pool *pgxpool.Pool) {
	if observingCensus() && classCensus.Release != nil {
		classCensus.Release(pool.Config().ConnConfig)
	}
}

// recordBareTag records the command tag of a bare statement the census cannot run in its own
// transaction, which is its observation, or reports the statement failed.
func recordBareTag(sql string, tag pgconn.CommandTag, err error) {
	if !observingCensus() || sql == "" {
		return
	}
	if err != nil {
		recordUnobserved(classCensus, RanStatement{SQL: sql}, txrecord.UnobservedFailed)
		return
	}
	classCensus.Record(RanStatement{SQL: sql}, &txrecord.Observation{Command: tag.String(), Rows: tag.RowsAffected()})
}

// recordUnobserved tells census why it holds no observation of statement.
func recordUnobserved(census *txrecord.Census, statement RanStatement, cause txrecord.Unobserved) {
	if census != nil && census.Unobserved != nil && statement.SQL != "" {
		census.Unobserved(statement, cause)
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

// observeStatement samples the statement's backend before the statement runs. The census reads the
// backend through a connection of its own (Census.Sample), so neither sample sends anything on the
// statement's connection. Both samples, this one and finish's, run on ctx without its
// cancellation: they are no part of the statement, and a statement's deadline or a cancel that ends
// it would otherwise end a sample and fail the census run. The statement itself still runs on ctx
// and answers its own deadline. A sample that fails is reported to the census (Census.Failed),
// which fails the census run naming the statement, and the statement is left unobserved.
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
			recordBareTag(s.statement.SQL, tag, nil)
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

// A bare command frees its statement's locks and XID as it answers. In census mode, keep
// the transaction open until it is sampled for commands whose behavior is the same in a
// transaction. Commands that require autocommit (such as VACUUM) stay on their normal path.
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

func (p *Pool) observeBare(ctx context.Context, sql string) (pgx.Tx, *statementObservation, error) {
	if !canObserveBare(sql) {
		return nil, nil, nil
	}
	tx, err := p.pgxFor(ctx).BeginTx(ctx, censusTransaction)
	if err != nil {
		recordUnobserved(classCensus, RanStatement{SQL: sql}, txrecord.UnobservedFailed)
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
