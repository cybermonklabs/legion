package indexupkeep

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// stateRow is index_upkeep_state's one row: the gauge's configuration and health, and the pause.
type stateRow struct {
	gauge       string
	firstPassAt *time.Time
	goodAt      *time.Time
	gaugeError  *string
	paused      bool
}

// tableRow is one table's row of index_upkeep_tables.
type tableRow struct {
	name                 string
	optionOwned          bool
	firstSeenOff         bool
	cycleDueAt           *time.Time
	held                 []byte
	rebuilt              []string
	lastRebuildAt        *time.Time
	cleanupStartedAt     *time.Time
	cleanupInstanceStart *time.Time
	cleanupBackend       *uint32
	cleanupBackendStart  *time.Time
	cleanupReadings      []byte
	cleanupVacuumCount   *int64
	cleanupPhase         *string
	cleanupIndexScans    *int64
	cleanupSampledAt     *time.Time
}

// indexRow is one index's row of index_upkeep.
type indexRow struct {
	name                 string
	table                string
	oid                  uint32
	size                 int64
	population           float64
	upd, del             int64
	dueNow               bool
	rebuildStartedAt     *time.Time
	rebuildInstanceStart *time.Time
	rebuildBackend       *uint32
	rebuildBackendStart  *time.Time
	rebuildWorkers       *int32
	rebuildReadings      []byte
}

// startReadings is what the record keeps beside a start, which the line of its end repeats when a
// later pass finds that end: the readings that admitted it and, for a rebuild, the index's size and
// population at the start and the build memory.
type startReadings struct {
	Reading    map[string]any `json:"reading"`
	SizeBefore int64          `json:"size_before,omitempty"`
	Population float64        `json:"population,omitempty"`
	Memory     string         `json:"memory,omitempty"`
}

// readings decodes a start's readings, the zero value where they do not decode.
func readings(raw []byte) startReadings {
	var r startReadings
	_ = json.Unmarshal(raw, &r)
	return r
}

// readingJSON is a start's reading as the lines print it.
func readingJSON(reading map[string]any) string {
	encoded, err := json.Marshal(reading)
	if err != nil {
		return err.Error()
	}
	return string(encoded)
}

func (u *Upkeep) readState(ctx context.Context) (stateRow, error) {
	var s stateRow
	if err := u.store.Pool.QueryRow(ctx, `select gauge, gauge_first_pass_at, gauge_good_at, gauge_error, paused
		from public.index_upkeep_state`).Scan(&s.gauge, &s.firstPassAt, &s.goodAt, &s.gaugeError, &s.paused); err != nil {
		return stateRow{}, fmt.Errorf("read the upkeep's state: %w", err)
	}
	return s, nil
}

