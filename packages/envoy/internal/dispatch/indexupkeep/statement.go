package indexupkeep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// begun is a maintenance statement this process has started: its connection, which holds UPKP,
// and what the record keeps of its start.
type begun struct {
	conn          *pgx.Conn
	backend       uint32
	backendStart  time.Time
	instanceStart time.Time
	at            time.Time
	table         *catalogTable
	reading       map[string]any
}

// begin takes the process's maintenance slot, dials it named application and takes UPKP on it,
// reading the backend, its start and the instance's start. It answers false, with nothing held,
// where the slot is taken, as a CleanupVacuum call takes it, or another session holds the key: the
// pass then ends.
func (u *Upkeep) begin(ctx context.Context, application string, table *catalogTable, reading map[string]any) (*begun, bool, error) {
	if !u.take() {
		return nil, false, nil
	}
	conn, err := u.dial(ctx, application, nil)
	if err != nil {
		u.release()
		return nil, false, err
	}
	held, err := takeKey(ctx, conn)
	if err != nil || !held {
		u.hangUp(conn, false)
		u.release()
		return nil, false, err
	}
	b := &begun{conn: conn, table: table, reading: reading}
	if err := conn.QueryRow(ctx, `select pg_backend_pid(), (select backend_start from pg_catalog.pg_stat_activity where pid = pg_backend_pid()),
		pg_postmaster_start_time(), now()`).Scan(&b.backend, &b.backendStart, &b.instanceStart, &b.at); err != nil {
		u.abandon(b)
		return nil, false, fmt.Errorf("read the maintenance backend: %w", err)
	}
	return b, true, nil
}

// abandon ends a begun statement that sent nothing: it gives the key back, closes the connection and
// frees the slot.
func (u *Upkeep) abandon(b *begun) {
	u.hangUp(b.conn, true)
	u.release()
}

// startRebuild records the start of graph's rebuild, logs it and sends the REINDEX INDEX
// CONCURRENTLY on a goroutine of its own, which ends it (runRebuild); it answers once the statement
// is on its way, or where it could not begin.
func (u *Upkeep) startRebuild(ctx context.Context, table *catalogTable, graph catalogIndex, population float64, reading map[string]any) error {
	b, ok, err := u.begin(ctx, store.MaintenanceReindexApplication, table, reading)
	if err != nil || !ok {
		return err
	}
	// The OID the rebuild starts from is read on its own session right before it, so an operator's
	// earlier rebuild, which the record never saw, is not taken for this one.
	var oid uint32
	if err := b.conn.QueryRow(ctx, `select c.oid from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = $1 and c.relname = $2`, graph.schema, graph.name).Scan(&oid); err != nil {
		u.abandon(b)
		return fmt.Errorf("read the OID of %s: %w", graph.qualified(), err)
	}
	encoded, err := json.Marshal(startReadings{Reading: reading, SizeBefore: graph.size, Population: population, Memory: u.config.BuildMemory})
	if err != nil {
		u.abandon(b)
		return fmt.Errorf("encode the readings of %s's rebuild: %w", graph.qualified(), err)
	}
	if err := u.exec(ctx, "record the start of "+graph.qualified(), `update public.index_upkeep set rebuild_started_at = $2,
		rebuild_instance_start = $3, rebuild_backend = $4, rebuild_backend_start = $5, rebuild_workers = $6, rebuild_readings = $7,
		index_oid = $8 where index_name = $1`, graph.qualified(), b.at, b.instanceStart, b.backend, b.backendStart, u.config.BuildWorkers,
		encoded, oid); err != nil {
		u.abandon(b)
		return err
	}
	u.log().Info(LineStarted, append(append([]any{"table", table.qualified(), "statement", StatementRebuild, "call", false,
		"index", graph.qualified(), "workers", u.config.BuildWorkers, "memory", u.config.BuildMemory},
		readingFields(reading)...), "backend", b.backend)...)
	end := rebuildEnd{table: table.qualified(), index: graph.qualified(), oid: oid, sizeBefore: graph.size, population: population,
		workers: u.config.BuildWorkers, memory: u.config.BuildMemory, reading: reading, started: b.at}
	go u.runRebuild(ctx, b, graph, end)
	return nil
}

