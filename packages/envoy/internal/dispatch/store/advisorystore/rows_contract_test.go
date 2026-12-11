package advisorystore

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/testwait"
)

type rowsContractScanner func(pgx.Rows) error

func (s rowsContractScanner) ScanRow(rows pgx.Rows) error { return s(rows) }

func rowsContractConn(t *testing.T, pool *pgxpool.Pool, mode pgx.QueryExecMode) *pgx.Conn {
	t.Helper()
	config := pool.Config().ConnConfig.Copy()
	config.DefaultQueryExecMode = mode
	conn, err := pgx.ConnectConfig(testwait.Context(t), config)
	must(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func rowsContractConnectionReady(t *testing.T, conn *pgx.Conn) {
	t.Helper()
	var answer int
	if err := conn.QueryRow(testwait.Context(t), `select 42`).Scan(&answer); err != nil || answer != 42 {
		t.Fatalf("the next statement answered %d, %v; want 42, nil without an explicit rows.Close", answer, err)
	}
}

func TestAWaitingTakeRowScannerFailureClosesItsBatch(t *testing.T) {
	pool := testPool(t, false)
	for _, mode := range []pgx.QueryExecMode{pgx.QueryExecModeExec, pgx.QueryExecModeSimpleProtocol, pgx.QueryExecModeCacheStatement} {
		t.Run(mode.String(), func(t *testing.T) {
			conn := rowsContractConn(t, pool, mode)
			rows, err := LockIssueRank("SCANNER-FAILURE").Query(testwait.Context(t), conn)
			must(t, err)
			t.Cleanup(rows.Close)
			if !rows.Next() {
				t.Fatalf("the uncontended take answered no row: %v", rows.Err())
			}
			scanErr := errors.New("the caller refused the waiting take's row")
			scanner := rowsContractScanner(func(row pgx.Rows) error {
				if got := len(row.FieldDescriptions()); got != 1 {
					t.Errorf("the scanner saw %d fields, want the statement's one field without its clock", got)
				}
				if got := len(row.RawValues()); got != 1 {
					t.Errorf("the scanner saw %d raw values, want one without the clock", got)
				}
				values, err := row.Values()
				must(t, err)
				if len(values) != 1 {
					t.Errorf("the scanner saw %d decoded values, want one without the clock", len(values))
				}
				if err := row.Scan(nil); err != nil {
					return err
				}
				return scanErr
			})
			if err := rows.Scan(scanner); !errors.Is(err, scanErr) {
				t.Fatalf("Scan returned %v, want %v", err, scanErr)
			}
			if err := rows.Err(); !errors.Is(err, scanErr) {
				t.Errorf("Err returned %v after Scan failed, want %v", err, scanErr)
			}
			rowsContractConnectionReady(t, conn)
			rows.Close()
			rows.Close()
			if err := rows.Err(); !errors.Is(err, scanErr) {
				t.Errorf("Err returned %v after repeated Close, want %v", err, scanErr)
			}
		})
	}
}

func TestAQueuedWaitingTakeScanFailureKeepsBatchResultOrder(t *testing.T) {
	pool := testPool(t, false)
	for _, mode := range []pgx.QueryExecMode{pgx.QueryExecModeExec, pgx.QueryExecModeSimpleProtocol, pgx.QueryExecModeCacheStatement} {
		t.Run(mode.String(), func(t *testing.T) {
			ctx := testwait.Context(t)
			conn := rowsContractConn(t, pool, mode)
			var batch pgx.Batch
			var locks Batch
			item := locks.Queue(&batch, LockIssueRank("QUEUED-SCANNER-FAILURE"))
			batch.Queue(`select 42`)
			results := locks.Send(ctx, conn, &batch)
			t.Cleanup(func() { _ = results.Close() })
			rows, err := item.Query(results)
			must(t, err)
			t.Cleanup(rows.Close)
			if !rows.Next() {
				t.Fatalf("the uncontended queued take answered no row: %v", rows.Err())
			}
			scanErr := errors.New("the caller refused the queued take's row")
			if err := rows.Scan(failingTakeScanner{scanErr}); !errors.Is(err, scanErr) {
				t.Fatalf("Scan returned %v, want %v", err, scanErr)
			}
			if err := rows.Err(); !errors.Is(err, scanErr) {
				t.Errorf("Err returned %v after Scan failed, want %v", err, scanErr)
			}
			var answer int
			err = results.QueryRow().Scan(&answer)
			if mode == pgx.QueryExecModeCacheStatement {
				// pgx's pipeline stops at failed rows, even for a client-side scan failure.
				if !errors.Is(err, scanErr) {
					t.Errorf("the pipeline's following read returned %v, want its first error %v", err, scanErr)
				}
				if err := results.Close(); !errors.Is(err, scanErr) {
					t.Errorf("the pipeline's Close returned %v, want %v", err, scanErr)
				}
			} else {
				if err != nil || answer != 42 {
					t.Errorf("the following result answered %d, %v; want 42, nil, not the timeout restore", answer, err)
				}
				must(t, results.Close())
			}
			rows.Close()
			rows.Close()
			if err := rows.Err(); !errors.Is(err, scanErr) {
				t.Errorf("Err returned %v after repeated Close, want %v", err, scanErr)
			}
			rowsContractConnectionReady(t, conn)
		})
	}
}

type rowsFailureCodec struct {
	pgtype.Codec
	err error
}

func (c rowsFailureCodec) PlanScan(*pgtype.Map, uint32, int16, any) pgtype.ScanPlan {
	return rowsFailureScanPlan{c.err}
}

func (c rowsFailureCodec) DecodeValue(*pgtype.Map, uint32, int16, []byte) (any, error) {
	return nil, c.err
}

type rowsFailureScanPlan struct{ err error }

func (p rowsFailureScanPlan) Scan([]byte, any) error { return p.err }

func failRowsCodec(t *testing.T, conn *pgx.Conn, oid uint32, err error) {
	t.Helper()
	types := conn.TypeMap()
	original, ok := types.TypeForOID(oid)
	if !ok {
		t.Fatalf("the connection has no codec for OID %d", oid)
	}
	types.RegisterType(&pgtype.Type{
		Name:  original.Name,
		OID:   original.OID,
		Codec: rowsFailureCodec{original.Codec, err},
	})
	t.Cleanup(func() { types.RegisterType(original) })
}

func TestATakeStopsItsRowsOnAnInternalDecodeFailure(t *testing.T) {
	pool := testPool(t, false)
	for _, tc := range []struct {
		name string
		oid  uint32
		take Take
	}{
		{"scalar boolean", pgtype.BoolOID, TryBuildAnnounce()},
		{"batched clock", pgtype.TimestamptzOID, LockIssueRank("CLOCK-DECODE-FAILURE")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := rowsContractConn(t, pool, pgx.QueryExecModeCacheStatement)
			rows, err := tc.take.Query(testwait.Context(t), conn)
			must(t, err)
			t.Cleanup(rows.Close)
			decodeErr := errors.New("the connection's codec refused the registry's value")
			// Query has already read any clocks preceding the take; fail its own value.
			failRowsCodec(t, conn, tc.oid, decodeErr)
			if rows.Next() {
				t.Error("Next returned true after the registry's own decode failed")
			}
			if err := rows.Err(); !errors.Is(err, decodeErr) {
				t.Errorf("Err returned %v after Next failed, want %v", err, decodeErr)
			}
			rowsContractConnectionReady(t, conn)
			rows.Close()
			rows.Close()
			if err := rows.Err(); !errors.Is(err, decodeErr) {
				t.Errorf("Err returned %v after repeated Close, want %v", err, decodeErr)
			}
		})
	}
}

func TestAWaitingTakeValuesFailureClosesItsBatch(t *testing.T) {
	pool := testPool(t, false)
	for _, mode := range []pgx.QueryExecMode{pgx.QueryExecModeExec, pgx.QueryExecModeSimpleProtocol, pgx.QueryExecModeCacheStatement} {
		t.Run(mode.String(), func(t *testing.T) {
			conn := rowsContractConn(t, pool, mode)
			rows, err := LockIssueRank("VALUES-FAILURE").Query(testwait.Context(t), conn)
			must(t, err)
			t.Cleanup(rows.Close)
			if !rows.Next() {
				t.Fatalf("the uncontended take answered no row: %v", rows.Err())
			}
			decodeErr := errors.New("the connection's codec refused the decoded clock")
			failRowsCodec(t, conn, pgtype.TimestamptzOID, decodeErr)
			if _, err := rows.Values(); !errors.Is(err, decodeErr) {
				t.Fatalf("Values returned %v, want %v", err, decodeErr)
			}
			if err := rows.Err(); !errors.Is(err, decodeErr) {
				t.Errorf("Err returned %v after Values failed, want %v", err, decodeErr)
			}
			rowsContractConnectionReady(t, conn)
			rows.Close()
			rows.Close()
			if err := rows.Err(); !errors.Is(err, decodeErr) {
				t.Errorf("Err returned %v after repeated Close, want %v", err, decodeErr)
			}
		})
	}
}

func TestAnUntracedTakeReadFailureEndsItsWait(t *testing.T) {
	// Not parallel: each case installs the process's lock timers.
	pool := testPool(t, false)
	for _, values := range []bool{false, true} {
		name := "Scan"
		if values {
			name = "Values"
		}
		t.Run(name, func(t *testing.T) {
			r := instrumented(t, pool)
			config := pool.Config().ConnConfig.Copy()
			config.Tracer = nil
			conn, err := pgx.ConnectConfig(r.ctx, config)
			must(t, err)
			t.Cleanup(func() { _ = conn.Close(context.Background()) })
			rows, err := TryBuildAnnounce().Query(r.ctx, conn)
			must(t, err)
			t.Cleanup(rows.Close)
			if !rows.Next() {
				t.Fatalf("the uncontended scalar try answered no row: %v", rows.Err())
			}
			readErr := errors.New("the untraced take's reader refused its value")
			if values {
				failRowsCodec(t, conn, pgtype.BoolOID, readErr)
				_, err = rows.Values()
			} else {
				err = rows.Scan(failingTakeScanner{readErr})
			}
			if !errors.Is(err, readErr) {
				t.Fatalf("the read returned %v, want %v", err, readErr)
			}
			// The wait must already be observed, without another Next or an explicit Close.
			r.counts(&BuildAnnounce, 1, 0)
			rowsContractConnectionReady(t, conn)
			rows.Close()
			r.counts(&BuildAnnounce, 1, 0)
			if err := rows.Err(); !errors.Is(err, readErr) {
				t.Errorf("Err returned %v after Close, want %v", err, readErr)
			}
		})
	}
}

func TestARowScannerCanEndItsWaitingTakeThroughItsRows(t *testing.T) {
	pool := testPool(t, false)
	for _, mode := range []pgx.QueryExecMode{pgx.QueryExecModeExec, pgx.QueryExecModeSimpleProtocol, pgx.QueryExecModeCacheStatement} {
		for _, tc := range []struct {
			name    string
			queued  bool
			exhaust bool
		}{
			{"owned Close", false, false},
			{"owned Next", false, true},
			{"queued Close", true, false},
			{"queued Next", true, true},
		} {
			t.Run(mode.String()+"/"+tc.name, func(t *testing.T) {
				ctx := testwait.Context(t)
				conn := rowsContractConn(t, pool, mode)
				var wantTimeout string
				must(t, conn.QueryRow(ctx, `select set_config('statement_timeout', '1min', false)`).Scan(&wantTimeout))
				_, err := conn.Exec(ctx, `select set_config($1, $2, false)`, DefaultStatementTimeout, wantTimeout)
				must(t, err)
				tx, err := conn.Begin(ctx)
				must(t, err)
				t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
				take := LockIssueRank("CALLBACK-END")
				var rows pgx.Rows
				var results pgx.BatchResults
				if tc.queued {
					var batch pgx.Batch
					var locks Batch
					item := locks.Queue(&batch, take)
					batch.Queue(`select 42, current_setting('statement_timeout')`)
					results = locks.Send(ctx, tx, &batch)
					t.Cleanup(func() { _ = results.Close() })
					rows, err = item.Query(results)
				} else {
					rows, err = take.Query(ctx, tx)
				}
				must(t, err)
				t.Cleanup(rows.Close)
				if !rows.Next() {
					t.Fatalf("the uncontended take answered no row: %v", rows.Err())
				}
				must(t, rows.Scan(rowsContractScanner(func(row pgx.Rows) error {
					if tc.exhaust {
						for row.Next() {
						}
					} else {
						row.Close()
					}
					return row.Err()
				})))
				var answer int
				var gotTimeout string
				if tc.queued {
					must(t, results.QueryRow().Scan(&answer, &gotTimeout))
					must(t, results.Close())
				} else {
					must(t, tx.QueryRow(ctx, `select 42, current_setting('statement_timeout')`).Scan(&answer, &gotTimeout))
				}
				if answer != 42 || gotTimeout != wantTimeout {
					t.Errorf("the following statement answered %d with timeout %q, want 42 with restored timeout %q",
						answer, gotTimeout, wantTimeout)
				}
				rows.Close()
				must(t, rows.Err())
			})
		}
	}
}
