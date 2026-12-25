package upkeeptest

import (
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
)

// line is one line as the server's text handler writes it.
func line(message string, args ...any) Line {
	var out strings.Builder
	slog.New(slog.NewTextHandler(&out, nil)).Info(message, args...)
	return Line(strings.TrimSuffix(out.String(), "\n"))
}

func state(option string, hnsw, btree map[string]uint32) TableState {
	return TableState{Option: option, HNSW: hnsw, Btree: btree}
}

// Each predicate of cf-rebuild passes on the reading the server's correct behaviour leaves and
// fails, on that predicate by name, on the reading the wrong build named beside it leaves. A
// predicate that passed a wrong reading, or failed under another name, would let a negative control
// count for the wrong reason.
func TestEachCaseJudgementFailsOnItsWrongReading(t *testing.T) {
	rebuild := indexupkeep.LineRebuild
	started := indexupkeep.LineStarted
	refused := indexupkeep.LineRefused
	cleanup := indexupkeep.LineCleanup
	gave := indexupkeep.LineGaveWay
	dropped := indexupkeep.LineLeftoverDropped
	overdue := indexupkeep.LineOverdue
	before := state("off", map[string]uint32{"h1": 1, "h2": 2}, map[string]uint32{"b1": 10})
	after := state("off", map[string]uint32{"h1": 11, "h2": 12}, map[string]uint32{"b1": 10})
	leftover := []Index{{Name: "h1_ccnew", Valid: false}}
	diskWant := map[string]string{"free_bytes": "", "reserve_bytes": "", "need_bytes": "", "disk_factor": "2"}
	busyWant := map[string]string{"busy_cores": "12.8", "current_cores": "16"}
	for _, row := range []struct {
		predicate string // the wrong build, in Verification's negative control, beside each
		pass      func() error
		wrong     func() error
	}{
		{"rebuild_oids", // the line omits the OID it produced (a)
			func() error {
				return judgeRebuildOIDs("rebuild_oids", line(rebuild, "oid_before", 1, "oid_after", 11), 1, 11)
			},
			func() error {
				return judgeRebuildOIDs("rebuild_oids", line(rebuild, "oid_before", 1, "oid_after", ""), 1, 11)
			}},
		{"option_after_rebuilds", // sets the option off before the table's rebuilds (a)
			func() error {
				return judgeOptionAfterRebuilds(before.HNSW, []TableState{state("", before.HNSW, nil),
					state("", map[string]uint32{"h1": 11, "h2": 2}, nil), state("off", after.HNSW, nil)})
			},
			func() error {
				return judgeOptionAfterRebuilds(before.HNSW, []TableState{state("off", map[string]uint32{"h1": 11, "h2": 2}, nil)})
			}},
		{"unnamed_untouched", // touches an unnamed table (a)
			func() error { return judgeUntouched(before, before, nil) },
			func() error {
				return judgeUntouched(before, state("off", map[string]uint32{"h1": 11, "h2": 2}, before.Btree), nil)
			}},
		{"first_sight_kept", // rebuilds a new graph at first sight (c)
			func() error {
				return judgeFirstSight(before, before, []IndexRecord{{Index: "s.h1", Bytes: 8192, Population: 50}, {Index: "s.h2", Bytes: 8192}})
			},
			func() error {
				return judgeFirstSight(before, after, []IndexRecord{{Index: "s.h1", Bytes: 8192}, {Index: "s.h2", Bytes: 8192}})
			}},
		{"off_rebuilt_at_once",
			func() error { return judgeRebuiltAtOnce(before, []TableState{before, after}) },
			func() error { return judgeRebuiltAtOnce(before, []TableState{before, state("", after.HNSW, nil)}) }},
		{"option_reset",
			func() error {
				return judgeOptionReset("", []Line{line(indexupkeep.LineOption, "action", "reset", "outcome", "done")})
			},
			func() error { return judgeOptionReset("off", nil) }},
		{"option_lock_bounded",
			func() error {
				return judgeOptionLockBounded(31*time.Second, "off", []Line{line(indexupkeep.LineOption, "outcome", "lock_not_taken")}, "")
			},
			func() error { return judgeOptionLockBounded(3*time.Minute, "off", nil, "") }},
		{"named_elsewhere_kept", // takes a recorded table it does not name as unnamed at once (q)
			func() error {
				return judgeNamedElsewhereKept("off", &TableRecord{Table: "s.q", FirstSeenOptionOff: true}, nil)
			},
			func() error {
				return judgeNamedElsewhereKept("", &TableRecord{Table: "s.q"},
					[]Line{line(indexupkeep.LineOption, "action", "reset", "outcome", "done")})
			}},
		{"inside_settle_kept", // takes a table as named by no server inside the settle (q)
			func() error {
				return judgeInsideSettleKept("off", &TableRecord{Table: "s.q", FirstSeenOptionOff: true}, nil)
			},
			func() error {
				return judgeInsideSettleKept("", nil, []Line{line(indexupkeep.LineOption, "action", "reset", "outcome", "done")})
			}},
		{"settled_reset", // never takes a table no server names as unnamed (q)
			func() error {
				return judgeSettledReset("", 0, 0, []Line{line(indexupkeep.LineOption, "action", "reset", "outcome", "done")})
			},
			func() error { return judgeSettledReset("off", 1, 2, nil) }},
		{"size_by_predicate", // scales by the table's rows, not the predicate's (b)
			func() error { return judgeRebuiltBySize(before, after, "h1", line(rebuild, "size_before", 300), 100) },
			func() error { return judgeRebuiltBySize(before, before, "h1", "", 100) }},
		{"inserts_start_nothing", // counts inserts (c)
			func() error { return judgeNoStart("inserts_start_nothing", nil, before, before) },
			func() error {
				return judgeNoStart("inserts_start_nothing", []Line{line(started, "index", "s.h1")}, before, after)
			}},
		{"partition_due",
			func() error {
				return judgeRebuilt("partition_due", before, state("off", map[string]uint32{"h1": 11, "h2": 2}, nil), "h1", []string{"h2"})
			},
			func() error { return judgeRebuilt("partition_due", before, after, "h1", []string{"h2"}) }},
		{"disk_present_only", // counts room the disk could grow (d)
			func() error {
				return judgeRefusal("disk_present_only", indexupkeep.GuardDisk, []Line{line(refused, "guard", "disk", "free_bytes", 1, "reserve_bytes", 2, "need_bytes", 3, "disk_factor", 2)}, nil, diskWant)
			},
			func() error {
				return judgeRefusal("disk_present_only", indexupkeep.GuardDisk, nil, []Line{line(started, "statement", "rebuild")}, diskWant)
			}},
		{"busy_per_sample", // computes busy cores from the current cores (d, the tier case)
			func() error {
				return judgeRefusal("busy_per_sample", indexupkeep.GuardLoad, []Line{line(refused, "guard", "load", "busy_cores", 12.8, "current_cores", 16)}, nil, busyWant)
			},
			func() error {
				return judgeRefusal("busy_per_sample", indexupkeep.GuardLoad, nil, []Line{line(started, "statement", "rebuild", "busy_cores", 6.4)}, busyWant)
			}},
		{"cleanup_pause_only", // applies the load and freezing guards to the cycle's cleanup (d)
			func() error {
				return judgeCleanupPauseOnly(map[indexupkeep.Guard]bool{"disk": true, "load": true, "gauge": true, "freezing": true, "other_builds": true}, false)
			},
			func() error {
				return judgeCleanupPauseOnly(map[indexupkeep.Guard]bool{"disk": true, "load": false, "gauge": true, "freezing": false, "other_builds": true}, false)
			}},
		{"other_database_ignored",
			func() error { return judgeOtherDatabaseIgnored(nil, []Line{line(started, "statement", "rebuild")}) },
			func() error {
				return judgeOtherDatabaseIgnored([]Line{line(refused, "guard", "other_builds")}, nil)
			}},
		{"admitted_when_clear",
			func() error {
				return judgeAdmitted("admitted_when_clear", []Line{line(started, "statement", "rebuild")})
			},
			func() error {
				return judgeAdmitted("admitted_when_clear", []Line{line(started, "statement", "cleanup")})
			}},
		{"cleanup_one_worker", // runs the cleanup vacuum without PARALLEL 0 (e)
			func() error { return judgeOneWorker(0, 0, 40) },
			func() error { return judgeOneWorker(2, 0, 40) }},
		{"orphan_holds_key", // has no maintenance key (f)
			func() error {
				return judgeOrphanHoldsKey([]Holder{{PID: 7, Application: storeReindex}}, 7, storeReindex)
			},
			func() error { return judgeOrphanHoldsKey(nil, 7, storeReindex) }},
		{"found_names_oids", // the rebuild line omits the produced OID (f)
			func() error {
				return judgeFoundCompletion(line(rebuild, "outcome", "completed_found", "oid_before", 1, "oid_after", 11, "duration", "unknown"), 1, 11)
			},
			func() error {
				return judgeFoundCompletion(line(rebuild, "outcome", "completed_found", "oid_before", 1, "duration", "unknown"), 1, 11)
			}},
		{"cleanup_found",
			func() error { return judgeCleanupFound([]Line{line(cleanup, "outcome", "completed_found")}, 0, 4, 5) },
			func() error { return judgeCleanupFound([]Line{line(cleanup, "outcome", "completed")}, 1, 4, 6) }},
		{"unfinished_retried",
			func() error {
				return judgeUnfinishedRetried(line(rebuild, "outcome", "unfinished"), []Line{line(dropped, "leftover", "s.h1_ccnew")}, true)
			},
			func() error { return judgeUnfinishedRetried(line(rebuild, "outcome", "failure"), nil, true) }},
		{"foreign_build_kept", // drops a leftover while another build runs on the table (f)
			func() error { return judgeForeignBuildKept([]bool{true, true, true}, nil, nil) },
			func() error {
				return judgeForeignBuildKept([]bool{true, false}, errors.New("index was dropped"), []Line{line(dropped, "leftover", "s.h1_ccnew")})
			}},
		{"leftover_dropped", // no leftover check (f, g, h, i, j, o)
			func() error {
				return judgeLeftoverDropped(leftover, nil, []Line{line(dropped, "leftover", "s.h1_ccnew")})
			},
			func() error { return judgeLeftoverDropped(leftover, leftover, nil) }},
		{"release_first", // the lock watch does not cancel a maintenance backend (g)
			func() error {
				return judgeReleaseFirst(5*time.Second, 12*time.Second, nil, line(rebuild, "outcome", "cancelled"),
					[]Line{line(gave, "pid", 5, "application", storeReindex)}, 5)
			},
			func() error {
				return judgeReleaseFirst(5*time.Minute, 12*time.Second, errors.New("lock timeout"), line(rebuild, "outcome", "completed"), nil, 5)
			}},
		{"release_after_deadlock", // a release that dies of a deadlock with the rebuild is not tried again (g)
			func() error {
				return judgeReleaseAfterDeadlock(nil, line(rebuild, "outcome", "cancelled"), []Line{line(gave, "pid", 7)}, 7)
			},
			func() error {
				return judgeReleaseAfterDeadlock(errors.New("ERROR: deadlock detected (SQLSTATE 40P01)"), line(rebuild, "outcome", "completed"), nil, 7)
			}},
		{"foreign_lock_kept",
			func() error { return judgeForeignLockKept(nil, []Line{line(gave, "pid", 9)}, 8) },
			func() error { return judgeForeignLockKept(errors.New("terminated"), []Line{line(gave, "pid", 8)}, 8) }},
		{"completes_after_give_ways",
			func() error { return judgeCompletesAfterGiveWays(3, []Line{line(cleanup, "outcome", "completed")}) },
			func() error { return judgeCompletesAfterGiveWays(3, []Line{line(cleanup, "outcome", "cancelled")}) }},
		{"freezing_cancel",
			func() error {
				return judgeFreezingCancel(line(rebuild, "outcome", "cancelled"), []Line{line(gave, "to", "freezing s.t age 99")}, "700", "900")
			},
			func() error { return judgeFreezingCancel(line(rebuild, "outcome", "completed"), nil, "700", "700") }},
		{"cancel_not_failure",
			func() error {
				return judgeEnded("cancel_not_failure", line(rebuild, "outcome", "cancelled"), indexupkeep.OutcomeCancelled, true)
			},
			func() error {
				return judgeEnded("cancel_not_failure", line(rebuild, "outcome", "failure"), indexupkeep.OutcomeCancelled, true)
			}},
		{"one_at_a_time", // has no maintenance key (k)
			func() error {
				return judgeOneAtATime([][]Running{{{PID: 1, Application: storeReindex}, {PID: 3, Application: storeFreeze}}, {{PID: 2, Application: storeCleanup}}})
			},
			func() error {
				return judgeOneAtATime([][]Running{{{PID: 1, Application: storeCleanup}, {PID: 2, Application: storeCleanup}}})
			}},
		{"freeze_beside",
			func() error {
				return judgeFreezeBeside([][]Running{{{Application: storeReindex}, {Application: storeFreeze}}})
			},
			func() error {
				return judgeFreezeBeside([][]Running{{{Application: storeReindex}}, {{Application: storeFreeze}}})
			}},
		{"all_rebuilt_first", // cleans up after rebuilding only the due index (l)
			func() error {
				return judgeAllRebuiltFirst([]string{"h3", "h2", "h1"}, []Line{line(started, "statement", "rebuild", "index", "s.h3"),
					line(started, "statement", "rebuild", "index", "s.h2"), line(started, "statement", "rebuild", "index", "s.h1"),
					line(started, "statement", "cleanup")})
			},
			func() error {
				return judgeAllRebuiltFirst([]string{"h3", "h2", "h1"}, []Line{line(started, "statement", "rebuild", "index", "s.h1"),
					line(started, "statement", "cleanup")})
			}},
		{"dead_cleared",
			func() error { return judgeDeadCleared(5000, 3) },
			func() error { return judgeDeadCleared(5000, 4800) }},
		{"dead_entries_gone", // runs the cleanup without INDEX_CLEANUP ON (cleanup-without-index-cleanup) (l)
			func() error { return judgeDeadEntriesGone(5000, 0) },
			func() error { return judgeDeadEntriesGone(5000, 4800) }},
		{"btree_untouched", // rebuilds every index of the table (l)
			func() error { return judgeBtreeUntouched(before, after) },
			func() error {
				return judgeBtreeUntouched(before, state("off", after.HNSW, map[string]uint32{"b1": 20}))
			}},
		{"cleanup_rerun",
			func() error {
				return judgeCleanupRerun([]Line{line(cleanup, "outcome", "cancelled"), line(cleanup, "outcome", "completed")})
			},
			func() error { return judgeCleanupRerun([]Line{line(cleanup, "outcome", "cancelled")}) }},
		{"stale_restarts", // never restarts a stale cycle (l)
			func() error {
				return judgeStaleRestarts([]Line{line(indexupkeep.LineCycleRestarted, "table", "s.t")}, true)
			},
			func() error { return judgeStaleRestarts(nil, false) }},
		{"retired_kept",
			func() error { return judgeRetiredKept(5, 5, []Line{line(started, "index", "s.h1")}, "r1") },
			func() error { return judgeRetiredKept(5, 6, []Line{line(started, "index", "s.r1")}, "r1") }},
		{"no_gauge_once",
			func() error { return judgeNoGaugeOnce([]Line{line(indexupkeep.LineNoGauge)}, nil) },
			func() error {
				return judgeNoGaugeOnce([]Line{line(indexupkeep.LineNoGauge), line(indexupkeep.LineNoGauge)}, []Line{line(started, "statement", "rebuild")})
			}},
		{"warned_each_pass",
			func() error {
				return judgeWarnedEachPass("warned_each_pass", []Line{line(overdue), line(overdue), line(overdue)}, 4)
			},
			func() error { return judgeWarnedEachPass("warned_each_pass", []Line{line(overdue)}, 4) }},
		{"ages_survive_restart", // measures either warning's age from its own process start (n)
			func() error {
				return judgeAgesSurvive("ages_survive_restart", "due_at", line(overdue, "due_at", "2026-12-17T10:00:00Z"), line(overdue, "due_at", "2026-12-17T10:00:00Z"))
			},
			func() error {
				return judgeAgesSurvive("ages_survive_restart", "due_at", line(overdue, "due_at", "2026-12-17T10:00:00Z"), line(overdue, "due_at", "2026-12-17T10:05:00Z"))
			}},
		{"hold_survives_restart", // forgets the last hold reason on restart (n)
			func() error { return judgeHoldSurvives(line(overdue, "held", "guard"), line(overdue, "held", "guard")) },
			func() error { return judgeHoldSurvives(line(overdue, "held", "guard"), line(overdue, "held", "")) }},
		{"refusal_retried",
			func() error {
				return judgeRefusalRetried([]Line{line(rebuild, "index", "s.h1", "outcome", "failure", "sqlstate", "53100")},
					[]Line{line(started, "index", "s.h1", "workers", 2), line(started, "index", "s.h1", "workers", 2)}, "h1", "2")
			},
			func() error {
				return judgeRefusalRetried([]Line{line(rebuild, "index", "s.h1", "outcome", "failure", "sqlstate", "53100")},
					[]Line{line(started, "index", "s.h1", "workers", 2), line(started, "index", "s.h1", "workers", 0)}, "h1", "2")
			}},
		{"runs_past_deadline", // cancels the cycle's statement at the deadline (p)
			func() error {
				return judgeRunsPastDeadline([]Line{line(overdue, "due_at", "x", "held", ""), line(overdue, "due_at", "x", "held", "")}, 2,
					line(rebuild, "outcome", "completed"), line(cleanup, "outcome", "completed"))
			},
			func() error {
				return judgeRunsPastDeadline([]Line{line(overdue, "due_at", "x", "held", ""), line(overdue, "due_at", "x", "held", "")}, 2,
					line(rebuild, "outcome", "cancelled"), Line(""))
			}},
		{"load_at_bar",
			func() error {
				return judgeRefusal("load_at_bar", indexupkeep.GuardLoad, []Line{line(refused, "guard", "load", "busy_cores", 19.2, "bar", 0.6)}, nil, map[string]string{"busy_cores": "", "bar": ""})
			},
			func() error {
				return judgeRefusal("load_at_bar", indexupkeep.GuardLoad, []Line{line(refused, "guard", "disk")}, nil, nil)
			}},
		{"load_fresh",
			func() error {
				return judgeRefusal("load_fresh", indexupkeep.GuardLoad, []Line{line(refused, "guard", "load", "newest_sample", "x")}, nil, map[string]string{"newest_sample": ""})
			},
			func() error {
				return judgeRefusal("load_fresh", indexupkeep.GuardLoad, nil, []Line{line(started, "statement", "rebuild")}, nil)
			}},
		{"gauge_error_refuses",
			func() error {
				return judgeRefusal("gauge_error_refuses", indexupkeep.GuardGauge, []Line{line(refused, "guard", "gauge", "error", "x")}, nil, map[string]string{"error": ""})
			},
			func() error {
				return judgeRefusal("gauge_error_refuses", indexupkeep.GuardGauge, []Line{line(refused, "guard", "gauge")}, nil, map[string]string{"error": ""})
			}},
		{"other_builds_refuses",
			func() error {
				return judgeRefusal("other_builds_refuses", indexupkeep.GuardOtherBuilds, []Line{line(refused, "guard", "other_builds")}, nil, nil)
			},
			func() error {
				return judgeRefusal("other_builds_refuses", indexupkeep.GuardOtherBuilds, nil, []Line{line(started, "statement", "rebuild")}, nil)
			}},
		{"pause_refuses",
			func() error {
				return judgeRefusal("pause_refuses", indexupkeep.GuardPause, []Line{line(refused, "guard", "pause")}, nil, nil)
			},
			func() error {
				return judgeRefusal("pause_refuses", indexupkeep.GuardPause, []Line{line(refused, "guard", "load")}, nil, nil)
			}},
		{"freezing_refuses",
			func() error {
				return judgeRefusal("freezing_refuses", indexupkeep.GuardFreezing, []Line{line(refused, "guard", "freezing", "oldest_relation", "s.t", "oldest_age", 9)}, nil, map[string]string{"oldest_relation": "", "oldest_age": ""})
			},
			func() error {
				return judgeRefusal("freezing_refuses", indexupkeep.GuardFreezing, nil, []Line{line(started, "statement", "rebuild")}, nil)
			}},
		{"freeze_runs",
			func() error { return judgeFreezeRuns([]Line{line("dispatch: HNSW freeze", "outcome", "done")}) },
			func() error {
				return judgeFreezeRuns([]Line{line("dispatch: HNSW freeze", "outcome", "lock_not_taken")})
			}},
		{"counters_reset_due",
			func() error {
				return judgeRefusal("counters_reset_due", indexupkeep.GuardGauge, []Line{line(refused, "guard", "gauge")}, nil, nil)
			},
			func() error {
				return judgeRefusal("counters_reset_due", indexupkeep.GuardGauge, nil, nil, nil)
			}},
		{"orphan_blocks",
			func() error { return judgeNoStart("orphan_blocks", nil, before, before) },
			func() error {
				return judgeNoStart("orphan_blocks", []Line{line(started, "statement", "cleanup")}, before, before)
			}},
		{"cycle_goes_on",
			func() error { return judgeCycleGoesOn(true, []Line{line(cleanup, "outcome", "completed")}) },
			func() error { return judgeCycleGoesOn(false, nil) }},
		{"terminate_not_failure",
			func() error {
				return judgeEnded("terminate_not_failure", line(rebuild, "outcome", "terminated"), indexupkeep.OutcomeTerminated, true)
			},
			func() error {
				return judgeEnded("terminate_not_failure", line(rebuild, "outcome", "failure"), indexupkeep.OutcomeTerminated, true)
			}},
		{"restart_logged",
			func() error {
				return judgeEnded("restart_logged", line(rebuild, "outcome", "restart"), indexupkeep.OutcomeRestart, true)
			},
			func() error {
				return judgeEnded("restart_logged", line(rebuild, "outcome", "unfinished"), indexupkeep.OutcomeRestart, true)
			}},
		{"failure_retried",
			func() error {
				return judgeEnded("failure_retried", line(rebuild, "outcome", "failure"), indexupkeep.OutcomeFailure, true)
			},
			func() error {
				return judgeEnded("failure_retried", line(rebuild, "outcome", "failure"), indexupkeep.OutcomeFailure, false)
			}},
		{"cycle_within_limit", // the cleanup before the rebuilds does not complete within the limit (cf-cycle-copy)
			func() error {
				due := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
				return judgeCycleWithinLimit(due, due.Add(90*time.Minute), 146*time.Minute, []string{"a", "b"}, []string{"a", "b"},
					line(cleanup, "outcome", "completed"))
			},
			func() error {
				due := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
				return judgeCycleWithinLimit(due, due.Add(5*time.Hour), 146*time.Minute, []string{"a"}, []string{"a", "b"},
					line(cleanup, "outcome", "completed"))
			}},
	} {
		t.Run(row.predicate, func(t *testing.T) {
			if err := row.pass(); err != nil {
				t.Fatalf("the correct reading failed: %v", err)
			}
			err := row.wrong()
			var failure *Failure
			if !errors.As(err, &failure) || failure.Predicate != row.predicate {
				t.Fatalf("the wrong reading gave %v, want a failure of %s", err, row.predicate)
			}
		})
	}
}