// runRebuild runs graph's REINDEX INDEX CONCURRENTLY on b's connection, pinned with the cycle's
// build memory and workers and each lock wait bounded by RebuildWait, under the store's lock watch
// for index builds. Once sent, the statement outlives ctx: the process's stop neither cancels it
// nor closes its connection under it, and it finishes alone. Where ctx has ended by the statement's
// end, the process is stopping, and it leaves that end to a later pass to find, as a stopped
// process does; it does the same where the statement lost its connection and the instance's start
// cannot be read. Otherwise it classifies the end, records it and logs it. Either way it then
// closes the connection, which frees the key, and gives the slot back.
func (u *Upkeep) runRebuild(ctx context.Context, b *begun, graph catalogIndex, end rebuildEnd) {
	defer u.release()
	locking := u.store.IndexBuildLocking()
	locking.IndexBuildTimeout = u.rebuildWait()
	// UPKP keeps any other maintenance statement from running beside this one, so the watch of the
	// rebuild's own waits has no maintenance backend to give way to.
	locking.GiveWay = nil
	build := pgmigrate.BuildSettings{MaintenanceWorkMem: u.config.BuildMemory, ParallelWorkers: u.config.BuildWorkers}
	began := time.Now()
	err := locking.ExecConcurrentReindexOutlivingCancel(ctx, b.conn, pgx.Identifier{graph.schema, graph.name}, build, func() {})
	took := time.Since(began)
	if ctx.Err() != nil {
		u.hangUp(b.conn, false)
		return
	}
	finishing, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionTimeout)
	defer cancel()
	if err != nil {
		pgmigrate.DiagnoseLockTimeout(finishing, err)
	}
	end.took = &took
	outcome, decided := u.classifyResponse(finishing, StatementRebuild, b, err)
	if !decided {
		u.hangUp(b.conn, false)
		return
	}
	end.outcome, end.err = outcome, err
	u.endRebuild(finishing, end)
	u.hangUp(b.conn, !b.conn.IsClosed())
}

// classifyResponse decides the end of a statement whose response this process read, and answers
// false where it cannot (responseEvidence): the start stays in the record for a later pass.
func (u *Upkeep) classifyResponse(ctx context.Context, statement Statement, b *begun, err error) (Outcome, bool) {
	evidence, decided := responseEvidence(statement, err, b.conn.IsClosed(), b.instanceStart, func() (time.Time, error) {
		var now time.Time
		return now, u.store.Pool.QueryRow(ctx, `select pg_postmaster_start_time()`).Scan(&now)
	})
	if !decided {
		return "", false
	}
	return Classify(evidence), true
}

// responseEvidence is the evidence of a statement whose response this process read. A lost
// connection, as a restart of the instance ends one, reads the instance's start (readStart) against
// the one at the statement's start, so it is a restart or a termination. Where that start cannot be
// read, as while the instance is still restarting, it answers false: the end is not decided here,
// and a later pass decides it from the record and the instance's start, as it does for a process
// that stopped.
func responseEvidence(statement Statement, err error, closed bool, instanceStart time.Time, readStart func() (time.Time, error)) (Evidence, bool) {
	evidence := Evidence{Statement: statement, Responded: true, Err: err}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		evidence.StatementTimeout = isStatementTimeout(pgErr)
	}
	if err != nil && closed {
		now, readErr := readStart()
		if readErr != nil {
			return evidence, false
		}
		evidence.InstanceStartChanged = !now.Equal(instanceStart)
	}
	return evidence, true
}

// rebuildEnd is a rebuild's end, observed or found, as its record and its line take it.
type rebuildEnd struct {
	table, index string
	oid          uint32
	sizeBefore   int64
	population   float64
	workers      int
	memory       string
	reading      map[string]any
	started      time.Time
	outcome      Outcome
	err          error
	took         *time.Duration // nil: the end was found, so its duration is unknown
}

