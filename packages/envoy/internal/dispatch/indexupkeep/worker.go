package indexupkeep

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LinePass is the line of a pass that could not read or write what it needed; the next pass reads
// everything again.
const LinePass = "dispatch: index upkeep pass"

// Run makes the upkeep's passes under its lease, every Interval (Config.Interval in a test), the
// first at once, as the server's other leased loops run (duty.RunLeasedTo), until ctx ends, and, in
// every process whether or not it holds the lease, stamps the tables its setting names at the same
// cadence (stampEvery). A statement a pass sent outlives the pass, and ctx too.
func (u *Upkeep) Run(ctx context.Context, leases duty.Leases) {
	if err := u.built(); err != nil {
		u.log().Error(LinePass, "error", err)
		return
	}
	every := u.config.Interval
	if every <= 0 {
		every = Interval
	}
	go u.stampEvery(ctx, every)
	duty.RunLeasedTo(ctx, u.log(), leases, Lease, every, duty.TickAtStart, u.Pass)
}

// Pass is one pass of the upkeep, in this order:
//
//  1. It reads the record's state and, where a gauge is configured, the gauge once, recording its
//     answer; with none, it logs so once per process.
//  2. Where the oldest relation the freeze may vacuum reaches the near-limit age, it cancels a
//     running rebuild, whose snapshot holds that relation's freeze back, and records and logs the
//     give-way to freezing. No vacuum is cancelled for freezing.
//  3. It reads each named table with its graphs, records each first seen, rebases a zero
//     population, makes the cycle due when a graph is (Due), and starts again a cycle whose cleanup
//     has not started within the restart window of its last rebuild (StaleCycle).
//  4. On each table no statement of the record runs on, it resets the option of a table that no
//     server has named for NamedSettle (unnamed), and sets it off on a named table once its cycle
//     has rebuilt each graph or the server owns it.
//  5. While any backend holds UPKP, or where it cancelled a rebuild at step 2, it starts nothing
//     more: the cancelled backend's end, and with it the release of UPKP, comes in its own time,
//     and a pass that read it gone would drop the leftover it left and start beside the freeze.
//  6. It reads the record again and decides each start the record holds undecided from the catalog
//     (Classify with no response). Where a start's backend still ran when step 3 read the catalog,
//     it starts nothing more: that start can have ended since, its process recording its end and
//     freeing UPKP, and the catalog then names the index its rebuild replaced; the next pass reads
//     both again.
//  7. It drops the leftovers of the record's tables, and forgets each table that no server has
//     named for NamedSettle once nothing of it is undecided, its option is reset and no leftover
//     remains.
//  8. It starts the rebuild a want calls for (wantedStep), else the next statement of the cycle due
//     longest (NextStatement), if its guards admit it (Admit), on a goroutine of its own, and
//     returns.
//
// At its end, whatever ended it, it logs the overdue warning of each cycle past its deadline and the
// telemetry warning of a gauge with no good reading for longer than the failing age.
func (u *Upkeep) Pass(ctx context.Context) {
	if err := u.built(); err != nil {
		u.log().Error(LinePass, "error", err)
		return
	}
	if err := u.pass(ctx); err != nil && ctx.Err() == nil {
		u.log().Error(LinePass, "error", err)
	}
	if err := u.warn(ctx); err != nil && ctx.Err() == nil {
		u.log().Error(LinePass, "error", err)
	}
}

// passReadings is what the first steps of a pass read that its start judges by.
type passReadings struct {
	now       time.Time
	state     stateRow
	reading   *dbgauge.Reading
	gaugeErr  error
	oldest    hnswfreeze.Relation
	threshold int64
	// gaveWay is whether the near-limit check cancelled a rebuild in this pass.
	gaveWay bool
}

func (u *Upkeep) pass(ctx context.Context) error {
	var r passReadings
	if err := u.store.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&r.now); err != nil {
		return fmt.Errorf("read the database's clock: %w", err)
	}
	var err error
	if r.state, err = u.readState(ctx); err != nil {
		return err
	}
	if err := u.readGauge(ctx, &r); err != nil {
		return err
	}
	if err := u.nearLimit(ctx, &r); err != nil {
		return err
	}
	tables, err := u.readTables(ctx)
	if err != nil {
		return err
	}
	indexes, err := u.readIndexes(ctx)
	if err != nil {
		return err
	}
	recorded := make([]string, 0, len(tables))
	for name := range tables {
		recorded = append(recorded, name)
	}
	// Checked before the catalog read: a start whose backend has gone by then has ended, and the
	// catalog shows its end.
	runningAtRead, err := u.anyRunning(ctx, tables, indexes)
	if err != nil {
		return err
	}
	catalog, err := u.readCatalog(ctx, u.store.Pool, recorded)
	if err != nil {
		return err
	}
	if err := u.recordCycles(ctx, r.now, catalog, tables, indexes); err != nil {
		return err
	}
	u.changeOptions(ctx, r.now, catalog, tables, indexes)
	if err := u.sampleRebuilds(ctx, indexes); err != nil {
		return err
	}
	if u.beforeKeyCheck != nil {
		u.beforeKeyCheck()
	}
	holders, err := u.keyHolders(ctx)
	if err != nil || len(holders) > 0 || r.gaveWay {
		return err
	}
	if tables, err = u.readTables(ctx); err != nil {
		return err
	}
	if indexes, err = u.readIndexes(ctx); err != nil {
		return err
	}
	running, err := u.decideStarts(ctx, catalog, tables, indexes)
	if err != nil || running || runningAtRead {
		return err
	}
	proceed, remaining, err := u.dropLeftovers(ctx, indexes, recorded)
	if err != nil || !proceed {
		return err
	}
	if err := u.forgetLeft(ctx, r.now, catalog, tables, indexes, remaining); err != nil {
		return err
	}
	return u.startNext(ctx, &r, catalog)
}

