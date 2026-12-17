package indexupkeep

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/namedtables"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/vacuumreport"
)

// CleanupResult is what a CleanupVacuum call answers.
type CleanupResult struct {
	Outcome CleanupOutcome // Completed | Busy | Refused | GaveWay | Failed
	Guard   string         // for Refused: the guard name and its reading
	Reports []string       // every NoticeResponse message of the VACUUM, in order
	NextXID uint64         // pg_snapshot_xmax(pg_current_snapshot()) on the same session right after
	Took    time.Duration
}

// CleanupOutcome is how a CleanupVacuum call ended, as its caller acts on it.
type CleanupOutcome string

const (
	// Completed: the VACUUM ran to its end.
	Completed CleanupOutcome = "completed"
	// Busy: nothing was sent, since another maintenance statement holds the key or this
	// process's connection, or a cycle's cleanup is owed; the caller tries again later.
	Busy CleanupOutcome = "busy"
	// Refused: a guard refused the start, which Guard names; nothing was sent.
	Refused CleanupOutcome = "refused"
	// GaveWay: the VACUUM was cancelled so a release, the freeze, an operator or the caller's
	// own end goes first; the caller tries again later.
	GaveWay CleanupOutcome = "gave_way"
	// Failed: every other end, the statement bound's included; the caller tries again later.
	Failed CleanupOutcome = "failed"
)

// cleanupVacuumIsAPopulationTable answers whether $1.$2 is a relation of hnswfreeze.FreezePopulation.
const cleanupVacuumIsAPopulationTable = `select exists (select from pg_catalog.pg_class c
	join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	where n.nspname = $1 and c.relname = $2 and ` + hnswfreeze.FreezePopulation + `)`

// cycleCleanups reads each table of the record whose current cycle has rebuilt at least one index
// and whose cleanup has not started, with the indexes it rebuilt and each valid HNSW index its table
// has now, by its schema-qualified name as the catalog spells it.
const cycleCleanups = `select t.table_name, t.rebuilt,
	coalesce((select array_agg(n.nspname || '.' || ic.relname)
		from pg_catalog.pg_class c
		join pg_catalog.pg_namespace cn on cn.oid = c.relnamespace
		join pg_catalog.pg_index i on i.indrelid = c.oid
		join pg_catalog.pg_class ic on ic.oid = i.indexrelid
		join pg_catalog.pg_namespace n on n.oid = ic.relnamespace
		join pg_catalog.pg_am am on am.oid = ic.relam
		where cn.nspname || '.' || c.relname = t.table_name and am.amname = 'hnsw' and i.indisvalid), '{}')
	from public.index_upkeep_tables t
	where t.cleanup_started_at is null and cardinality(t.rebuilt) > 0`

// errNoGauge is the gauge guard's reading where the server has no gauge.
var errNoGauge = errors.New("no database gauge is configured")

// indexScansPattern reads the index scans of a heap's summary.
var indexScansPattern = regexp.MustCompile(`: index scans: ([0-9]+)`)