// endRebuild records a rebuild's end and logs its line. Every line names the OID the rebuild
// started from and, where the index's name now names another, the OID it produced; an end that
// swapped nothing names none. A completed rebuild, observed or found, takes a new baseline and
// joins its table's rebuilt graphs. A failure holds the cycle as a failure; a cancel, a termination
// or a restart holds it as a cancel, unless a give-way or the near-limit cancel recorded since the
// start says more.
func (u *Upkeep) endRebuild(ctx context.Context, end rebuildEnd) {
	oidAfter, sizeAfter, readErr := u.indexNow(ctx, end.index)
	var produced any = ""
	if oidAfter != 0 && oidAfter != end.oid {
		produced = oidAfter
	}
	var recordErr error
	switch end.outcome {
	case OutcomeCompleted, OutcomeCompletedFound:
		recordErr = u.rebaselineIndex(ctx, end, oidAfter, sizeAfter)
	case OutcomeFailure:
		recordErr = errors.Join(u.clearRebuildStart(ctx, end.index),
			u.hold(ctx, end.table, "failure", time.Now(), nil, failureFields(StatementRebuild, end.index, end.err)))
	case OutcomeCancelled, OutcomeTerminated, OutcomeRestart:
		recordErr = errors.Join(u.clearRebuildStart(ctx, end.index),
			u.hold(ctx, end.table, "cancelled", time.Now(), &end.started, map[string]any{"statement": StatementRebuild, "index": end.index, "outcome": end.outcome}))
	default:
		recordErr = u.clearRebuildStart(ctx, end.index)
	}
	fields := []any{"table", end.table, "index", end.index, "oid_before", end.oid, "oid_after", produced, "outcome", end.outcome,
		"size_before", end.sizeBefore, "size_after", sizeAfter, "population", end.population, "workers", end.workers,
		"memory", end.memory, "readings", readingJSON(end.reading)}
	fields = append(fields, duration(end.took)...)
	fields = append(fields, errorFields(errors.Join(end.err, readErr, recordErr))...)
	if end.outcome == OutcomeFailure {
		u.log().Warn(LineRebuild, fields...)
	} else {
		u.log().Info(LineRebuild, fields...)
	}
}

// rebaselineIndex writes a completed rebuild's baseline from the index and its table now.
func (u *Upkeep) rebaselineIndex(ctx context.Context, end rebuildEnd, oid uint32, size int64) error {
	schema, name, _ := splitTable(end.table)
	table := &catalogTable{schema: schema, name: name}
	if err := u.store.Pool.QueryRow(ctx, `select coalesce(s.n_tup_upd, 0), coalesce(s.n_tup_del, 0) from pg_catalog.pg_class c
		left join pg_catalog.pg_stat_all_tables s on s.relid = c.oid where c.oid = $1::regclass`,
		pgx.Identifier{schema, name}.Sanitize()).Scan(&table.upd, &table.del); err != nil {
		return fmt.Errorf("read the counters of %s: %w", end.table, err)
	}
	var predicate string
	if err := u.store.Pool.QueryRow(ctx, `select coalesce(pg_catalog.pg_get_expr(indpred, indrelid), '') from pg_catalog.pg_index
		where indexrelid = $1`, oid).Scan(&predicate); err != nil {
		return fmt.Errorf("read the predicate of %s: %w", end.index, err)
	}
	indexSchema, indexName, _ := splitTable(end.index)
	population, err := u.population(ctx, table, catalogIndex{schema: indexSchema, name: indexName, predicate: predicate})
	if err != nil {
		return err
	}
	return u.rebaseline(ctx, end.index, end.table, oid, size, population, table.upd, table.del)
}

// failureFields is what the record keeps of a failure that held a cycle.
func failureFields(statement Statement, target string, err error) map[string]any {
	fields := map[string]any{"statement": statement, "target": target}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		fields["sqlstate"] = pgErr.Code
	}
	if err != nil {
		fields["error"] = err.Error()
	}
	return fields
}