// readGauge reads the gauge once, where one is configured, and records its answer: a configuration
// that differs from the record's starts its first pass now. With no gauge it logs so, once per
// process.
func (u *Upkeep) readGauge(ctx context.Context, r *passReadings) error {
	if r.state.gauge != u.gaugeConfig {
		if err := u.exec(ctx, "record the gauge's configuration", `update public.index_upkeep_state set gauge = $1,
			gauge_first_pass_at = $2, gauge_good_at = null, gauge_error = null`, u.gaugeConfig, r.now); err != nil {
			return err
		}
	}
	if u.gauge == nil {
		if u.noGaugeLogged.CompareAndSwap(false, true) {
			u.log().Info(LineNoGauge)
		}
		return nil
	}
	reading, err := u.gauge.Read(ctx)
	if err != nil {
		r.gaugeErr = err
		return u.exec(ctx, "record the gauge's error", `update public.index_upkeep_state set gauge_error = $1`, err.Error())
	}
	r.reading = &reading
	return u.exec(ctx, "record the gauge's reading", `update public.index_upkeep_state set gauge_good_at = $1, gauge_error = null`, r.now)
}

// nearLimit reads the oldest relation the freeze may vacuum and the freeze threshold, and where that
// relation's age reaches the near-limit age it cancels each backend that holds UPKP as a rebuild,
// whose snapshot holds the freeze back: it records freezing as what held the rebuild's cycle, sends
// pg_cancel_backend to that backend, pid and backend_start both, logs the give-way, and marks the
// pass as one that gave way (passReadings.gaveWay).
func (u *Upkeep) nearLimit(ctx context.Context, r *passReadings) error {
	var err error
	if r.oldest, err = hnswfreeze.Oldest(ctx, u.store.Pool); err != nil {
		return err
	}
	if r.threshold, err = hnswfreeze.Threshold(ctx, u.store.Pool, u.config.FreezeThreshold); err != nil {
		return err
	}
	limit := u.config.NearLimit
	if limit <= 0 {
		maxAge, err := hnswfreeze.FreezeMaxAge(ctx, u.store.Pool)
		if err != nil {
			return err
		}
		limit = maxAge - NearLimitMargin
	}
	if r.oldest.Age < limit {
		return nil
	}
	holders, err := u.keyHolders(ctx)
	if err != nil {
		return err
	}
	to := fmt.Sprintf("freezing %s age %d", r.oldest.Name, r.oldest.Age)
	for _, holder := range holders {
		if holder.application != store.MaintenanceReindexApplication {
			continue
		}
		var table string
		err := u.store.Pool.QueryRow(ctx, `select table_name from public.index_upkeep where rebuild_backend = $1 and rebuild_backend_start = $2`,
			holder.pid, holder.backendStart).Scan(&table)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("read the rebuild of backend %d: %w", holder.pid, err)
		}
		if table != "" {
			if err := u.hold(ctx, table, "freezing", r.now, nil, map[string]any{"relation": r.oldest.Name, "age": r.oldest.Age,
				"near_limit": limit, "pid": holder.pid}); err != nil {
				return err
			}
		}
		var signalled bool
		if err := u.store.Pool.QueryRow(ctx, `select coalesce((select pg_catalog.pg_cancel_backend(pid) from pg_catalog.pg_stat_activity
			where pid = $1 and backend_start = $2), false)`, holder.pid, holder.backendStart).Scan(&signalled); err != nil {
			return fmt.Errorf("cancel the rebuild of backend %d: %w", holder.pid, err)
		}
		if signalled {
			r.gaveWay = true
			logGaveWay(u.log(), holder.pid, holder.backendStart, holder.application, StatementRebuild, table, to, "")
		}
	}
	return nil
}

