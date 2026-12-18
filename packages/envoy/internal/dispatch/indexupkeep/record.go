package indexupkeep

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
)

// stateRow is index_upkeep_state's one row: the gauge's configuration and health, the pause, and
// whether a cycle's rebuild goes before a want at the next start (cycleTurn).
type stateRow struct {
	gauge       string
	firstPassAt *time.Time
	goodAt      *time.Time
	gaugeError  *string
	paused      bool
	cycleTurn   bool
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
	statementEndedAt     *time.Time // when the end of the table's last rebuild or cleanup was decided
	cleanupSeconds       *float64   // the duration of its last completed cleanup (recordedSeconds)
	namedAt              time.Time  // when a process last stamped it as one its setting names (stamp)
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
	horizon              *uint64  // the horizon of the last completed rebuild the record took with proof of the index it produced, nil where none is known
	filenode             *uint32  // the file node that rebuild produced, which the horizon holds for
	rebuildSeconds       *float64 // the duration of its last completed rebuild (recordedSeconds)
}

// startReadings is what the record keeps beside a start, which the line of its end repeats when a
// later pass finds that end: the readings that admitted it and, for a rebuild, the index's size and
// population at the start, the build memory, whether a want started it, the horizon it read before
// its REINDEX, and the OID and file node of the index it builds, which a pass reads from
// pg_stat_progress_create_index while it runs: a later pass that finds the rebuild completed records
// the horizon only where the index's name now names that OID and file node.
type startReadings struct {
	Reading     map[string]any `json:"reading"`
	SizeBefore  int64          `json:"size_before,omitempty"`
	Population  float64        `json:"population,omitempty"`
	Memory      string         `json:"memory,omitempty"`
	Wanted      bool           `json:"wanted,omitempty"`
	Horizon     uint64         `json:"horizon,omitempty"`
	NewOID      uint32         `json:"new_oid,omitempty"`
	NewFilenode uint32         `json:"new_filenode,omitempty"`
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

// parseXID reads an xid8 as its text, nil where the column is null.
func parseXID(text *string) (*uint64, error) {
	if text == nil {
		return nil, nil
	}
	value, err := strconv.ParseUint(*text, 10, 64)
	if err != nil {
		return nil, fmt.Errorf("read the transaction ID %q: %w", *text, err)
	}
	return &value, nil
}

// xidText is an xid8's text for a query parameter that the query casts ($n::text::xid8), nil for
// none.
func xidText(value uint64) *string {
	if value == 0 {
		return nil
	}
	text := strconv.FormatUint(value, 10)
	return &text
}

func (u *Upkeep) readState(ctx context.Context) (stateRow, error) {
	var s stateRow
	if err := u.store.Pool.QueryRow(ctx, `select gauge, gauge_first_pass_at, gauge_good_at, gauge_error, paused, cycle_turn
		from public.index_upkeep_state`).Scan(&s.gauge, &s.firstPassAt, &s.goodAt, &s.gaugeError, &s.paused, &s.cycleTurn); err != nil {
		return stateRow{}, fmt.Errorf("read the upkeep's state: %w", err)
	}
	return s, nil
}

func (u *Upkeep) readTables(ctx context.Context) (map[string]*tableRow, error) {
	rows, err := u.store.Pool.Query(ctx, `select table_name, option_owned, first_seen_option_off, cycle_due_at, held, rebuilt,
		last_rebuild_at, cleanup_started_at, cleanup_instance_start, cleanup_backend, cleanup_backend_start, cleanup_readings,
		cleanup_vacuum_count, cleanup_phase, cleanup_index_scans, cleanup_sampled_at, statement_ended_at, cleanup_seconds, named_at
		from public.index_upkeep_tables`)
	if err != nil {
		return nil, fmt.Errorf("read the upkeep's tables: %w", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*tableRow, error) {
		t := &tableRow{}
		err := row.Scan(&t.name, &t.optionOwned, &t.firstSeenOff, &t.cycleDueAt, &t.held, &t.rebuilt, &t.lastRebuildAt,
			&t.cleanupStartedAt, &t.cleanupInstanceStart, &t.cleanupBackend, &t.cleanupBackendStart, &t.cleanupReadings,
			&t.cleanupVacuumCount, &t.cleanupPhase, &t.cleanupIndexScans, &t.cleanupSampledAt, &t.statementEndedAt, &t.cleanupSeconds,
			&t.namedAt)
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

// pendingWant is a named table's oldest pending want: its transaction ID and time.
type pendingWant struct {
	table string
	xid   uint64
	at    time.Time
}

// readWants reads each table's oldest pending want, by table.
func (u *Upkeep) readWants(ctx context.Context) (map[string]pendingWant, error) {
	rows, err := u.store.Pool.Query(ctx, `select distinct on (table_name) table_name, wanted_xid::text, wanted_at
		from public.index_upkeep_wants order by table_name, wanted_xid`)
	if err != nil {
		return nil, fmt.Errorf("read the wants: %w", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pendingWant, error) {
		var w pendingWant
		var text string
		if err := row.Scan(&w.table, &text, &w.at); err != nil {
			return w, err
		}
		xid, err := parseXID(&text)
		if err == nil {
			w.xid = *xid
		}
		return w, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the wants: %w", err)
	}
	wants := make(map[string]pendingWant, len(read))
	for _, w := range read {
		wants[w.table] = w
	}
	return wants, nil
}

func (u *Upkeep) readIndexes(ctx context.Context) (map[string]*indexRow, error) {
	rows, err := u.store.Pool.Query(ctx, `select index_name, table_name, index_oid, size_bytes, population, tup_upd, tup_del, due_now,
		rebuild_started_at, rebuild_instance_start, rebuild_backend, rebuild_backend_start, rebuild_workers, rebuild_readings,
		rebuild_horizon::text, rebuild_filenode, rebuild_seconds
		from public.index_upkeep`)
	if err != nil {
		return nil, fmt.Errorf("read the upkeep's indexes: %w", err)
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (*indexRow, error) {
		i := &indexRow{}
		var horizon *string
		err := row.Scan(&i.name, &i.table, &i.oid, &i.size, &i.population, &i.upd, &i.del, &i.dueNow,
			&i.rebuildStartedAt, &i.rebuildInstanceStart, &i.rebuildBackend, &i.rebuildBackendStart, &i.rebuildWorkers, &i.rebuildReadings,
			&horizon, &i.filenode, &i.rebuildSeconds)
		if err == nil {
			i.horizon, err = parseXID(horizon)
		}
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

// rebuildIdentity is what a completed rebuild that this process saw end produced, which the clean
// horizon holds for: the snapshot xmin the rebuild read before its REINDEX and the file node of the
// index it produced. Its zero value, for a completion a later pass found, records no horizon.
type rebuildIdentity struct {
	horizon  uint64
	filenode uint32
}

// identityArgs is identity's horizon and file node as query parameters, null where unknown.
func (i rebuildIdentity) identityArgs() (*string, *uint32) {
	if i.horizon == 0 {
		return nil, nil
	}
	return xidText(i.horizon), &i.filenode
}

// rebaseline writes index's baseline after a completed rebuild of its table's due cycle, observed or
// found: its OID, size, population and counters now, due no longer, and the rebuild's identity;
// clears its start; and adds it to its table's rebuilt. It writes, in one transaction, only where
// the record still holds the start at started, and answers whether it did: a write that fails
// leaves the start, so a later pass decides the end.
func (u *Upkeep) rebaseline(ctx context.Context, index, table string, started time.Time, oid uint32, size int64, population float64, upd, del int64, identity rebuildIdentity) (bool, error) {
	horizon, filenode := identity.identityArgs()
	claimed := false
	err := pgx.BeginFunc(ctx, u.store.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update public.index_upkeep set index_oid = $2, size_bytes = $3, population = $4,
			tup_upd = $5, tup_del = $6, due_now = false, baseline_at = now(), rebuild_horizon = $7::text::xid8, rebuild_filenode = $8,
			`+clearRebuild+` where index_name = $1 and rebuild_started_at = $9`, index, oid, size, population, upd, del, horizon, filenode, started)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		claimed = true
		_, err = tx.Exec(ctx, `update public.index_upkeep_tables
			set rebuilt = case when $2 = any(rebuilt) then rebuilt else array_append(rebuilt, $2) end, last_rebuild_at = now()
			where table_name = $1`, table, index)
		return err
	})
	if err != nil {
		return false, fmt.Errorf("record the rebuild of %s in its cycle: %w", index, err)
	}
	return claimed, nil
}

// recordRebuild writes a completed rebuild outside a due cycle, as a want's, observed or found: the
// index's OID and the rebuild's identity, and clears its start. It keeps the index's baseline, from
// which its cycle falls due, and adds nothing to its table's cycle. It writes only where the record
// still holds the start at started, and answers whether it did.
func (u *Upkeep) recordRebuild(ctx context.Context, index string, started time.Time, oid uint32, identity rebuildIdentity) (bool, error) {
	horizon, filenode := identity.identityArgs()
	tag, err := u.store.Pool.Exec(ctx, `update public.index_upkeep set index_oid = $2, rebuild_horizon = $3::text::xid8,
		rebuild_filenode = $4, `+clearRebuild+` where index_name = $1 and rebuild_started_at = $5`, index, oid, horizon, filenode, started)
	if err != nil {
		return false, fmt.Errorf("record the rebuild of %s: %w", index, err)
	}
	return tag.RowsAffected() > 0, nil
}

// claimRebuildEnd clears index's start where the record still holds it at started, and answers
// whether it did, so each end is recorded and logged once: by whichever of the statement's own
// process and a later pass decides it first. A backend that a termination or a restart ends frees
// UPKP as it exits, before its process reads the error, and a pass in that window decides the start
// too; the later of the two, and any end that would clear a later start of the same index, finds no
// start at started.
func (u *Upkeep) claimRebuildEnd(ctx context.Context, index string, started time.Time) (bool, error) {
	tag, err := u.store.Pool.Exec(ctx, `update public.index_upkeep set `+clearRebuild+` where index_name = $1 and rebuild_started_at = $2`, index, started)
	if err != nil {
		return false, fmt.Errorf("clear the start of %s: %w", index, err)
	}
	return tag.RowsAffected() > 0, nil
}

// completeCycle ends table's cycle with its completed cleanup, observed or found: no cycle due, no
// graph rebuilt, nothing holding it, no start. It writes only where the record still holds the
// cleanup's start at started, and answers whether it did.
func (u *Upkeep) completeCycle(ctx context.Context, table string, started time.Time) (bool, error) {
	tag, err := u.store.Pool.Exec(ctx, `update public.index_upkeep_tables set cycle_due_at = null, rebuilt = '{}',
		held = null, last_rebuild_at = null, `+clearCleanup+` where table_name = $1 and cleanup_started_at = $2`, table, started)
	if err != nil {
		return false, fmt.Errorf("record the cleanup of %s: %w", table, err)
	}
	return tag.RowsAffected() > 0, nil
}

// clearCleanup is the assignments that clear a cycle cleanup's start and samples, its backend kept
// as clearRebuild keeps a rebuild's.
const clearCleanup = `cleanup_started_at = null, cleanup_instance_start = null, cleanup_readings = null,
	cleanup_vacuum_count = null, cleanup_phase = null, cleanup_index_scans = null, cleanup_sampled_at = null`

// claimCleanupEnd clears table's cleanup start where the record still holds it at started, and
// answers whether it did, as claimRebuildEnd does for a rebuild. A cleanup whose end is not
// completed stays owed and runs again.
func (u *Upkeep) claimCleanupEnd(ctx context.Context, table string, started time.Time) (bool, error) {
	tag, err := u.store.Pool.Exec(ctx, `update public.index_upkeep_tables set `+clearCleanup+` where table_name = $1 and cleanup_started_at = $2`,
		table, started)
	if err != nil {
		return false, fmt.Errorf("clear the cleanup start of %s: %w", table, err)
	}
	return tag.RowsAffected() > 0, nil
}

// forget deletes table's rows from the record, its wants among them.
func (u *Upkeep) forget(ctx context.Context, table string) error {
	if err := u.exec(ctx, "forget the indexes of "+table, `delete from public.index_upkeep where table_name = $1`, table); err != nil {
		return err
	}
	if err := u.exec(ctx, "forget the wants of "+table, `delete from public.index_upkeep_wants where table_name = $1`, table); err != nil {
		return err
	}
	return u.exec(ctx, "forget "+table, `delete from public.index_upkeep_tables where table_name = $1`, table)
}