// CleanupVacuum runs one VACUUM (VERBOSE, INDEX_CLEANUP ON, PARALLEL 0) of table, written
// <schema>.<table> as the catalog spells it, under the upkeep's key, guards, record and
// classification, on the process's one maintenance connection, so the call adds no connection and
// never runs beside another maintenance statement.
//
// CleanupVacuum answers Busy at once while a cycle's cleanup is owed and not yet started, while
// this process's maintenance connection is taken, or while another session holds UPKP. Busy can
// last hours: a rebuild runs for hours, and an owed cycle cleanup stays owed for as long as its
// guards refuse it, behind another index build of the database included.
//
// Its guards are the pause, freezing, the gauge and load, on one fresh reading; a refusal answers
// Refused with the guard and its reading, writes nothing to the record and logs the refusal. A
// start writes the call's row of index_upkeep_runs, and its end that row's outcome; a completed call
// also writes the heap's removable cutoff, as a full transaction ID, to index_upkeep_cutoffs. The
// VACUUM waits at most CleanupVacuumLockWait for its table's lock and runs at most
// Config.CleanupVacuumBound; its end maps to the caller as completed to Completed, a cancel (R10's
// give-way, the near-limit cancel, an operator's cancel, or the end of ctx, which cancels the
// statement) to GaveWay, and every other end, the statement bound's included, to Failed. It holds no
// lock between calls: every return gives the key back and closes the connection.
//
// It returns an error only for a table it refuses before any attempt, one not in
// hnswfreeze.FreezePopulation or a name that is not <schema>.<table>, and ErrNotBuilt.
func (u *Upkeep) CleanupVacuum(ctx context.Context, table string) (CleanupResult, error) {
	if err := u.built(); err != nil {
		return CleanupResult{}, err
	}
	schema, name, ok := splitTable(table)
	if !ok {
		return CleanupResult{}, fmt.Errorf("indexupkeep: a cleanup vacuum names its table as <schema>.<table>, not %q", table)
	}
	var vacuumable bool
	if err := u.store.Pool.QueryRow(ctx, cleanupVacuumIsAPopulationTable, schema, name).Scan(&vacuumable); err != nil {
		return u.failedBeforeStart(table, fmt.Errorf("read whether %s is a table the freeze may vacuum: %w", table, err)), nil
	}
	if !vacuumable {
		return CleanupResult{}, fmt.Errorf("indexupkeep: %q is no table, partition or materialized view of this database that this login may vacuum (hnswfreeze.FreezePopulation)", table)
	}
	owed, err := u.cycleCleanupOwed(ctx)
	if err != nil {
		return u.failedBeforeStart(table, err), nil
	}
	if owed != "" || !u.take() {
		return CleanupResult{Outcome: Busy}, nil
	}
	defer u.release()

	var reports []string
	var noticed sync.Mutex
	conn, err := u.dial(ctx, store.MaintenanceCleanupApplication, func(notice *pgconn.Notice) {
		noticed.Lock()
		reports = append(reports, notice.Message)
		noticed.Unlock()
	})
	if err != nil {
		return u.failedBeforeStart(table, err), nil
	}
	keyHeld := false
	defer func() { u.hangUp(conn, keyHeld) }()
	if keyHeld, err = takeKey(ctx, conn); err != nil {
		return u.failedBeforeStart(table, err), nil
	}
	if !keyHeld {
		return CleanupResult{Outcome: Busy}, nil
	}

	admission, err := u.admitCleanupVacuum(ctx)
	if err != nil {
		return u.failedBeforeStart(table, err), nil
	}
	if !admission.Admitted {
		u.log().Info(LineRefused, append([]any{"table", table, "statement", StatementCleanupVacuum, "guard", admission.Guard}, readingFields(admission.Reading)...)...)
		return CleanupResult{Outcome: Refused, Guard: describe(admission)}, nil
	}
	start, err := u.recordCleanupVacuumStart(ctx, conn, table, admission.Reading)
	if err != nil {
		return u.failedBeforeStart(table, err), nil
	}
	u.log().Info(LineStarted, append(append([]any{"table", table, "statement", StatementCleanupVacuum, "call", start.run},
		readingFields(admission.Reading)...), "backend", start.backend)...)

	result := CleanupResult{Outcome: Failed}
	err = setCleanupVacuumSession(ctx, conn, u.cleanupVacuumBound())
	if err == nil {
		started := time.Now()
		_, err = conn.Exec(ctx, `VACUUM (VERBOSE, INDEX_CLEANUP ON, PARALLEL 0) `+pgx.Identifier{schema, name}.Sanitize())
		result.Took = time.Since(started)
		if err == nil {
			result.NextXID, err = nextXID(ctx, conn)
		}
	}
	noticed.Lock()
	result.Reports = slices.Clone(reports)
	noticed.Unlock()
	u.endCleanupVacuum(conn, table, start, err, &result)
	return result, nil
}

// cycleCleanupOwed answers the table whose cycle's cleanup is owed and not yet started, "" where
// none is: a table the setting names whose current cycle has rebuilt every valid HNSW index it has
// that is not retired, and whose cleanup has not started.
func (u *Upkeep) cycleCleanupOwed(ctx context.Context) (string, error) {
	rows, err := u.store.Pool.Query(ctx, cycleCleanups)
	if err != nil {
		return "", fmt.Errorf("read the cycles whose cleanup is owed: %w", err)
	}
	type cycle struct {
		table            string
		rebuilt, indexes []string
	}
	cycles, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (cycle, error) {
		var c cycle
		err := row.Scan(&c.table, &c.rebuilt, &c.indexes)
		return c, err
	})
	if err != nil {
		return "", fmt.Errorf("read the cycles whose cleanup is owed: %w", err)
	}
	for _, c := range cycles {
		schema, name, ok := splitTable(c.table)
		if !ok || !slices.ContainsFunc(u.config.Tables, func(m namedtables.Match) bool { return m.Matches(schema, name) }) {
			continue
		}
		owed := true
		for _, index := range c.indexes {
			if !u.retired(index) && !slices.Contains(c.rebuilt, index) {
				owed = false
				break
			}
		}
		if owed {
			return c.table, nil
		}
	}
	return "", nil
}

