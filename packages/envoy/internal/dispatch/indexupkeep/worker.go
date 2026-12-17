package indexupkeep

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/dbgauge"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LinePass is the line of a pass that could not read or write what it needed; the next pass reads
// everything again.
const LinePass = "dispatch: index upkeep pass"

// Run makes the upkeep's passes under its lease, every Interval (Config.Interval in a test), the
// first at once, as the server's other leased loops run (duty.RunLeasedTo), until ctx ends. A
// statement a pass sent outlives the pass, and ctx too.
func (u *Upkeep) Run(ctx context.Context, leases duty.Leases) {
	if err := u.built(); err != nil {
		u.log().Error(LinePass, "error", err)
		return
	}
	every := u.config.Interval
	if every <= 0 {
		every = Interval
	}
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
//  4. On each table no statement of the record runs on, it resets the option of a table that left
//     the setting, and sets it off on a named table once its cycle has rebuilt each graph or the
//     server owns it (R6).
//  5. While any backend holds UPKP, or where it cancelled a rebuild at step 2, it starts nothing
//     more: the cancelled backend's end, and with it the release of UPKP, comes in its own time,
//     and a pass that read it gone would drop the leftover it left and start beside the freeze.
//  6. It decides each start the record holds undecided from the catalog (Classify with no
//     response), drops the leftovers of the record's tables, and forgets each table that left the
//     setting once nothing of it is undecided, its option is reset and no leftover remains.
//  7. It starts the next statement of the cycle due longest (NextStatement), if its guards admit it
//     (Admit), on a goroutine of its own, and returns.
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
	catalog, err := u.readCatalog(ctx, recorded)
	if err != nil {
		return err
	}
	if err := u.recordCycles(ctx, r.now, catalog, tables, indexes); err != nil {
		return err
	}
	u.changeOptions(ctx, catalog, tables, indexes)
	holders, err := u.keyHolders(ctx)
	if err != nil || len(holders) > 0 || r.gaveWay {
		return err
	}
	running, err := u.decideStarts(ctx, catalog, tables, indexes)
	if err != nil || running {
		return err
	}
	proceed, remaining, err := u.dropLeftovers(ctx, indexes, recorded)
	if err != nil || !proceed {
		return err
	}
	if err := u.forgetLeft(ctx, catalog, tables, indexes, remaining); err != nil {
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
		if row.lastRebuildAt != nil && !undecided(name, row, indexes) &&
			StaleCycle(*row.lastRebuildAt, row.cleanupStartedAt != nil, now, u.restartWindow()) {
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

// changeOptions makes R6's option changes on each table of the record on which no start is
// undecided: it resets the option of a table that left the setting, and sets it off on a named
// table that the server owns or whose cycle has rebuilt each of its graphs, recording that the
// server owns it, so it stays off while the table stays named. A change that does not get its lock
// is tried at the next pass.
func (u *Upkeep) changeOptions(ctx context.Context, catalog map[string]*catalogTable, tables map[string]*tableRow, indexes map[string]*indexRow) {
	for _, name := range sortedKeys(tables) {
		row := tables[name]
		t, exists := catalog[name]
		if !exists || undecided(name, row, indexes) {
			continue
		}
		if !u.namedQualified(name) {
			if t.option != "" && u.changeOption(ctx, t, optionReset) {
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
// starts nothing; any other is decided by Classify with no response and logged.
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
		u.endRebuild(ctx, rebuildEnd{table: index.table, index: name, oid: index.oid, sizeBefore: start.SizeBefore,
			population: start.Population, workers: workers, memory: start.Memory, reading: start.Reading,
			started: *index.rebuildStartedAt, outcome: outcome})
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
		u.endCleanup(ctx, cleanupEnd{table: name, started: *row.cleanupStartedAt, reading: readings(row.cleanupReadings).Reading,
			outcome: outcome, phase: phase, scans: row.cleanupIndexScans, sampledAt: row.cleanupSampledAt})
		row.cleanupStartedAt = nil
		if outcome == OutcomeCompletedFound {
			row.cycleDueAt, row.rebuilt, row.lastRebuildAt = nil, nil, nil
		}
	}
	return running, nil
}

// forgetLeft deletes the rows of each table that left the setting, or whose table is gone, once no
// start on it is undecided, its option is reset and no leftover of its indexes remains: until then
// the record keeps it, so a later pass decides its starts and drops its leftovers.
func (u *Upkeep) forgetLeft(ctx context.Context, catalog map[string]*catalogTable, tables map[string]*tableRow, indexes map[string]*indexRow, remaining map[string]bool) error {
	for _, name := range sortedKeys(tables) {
		t, exists := catalog[name]
		if exists && u.namedQualified(name) || remaining[name] || undecided(name, tables[name], indexes) {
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

// startNext starts the next statement of the named table whose cycle has been due longest: its
// smallest graph not yet rebuilt, else its cleanup (NextStatement), if the statement's guards admit
// it. A refusal records the guard and its reading as what held the cycle and logs them; with no
// gauge, the no-gauge line, logged once, says why no rebuild starts, and no refusal of the gauge
// guard is logged.
func (u *Upkeep) startNext(ctx context.Context, r *passReadings, catalog map[string]*catalogTable) error {
	tables, err := u.readTables(ctx)
	if err != nil {
		return err
	}
	var due []*tableRow
	for name, row := range tables {
		if t, ok := catalog[name]; ok && row.cycleDueAt != nil && u.named(t.schema, t.name) {
			due = append(due, row)
		}
	}
	if len(due) == 0 {
		return nil
	}
	slices.SortFunc(due, func(a, b *tableRow) int {
		return cmp.Or(a.cycleDueAt.Compare(*b.cycleDueAt), cmp.Compare(a.name, b.name))
	})
	row := due[0]
	t := catalog[row.name]
	states := make([]IndexState, len(t.graphs))
	for i, graph := range t.graphs {
		states[i] = IndexState{Name: graph.qualified(), Method: MethodHNSW, Size: graph.size, Rebuilt: slices.Contains(row.rebuilt, graph.qualified())}
	}
	step := NextStatement(TableState{Name: row.name, CleanupStarted: row.cleanupStartedAt != nil, DueAt: *row.cycleDueAt}, states)
	if step.Statement == "" {
		return nil
	}
	input := GuardInput{Statement: step.Statement, Paused: r.state.paused}
	var graph catalogIndex
	if step.Statement == StatementRebuild {
		graph = t.graphs[slices.IndexFunc(t.graphs, func(g catalogIndex) bool { return g.qualified() == step.Target })]
		builds, err := u.otherBuilds(ctx)
		if err != nil {
			return err
		}
		statementCores := 1.0
		if u.config.BuildWorkers > 0 {
			statementCores += float64(u.config.BuildWorkers)
		}
		input.OldestAge, input.OldestName, input.FreezeThreshold = r.oldest.Age, r.oldest.Name, r.threshold
		input.OtherBuilds, input.Reading, input.GaugeErr, input.Now = len(builds), r.reading, r.gaugeErr, time.Now()
		input.CPUBar, input.StatementCores, input.IndexBytes, input.DiskFactor = u.config.CPUBar, statementCores, graph.size, u.config.DiskFactor
	}
	admission := Admit(input)
	if !admission.Admitted {
		fields := map[string]any{"guard": admission.Guard, "statement": step.Statement, "reading": admission.Reading}
		if step.Statement == StatementRebuild {
			fields["index"] = step.Target
		}
		if err := u.hold(ctx, row.name, "guard", r.now, nil, fields); err != nil {
			return err
		}
		if admission.Guard == GuardGauge && u.gauge == nil {
			return nil
		}
		line := []any{"table", row.name, "statement", step.Statement, "call", false}
		if step.Statement == StatementRebuild {
			line = append(line, "index", step.Target)
		}
		u.log().Info(LineRefused, append(append(line, "guard", admission.Guard), readingFields(admission.Reading)...)...)
		return nil
	}
	if step.Statement == StatementRebuild {
		population, err := u.population(ctx, t, graph)
		if err != nil {
			return err
		}
		return u.startRebuild(ctx, t, graph, population, admission.Reading)
	}
	return u.startCleanup(ctx, t, admission.Reading)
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