// recordCycles records each named table first seen with its graphs and each graph first seen,
// rebases a zero population, makes a table's cycle due when one of its graphs is, and starts again
// a stale cycle.
func (u *Upkeep) recordCycles(ctx context.Context, now time.Time, catalog map[string]*catalogTable, tables map[string]*tableRow, indexes map[string]*indexRow) error {
	// The restart window runs from the later of a cycle's last rebuild and the end of the last
	// rebuild or cleanup of any other table, and no cycle starts again while any start is
	// undecided: time in which another table's statement, a want's rebuild or another cycle's
	// cleanup, held the key is no delay of the cycle's own, and counts for no restart. The cycle's
	// own failed or cancelled statements move nothing, so a cleanup that releases keep cancelling
	// still starts its cycle again past the window.
	running := anyUndecided(tables, indexes)
	for _, name := range sortedKeys(catalog) {
		t := catalog[name]
		if !u.named(t.schema, t.name) {
			continue
		}
		row, ok := tables[name]
		if !ok {
			if len(t.graphs) == 0 {
				continue
			}
			row = &tableRow{name: name, firstSeenOff: optionIsOff(t.option)}
			if err := u.exec(ctx, "record "+name, `insert into public.index_upkeep_tables (table_name, first_seen_option_off)
				values ($1, $2) on conflict (table_name) do nothing`, name, row.firstSeenOff); err != nil {
				return err
			}
			tables[name] = row
		}
		for _, graph := range t.graphs {
			population, err := u.population(ctx, t, graph)
			if err != nil {
				return err
			}
			index, ok := indexes[graph.qualified()]
			if !ok {
				index = &indexRow{name: graph.qualified(), table: name, oid: graph.oid, size: graph.size, population: population,
					upd: t.upd, del: t.del, dueNow: row.firstSeenOff && !row.optionOwned}
				if err := u.exec(ctx, "record "+index.name, `insert into public.index_upkeep (index_name, table_name, index_oid, size_bytes,
					population, tup_upd, tup_del, due_now, baseline_at) values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
					on conflict (index_name) do nothing`, index.name, name, index.oid, index.size, index.population, index.upd, index.del,
					index.dueNow, now); err != nil {
					return err
				}
				indexes[index.name] = index
			}
			due, rebase, _ := Due(Baseline{Size: index.size, Population: index.population, Upd: index.upd, Del: index.del, DueNow: index.dueNow},
				Current{Size: graph.size, Population: population, Upd: t.upd, Del: t.del, Partition: t.partition})
			if rebase {
				if err := u.exec(ctx, "rebase "+index.name, `update public.index_upkeep set population = $2, size_bytes = $3, baseline_at = $4
					where index_name = $1`, index.name, population, graph.size, now); err != nil {
					return err
				}
				index.population, index.size = population, graph.size
			}
			if due && row.cycleDueAt == nil {
				if err := u.exec(ctx, "make the cycle of "+name+" due", `update public.index_upkeep_tables set cycle_due_at = $2
					where table_name = $1 and cycle_due_at is null`, name, now); err != nil {
					return err
				}
				row.cycleDueAt = &now
			}
		}
		if row.lastRebuildAt != nil && !running &&
			StaleCycle(laterOf(*row.lastRebuildAt, otherEnded(name, tables)), row.cleanupStartedAt != nil, now, u.restartWindow()) {
			if err := u.exec(ctx, "start the cycle of "+name+" again", `update public.index_upkeep_tables set rebuilt = '{}', last_rebuild_at = null
				where table_name = $1`, name); err != nil {
				return err
			}
			u.log().Info(LineCycleRestarted, "table", name, "last_rebuild_at", row.lastRebuildAt.UTC().Format(time.RFC3339Nano),
				"restart_window", u.restartWindow())
			row.rebuilt, row.lastRebuildAt = nil, nil
		}
	}
	return nil
}

// laterOf is the later of t and since, t where since is nil.
func laterOf(t time.Time, since *time.Time) time.Time {
	if since != nil && since.After(t) {
		return *since
	}
	return t
}

// otherEnded is the latest end of a rebuild or cleanup of a table of the record other than table,
// nil where none has ended.
func otherEnded(table string, tables map[string]*tableRow) *time.Time {
	var latest *time.Time
	for name, row := range tables {
		if name != table && row.statementEndedAt != nil && (latest == nil || row.statementEndedAt.After(*latest)) {
			latest = row.statementEndedAt
		}
	}
	return latest
}

// sampleRebuilds records, for each rebuild the record holds undecided whose backend still runs, the
// OID and the file node of the index pg_stat_progress_create_index shows it building, once that is
// no longer the index it started from: REINDEX INDEX CONCURRENTLY names the old index while it
// initializes and the new one while it builds and validates it. A later pass that finds the rebuild
// completed records its horizon only where the index's name then names that OID and file node.
func (u *Upkeep) sampleRebuilds(ctx context.Context, indexes map[string]*indexRow) error {
	for _, name := range sortedKeys(indexes) {
		index := indexes[name]
		if index.rebuildStartedAt == nil || index.rebuildBackend == nil || index.rebuildBackendStart == nil {
			continue
		}
		var oid, filenode uint32
		err := u.store.Pool.QueryRow(ctx, `select p.index_relid, c.relfilenode from pg_catalog.pg_stat_progress_create_index p
			join pg_catalog.pg_stat_activity a on a.pid = p.pid and a.backend_start = $2
			join pg_catalog.pg_class c on c.oid = p.index_relid
			where p.pid = $1 and p.index_relid <> $3`, *index.rebuildBackend, *index.rebuildBackendStart, index.oid).Scan(&oid, &filenode)
		if err == pgx.ErrNoRows {
			continue
		}
		if err != nil {
			return fmt.Errorf("read the index %s's rebuild builds: %w", name, err)
		}
		if err := u.exec(ctx, "record the index "+name+"'s rebuild builds", `update public.index_upkeep
			set rebuild_readings = rebuild_readings || jsonb_build_object('new_oid', $2::bigint, 'new_filenode', $3::bigint)
			where index_name = $1 and rebuild_started_at = $4`, name, int64(oid), int64(filenode), *index.rebuildStartedAt); err != nil {
			return err
		}
	}
	return nil
}

// undecided reports whether the record holds a start on table whose end is not decided.
func undecided(table string, row *tableRow, indexes map[string]*indexRow) bool {
	if row.cleanupStartedAt != nil {
		return true
	}
	for _, index := range indexes {
		if index.table == table && index.rebuildStartedAt != nil {
			return true
		}
	}
	return false
}