func (u *Upkeep) readTables(ctx context.Context) (map[string]*tableRow, error) {
	rows, err := u.store.Pool.Query(ctx, `select table_name, option_owned, first_seen_option_off, cycle_due_at, held, rebuilt,
		last_rebuild_at, cleanup_started_at, cleanup_instance_start, cleanup_backend, cleanup_backend_start, cleanup_readings,
		cleanup_vacuum_count, cleanup_phase, cleanup_index_scans, cleanup_sampled_at
		from public.index_upkeep_tables`)
	if err != nil {
		return nil, fmt.Errorf("read the upkeep's tables: %w", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*tableRow, error) {
		t := &tableRow{}
		err := row.Scan(&t.name, &t.optionOwned, &t.firstSeenOff, &t.cycleDueAt, &t.held, &t.rebuilt, &t.lastRebuildAt,
			&t.cleanupStartedAt, &t.cleanupInstanceStart, &t.cleanupBackend, &t.cleanupBackendStart, &t.cleanupReadings,
			&t.cleanupVacuumCount, &t.cleanupPhase, &t.cleanupIndexScans, &t.cleanupSampledAt)
		return t, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the upkeep's tables: %w", err)
	}
	tables := make(map[string]*tableRow, len(read))
	for _, t := range read {
		tables[t.name] = t
	}
	return tables, nil
}

func (u *Upkeep) readIndexes(ctx context.Context) (map[string]*indexRow, error) {
	rows, err := u.store.Pool.Query(ctx, `select index_name, table_name, index_oid, size_bytes, population, tup_upd, tup_del, due_now,
		rebuild_started_at, rebuild_instance_start, rebuild_backend, rebuild_backend_start, rebuild_workers, rebuild_readings
		from public.index_upkeep`)
	if err != nil {
		return nil, fmt.Errorf("read the upkeep's indexes: %w", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*indexRow, error) {
		i := &indexRow{}
		err := row.Scan(&i.name, &i.table, &i.oid, &i.size, &i.population, &i.upd, &i.del, &i.dueNow,
			&i.rebuildStartedAt, &i.rebuildInstanceStart, &i.rebuildBackend, &i.rebuildBackendStart, &i.rebuildWorkers, &i.rebuildReadings)
		return i, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the upkeep's indexes: %w", err)
	}
	indexes := make(map[string]*indexRow, len(read))
	for _, i := range read {
		indexes[i.name] = i
	}
	return indexes, nil
}

// exec runs one write of the record on the shared pool, a transaction of its own.
func (u *Upkeep) exec(ctx context.Context, what, sql string, args ...any) error {
	if _, err := u.store.Pool.Exec(ctx, sql, args...); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

// heldNewerThan is the condition that keeps a hold written after a statement's start ($3): a
// give-way or the near-limit cancel recorded while it ran says more of what held the cycle than
// the cancel its own end reads.
const heldNewerThan = `held is not null and (held->>'at')::timestamptz >= $3`

// hold records what held table's cycle: reason, the time, and fields. With since set, it keeps a
// hold written at or after since.
func (u *Upkeep) hold(ctx context.Context, table, reason string, at time.Time, since *time.Time, fields map[string]any) error {
	held := map[string]any{"reason": reason, "at": at.UTC().Format(time.RFC3339Nano)}
	for key, value := range fields {
		held[key] = value
	}
	encoded, err := json.Marshal(held)
	if err != nil {
		return fmt.Errorf("encode what held %s: %w", table, err)
	}
	if since == nil {
		return u.exec(ctx, "record what held "+table, `update public.index_upkeep_tables set held = $2 where table_name = $1`, table, encoded)
	}
	return u.exec(ctx, "record what held "+table, `update public.index_upkeep_tables set held = $2
		where table_name = $1 and not (`+heldNewerThan+`)`, table, encoded, *since)
}

// clearRebuild is the assignments that clear a rebuild's start once its end is decided. They keep
// its backend, pid and backend_start, which a start's undecided end no longer needs: a lock watch
// can tell the GiveWays of a backend it cancelled after that backend's own process has already
// recorded the cancel, and the GiveWays finds the cycle it held by that backend (GiveWays.record).
const clearRebuild = `rebuild_started_at = null, rebuild_instance_start = null, rebuild_workers = null, rebuild_readings = null`

// rebaseline writes index's baseline after a completed rebuild, observed or found: its OID, size,
// population and counters now, due no longer; clears its start; and adds it to its table's rebuilt.
func (u *Upkeep) rebaseline(ctx context.Context, index, table string, oid uint32, size int64, population float64, upd, del int64) error {
	if err := u.exec(ctx, "record the rebuild of "+index, `update public.index_upkeep set index_oid = $2, size_bytes = $3, population = $4,
		tup_upd = $5, tup_del = $6, due_now = false, baseline_at = now(), `+clearRebuild+` where index_name = $1`,
		index, oid, size, population, upd, del); err != nil {
		return err
	}
	return u.exec(ctx, "record the rebuild of "+index+" in its cycle", `update public.index_upkeep_tables
		set rebuilt = case when $2 = any(rebuilt) then rebuilt else array_append(rebuilt, $2) end, last_rebuild_at = now()
		where table_name = $1`, table, index)
}

// clearRebuildStart clears index's start, decided otherwise than completed.
func (u *Upkeep) clearRebuildStart(ctx context.Context, index string) error {
	return u.exec(ctx, "clear the start of "+index, `update public.index_upkeep set `+clearRebuild+` where index_name = $1`, index)
}

// completeCycle ends table's cycle with its completed cleanup, observed or found: no cycle due, no
// graph rebuilt, nothing holding it, no start.
func (u *Upkeep) completeCycle(ctx context.Context, table string) error {
	return u.exec(ctx, "record the cleanup of "+table, `update public.index_upkeep_tables set cycle_due_at = null, rebuilt = '{}',
		held = null, last_rebuild_at = null, `+clearCleanup+` where table_name = $1`, table)
}

// clearCleanup is the assignments that clear a cycle cleanup's start and samples, its backend kept
// as clearRebuild keeps a rebuild's.
const clearCleanup = `cleanup_started_at = null, cleanup_instance_start = null, cleanup_readings = null,
	cleanup_vacuum_count = null, cleanup_phase = null, cleanup_index_scans = null, cleanup_sampled_at = null`

// clearCleanupStart clears table's cleanup start, decided otherwise than completed, so the cleanup
// stays owed and runs again.
func (u *Upkeep) clearCleanupStart(ctx context.Context, table string) error {
	return u.exec(ctx, "clear the cleanup start of "+table, `update public.index_upkeep_tables set `+clearCleanup+` where table_name = $1`, table)
}

// forget deletes table's rows from the record.
func (u *Upkeep) forget(ctx context.Context, table string) error {
	if err := u.exec(ctx, "forget the indexes of "+table, `delete from public.index_upkeep where table_name = $1`, table); err != nil {
		return err
	}
	return u.exec(ctx, "forget "+table, `delete from public.index_upkeep_tables where table_name = $1`, table)
}
