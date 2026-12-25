package upkeeptest

import (
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The application_name of each maintenance backend a sample tells apart.
const (
	storeReindex = store.MaintenanceReindexApplication
	storeCleanup = store.MaintenanceCleanupApplication
	storeFreeze  = store.MaintenanceFreezeApplication
)

// Each judgement below decides one named predicate of cf-rebuild from readings the harness took
// itself (pg_class, pg_index, pg_locks, pg_stat_activity, the upkeep's record) and from the server's
// log lines, read through indexupkeep's message constants. Each is a pure function of its readings,
// so TestEachCaseJudgementFailsOnItsWrongReading feeds every one the reading a wrong build leaves.

// TableState is one read of a table: its vacuum_index_cleanup option and the OID of each index by
// name, its HNSW and its btree indexes apart.
type TableState struct {
	Option string
	HNSW   map[string]uint32
	Btree  map[string]uint32
}

func stateOf(option string, indexes []Index) TableState {
	s := TableState{Option: option, HNSW: map[string]uint32{}, Btree: map[string]uint32{}}
	for _, x := range indexes {
		if !x.Valid {
			continue
		}
		switch x.Method {
		case "hnsw":
			s.HNSW[x.Name] = x.OID
		case "btree":
			s.Btree[x.Name] = x.OID
		}
	}
	return s
}

func changed(before, after map[string]uint32) []string {
	var names []string
	for name, oid := range before {
		if after[name] != oid {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func oidField(l Line, key string) (uint32, bool) {
	v, err := strconv.ParseUint(l.Field(key), 10, 32)
	return uint32(v), err == nil
}

// judgeRebuildOIDs: a rebuild line names the OID its rebuild started from and the one it produced,
// each equal to the index's OID in pg_class as the harness read it before and after the rebuild.
func judgeRebuildOIDs(predicate string, line Line, before, after uint32) error {
	gotBefore, okBefore := oidField(line, "oid_before")
	gotAfter, okAfter := oidField(line, "oid_after")
	if !okBefore || !okAfter || gotBefore != before || gotAfter != after || before == after {
		return failed(predicate, "pg_class read %d before and %d after; the line says oid_before=%q oid_after=%q: %s",
			before, after, line.Field("oid_before"), line.Field("oid_after"), line)
	}
	return nil
}

// judgeFoundCompletion: a rebuild whose server stopped is found completed at a successor's pass,
// with both OIDs as pg_class held them and an unknown duration.
func judgeFoundCompletion(line Line, before, after uint32) error {
	if line.Field("outcome") != string(indexupkeep.OutcomeCompletedFound) || line.Field("duration") != "unknown" {
		return failed("found_names_oids", "not a found completion with duration=unknown: %s", line)
	}
	return judgeRebuildOIDs("found_names_oids", line, before, after)
}

// judgeOptionAfterRebuilds: the option of a named table is never off in a read before every HNSW
// index of the table has a new OID, and it is off at the end.
func judgeOptionAfterRebuilds(initial map[string]uint32, polls []TableState) error {
	for i, poll := range polls {
		if poll.Option != "off" {
			continue
		}
		if left := len(initial) - len(changed(initial, poll.HNSW)); left > 0 {
			return failed("option_after_rebuilds", "read %d found the option off with %d HNSW indexes not yet rebuilt: %v", i, left, poll.HNSW)
		}
		return nil
	}
	return failed("option_after_rebuilds", "the option never read off in %d reads", len(polls))
}

// judgeUntouched: a table the setting does not name keeps its option and every index's OID, and
// no upkeep line names it.
func judgeUntouched(before, after TableState, lines []Line) error {
	if before.Option != after.Option || len(changed(before.HNSW, after.HNSW)) > 0 || len(changed(before.Btree, after.Btree)) > 0 {
		return failed("unnamed_untouched", "%+v became %+v", before, after)
	}
	if len(lines) > 0 {
		return failed("unnamed_untouched", "the upkeep wrote %d lines naming it, first %s", len(lines), lines[0])
	}
	return nil
}

// judgeFirstSight: a graph the server sees for the first time is recorded with its baselines and
// not rebuilt, and its table's option is left as it was.
func judgeFirstSight(before, after TableState, records []IndexRecord) error {
	if moved := changed(before.HNSW, after.HNSW); len(moved) > 0 || before.Option != after.Option {
		return failed("first_sight_kept", "rebuilt %v or changed the option %q to %q", moved, before.Option, after.Option)
	}
	recorded := map[string]bool{}
	for _, r := range records {
		if r.Population >= 0 && r.Bytes > 0 && !r.DueNow {
			recorded[unqualified(r.Index)] = true
		}
	}
	for name := range before.HNSW {
		if !recorded[name] {
			return failed("first_sight_kept", "no baseline recorded for %s: %+v", name, records)
		}
	}
	return nil
}

func unqualified(name string) string {
	if _, after, ok := strings.Cut(name, "."); ok {
		return after
	}
	return name
}

// judgeRebuiltAtOnce: every HNSW index of a table whose option was off at first sight is rebuilt
// at once, and its option stays off in every read.
func judgeRebuiltAtOnce(before TableState, polls []TableState) error {
	if len(polls) == 0 {
		return failed("off_rebuilt_at_once", "no read")
	}
	for i, poll := range polls {
		if poll.Option != "off" {
			return failed("off_rebuilt_at_once", "read %d found the option %q", i, poll.Option)
		}
	}
	last := polls[len(polls)-1]
	if left := len(before.HNSW) - len(changed(before.HNSW, last.HNSW)); left > 0 {
		return failed("off_rebuilt_at_once", "%d of %d HNSW indexes not rebuilt: %v", left, len(before.HNSW), last.HNSW)
	}
	return nil
}

// judgeOptionReset: a table that left the setting has its option reset to its default.
func judgeOptionReset(option string, lines []Line) error {
	if option != "" || !slices.ContainsFunc(lines, func(l Line) bool {
		return l.Field("action") == "reset" && l.Field("outcome") == "done"
	}) {
		return failed("option_reset", "the option reads %q with option lines %q", option, lines)
	}
	return nil
}

// judgeOptionLockBounded: while another session holds a lock that conflicts with the option's
// change, the change waits at most its 30 s, logs lock_not_taken and leaves the option; once the
// lock is gone the next pass makes it.
func judgeOptionLockBounded(waited time.Duration, during string, lines []Line, after string) error {
	bound := 30 * time.Second
	if waited < bound-2*time.Second || waited > bound+15*time.Second {
		return failed("option_lock_bounded", "the change waited %s for the lock, not the 30 s bound", waited)
	}
	if during != "off" || after != "" {
		return failed("option_lock_bounded", "the option read %q under the lock and %q after it", during, after)
	}
	if !slices.ContainsFunc(lines, func(l Line) bool { return l.Field("outcome") == "lock_not_taken" }) {
		return failed("option_lock_bounded", "no lock_not_taken line: %q", lines)
	}
	return nil
}

// judgeNamedElsewhereKept: while another server, one that makes no pass, stamps a table that this
// server's setting does not name, as during a roll that adds the table, this server's passes leave
// its option off and write no option line for it, and the record keeps the table as first seen with
// its option off.
func judgeNamedElsewhereKept(option string, record *TableRecord, lines []Line) error {
	return keptAsFirstSeen("named_elsewhere_kept", option, record, lines)
}

// judgeInsideSettleKept: once no server stamps a recorded table, a server whose setting does not
// name it still leaves its option off, writes no option line for it and keeps its record while the
// table's last stamp is younger than the settle.
func judgeInsideSettleKept(option string, record *TableRecord, lines []Line) error {
	return keptAsFirstSeen("inside_settle_kept", option, record, lines)
}

// keptAsFirstSeen fails predicate unless the option reads off, lines holds no option line, and the
// record holds the table as first seen with its option off.
func keptAsFirstSeen(predicate, option string, record *TableRecord, lines []Line) error {
	if option != "off" || len(lines) > 0 {
		return failed(predicate, "the option reads %q, and the server that does not name the table wrote the option lines %q", option, lines)
	}
	if record == nil || !record.FirstSeenOptionOff {
		return failed(predicate, "the record holds %+v, want the table first seen with its option off", record)
	}
	return nil
}

// judgeSettledReset: once no server has stamped a recorded table for longer than the settle, a pass
// of a server that does not name it resets its option to its default and forgets the table: no row
// of it stays in index_upkeep_tables or index_upkeep.
func judgeSettledReset(option string, tableRows, indexRows int, lines []Line) error {
	if option != "" || !slices.ContainsFunc(lines, func(l Line) bool {
		return l.Field("action") == "reset" && l.Field("outcome") == "done"
	}) {
		return failed("settled_reset", "the option reads %q with the option lines %q", option, lines)
	}
	if tableRows > 0 || indexRows > 0 {
		return failed("settled_reset", "the record still holds %d table row(s) and %d index row(s) of the table", tableRows, indexRows)
	}
	return nil
}

// judgeNoStart: in a phase where no rule makes the index due, nothing starts on it and it keeps
// its OID.
func judgeNoStart(predicate string, started []Line, before, after TableState) error {
	if len(started) > 0 || len(changed(before.HNSW, after.HNSW)) > 0 {
		return failed(predicate, "%d starts, rebuilt %v", len(started), changed(before.HNSW, after.HNSW))
	}
	return nil
}

// judgeRebuilt: once a rule makes index due, the cycle rebuilds it, and nothing rebuilds the
// indexes in keep.
func judgeRebuilt(predicate string, before, after TableState, index string, keep []string) error {
	if before.HNSW[index] == after.HNSW[index] {
		return failed(predicate, "%s kept OID %d", index, before.HNSW[index])
	}
	for _, other := range keep {
		if before.HNSW[other] != after.HNSW[other] {
			return failed(predicate, "%s was rebuilt too", other)
		}
	}
	return nil
}

// judgeRebuiltBySize: once index passes twice its baseline size at an unchanged population, the
// cycle rebuilds it, and its rebuild line starts from more than twice the baseline size and less
// than six times it, which scaling by the table's tripled rows would ask for.
func judgeRebuiltBySize(before, after TableState, index string, line Line, baseline int64) error {
	if before.HNSW[index] == after.HNSW[index] {
		return failed("size_by_predicate", "%s kept OID %d", index, before.HNSW[index])
	}
	sizeBefore, err := strconv.ParseInt(line.Field("size_before"), 10, 64)
	if err != nil || sizeBefore <= 2*baseline || sizeBefore >= 6*baseline {
		return failed("size_by_predicate", "the rebuild started from size_before=%q, not between 2 and 6 times the baseline %d: %s",
			line.Field("size_before"), baseline, line)
	}
	return nil
}

// judgeRefusal: under one guard no rebuild starts, and each refusal line names that guard and
// carries the reading fields want holds, each with its value where want gives one.
func judgeRefusal(predicate string, guard indexupkeep.Guard, refusals, started []Line, want map[string]string) error {
	for _, s := range started {
		if s.Field("statement") == string(indexupkeep.StatementRebuild) {
			return failed(predicate, "a rebuild started under the %s guard: %s", guard, s)
		}
	}
	if len(refusals) == 0 {
		return failed(predicate, "no refusal line under the %s guard", guard)
	}
	for _, r := range refusals {
		if r.Field("guard") != string(guard) {
			return failed(predicate, "refused on %q, not %s: %s", r.Field("guard"), guard, r)
		}
		for key, value := range want {
			if !r.Has(key) || (value != "" && r.Field(key) != value) {
				return failed(predicate, "the refusal's %s is %q, want %q: %s", key, r.Field(key), value, r)
			}
		}
	}
	return nil
}

// judgeAdmitted: once the guard's reading clears, the rebuild starts.
func judgeAdmitted(predicate string, started []Line) error {
	if !slices.ContainsFunc(started, func(l Line) bool { return l.Field("statement") == string(indexupkeep.StatementRebuild) }) {
		return failed(predicate, "no rebuild started once the reading cleared")
	}
	return nil
}

// judgeCleanupPauseOnly: an owed cycle cleanup starts under each guard of a rebuild but the pause,
// and the pause holds it.
func judgeCleanupPauseOnly(startedUnder map[indexupkeep.Guard]bool, startedPaused bool) error {
	for _, guard := range []indexupkeep.Guard{indexupkeep.GuardDisk, indexupkeep.GuardLoad, indexupkeep.GuardGauge,
		indexupkeep.GuardFreezing, indexupkeep.GuardOtherBuilds} {
		if !startedUnder[guard] {
			return failed("cleanup_pause_only", "the owed cleanup did not start under the %s guard", guard)
		}
	}
	if startedPaused {
		return failed("cleanup_pause_only", "the owed cleanup started under the pause")
	}
	return nil
}

// judgeOneWorker: no parallel worker had the cleanup's backend, or a rebuild's, as its leader.
func judgeOneWorker(cleanupWorkers, rebuildWorkers, samples int) error {
	if samples == 0 || cleanupWorkers > 0 || rebuildWorkers > 0 {
		return failed("cleanup_one_worker", "%d samples saw at most %d workers of the cleanup and %d of a rebuild",
			samples, cleanupWorkers, rebuildWorkers)
	}
	return nil
}

// judgeOrphanHoldsKey: the backend of a killed server's statement still runs and holds the key.
func judgeOrphanHoldsKey(holders []Holder, pid int32, application string) error {
	for _, h := range holders {
		if h.PID == pid && h.Application == application {
			return nil
		}
	}
	return failed("orphan_holds_key", "backend %d (%s) holds no key after its server was killed: %+v", pid, application, holders)
}

// judgeCleanupFound: a cleanup whose server was killed is found completed from vacuum_count, which
// rose by one, and no second cleanup starts.
func judgeCleanupFound(lines []Line, startedCleanups int, countAtStart, countNow int64) error {
	found := slices.ContainsFunc(lines, func(l Line) bool { return l.Field("outcome") == string(indexupkeep.OutcomeCompletedFound) })
	if !found || startedCleanups > 0 || countNow != countAtStart+1 {
		return failed("cleanup_found", "found=%v, %d cleanups started again, vacuum_count %d -> %d", found, startedCleanups, countAtStart, countNow)
	}
	return nil
}

// judgeUnfinishedRetried: a rebuild whose orphan was terminated ends unfinished, not as a failure,
// its leftover is dropped, and the index is rebuilt again.
func judgeUnfinishedRetried(rebuild Line, dropped []Line, rebuiltAgain bool) error {
	if rebuild.Field("outcome") != string(indexupkeep.OutcomeUnfinished) || len(dropped) == 0 || !rebuiltAgain {
		return failed("unfinished_retried", "outcome %q, %d drops, rebuilt again %v: %s", rebuild.Field("outcome"), len(dropped), rebuiltAgain, rebuild)
	}
	return nil
}

// judgeForeignBuildKept: another program's concurrent build of a named table's index keeps its
// _ccnew in every read while it runs, completes, and no pass drops its leftover.
func judgeForeignBuildKept(present []bool, buildErr error, dropped []Line) error {
	if len(present) == 0 || slices.Contains(present, false) || buildErr != nil || len(dropped) > 0 {
		return failed("foreign_build_kept", "present in %v, build ended %v, %d drops", present, buildErr, len(dropped))
	}
	return nil
}

// judgeLeftoverDropped: after the pass that follows a rebuild's end, no invalid _ccnew or _ccold of
// the rebuilt index remains, and each one present at the end was dropped by a logged drop.
func judgeLeftoverDropped(atEnd, after []Index, dropped []Line) error {
	if len(after) > 0 {
		return failed("leftover_dropped", "invalid leftovers remain: %+v", after)
	}
	for _, x := range atEnd {
		if !slices.ContainsFunc(dropped, func(l Line) bool { return unqualified(l.Field("leftover")) == x.Name }) {
			return failed("leftover_dropped", "%s is gone with no drop logged: %q", x.Name, dropped)
		}
	}
	return nil
}

// judgeReleaseFirst: a release's waiter cancels the maintenance statement within one interval of
// its lock watch and finishes, and the canceller logs the give-way of that statement's backend,
// pid. gaveWay is the arm's own window of give-way lines; a line of another backend, an earlier
// arm's, is not this statement's give-way.
func judgeReleaseFirst(waited, interval time.Duration, waiterErr error, ended Line, gaveWay []Line, pid int32) error {
	if waiterErr != nil || waited > interval+10*time.Second || !containsPID(gaveWay, pid) ||
		ended.Field("outcome") != string(indexupkeep.OutcomeCancelled) {
		return failed("release_first", "the waiter ended %v after %s (watch %s), the give-ways %q (one of backend %d wanted), the statement ended %q",
			waiterErr, waited, interval, gaveWay, pid, ended.Field("outcome"))
	}
	return nil
}

// judgeReleaseAfterDeadlock: a release that PostgreSQL ended in a deadlock with the rebuild of
// backend pid is tried again under its lock watch, which then cancels that rebuild, and finishes.
func judgeReleaseAfterDeadlock(releaseErr error, ended Line, gaveWay []Line, pid int32) error {
	if releaseErr != nil || ended.Field("outcome") != string(indexupkeep.OutcomeCancelled) ||
		!slices.ContainsFunc(gaveWay, func(l Line) bool { return l.Field("pid") == strconv.Itoa(int(pid)) }) {
		return failed("release_after_deadlock", "the release ended %v, the rebuild of backend %d ended %q, give-ways %q",
			releaseErr, pid, ended.Field("outcome"), gaveWay)
	}
	return nil
}

// judgeForeignLockKept: another program's transaction that holds a conflicting lock is not
// cancelled by any give-way.
func judgeForeignLockKept(commitErr error, gaveWay []Line, pid int32) error {
	if commitErr != nil || slices.ContainsFunc(gaveWay, func(l Line) bool { return l.Field("pid") == strconv.Itoa(int(pid)) }) {
		return failed("foreign_lock_kept", "the foreign transaction ended %v; give-ways %q", commitErr, gaveWay)
	}
	return nil
}

// judgeCompletesAfterGiveWays: after three give-ways in a row and no further release, the cycle
// completes with its cleanup.
func judgeCompletesAfterGiveWays(gaveWays int, cleanup []Line) error {
	if gaveWays < 3 || !slices.ContainsFunc(cleanup, func(l Line) bool { return l.Field("outcome") == string(indexupkeep.OutcomeCompleted) }) {
		return failed("completes_after_give_ways", "%d give-ways, cleanup lines %q", gaveWays, cleanup)
	}
	return nil
}

// judgeFreezingCancel: a table at the near-limit bound cancels the running rebuild within a pass,
// the give-way names freezing, and the freeze advances that table.
func judgeFreezingCancel(ended Line, gaveWay []Line, frozenBefore, frozenAfter string) error {
	named := slices.ContainsFunc(gaveWay, func(l Line) bool { return strings.HasPrefix(l.Field("to"), "freezing ") })
	if ended.Field("outcome") != string(indexupkeep.OutcomeCancelled) || !named || frozenBefore == frozenAfter {
		return failed("freezing_cancel", "outcome %q, a give-way to freezing %v, relfrozenxid %s -> %s",
			ended.Field("outcome"), named, frozenBefore, frozenAfter)
	}
	return nil
}

// judgeEnded: a statement ended with the outcome want, which for an operator's cancel and
// termination and a restart is not a failure, and the cycle starts it again.
func judgeEnded(predicate string, line Line, want indexupkeep.Outcome, startedAgain bool) error {
	if line.Field("outcome") != string(want) || !startedAgain {
		return failed(predicate, "ended %q, want %s; started again %v: %s", line.Field("outcome"), want, startedAgain, line)
	}
	return nil
}

// Running is one maintenance statement the harness saw running in one sample of pg_stat_activity.
type Running struct {
	PID         int32
	Application string
	Table       string
}

// judgeOneAtATime: no sample saw two rebuilds or cycle cleanups running at once.
func judgeOneAtATime(samples [][]Running) error {
	for i, sample := range samples {
		n := 0
		for _, r := range sample {
			if r.Application == storeReindex || r.Application == storeCleanup {
				n++
			}
		}
		if n > 1 {
			return failed("one_at_a_time", "sample %d saw %d maintenance statements at once: %+v", i, n, sample)
		}
	}
	if len(samples) == 0 {
		return failed("one_at_a_time", "no sample")
	}
	return nil
}

// judgeFreezeBeside: another table's freeze ran beside a rebuild in at least one sample.
func judgeFreezeBeside(samples [][]Running) error {
	for _, sample := range samples {
		rebuild := slices.ContainsFunc(sample, func(r Running) bool { return r.Application == storeReindex })
		freeze := slices.ContainsFunc(sample, func(r Running) bool { return r.Application == storeFreeze })
		if rebuild && freeze {
			return nil
		}
	}
	return failed("freeze_beside", "no sample of %d saw a freeze beside a rebuild", len(samples))
}

// judgeAllRebuiltFirst: one due index starts a cycle that rebuilds each HNSW index of the table,
// smallest first, and then the cleanup at once, with no statement between.
func judgeAllRebuiltFirst(bySize []string, statements []Line) error {
	var rebuilt []string
	for i, s := range statements {
		switch s.Field("statement") {
		case string(indexupkeep.StatementRebuild):
			rebuilt = append(rebuilt, unqualified(s.Field("index")))
		case string(indexupkeep.StatementCleanup):
			if !slices.Equal(rebuilt, bySize) {
				return failed("all_rebuilt_first", "the cleanup started after %v, not %v", rebuilt, bySize)
			}
			if i != len(bySize) {
				return failed("all_rebuilt_first", "%d other statements ran before the cleanup", i-len(bySize))
			}
			return nil
		}
	}
	return failed("all_rebuilt_first", "no cleanup after %v", rebuilt)
}

// judgeDeadCleared: after the cleanup, the table's dead tuples are near zero.
func judgeDeadCleared(before, after int64) error {
	if before == 0 || after > before/20 {
		return failed("dead_cleared", "n_dead_tup %d before, %d after", before, after)
	}
	return nil
}

// judgeDeadEntriesGone: after the cleanup, the table's heap holds near zero LP_DEAD line pointers.
// A vacuum that vacuums the indexes removes each dead tuple's index entries and then frees its
// line pointer; one that skips them leaves each dead tuple it prunes as an LP_DEAD line pointer
// whose index entries remain, which n_dead_tup does not count. The bound is dead_cleared's: the
// dead tuples the cleanup could not yet remove may be pruned to LP_DEAD after it.
func judgeDeadEntriesGone(deadBefore, lpDead int64) error {
	if deadBefore == 0 || lpDead > deadBefore/20 {
		return failed("dead_entries_gone", "%d LP_DEAD line pointers after the cleanup, of %d dead tuples before it", lpDead, deadBefore)
	}
	return nil
}

// judgeBtreeUntouched: a cycle rebuilds no btree index.
func judgeBtreeUntouched(before, after TableState) error {
	if moved := changed(before.Btree, after.Btree); len(moved) > 0 || len(before.Btree) == 0 {
		return failed("btree_untouched", "btree indexes rebuilt: %v of %v", moved, before.Btree)
	}
	return nil
}

// judgeCleanupRerun: a cleanup ended by a give-way runs again at a later pass and completes.
func judgeCleanupRerun(cleanup []Line) error {
	gave := slices.IndexFunc(cleanup, func(l Line) bool { return l.Field("outcome") == string(indexupkeep.OutcomeCancelled) })
	if gave < 0 || !slices.ContainsFunc(cleanup[gave+1:], func(l Line) bool { return l.Field("outcome") == string(indexupkeep.OutcomeCompleted) }) {
		return failed("cleanup_rerun", "cleanup lines %q", cleanup)
	}
	return nil
}

// judgeStaleRestarts: a cycle whose cleanup could not start within the restart window starts again
// from its first rebuild.
func judgeStaleRestarts(restarted []Line, rebuiltAgain bool) error {
	if len(restarted) == 0 || !rebuiltAgain {
		return failed("stale_restarts", "%d restart lines, first index rebuilt again %v", len(restarted), rebuiltAgain)
	}
	return nil
}

// judgeRetiredKept: an index the retired-index list names is never rebuilt.
func judgeRetiredKept(before, after uint32, started []Line, index string) error {
	if before != after || slices.ContainsFunc(started, func(l Line) bool { return unqualified(l.Field("index")) == index }) {
		return failed("retired_kept", "%s's OID %d -> %d, starts %q", index, before, after, started)
	}
	return nil
}

// judgeNoGaugeOnce: a server with no gauge logs that once and starts no rebuild.
func judgeNoGaugeOnce(noGauge, started []Line) error {
	rebuilds := slices.ContainsFunc(started, func(l Line) bool { return l.Field("statement") == string(indexupkeep.StatementRebuild) })
	if len(noGauge) != 1 || rebuilds {
		return failed("no_gauge_once", "%d no-gauge lines, a rebuild started %v", len(noGauge), rebuilds)
	}
	return nil
}

// judgeWarnedEachPass: while it holds, a warning is logged at each pass: at least one line per pass
// the server ran in the window, less one for a pass at its edge.
func judgeWarnedEachPass(predicate string, warnings []Line, passes int) error {
	if passes < 2 || len(warnings) < passes-1 {
		return failed(predicate, "%d warnings over %d passes", len(warnings), passes)
	}
	return nil
}

// judgeAgesSurvive: after restarts, the overdue warning measures from the cycle's original due time
// and the telemetry warning from the original first pass with that gauge.
func judgeAgesSurvive(predicate, field string, before, after Line) error {
	if before.Field(field) == "" || before.Field(field) != after.Field(field) {
		return failed(predicate, "%s was %q before the restarts and %q after", field, before.Field(field), after.Field(field))
	}
	return nil
}

// judgeHoldSurvives: after restarts, the overdue warning names the same blocking reason.
func judgeHoldSurvives(before, after Line) error {
	if before.Field("held") == "" || before.Field("held") != after.Field("held") {
		return failed("hold_survives_restart", "held %q before the restarts, %q after", before.Field("held"), after.Field("held"))
	}
	return nil
}

// judgeRefusalRetried: a parallel build whose shared memory segment PostgreSQL refuses ends as a
// failure with SQLSTATE 53100, and a later pass tries the same index again with the same workers.
func judgeRefusalRetried(rebuilds, started []Line, index string, workers string) error {
	first := slices.IndexFunc(rebuilds, func(l Line) bool { return unqualified(l.Field("index")) == index })
	if first < 0 || rebuilds[first].Field("outcome") != string(indexupkeep.OutcomeFailure) || rebuilds[first].Field("sqlstate") != "53100" {
		return failed("refusal_retried", "no failure with SQLSTATE 53100 for %s: %q", index, rebuilds)
	}
	again := 0
	for _, s := range started {
		if unqualified(s.Field("index")) == index && s.Field("workers") == workers {
			again++
		}
	}
	if again < 2 {
		return failed("refusal_retried", "%s started %d times with %s workers, not tried again", index, again, workers)
	}
	return nil
}

// judgeRunsPastDeadline: past a lowered deadline the overdue warning is logged at each pass with
// the due time and what held the cycle, the running rebuild is not cancelled and completes, and
// the cycle's cleanup runs.
func judgeRunsPastDeadline(overdue []Line, passes int, rebuild, cleanup Line) error {
	if err := judgeWarnedEachPass("runs_past_deadline", overdue, passes); err != nil {
		return err
	}
	for _, o := range overdue {
		if o.Field("due_at") == "" || !o.Has("held") {
			return failed("runs_past_deadline", "an overdue line without due_at or held: %s", o)
		}
	}
	if rebuild.Field("outcome") != string(indexupkeep.OutcomeCompleted) || cleanup.Field("outcome") != string(indexupkeep.OutcomeCompleted) {
		return failed("runs_past_deadline", "the rebuild ended %q and the cleanup %q", rebuild.Field("outcome"), cleanup.Field("outcome"))
	}
	return nil
}

// judgeOtherDatabaseIgnored: an index build in another database of the instance refuses nothing.
func judgeOtherDatabaseIgnored(refusals, started []Line) error {
	if slices.ContainsFunc(refusals, func(l Line) bool { return l.Field("guard") == string(indexupkeep.GuardOtherBuilds) }) {
		return failed("other_database_ignored", "a build in another database refused a start")
	}
	return judgeAdmitted("other_database_ignored", started)
}

// judgeFreezeRuns: while the freezing guard refuses the rebuild, the freeze itself still runs.
func judgeFreezeRuns(runs []Line) error {
	if !slices.ContainsFunc(runs, func(l Line) bool { return l.Field("outcome") == "done" }) {
		return failed("freeze_runs", "no freeze run completed beside the freezing guard's refusals: %q", runs)
	}
	return nil
}

// judgeCycleGoesOn: after a found completion, the cycle rebuilds the table's other indexes and
// runs its cleanup.
func judgeCycleGoesOn(rebuiltAll bool, cleanup []Line) error {
	if !rebuiltAll || !slices.ContainsFunc(cleanup, func(l Line) bool { return l.Field("outcome") == string(indexupkeep.OutcomeCompleted) }) {
		return failed("cycle_goes_on", "every index rebuilt %v, cleanup lines %q", rebuiltAll, cleanup)
	}
	return nil
}

// judgeCycleWithinLimit: on the production-shaped copy, the server's own cycle rebuilt each of the
// table's HNSW indexes and completed its cleanup within the cycle limit of the time it became due.
func judgeCycleWithinLimit(dueAt, ended time.Time, limit time.Duration, rebuilt, want []string, cleanup Line) error {
	missing := slices.DeleteFunc(slices.Clone(want), func(name string) bool { return slices.Contains(rebuilt, name) })
	took := ended.Sub(dueAt)
	if dueAt.IsZero() || ended.IsZero() || took > limit || len(missing) > 0 ||
		cleanup.Field("outcome") != string(indexupkeep.OutcomeCompleted) {
		return failed("cycle_within_limit", "due at %s, cleanup ended %s (%s of the %s limit), not rebuilt %v, cleanup %s",
			dueAt.Format(time.RFC3339), ended.Format(time.RFC3339), took, limit, missing, cleanup)
	}
	return nil
}