// anyUndecided reports whether the record holds a start on any of its tables whose end is not
// decided.
func anyUndecided(tables map[string]*tableRow, indexes map[string]*indexRow) bool {
	for name, row := range tables {
		if undecided(name, row, indexes) {
			return true
		}
	}
	return false
}

// anyRunning reports whether the backend of any start the record holds undecided still runs, by its
// pid and backend_start both.
func (u *Upkeep) anyRunning(ctx context.Context, tables map[string]*tableRow, indexes map[string]*indexRow) (bool, error) {
	for _, index := range indexes {
		if index.rebuildStartedAt != nil && index.rebuildBackend != nil && index.rebuildBackendStart != nil {
			if alive, err := u.backendAlive(ctx, *index.rebuildBackend, *index.rebuildBackendStart); err != nil || alive {
				return alive, err
			}
		}
	}
	for _, row := range tables {
		if row.cleanupStartedAt != nil && row.cleanupBackend != nil && row.cleanupBackendStart != nil {
			if alive, err := u.backendAlive(ctx, *row.cleanupBackend, *row.cleanupBackendStart); err != nil || alive {
				return alive, err
			}
		}
	}
	return false, nil
}

// changeOptions makes the option changes on each table of the record on which no start is
// undecided: it resets the option of a table that no server has named for NamedSettle (unnamed),
// and sets it off on a named table that the server owns or whose cycle has rebuilt each of its
// graphs, recording that the server owns it, so it stays off while the table stays named. It leaves
// a table that another process's setting still names as it is. A change that does not get its lock
// is tried at the next pass.
func (u *Upkeep) changeOptions(ctx context.Context, now time.Time, catalog map[string]*catalogTable, tables map[string]*tableRow, indexes map[string]*indexRow) {
	for _, name := range sortedKeys(tables) {
		row := tables[name]
		t, exists := catalog[name]
		if !exists || undecided(name, row, indexes) {
			continue
		}
		if !u.namedQualified(name) {
			if t.option != "" && u.unnamed(row, now) && u.changeOption(ctx, t, optionReset) {
				t.option = ""
			}
			continue
		}
		rebuiltEach := len(row.rebuilt) > 0 && !slices.ContainsFunc(t.graphs, func(g catalogIndex) bool {
			return !slices.Contains(row.rebuilt, g.qualified())
		})
		if !row.optionOwned && !rebuiltEach {
			continue
		}
		if !optionIsOff(t.option) {
			if !u.changeOption(ctx, t, optionOff) {
				continue
			}
			t.option = optionOff
		}
		if !row.optionOwned {
			if err := u.exec(ctx, "record that the server owns the option of "+name, `update public.index_upkeep_tables set option_owned = true
				where table_name = $1`, name); err != nil {
				u.log().Error(LinePass, "error", err)
				continue
			}
			row.optionOwned = true
		}
	}
}

// decideStarts decides each start the record holds undecided, with no backend holding UPKP: a
// start whose backend still runs, by its pid and backend_start both, is running, and the pass then
// starts nothing; any other is decided by Classify with no response and logged. Where recording an
// end fails, the start stays in the record and the pass starts nothing either, so no statement starts
// over that start and a later pass decides it.
func (u *Upkeep) decideStarts(ctx context.Context, catalog map[string]*catalogTable, tables map[string]*tableRow, indexes map[string]*indexRow) (bool, error) {
	var instanceStart time.Time
	if err := u.store.Pool.QueryRow(ctx, `select pg_postmaster_start_time()`).Scan(&instanceStart); err != nil {
		return false, fmt.Errorf("read the instance's start: %w", err)
	}
	running := false
	for _, name := range sortedKeys(indexes) {
		index := indexes[name]
		if index.rebuildStartedAt == nil {
			continue
		}
		if index.rebuildBackend != nil && index.rebuildBackendStart != nil {
			alive, err := u.backendAlive(ctx, *index.rebuildBackend, *index.rebuildBackendStart)
			if err != nil {
				return false, err
			}
			if alive {
				running = true
				continue
			}
		}
		oid, _, err := u.indexNow(ctx, name)
		if err != nil {
			return false, err
		}
		outcome := Classify(Evidence{Statement: StatementRebuild, InstanceStartChanged: index.rebuildInstanceStart == nil ||
			!index.rebuildInstanceStart.Equal(instanceStart), OIDChanged: oid != 0 && oid != index.oid})
		start := readings(index.rebuildReadings)
		workers := 0
		if index.rebuildWorkers != nil {
			workers = int(*index.rebuildWorkers)
		}
		if u.endRebuild(ctx, rebuildEnd{table: index.table, index: name, oid: index.oid, sizeBefore: start.SizeBefore,
			population: start.Population, workers: workers, memory: start.Memory, reading: start.Reading,
			started: *index.rebuildStartedAt, outcome: outcome, horizon: start.Horizon, newOID: start.NewOID, newFilenode: start.NewFilenode}) {
			running = true
		}
		index.rebuildStartedAt = nil
	}
	for _, name := range sortedKeys(tables) {
		row := tables[name]
		if row.cleanupStartedAt == nil {
			continue
		}
		if row.cleanupBackend != nil && row.cleanupBackendStart != nil {
			alive, err := u.backendAlive(ctx, *row.cleanupBackend, *row.cleanupBackendStart)
			if err != nil {
				return false, err
			}
			if alive {
				running = true
				continue
			}
		}
		// The count is read now, with no backend holding UPKP, not at the pass's catalog read: a
		// cleanup that ended between the two has already counted.
		var count int64
		if t, ok := catalog[name]; ok {
			if err := u.store.Pool.QueryRow(ctx, `select coalesce(pg_catalog.pg_stat_get_vacuum_count($1), 0)`, t.oid).Scan(&count); err != nil {
				return false, fmt.Errorf("read the vacuum count of %s: %w", name, err)
			}
		}
		outcome := Classify(Evidence{Statement: StatementCleanup, InstanceStartChanged: row.cleanupInstanceStart == nil ||
			!row.cleanupInstanceStart.Equal(instanceStart), VacuumCountRose: row.cleanupVacuumCount != nil && count > *row.cleanupVacuumCount})
		phase := ""
		if row.cleanupPhase != nil {
			phase = *row.cleanupPhase
		}
		if u.endCleanup(ctx, cleanupEnd{table: name, started: *row.cleanupStartedAt, reading: readings(row.cleanupReadings).Reading,
			outcome: outcome, phase: phase, scans: row.cleanupIndexScans, sampledAt: row.cleanupSampledAt}) {
			running = true
		}
		row.cleanupStartedAt = nil
		if outcome == OutcomeCompletedFound {
			row.cycleDueAt, row.rebuilt, row.lastRebuildAt = nil, nil, nil
		}
	}
	return running, nil
}