// duration is a line's duration: took, or unknown for an end a later pass found.
func duration(took *time.Duration) []any {
	if took == nil {
		return []any{"duration", "unknown"}
	}
	return []any{"duration", *took}
}

// errorFields is a line's sqlstate and error, where err holds one.
func errorFields(err error) []any {
	if err == nil {
		return nil
	}
	var fields []any
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		fields = append(fields, "sqlstate", pgErr.Code)
	}
	return append(fields, "error", err.Error())
}

// cycleCleanupSession sets the session the cycle's cleanup runs on: lock_timeout at
// CycleCleanupLockWait; no statement_timeout, since the cleanup has no limit, and no
// transaction_timeout, which from PostgreSQL 17 would end the session; client_min_messages at error
// and client_connection_check_interval at 0, so a cleanup whose process stopped neither writes to
// its gone client nor is ended for it before its own end.
const cycleCleanupSession = `select set_config('lock_timeout', $1, false), set_config('statement_timeout', '0', false),
	case when current_setting('transaction_timeout', true) is null then null
	     else set_config('transaction_timeout', '0', false) end,
	set_config('client_min_messages', 'error', false), set_config('client_connection_check_interval', '0', false)`

// CycleCleanupLockWait is how long the cycle's cleanup waits for its table's lock.
const CycleCleanupLockWait = 30 * time.Second

// startCleanup records the start of table's cycle cleanup with its vacuum_count, logs it and sends
// the VACUUM on a goroutine of its own, which ends it (runCleanup).
func (u *Upkeep) startCleanup(ctx context.Context, table *catalogTable, reading map[string]any) error {
	b, ok, err := u.begin(ctx, store.MaintenanceCleanupApplication, table, reading)
	if err != nil || !ok {
		return err
	}
	var count int64
	if err := b.conn.QueryRow(ctx, `select coalesce(pg_catalog.pg_stat_get_vacuum_count($1), 0)`, table.oid).Scan(&count); err != nil {
		u.abandon(b)
		return fmt.Errorf("read the vacuum count of %s: %w", table.qualified(), err)
	}
	encoded, err := json.Marshal(startReadings{Reading: reading})
	if err != nil {
		u.abandon(b)
		return fmt.Errorf("encode the readings of %s's cleanup: %w", table.qualified(), err)
	}
	if err := u.exec(ctx, "record the cleanup start of "+table.qualified(), `update public.index_upkeep_tables set cleanup_started_at = $2,
		cleanup_instance_start = $3, cleanup_backend = $4, cleanup_backend_start = $5, cleanup_readings = $6, cleanup_vacuum_count = $7,
		cleanup_phase = null, cleanup_index_scans = null, cleanup_sampled_at = null where table_name = $1`,
		table.qualified(), b.at, b.instanceStart, b.backend, b.backendStart, encoded, count); err != nil {
		u.abandon(b)
		return err
	}
	u.log().Info(LineStarted, append(append([]any{"table", table.qualified(), "statement", StatementCleanup, "call", false},
		readingFields(reading)...), "backend", b.backend)...)
	go u.runCleanup(ctx, b)
	return nil
}