// TestReleaseFirstNeedsTheArmsOwnGiveWay: case g's arms run one after another on one harness, so
// the give-way lines a later arm reads may hold an earlier arm's. Each arm passes release_first
// only on a give-way of its own statement's backend: the reading of an arm whose statement ended
// cancelled and whose waiter finished in time, but whose only give-way line names another backend,
// an earlier arm's, fails as a reading with no line does. The same reading with a line of its own
// backend beside the earlier arm's passes.
func TestReleaseFirstNeedsTheArmsOwnGiveWay(t *testing.T) {
	gave := indexupkeep.LineGaveWay
	ended := line(indexupkeep.LineRebuild, "outcome", "cancelled")
	earlier := line(gave, "pid", 4141, "application", storeReindex)
	own := line(gave, "pid", 4242, "application", storeReindex)
	if err := judgeReleaseFirst(5*time.Second, 12*time.Second, nil, ended, []Line{earlier, own}, 4242); err != nil {
		t.Fatalf("the arm's own give-way beside an earlier arm's gave %v, want a pass", err)
	}
	for name, lines := range map[string][]Line{"an earlier arm's give-way alone": {earlier}, "no give-way": nil} {
		err := judgeReleaseFirst(5*time.Second, 12*time.Second, nil, ended, lines, 4242)
		var failure *Failure
		if !errors.As(err, &failure) || failure.Predicate != "release_first" {
			t.Errorf("%s: judgeReleaseFirst gave %v, want a failure of release_first", name, err)
		}
	}
}