// forgetLeft deletes the rows of each table that no server has named for NamedSettle (unnamed), or
// whose table is gone, once no start on it is undecided, its option is reset and no leftover of its
// indexes remains: until then the record keeps it, so a later pass decides its starts and drops its
// leftovers.
func (u *Upkeep) forgetLeft(ctx context.Context, now time.Time, catalog map[string]*catalogTable, tables map[string]*tableRow, indexes map[string]*indexRow, remaining map[string]bool) error {
	for _, name := range sortedKeys(tables) {
		t, exists := catalog[name]
		if exists && !u.unnamed(tables[name], now) || remaining[name] || undecided(name, tables[name], indexes) {
			continue
		}
		if exists && t.option != "" {
			continue
		}
		if err := u.forget(ctx, name); err != nil {
			return err
		}
		delete(tables, name)
	}
	return nil
}

// candidate is a statement a pass may start: the table it is for, the step, and for a cycle's
// statement the time the cycle became due.
type candidate struct {
	table string
	step  CycleStep
	dueAt time.Time
}

// startNext starts the next statement whose guards admit it. Its candidates, in order: the cleanup
// that each due cycle owes, the cycle due longest first, since a delay past the restart window
// throws away that cycle's rebuilds; then the rebuild a want calls for (wantedStep) and the next
// rebuild of the cycle due longest that has one (dueSteps), the want's first unless the last start
// was a wanted rebuild (the state's cycle_turn), so a stream of wants cannot starve a due cycle, or
// unless the cut applies at this pass (wantCut): the cycle has been due for half the deadline, or
// the want could leave it too little time to finish by its deadline; the pass then logs the want
// held once.
// A refusal records the guard and its reading as what held the table and logs them, and the pass
// tries the next candidate; the pause refuses each, so it ends the pass. A wanted rebuild that
// starts records the want as what held the cycle due longest only where that cycle's own rebuild
// was not refused in this pass, so the refusal stays the reason the record keeps. With no gauge,
// the no-gauge line, logged once, says why no rebuild starts, and no refusal of the gauge guard is
// logged.
func (u *Upkeep) startNext(ctx context.Context, r *passReadings, catalog map[string]*catalogTable) error {
	tables, err := u.readTables(ctx)
	if err != nil {
		return err
	}
	var candidates []candidate
	var cycle candidate
	for _, c := range u.dueSteps(catalog, tables) {
		switch {
		case c.step.Statement == StatementCleanup:
			candidates = append(candidates, c)
		case c.step.Statement == StatementRebuild && cycle.table == "":
			cycle = c
		}
	}
	indexes, err := u.readIndexes(ctx)
	if err != nil {
		return err
	}
	var want candidate
	if want.table, want.step, err = u.wantedStep(ctx, catalog, indexes); err != nil {
		return err
	}
	cut := u.wantCut(r.now, catalog, tables, indexes, cycle, want)
	if r.state.cycleTurn || cut.applies {
		candidates = append(candidates, cycle, want)
	} else {
		candidates = append(candidates, want, cycle)
	}
	held := cycle.table
	for _, c := range candidates {
		if c.step.Statement == "" {
			continue
		}
		stop, began, err := u.tryStart(ctx, r, catalog, c, held)
		if err != nil {
			return err
		}
		if stop {
			if began && cut.applies && !r.state.paused && c.table == cycle.table && c.step == cycle.step && want.step.Statement != "" {
				return u.holdWant(ctx, want, cycle, cut)
			}
			return nil
		}
		if c.table == cycle.table && c.step == cycle.step {
			held = ""
		}
	}
	return nil
}

// wantCut is the decision, made again at each pass, that the head cycle, the cycle due longest that
// still has a rebuild, takes the turn over a want. It applies while either holds: the cycle has been
// due for half the cycle deadline (half_deadline); or the room cut leaves no room, because a
// statement of the cycle's remainder, each of its graphs not yet rebuilt and its cleanup, or the
// want's own rebuild has no recorded duration (unrecorded), or the want's rebuild at its recorded
// duration would leave the cycle less time than its remainder before its deadline (deadline_room).
// Only the head cycle is judged: another due cycle waits behind it whatever the want does. A want
// of the head cycle's own table whose rebuild is of a graph the cycle has not yet rebuilt is no
// cut, since that rebuild is a step of the cycle (rebaselineIndex).
type wantCut struct {
	applies          bool
	reason           string
	remaining, taken time.Duration
	room             time.Duration
	// unrecorded names the first statement with no recorded duration, "" where each has one.
	unrecorded string
}

