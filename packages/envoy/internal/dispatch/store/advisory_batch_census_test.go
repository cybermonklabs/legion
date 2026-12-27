package store

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
	"github.com/sjawhar/envoy/internal/metrics"
)

//nolint:paralleltest // replaces package-global classCensus.
func TestRegistryBatchesKeepTheirPipelineUnderCensusSampling(t *testing.T) {
	ctx := t.Context()
	database := openEmptyTestStore(t)
	if _, err := database.Pool.Exec(ctx, "create table registry_census_wait (id int primary key); insert into registry_census_wait values (1)"); err != nil {
		t.Fatal(err)
	}
	sampler := newSampler(t)
	for _, sampling := range []bool{false, true} {
		mode := "sampling off"
		if sampling {
			mode = "sampling on"
		}
		t.Run(mode, func(t *testing.T) {
			for _, shape := range []string{"pool", "root", "savepoint"} {
				t.Run(shape, func(t *testing.T) {
					var log censusLog
					met := metrics.New()
					advisorystore.Instrument(met)
					var sampleCalls atomic.Int32
					var sample func(context.Context, *pgx.Conn) (bool, []txrecord.Lock, error)
					if sampling {
						sample = func(ctx context.Context, conn *pgx.Conn) (bool, []txrecord.Lock, error) {
							sampleCalls.Add(1)
							return sampler.Sample(ctx, conn)
						}
					}
					previous := classCensus
					census := log.census(sample)
					if previous != nil {
						mine := census
						census = &txrecord.Census{
							Record: func(s txrecord.Statement, o *txrecord.Observation) { previous.Record(s, o); mine.Record(s, o) },
							Sample: mine.Sample, Release: previous.Release,
							Failed: func(s txrecord.Statement, err error) {
								if previous.Failed != nil {
									previous.Failed(s, err)
								}
								mine.Failed(s, err)
							},
							Unobserved: func(s txrecord.Statement, cause txrecord.Unobserved) {
								if previous.Unobserved != nil {
									previous.Unobserved(s, cause)
								}
								mine.Unobserved(s, cause)
							},
						}
					}
					classCensus = census
					defer func() { classCensus = previous }()
					var classes []RanStatement
					capture := census.Record
					classCensus.Record = func(statement RanStatement, observation *txrecord.Observation) {
						capture(statement, observation)
						classes = append(classes, statement)
					}

					var sender advisorystore.BatchSender = database.Pool
					var root, child pgx.Tx
					if shape != "pool" {
						var err error
						root, err = database.Pool.Begin(ctx)
						if err != nil {
							t.Fatal(err)
						}
						defer root.Rollback(context.Background())
						sender = root
						if shape == "savepoint" {
							child, err = root.Begin(ctx)
							if err != nil {
								t.Fatal(err)
							}
							defer child.Rollback(context.Background())
							sender = child
						}
					}

					const callerRead = "select 42 as registry_census_read"
					var timed pgx.Batch
					var locks advisorystore.Batch
					locks.Queue(&timed, advisorystore.LockIssueRank("CENSUS-"+shape))
					locks.Queue(&timed, advisorystore.TryBuildAnnounce())
					readCalled := false
					timed.Queue(callerRead).QueryRow(func(row pgx.Row) error {
						var got int
						if err := row.Scan(&got); err != nil {
							return err
						}
						if got != 42 {
							t.Fatalf("caller callback read %d, want 42", got)
						}
						readCalled = true
						return nil
					})
					beforeSamples := sampleCalls.Load()
					if err := locks.Send(ctx, sender, &timed).Close(); err != nil {
						t.Fatal(err)
					}
					if !readCalled {
						t.Fatal("timed batch callback did not run")
					}

					const rowLock = "select id from registry_census_wait where id = 1 for update"
					var lift pgx.Batch
					restore := QueueLiftDefaultStatementTimeout(&lift)
					lift.Queue(rowLock)
					restore()
					if err := sender.SendBatch(ctx, &lift).Close(); err != nil {
						t.Fatal(err)
					}
					if child != nil {
						if err := child.Rollback(ctx); err != nil {
							t.Fatal(err)
						}
					}
					if root != nil {
						if err := root.Rollback(ctx); err != nil {
							t.Fatal(err)
						}
					}
					for _, metric := range []string{"envoy_dispatch_advisory_lock_wait_seconds", "envoy_dispatch_advisory_lock_hold_seconds"} {
						key := metric + "_count{lock=\"issue-rank\"} "
						count := 0
						for line := range strings.SplitSeq(string(met.Text(metric)), "\n") {
							if value, ok := strings.CutPrefix(line, key); ok {
								var err error
								count, err = strconv.Atoi(value)
								if err != nil {
									t.Fatal(err)
								}
							}
						}
						if count != 1 {
							t.Errorf("%s counted %d registry takes, want 1 with %s", metric, count, mode)
						}
					}
					for _, statement := range classes {
						if statement.SQL == "" {
							continue
						}
						if statement.Class != ClassOf(statement.SQL) {
							t.Errorf("captured class %s for %q, want %s", statement.Class, statement.SQL, ClassOf(statement.SQL))
						}
						if sampling {
							if got := log.unobserved[statement.SQL]; got != txrecord.UnobservedRegistryPipeline {
								t.Errorf("captured pipeline text %q has cause %q, want registry-pipeline", statement.SQL, got)
							}
						}
					}

					if got := sampleCalls.Load() - beforeSamples; got != 0 {
						t.Fatalf("registry pipelines called per-item sampler %d times, want 0", got)
					}
					if len(log.failures) != 0 {
						t.Fatalf("census recorded sample failures: %v", log.failures)
					}
					for _, sql := range []string{SaveStatementTimeout, LiftDefaultStatementTimeout, RestoreStatementTimeout, callerRead, rowLock} {
						matched := false
						for _, record := range log.records {
							if record.sql != sql {
								continue
							}
							matched = true
							if record.observation != nil {
								t.Errorf("registry pipeline item %q recorded observation %+v, want nil", sql, *record.observation)
							}
						}
						if !matched {
							t.Errorf("census did not record registry pipeline text %q", sql)
						}
						if sampling {
							if got := log.unobserved[sql]; got != txrecord.UnobservedRegistryPipeline {
								t.Errorf("unobserved cause for %q = %q, want %q", sql, got, txrecord.UnobservedRegistryPipeline)
							}
						} else if got, ok := log.unobserved[sql]; ok {
							t.Errorf("sampling off recorded unobserved cause %q for %q, want none", got, sql)
						}
					}

					if shape == "root" && sampling {
						ordinaryTx, err := database.Pool.Begin(ctx)
						if err != nil {
							t.Fatal(err)
						}
						defer ordinaryTx.Rollback(context.Background())
						const ordinarySQL = "select 99 as ordinary_census_batch"
						var ordinary pgx.Batch
						ordinary.Queue(ordinarySQL)
						beforeOrdinary := sampleCalls.Load()
						if err := ordinaryTx.SendBatch(ctx, &ordinary).Close(); err != nil {
							t.Fatal(err)
						}
						if sampleCalls.Load() == beforeOrdinary {
							t.Fatal("ordinary batch did not invoke the per-item census sampler")
						}
						if !slices.ContainsFunc(log.records, func(r censusRecord) bool { return r.sql == ordinarySQL && r.observation != nil }) {
							t.Fatalf("ordinary batch did not capture per-item observation for %q", ordinarySQL)
						}
						if err := ordinaryTx.Rollback(ctx); err != nil {
							t.Fatal(err)
						}
					}

					if shape == "root" && sampling {
						faultCtx, attempt := WithAttempt(ctx)
						if err := attempt.SetConflictFault(ConflictFault{Place: BeforeStatement, SQLState: "40001", Statement: "pg_try_advisory_xact_lock"}); err != nil {
							t.Fatal(err)
						}
						faultTx, err := database.Pool.Begin(faultCtx)
						if err != nil {
							t.Fatal(err)
						}
						defer faultTx.Rollback(context.Background())
						const afterFaultSQL = "select 777 as after_registry_fault"
						var faultBatch pgx.Batch
						var faultLocks advisorystore.Batch
						faultLocks.Queue(&faultBatch, advisorystore.TryBuildAnnounce())
						faultBatch.Queue(afterFaultSQL)
						if err := faultLocks.Send(faultCtx, faultTx, &faultBatch).Close(); !ReadSQLState(err).Is("40001") {
							t.Fatalf("faulted registry batch returned %v, want 40001", err)
						}
						for _, record := range log.records {
							if strings.HasPrefix(record.sql, conflictComment) || record.sql == afterFaultSQL {
								t.Errorf("fault-excluded SQL %q was recorded in census", record.sql)
							}
						}
						if _, ok := log.unobserved[afterFaultSQL]; ok {
							t.Errorf("SQL %q after fault break was marked unobserved", afterFaultSQL)
						}
					}
				})
			}
		})
	}
}