// admitCleanupVacuum reads the pause, the oldest relation and the freeze threshold, and one fresh
// gauge reading, and judges a cleanup_vacuum's start by them (Admit).
func (u *Upkeep) admitCleanupVacuum(ctx context.Context) (Admission, error) {
	in := GuardInput{Statement: StatementCleanupVacuum, CPUBar: u.config.CPUBar, StatementCores: 1}
	if err := u.store.Pool.QueryRow(ctx, `select paused from public.index_upkeep_state`).Scan(&in.Paused); err != nil {
		return Admission{}, fmt.Errorf("read the pause: %w", err)
	}
	oldest, err := hnswfreeze.Oldest(ctx, u.store.Pool)
	if err != nil {
		return Admission{}, err
	}
	in.OldestName, in.OldestAge = oldest.Name, oldest.Age
	if in.FreezeThreshold, err = hnswfreeze.Threshold(ctx, u.store.Pool, u.config.FreezeThreshold); err != nil {
		return Admission{}, err
	}
	if u.gauge == nil {
		in.GaugeErr = errNoGauge
	} else {
		reading, err := u.gauge.Read(ctx)
		if err != nil {
			in.GaugeErr = err
		} else {
			in.Reading = &reading
		}
	}
	in.Now = time.Now()
	return Admit(in), nil
}

// cleanupVacuumStart is what a call's start recorded.
type cleanupVacuumStart struct {
	run           int64
	backend       uint32
	instanceStart time.Time
	readings      string
}

// recordCleanupVacuumStart writes the call's row of index_upkeep_runs, in its own transaction, with
// the backend of conn, the session that holds the key and runs the VACUUM.
func (u *Upkeep) recordCleanupVacuumStart(ctx context.Context, conn *pgx.Conn, table string, reading map[string]any) (cleanupVacuumStart, error) {
	encoded, err := json.Marshal(reading)
	if err != nil {
		return cleanupVacuumStart{}, fmt.Errorf("encode the readings: %w", err)
	}
	start := cleanupVacuumStart{readings: string(encoded)}
	var backendStart time.Time
	if err := conn.QueryRow(ctx, `select pg_backend_pid(), backend_start, pg_postmaster_start_time()
		from pg_stat_activity where pid = pg_backend_pid()`).Scan(&start.backend, &backendStart, &start.instanceStart); err != nil {
		return cleanupVacuumStart{}, fmt.Errorf("read the maintenance backend: %w", err)
	}
	if err := u.store.Pool.QueryRow(ctx, `insert into public.index_upkeep_runs (table_name, started_at, instance_start, backend, backend_start, readings)
		values ($1, clock_timestamp(), $2, $3, $4, $5::jsonb) returning id`,
		table, start.instanceStart, int32(start.backend), backendStart, start.readings).Scan(&start.run); err != nil {
		return cleanupVacuumStart{}, fmt.Errorf("record the cleanup vacuum's start: %w", err)
	}
	return start, nil
}

// setCleanupVacuumSession bounds the session a call's VACUUM runs on: lock_timeout at
// CleanupVacuumLockWait; statement_timeout at bound; transaction_timeout, where it exists, at 0, since
// from PostgreSQL 17 it ends the session when it fires and its race with statement_timeout would
// leave a timed-out call recorded either way (hnswfreeze's vacuum clears it for the same reason);
// and client_connection_check_interval at 0, as every maintenance session sets it.
func setCleanupVacuumSession(ctx context.Context, conn *pgx.Conn, bound time.Duration) error {
	if _, err := conn.Exec(ctx, `select set_config('lock_timeout', $1, false), set_config('statement_timeout', $2, false),
		case when current_setting('transaction_timeout', true) is null then null
		     else set_config('transaction_timeout', '0', false) end,
		set_config('client_connection_check_interval', '0', false)`,
		strconv.FormatInt(CleanupVacuumLockWait.Milliseconds(), 10)+"ms", strconv.FormatInt(bound.Milliseconds(), 10)+"ms"); err != nil {
		return fmt.Errorf("bound the cleanup vacuum's session: %w", err)
	}
	return nil
}

// cleanupVacuumBound is the configuration's CleanupVacuumBound, DefaultCleanupVacuumBound where it
// is zero.
func (u *Upkeep) cleanupVacuumBound() time.Duration {
	if u.config.CleanupVacuumBound > 0 {
		return u.config.CleanupVacuumBound
	}
	return DefaultCleanupVacuumBound
}

// nextXID reads pg_snapshot_xmax(pg_current_snapshot()) on conn.
func nextXID(ctx context.Context, conn *pgx.Conn) (uint64, error) {
	var text string
	if err := conn.QueryRow(ctx, `select pg_snapshot_xmax(pg_current_snapshot())::text`).Scan(&text); err != nil {
		return 0, fmt.Errorf("read the next transaction ID: %w", err)
	}
	next, err := strconv.ParseUint(text, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("read the next transaction ID %q: %w", text, err)
	}
	return next, nil
}