func (u *Upkeep) wantCut(now time.Time, catalog map[string]*catalogTable, tables map[string]*tableRow, indexes map[string]*indexRow, cycle, want candidate) wantCut {
	if cycle.table == "" || want.step.Statement == "" {
		return wantCut{}
	}
	row := tables[cycle.table]
	if want.table == cycle.table && !slices.Contains(row.rebuilt, want.step.Target) {
		return wantCut{}
	}
	deadline := u.cycleDeadline()
	cut := wantCut{room: cycle.dueAt.Add(deadline).Sub(now)}
	var seconds []*float64
	note := func(s *float64, statement string) {
		if s == nil && cut.unrecorded == "" {
			cut.unrecorded = statement
		}
	}
	for _, graph := range catalog[cycle.table].graphs {
		if slices.Contains(row.rebuilt, graph.qualified()) {
			continue
		}
		var s *float64
		if index, ok := indexes[graph.qualified()]; ok {
			s = index.rebuildSeconds
		}
		note(s, string(StatementRebuild)+" "+graph.qualified())
		seconds = append(seconds, s)
	}
	note(row.cleanupSeconds, string(StatementCleanup)+" "+cycle.table)
	seconds = append(seconds, row.cleanupSeconds)
	var wanted *float64
	if index, ok := indexes[want.step.Target]; ok {
		wanted = index.rebuildSeconds
	}
	note(wanted, string(StatementRebuild)+" "+want.step.Target)
	cut.remaining, _ = Remainder(seconds...)
	cut.taken, _ = Remainder(wanted)
	switch {
	case CycleTakesEveryTurn(cycle.dueAt, now, deadline):
		cut.applies, cut.reason = true, "half_deadline"
	case cut.unrecorded != "":
		cut.applies, cut.reason = true, "unrecorded"
	case !WantLeavesRoom(cycle.dueAt, now, deadline, cut.remaining, cut.taken):
		cut.applies, cut.reason = true, "deadline_room"
	}
	return cut
}

// holdWant logs, once for each want, that want waited behind cycle at a pass where the cut applied,
// with the cut's reason and readings. The cut is judged again at each pass, so the want can start at
// a later pass where it no longer applies.
func (u *Upkeep) holdWant(ctx context.Context, want, cycle candidate, cut wantCut) error {
	tag, err := u.store.Pool.Exec(ctx, `update public.index_upkeep_wants set held_at = now()
		where table_name = $1 and wanted_xid = $2::text::xid8 and held_at is null`, want.table, xidText(want.step.WantedXID))
	if err != nil {
		return fmt.Errorf("record the hold of the want of %s: %w", want.table, err)
	}
	if tag.RowsAffected() > 0 {
		fields := []any{"table", want.table, "wanted_xid", want.step.WantedXID, "cycle", cycle.table,
			"cycle_due_at", cycle.dueAt.UTC().Format(time.RFC3339Nano), "cut", cut.reason, "half_deadline", u.cycleDeadline() / 2,
			"room", cut.room}
		if cut.unrecorded != "" {
			fields = append(fields, "unrecorded", cut.unrecorded)
		} else {
			fields = append(fields, "remaining", cut.remaining, "want_took", cut.taken)
		}
		u.log().Info(LineWantHeld, fields...)
	}
	return nil
}