// runCleanup runs the cycle's VACUUM (INDEX_CLEANUP ON, PARALLEL 0) of b's table on b's connection,
// without VERBOSE, sampling its progress meanwhile (sampleProgress). It sends the statement on
// ctx with its cancellation removed, so the process's stop neither cancels it nor writes to its
// client before it ends; where ctx has ended by then, or the statement lost its connection and the
// instance's start cannot be read, it leaves the end to a later pass, which finds it from the
// record, the instance's start and the table's vacuum_count. Otherwise it classifies the end,
// records it and logs it.
func (u *Upkeep) runCleanup(ctx context.Context, b *begun) {
	defer u.release()
	samples := &progressSamples{}
	var took *time.Duration
	_, err := b.conn.Exec(ctx, cycleCleanupSession, strconv.FormatInt(CycleCleanupLockWait.Milliseconds(), 10)+"ms")
	if err == nil {
		done := make(chan struct{})
		sampled := make(chan struct{})
		go func() {
			defer close(sampled)
			u.sampleProgress(ctx, b, samples, done)
		}()
		began := time.Now()
		_, err = b.conn.Exec(context.WithoutCancel(ctx), `VACUUM (INDEX_CLEANUP ON, PARALLEL 0) `+pgx.Identifier{b.table.schema, b.table.name}.Sanitize())
		elapsed := time.Since(began)
		took = &elapsed
		close(done)
		<-sampled
	}
	if ctx.Err() != nil {
		u.hangUp(b.conn, false)
		return
	}
	finishing, cancel := context.WithTimeout(context.WithoutCancel(ctx), connectionTimeout)
	defer cancel()
	outcome, decided := u.classifyResponse(finishing, StatementCleanup, b, err)
	if !decided {
		u.hangUp(b.conn, false)
		return
	}
	phase, scans, at := samples.last()
	u.endCleanup(finishing, cleanupEnd{table: b.table.qualified(), started: b.at, reading: b.reading, outcome: outcome, err: err,
		took: took, phase: phase, scans: scans, sampledAt: at})
	u.hangUp(b.conn, !b.conn.IsClosed())
}

// cleanupEnd is a cycle cleanup's end, observed or found, as its record and its line take it.
type cleanupEnd struct {
	table     string
	started   time.Time
	reading   map[string]any
	outcome   Outcome
	err       error
	took      *time.Duration
	phase     string
	scans     *int64
	sampledAt *time.Time
}

// endCleanup records a cycle cleanup's end and logs its line. A completed cleanup, observed or
// found, completes the cycle; any other end leaves the cleanup owed, so it runs again at the next
// pass that admits it, a failure holding the cycle as a failure and a cancel, a termination or a
// restart as a cancel, unless a give-way recorded since the start says more. Its index scans are
// the last progress sample's where that sample followed the index phase, and unknown otherwise.
func (u *Upkeep) endCleanup(ctx context.Context, end cleanupEnd) {
	var recordErr error
	switch end.outcome {
	case OutcomeCompleted, OutcomeCompletedFound:
		recordErr = u.completeCycle(ctx, end.table)
	case OutcomeFailure:
		recordErr = errors.Join(u.clearCleanupStart(ctx, end.table),
			u.hold(ctx, end.table, "failure", time.Now(), nil, failureFields(StatementCleanup, end.table, end.err)))
	case OutcomeCancelled, OutcomeTerminated, OutcomeRestart:
		recordErr = errors.Join(u.clearCleanupStart(ctx, end.table),
			u.hold(ctx, end.table, "cancelled", time.Now(), &end.started, map[string]any{"statement": StatementCleanup, "outcome": end.outcome}))
	default:
		recordErr = u.clearCleanupStart(ctx, end.table)
	}
	var scans any = "unknown"
	if end.scans != nil && afterIndexPhase(end.phase) {
		scans = *end.scans
	}
	var sampledAt any = ""
	if end.sampledAt != nil {
		sampledAt = end.sampledAt.UTC().Format(time.RFC3339Nano)
	}
	fields := []any{"table", end.table, "call", false, "verbose", false, "outcome", end.outcome, "index_scans", scans,
		"phase", end.phase, "sampled_at", sampledAt}
	fields = append(fields, duration(end.took)...)
	fields = append(fields, "readings", readingJSON(end.reading))
	fields = append(fields, errorFields(errors.Join(end.err, recordErr))...)
	if end.outcome == OutcomeFailure {
		u.log().Warn(LineCleanup, fields...)
	} else {
		u.log().Info(LineCleanup, fields...)
	}
}

// rebuildWait is a rebuild's lock_timeout: the configuration's RebuildWait, or the constant.
func (u *Upkeep) rebuildWait() time.Duration {
	if u.config.RebuildWait > 0 {
		return u.config.RebuildWait
	}
	return RebuildWait
}