// endCleanupVacuum classifies a call's end, writes it to the call's row and, for a completed call,
// the table's removable cutoff, sets result's outcome and logs the cleanup line. It writes on a
// context of its own, since the caller's may have ended the call.
func (u *Upkeep) endCleanupVacuum(conn *pgx.Conn, table string, start cleanupVacuumStart, err error, result *CleanupResult) {
	ctx, cancel := context.WithTimeout(context.Background(), connectionTimeout)
	defer cancel()
	evidence := Evidence{Statement: StatementCleanupVacuum, Responded: true, Err: err}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		evidence.StatementTimeout = isStatementTimeout(pgErr)
	}
	if err != nil && conn.IsClosed() {
		var instanceStart time.Time
		if readErr := u.store.Pool.QueryRow(ctx, `select pg_postmaster_start_time()`).Scan(&instanceStart); readErr == nil {
			evidence.InstanceStartChanged = !instanceStart.Equal(start.instanceStart)
		}
	}
	outcome := Classify(evidence)
	switch outcome {
	case OutcomeCompleted:
		result.Outcome = Completed
	case OutcomeCancelled:
		result.Outcome = GaveWay
	default:
		result.Outcome = Failed
	}
	fields := []any{"table", table, "call", start.run, "verbose", true, "outcome", outcome}
	var cutoff string
	var errText *string
	if err != nil {
		text := err.Error()
		errText = &text
	}
	if outcome == OutcomeCompleted {
		heap := heapSummary(result.Reports, table)
		if scans := indexScansPattern.FindStringSubmatch(heap); scans != nil {
			fields = append(fields, "index_scans", scans[1])
		} else {
			fields = append(fields, "index_scans", "unknown")
		}
		if low, _, cutoffErr := vacuumreport.RemovableCutoff(heap); cutoffErr == nil {
			cutoff = strconv.FormatUint(vacuumreport.FullXID(low, result.NextXID), 10)
			fields = append(fields, "removable_cutoff", cutoff)
		} else {
			text := fmt.Sprintf("read the heap's removable cutoff: %v", cutoffErr)
			errText = &text
		}
	}
	fields = append(fields, "duration", result.Took, "readings", start.readings)
	if pgErr != nil {
		fields = append(fields, "sqlstate", pgErr.Code)
	}
	if errText != nil {
		fields = append(fields, "error", *errText)
	}
	const end = `update public.index_upkeep_runs set ended_at = clock_timestamp(), outcome = $2, took = $3::double precision * interval '1 microsecond', error = $4
		where id = $1 returning ended_at`
	var writeErr error
	if cutoff != "" {
		_, writeErr = u.store.Pool.Exec(ctx, `with ended as (`+end+`)
			insert into public.index_upkeep_cutoffs (table_name, removable_cutoff, ended_at, run)
			select $5, $6::numeric, ended_at, $1 from ended
			on conflict (table_name) do update set removable_cutoff = excluded.removable_cutoff, ended_at = excluded.ended_at, run = excluded.run`,
			start.run, string(outcome), float64(result.Took.Microseconds()), errText, table, cutoff)
	} else {
		_, writeErr = u.store.Pool.Exec(ctx, end, start.run, string(outcome), float64(result.Took.Microseconds()), errText)
	}
	if writeErr != nil {
		fields = append(fields, "record_error", writeErr.Error())
	}
	if outcome == OutcomeCompleted && writeErr == nil {
		u.log().Info(LineCleanup, fields...)
	} else {
		u.log().Warn(LineCleanup, fields...)
	}
}

// heapSummary is the heap's summary among a VACUUM VERBOSE's reports, "" where none is: the message
// that starts `finished vacuuming "<database>.<schema>.<table>": index scans: `, the database's name
// left as any, so its TOAST table's summary is never taken for it.
func heapSummary(reports []string, table string) string {
	for _, report := range reports {
		first, _, _ := strings.Cut(report, "\n")
		relation, found := strings.CutPrefix(first, `finished vacuuming "`)
		if !found {
			continue
		}
		relation, _, _ = strings.Cut(relation, `": index scans: `)
		if _, qualified, ok := strings.Cut(relation, "."); ok && qualified == table {
			return report
		}
	}
	return ""
}

// failedBeforeStart logs a call that failed before it sent anything and answers Failed.
func (u *Upkeep) failedBeforeStart(table string, err error) CleanupResult {
	u.log().Warn(LineCleanup, "table", table, "verbose", true, "outcome", OutcomeFailure, "error", err.Error())
	return CleanupResult{Outcome: Failed}
}