// tryStart starts c's statement if its guards admit it, and answers whether the pass should stop
// (the statement began, the pause refused it, or the process's maintenance slot or UPKP was taken,
// so no other start can begin either) and whether the statement began. Only a statement that began
// writes the turn: a wanted rebuild records the want as what held the cycle dueTable names, where it
// names one, and sets cycle_turn so the next start goes to the due cycle; a cycle's statement clears
// it.
func (u *Upkeep) tryStart(ctx context.Context, r *passReadings, catalog map[string]*catalogTable, c candidate, dueTable string) (stop, began bool, err error) {
	step := c.step
	t := catalog[c.table]
	input := GuardInput{Statement: step.Statement, Paused: r.state.paused}
	var graph catalogIndex
	if step.Statement == StatementRebuild {
		graph = t.graphs[slices.IndexFunc(t.graphs, func(g catalogIndex) bool { return g.qualified() == step.Target })]
		builds, err := u.otherBuilds(ctx)
		if err != nil {
			return false, false, err
		}
		statementCores := 1.0
		if u.config.BuildWorkers > 0 {
			statementCores += float64(u.config.BuildWorkers)
		}
		input.OldestAge, input.OldestName, input.FreezeThreshold = r.oldest.Age, r.oldest.Name, r.threshold
		input.OtherBuilds, input.Reading, input.GaugeErr, input.Now = len(builds), r.reading, r.gaugeErr, u.now()
		input.CPUBar, input.StatementCores, input.IndexBytes, input.DiskFactor = u.config.CPUBar, statementCores, graph.size, u.config.DiskFactor
	}
	admission := Admit(input)
	if !admission.Admitted {
		fields := map[string]any{"guard": admission.Guard, "statement": step.Statement, "reading": admission.Reading}
		if step.Statement == StatementRebuild {
			fields["index"] = step.Target
		}
		if err := u.hold(ctx, c.table, "guard", r.now, nil, fields); err != nil {
			return false, false, err
		}
		if admission.Guard == GuardGauge && u.gauge == nil {
			return false, false, nil
		}
		line := []any{"table", c.table, "statement", step.Statement}
		if step.Statement == StatementRebuild {
			line = append(line, "index", step.Target)
			if step.WantedXID != 0 {
				line = append(line, "wanted_xid", step.WantedXID)
			}
		}
		u.log().Info(LineRefused, append(append(line, "guard", admission.Guard), readingFields(admission.Reading)...)...)
		return admission.Guard == GuardPause, false, nil
	}
	if step.Statement == StatementRebuild {
		var population float64
		if population, err = u.population(ctx, t, graph); err != nil {
			return false, false, err
		}
		began, err = u.startRebuild(ctx, t, graph, population, admission.Reading, step.WantedXID)
	} else {
		began, err = u.startCleanup(ctx, t, admission.Reading)
	}
	if err != nil || !began {
		return true, false, err
	}
	wanted := step.WantedXID != 0
	if wanted != r.state.cycleTurn {
		if err := u.exec(ctx, "record whose turn the next start is", `update public.index_upkeep_state set cycle_turn = $1`, wanted); err != nil {
			return true, true, err
		}
		r.state.cycleTurn = wanted
	}
	if wanted && dueTable != "" && dueTable != c.table {
		if err := u.hold(ctx, dueTable, "want", r.now, nil, map[string]any{"table": c.table, "wanted_xid": step.WantedXID}); err != nil {
			return true, true, err
		}
	}
	return true, true, nil
}

// dueSteps is the next statement of each named table whose cycle is due, the cycle due longest
// first: its smallest graph not yet rebuilt, else its cleanup (NextStatement).
func (u *Upkeep) dueSteps(catalog map[string]*catalogTable, tables map[string]*tableRow) []candidate {
	var due []*tableRow
	for name, row := range tables {
		if t, ok := catalog[name]; ok && row.cycleDueAt != nil && u.named(t.schema, t.name) {
			due = append(due, row)
		}
	}
	slices.SortFunc(due, func(a, b *tableRow) int {
		return cmp.Or(a.cycleDueAt.Compare(*b.cycleDueAt), cmp.Compare(a.name, b.name))
	})
	steps := make([]candidate, 0, len(due))
	for _, row := range due {
		t := catalog[row.name]
		states := make([]IndexState, len(t.graphs))
		for i, graph := range t.graphs {
			states[i] = IndexState{Name: graph.qualified(), Method: MethodHNSW, Size: graph.size, Rebuilt: slices.Contains(row.rebuilt, graph.qualified())}
		}
		step := NextStatement(TableState{Name: row.name, CleanupStarted: row.cleanupStartedAt != nil, DueAt: *row.cycleDueAt}, states)
		steps = append(steps, candidate{table: row.name, step: step, dueAt: *row.cycleDueAt})
	}
	return steps
}

// wantedStep is the rebuild a want calls for (store.WantIndexUpkeep). First it serves the wants it
// can: for each named table with a pending want, it deletes the wants whose transaction ID is below
// the table's clean horizon (CleanHorizon), every want of a table with no graph, and logs them
// served. Then, of the tables whose oldest remaining want's transaction ID is below this pass's
// snapshot xmin, it takes the one wanted first, by that ID, and its next rebuild (WantedRebuild). A
// want whose transaction ID is at or above that xmin gives its table no priority: a transaction at
// least as old is still open, so a rebuild started now would read a horizon at or below the want's
// ID and serve nothing, and each pass would start it again. It answers no table where no want calls
// for a rebuild now.
func (u *Upkeep) wantedStep(ctx context.Context, catalog map[string]*catalogTable, indexes map[string]*indexRow) (string, CycleStep, error) {
	wants, err := u.readWants(ctx)
	if err != nil || len(wants) == 0 {
		return "", CycleStep{}, err
	}
	var xminText string
	if err := u.store.Pool.QueryRow(ctx, `select pg_snapshot_xmin(pg_current_snapshot())::text`).Scan(&xminText); err != nil {
		return "", CycleStep{}, fmt.Errorf("read the pass's snapshot xmin: %w", err)
	}
	xmin, err := strconv.ParseUint(xminText, 10, 64)
	if err != nil {
		return "", CycleStep{}, fmt.Errorf("read the pass's snapshot xmin %q: %w", xminText, err)
	}
	pending := make([]pendingWant, 0, len(wants))
	for _, w := range wants {
		pending = append(pending, w)
	}
	slices.SortFunc(pending, func(a, b pendingWant) int { return cmp.Or(cmp.Compare(a.xid, b.xid), cmp.Compare(a.table, b.table)) })
	var chosen string
	var step CycleStep
	for _, w := range pending {
		t, ok := catalog[w.table]
		if !ok || !u.named(t.schema, t.name) {
			continue
		}
		graphs := make([]WantedIndex, len(t.graphs))
		for i, graph := range t.graphs {
			graphs[i] = WantedIndex{Name: graph.qualified(), Size: graph.size}
			if index, ok := indexes[graph.qualified()]; ok && index.oid == graph.oid && index.filenode != nil && *index.filenode == graph.filenode {
				graphs[i].Horizon = index.horizon
			}
		}
		horizon, clean := CleanHorizon(graphs)
		if clean || len(graphs) == 0 {
			oldest, err := u.serveWants(ctx, w, horizon, clean)
			if err != nil {
				return "", CycleStep{}, err
			}
			if oldest == 0 {
				continue
			}
			w.xid = oldest
		}
		if chosen != "" || w.xid >= xmin {
			continue
		}
		if next := WantedRebuild(w.xid, graphs); next != "" {
			chosen, step = w.table, CycleStep{Statement: StatementRebuild, Target: next, WantedXID: w.xid}
		}
	}
	return chosen, step, nil
}