// cf-cycle-copy's cycle wants each HNSW index of the migrated table that the retired-index list does
// not name (store.IndexRetired): the server never rebuilds a retired index (spec R7), and it drops
// one once it serves. With the four HNSW indexes main's migrations make, the wanted set is the three
// per-kind graphs and embeddings_cosine is the one retired, and a cycle that rebuilt those three
// within the limit passes cycle_within_limit. Control: the same reading judged against all four, as
// the copy judged it before the list named embeddings_cosine, fails cycle_within_limit naming it as
// not rebuilt.
func TestTheCopysCycleWantsTheHNSWIndexesTheRetiredListDoesNotName(t *testing.T) {
	migrated := []string{"embeddings_cosine", "embeddings_cosine_ask_part", "embeddings_cosine_issue", "embeddings_cosine_message_block"}
	perKind := migrated[1:]
	wanted, retired := cycleWants(migrated)
	if !slices.Equal(wanted, perKind) || !slices.Equal(retired, []string{"embeddings_cosine"}) {
		t.Fatalf("cycleWants(%q) = %q, retired %q; want %q, retired [embeddings_cosine]", migrated, wanted, retired, perKind)
	}
	due := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	cleanup := line(indexupkeep.LineCleanup, "outcome", "completed")
	if err := judgeCycleWithinLimit(due, due.Add(90*time.Minute), 146*time.Minute, perKind, wanted, cleanup); err != nil {
		t.Fatalf("a cycle that rebuilt the three per-kind graphs, judged against the wanted set, gave %v; want a pass", err)
	}
	err := judgeCycleWithinLimit(due, due.Add(90*time.Minute), 146*time.Minute, perKind, migrated, cleanup)
	var failure *Failure
	if !errors.As(err, &failure) || failure.Predicate != "cycle_within_limit" || !strings.Contains(failure.Detail, "not rebuilt [embeddings_cosine]") {
		t.Fatalf("control: the same reading judged against every migrated HNSW index gave %v; want a failure of cycle_within_limit "+
			"naming embeddings_cosine as not rebuilt", err)
	}
}

