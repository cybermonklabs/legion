package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const sessionLockBatchTracerKey = "dispatch.store.sessionLockBatchTracer"

func sessionLockBatchTracer(conn *pgx.Conn) pgx.BatchTracer {
	custom := conn.PgConn().CustomData()
	cached, found := custom[sessionLockBatchTracerKey]
	if !found {
		tracer, _ := conn.Config().Tracer.(pgx.BatchTracer)
		custom[sessionLockBatchTracerKey] = tracer
		return tracer
	}
	tracer, _ := cached.(pgx.BatchTracer)
	return tracer
}

func sendSessionLockWait(ctx context.Context, conn *pgx.Conn, sql string, args []any) (err error) {
	queries := [2]pgx.QueuedQuery{{SQL: LiftDefaultStatementTimeout}, {SQL: sql, Arguments: args}}
	tracer := sessionLockBatchTracer(conn)
	if tracer != nil {
		batch := &pgx.Batch{QueuedQueries: []*pgx.QueuedQuery{&queries[0], &queries[1]}}
		ctx = tracer.TraceBatchStart(ctx, conn, pgx.TraceBatchStartData{Batch: batch})
		defer func() {
			tracer.TraceBatchEnd(ctx, conn, pgx.TraceBatchEndData{Err: err})
		}()
	}

	var encoded pgx.ExtendedQueryBuilder
	var batch pgconn.Batch
	for i := range queries {
		query := &queries[i]
		if err := encoded.Build(conn.TypeMap(), nil, query.Arguments); err != nil {
			return err
		}
		batch.ExecParams(query.SQL, encoded.ParamValues, nil, encoded.ParamFormats, nil)
	}

	results := conn.PgConn().ExecBatch(ctx, &batch)
	for i := range queries {
		query := &queries[i]
		var readStart time.Time
		if tracer != nil {
			readStart = time.Now()
		}
		var tag pgconn.CommandTag
		var queryErr error
		available := results.NextResult()
		if available {
			tag, queryErr = results.ResultReader().Close()
		} else {
			queryErr = results.Close()
			if queryErr == nil {
				queryErr = errors.New("no more results in session lock batch")
			}
		}
		if err == nil {
			err = queryErr
		}
		if tracer != nil {
			tracer.TraceBatchQuery(ctx, conn, pgx.TraceBatchQueryData{
				SQL: query.SQL, Args: query.Arguments, CommandTag: tag, Err: queryErr, ReadStartTime: readStart,
			})
		}
		if available && queryErr != nil {
			break
		}
	}
	if drainErr := results.Close(); err == nil {
		err = drainErr
	}
	return err
}