// serveWants deletes w's table's wants that its clean horizon serves, those below it, or every want
// of a table with no graph (clean false), logs them served, and answers the transaction ID of the
// table's oldest want that remains, 0 where none does.
func (u *Upkeep) serveWants(ctx context.Context, w pendingWant, horizon uint64, clean bool) (uint64, error) {
	var tag pgconn.CommandTag
	var err error
	if clean {
		tag, err = u.store.Pool.Exec(ctx, `delete from public.index_upkeep_wants where table_name = $1 and wanted_xid < $2::text::xid8`,
			w.table, xidText(horizon))
	} else {
		tag, err = u.store.Pool.Exec(ctx, `delete from public.index_upkeep_wants where table_name = $1`, w.table)
	}
	if err != nil {
		return 0, fmt.Errorf("delete the served wants of %s: %w", w.table, err)
	}
	if tag.RowsAffected() > 0 {
		u.log().Info(LineWantServed, "table", w.table, "wanted_xid", w.xid, "wanted_at", w.at.UTC().Format(time.RFC3339Nano),
			"wants", tag.RowsAffected(), "horizon", horizonField(horizon))
	}
	var oldest *string
	if err := u.store.Pool.QueryRow(ctx, `select (select wanted_xid::text from public.index_upkeep_wants where table_name = $1
		order by wanted_xid limit 1)`, w.table).Scan(&oldest); err != nil {
		return 0, fmt.Errorf("read the oldest want of %s: %w", w.table, err)
	}
	xid, err := parseXID(oldest)
	if err != nil || xid == nil {
		return 0, err
	}
	return *xid, nil
}

// warn logs the two warnings R11 alerts on, at each pass while each holds: the overdue warning of
// each named table whose cycle has been due longer than the cycle deadline, with its due time and
// what last held it, which the record keeps across restarts; and, where a gauge is configured, the
// telemetry warning of a gauge with no good reading for longer than the failing age, measured from
// its last good reading or, for one that never answered, from the first pass with its
// configuration.
func (u *Upkeep) warn(ctx context.Context) error {
	var now time.Time
	if err := u.store.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return fmt.Errorf("read the database's clock: %w", err)
	}
	tables, err := u.readTables(ctx)
	if err != nil {
		return err
	}
	deadline := u.cycleDeadline()
	for _, name := range sortedKeys(tables) {
		row := tables[name]
		if row.cycleDueAt == nil || !u.namedQualified(name) || !Overdue(*row.cycleDueAt, now, deadline) {
			continue
		}
		held, heldAt, heldReading := heldFields(row.held)
		u.log().Warn(LineOverdue, "table", name, "due_at", row.cycleDueAt.UTC().Format(time.RFC3339Nano), "deadline", deadline,
			"held", held, "held_at", heldAt, "held_reading", heldReading)
	}
	if u.gauge == nil {
		return nil
	}
	state, err := u.readState(ctx)
	if err != nil {
		return err
	}
	var first time.Time
	if state.firstPassAt != nil {
		first = *state.firstPassAt
	}
	if !Failing(state.goodAt, first, now, u.failingAge()) {
		return nil
	}
	fields := []any{"gauge", state.gauge, "last_error", ""}
	if state.gaugeError != nil {
		fields[3] = *state.gaugeError
	}
	if state.goodAt != nil {
		fields = append(fields, "last_good_at", state.goodAt.UTC().Format(time.RFC3339Nano))
	} else {
		fields = append(fields, "never_answered", true)
	}
	fields = append(fields, "first_pass_at", first.UTC().Format(time.RFC3339Nano), "failing_after", u.failingAge())
	u.log().Warn(LineGaugeFailing, fields...)
	return nil
}

// heldFields is what a table's held names for the overdue line: its reason, when it was written,
// and the whole record; "none" where nothing held the cycle.
func heldFields(raw []byte) (reason, at, reading string) {
	if raw == nil {
		return "none", "", ""
	}
	var held struct {
		Reason string `json:"reason"`
		At     string `json:"at"`
	}
	_ = json.Unmarshal(raw, &held)
	return held.Reason, held.At, string(raw)
}

func (u *Upkeep) restartWindow() time.Duration {
	if u.config.RestartWindow > 0 {
		return u.config.RestartWindow
	}
	return DefaultRestartWindow
}

func (u *Upkeep) cycleDeadline() time.Duration {
	if u.config.CycleDeadline > 0 {
		return u.config.CycleDeadline
	}
	return DefaultCycleDeadline
}

func (u *Upkeep) failingAge() time.Duration {
	if u.config.FailingAge > 0 {
		return u.config.FailingAge
	}
	return DefaultFailingAge
}

// sortedKeys is m's keys in order, so a pass decides and logs in the same order each time.
func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}