// cf-cycle-copy starts as production stands when a deployment names embeddings: the driver drops
// the retired-index list's indexes after its migrations (store.RetireIndexes), as a server does once
// it serves, so setup.json records the three per-kind graphs alone. A copy whose setup.json still
// records a retired graph did not start that way (the driver's step did not run), so copyWants
// refuses it, naming the graph, rather than judging the other graphs from another starting state.
// Control: the three per-kind graphs alone are the copy's wants, with no error.
func TestTheCopyRefusesASetupThatStillHoldsARetiredGraph(t *testing.T) {
	perKind := []string{"embeddings_cosine_ask_part", "embeddings_cosine_issue", "embeddings_cosine_message_block"}
	want, err := copyWants(perKind)
	if err != nil || !slices.Equal(want, perKind) {
		t.Fatalf("copyWants(%q) = %q, %v; want the three graphs and no error", perKind, want, err)
	}
	withRetired := append([]string{"embeddings_cosine"}, perKind...)
	want, err = copyWants(withRetired)
	if err == nil || !strings.Contains(err.Error(), `"embeddings_cosine"`) {
		t.Fatalf("copyWants(%q) = %q, %v; want an error naming embeddings_cosine, a retired graph the copy still holds", withRetired, want, err)
	}
}

// cf-cycle-copy's negative control is the wrong build cycle-skips-smallest, whose cycle leaves out
// its smallest HNSW index that the retired-index list does not name. smallestWanted names that
// index from the sizes read at the cycle's first statement, as the server orders its cycle:
// smallest first, by name between equal sizes, the retired graph and the btree indexes left out
// though smaller. The reading that wrong build leaves, the three per-kind graphs wanted and the two
// larger rebuilt, fails cycle_within_limit naming that index as not rebuilt; the head's reading, all
// three rebuilt, passes. Control: a reading that left out another graph names that graph, not the
// smallest, so the run's check of the control's failure tells the two apart.
func TestTheCycleSkipsSmallestReadingFailsNamingTheSmallestWantedGraph(t *testing.T) {
	wanted := []string{"embeddings_cosine_ask_part", "embeddings_cosine_issue", "embeddings_cosine_message_block"}
	indexes := []Index{
		{Name: "embeddings_cosine", Method: indexupkeep.MethodHNSW, Bytes: 10},
		{Name: "embeddings_cosine_ask_part", Method: indexupkeep.MethodHNSW, Bytes: 300},
		{Name: "embeddings_cosine_issue", Method: indexupkeep.MethodHNSW, Bytes: 200},
		{Name: "embeddings_cosine_issue_ccnew", Method: indexupkeep.MethodHNSW, Bytes: 1},
		{Name: "embeddings_cosine_message_block", Method: indexupkeep.MethodHNSW, Bytes: 900},
		{Name: "embeddings_pkey", Method: "btree", Bytes: 5},
	}
	if got := smallestWanted(wanted, indexes); got != "embeddings_cosine_issue" {
		t.Fatalf("smallestWanted = %q; want embeddings_cosine_issue, the smallest of the wanted graphs", got)
	}
	tie := []Index{{Name: "embeddings_cosine_issue", Bytes: 200}, {Name: "embeddings_cosine_ask_part", Bytes: 200}}
	if got := smallestWanted(wanted, tie); got != "embeddings_cosine_ask_part" {
		t.Fatalf("smallestWanted of two graphs of one size = %q; want embeddings_cosine_ask_part, first by name", got)
	}
	due := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	cleanup := line(indexupkeep.LineCleanup, "outcome", "completed")
	if err := judgeCycleWithinLimit(due, due.Add(90*time.Minute), 146*time.Minute, wanted, wanted, cleanup); err != nil {
		t.Fatalf("the head's reading, every wanted graph rebuilt, gave %v; want a pass", err)
	}
	for _, row := range []struct {
		name    string
		rebuilt []string
		missing string
	}{
		{"cycle-skips-smallest", []string{"embeddings_cosine_ask_part", "embeddings_cosine_message_block"}, "embeddings_cosine_issue"},
		{"control: a larger graph left out", []string{"embeddings_cosine_issue", "embeddings_cosine_message_block"}, "embeddings_cosine_ask_part"},
	} {
		err := judgeCycleWithinLimit(due, due.Add(90*time.Minute), 146*time.Minute, row.rebuilt, wanted, cleanup)
		var failure *Failure
		if !errors.As(err, &failure) || failure.Predicate != "cycle_within_limit" || !strings.Contains(failure.Detail, "not rebuilt ["+row.missing+"]") {
			t.Fatalf("%s: the reading gave %v; want a failure of cycle_within_limit naming %s as not rebuilt", row.name, err, row.missing)
		}
		names := strings.Contains(failure.Detail, "not rebuilt ["+smallestWanted(wanted, indexes)+"]")
		if names != (row.missing == "embeddings_cosine_issue") {
			t.Fatalf("%s: the failure %q names the smallest wanted graph: %t; want %t", row.name, failure.Detail, names, !names)
		}
	}
}
