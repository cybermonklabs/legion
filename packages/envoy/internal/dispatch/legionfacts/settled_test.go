package legionfacts

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// factsState is every row the consumer writes or moves: its rows, its filings, the records of
// its whole reads, its cursors, and the change log's outbox and log, each table as one sorted
// JSON array. Owed must leave all of it as it found it.
func factsState(t *testing.T, run *consumer) []string {
	t.Helper()
	var state []string
	for _, table := range []string{
		"issue_facts", "issue_filings", "issue_facts_computed", "issue_facts_cursor",
		"delivery_changes_pending", "delivery_changes",
	} {
		var rows string
		if err := run.database.Pool.QueryRow(t.Context(), `select
			coalesce(jsonb_agg(to_jsonb(held) order by to_jsonb(held)), '[]'::jsonb)::text
			from `+table+` held`).Scan(&rows); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		state = append(state, rows)
	}
	return state
}

// owedIdentity models a distinct registry clock and canonical first-pass evidence with the real
// text handler. These controlled fixtures know their schedule's start; production observes only
// the first own pass line and cannot claim to know that private value.
func owedIdentity(t *testing.T, run *consumer, build string) ProcessIdentity {
	t.Helper()
	var log bytes.Buffer
	slog.New(slog.NewTextHandler(&log, nil)).Info("dispatch: Legion facts pass started", "started", run.sched.started)
	raw, ok := horizontest.Field(strings.TrimSuffix(log.String(), "\n"), "started")
	if !ok {
		t.Fatal("the canonical fixture pass line has no started field")
	}
	return ProcessIdentity{
		ID: t.Name(), Commit: build, StartedAt: run.sched.started.Add(-time.Hour),
		FactsPassStartedRaw: raw, FactsLoopStartUpperBound: run.sched.started.Truncate(time.Millisecond).Add(time.Millisecond),
	}
}

// observeOwed supplies canonical first-pass evidence and the current clock in a context that
// tracks the transaction. A second pool acquire while the snapshot is open fails as a request's
// would (poolguard.ErrNestedAcquire). It also checks that no consumer state moved.
func observeOwed(t *testing.T, run *consumer, build string) (Observation, error) {
	t.Helper()
	before := factsState(t, run)
	facts, err := Owed(poolguard.WithTransactionTracking(t.Context()), run.database.Pool,
		owedIdentity(t, run, build), run.at)
	if after := factsState(t, run); !slices.Equal(before, after) {
		t.Error("observing the facts' debt changed a row, a filing, a record, a cursor or the change log")
	}
	return facts, err
}

// requireOwed requires Owed, under the consumer's build, to name each of want, or nothing at all
// where want is empty.
func requireOwed(t *testing.T, run *consumer, want ...string) Observation {
	t.Helper()
	facts, err := observeOwed(t, run, run.deps.Build)
	if err != nil {
		t.Fatalf("observe the facts' debt: %v", err)
	}
	if facts.Process != owedIdentity(t, run, run.deps.Build) || !facts.At.Equal(run.at) {
		t.Fatalf("observation %+v does not retain the fixture's registry identity, pass bound and current clock %s", facts, run.at)
	}
	if len(want) == 0 && len(facts.Debt) != 0 {
		t.Fatalf("the facts owe %q, want nothing", facts.Debt)
	}
	for _, debt := range want {
		if !slices.Contains(facts.Debt, debt) {
			t.Errorf("the facts owe %q, want %q among them", facts.Debt, debt)
		}
	}
	return facts
}

// settle makes the two passes that leave the consumer owing nothing: the first computes what it
// owes and drains the changes its write left pending, and the second reads those changes.
func settle(t *testing.T, run *consumer) {
	t.Helper()
	run.pass(t)
	run.pass(t)
}

// TestLegionFactsOwedTracksTheConsumersOwnPasses: before its first pass the consumer owes its
// cursors and the project's whole read; after it, the changes that pass drained into the log
// past its own cursor; after the second, nothing. A second process of the build owes nothing
// and its first pass writes no row.
func TestLegionFactsOwedTracksTheConsumersOwnPasses(t *testing.T) {
	t.Parallel()
	run := newConsumer(t, 1)
	requireOwed(t, run, "cursors_missing", "project_whole:"+run.fixture.Project)
	run.pass(t)
	requireOwed(t, run, "delivery_changes_tail")
	run.pass(t)
	requireOwed(t, run)
	run.at = run.at.Add(time.Minute)
	run.restart()
	requireOwed(t, run)
	if changed := run.pass(t); len(changed) != 0 {
		t.Fatalf("the second process's first pass changed %q with no input moving", changed)
	}
}

// TestLegionFactsOwedNamesAWholeReadAndMissingCursors: a project with no record of a whole read,
// or whose recorded rows have gone, owes its whole read, and a database with no cursor row owes
// its cursors, until the consumer's passes write them.
func TestLegionFactsOwedNamesAWholeReadAndMissingCursors(t *testing.T) {
	for _, row := range []struct {
		name, statement, debt string
	}{
		{"no_record", `delete from issue_facts_computed`, "project_whole:LEGION"},
		{"rows_gone", `delete from issue_facts`, "project_whole:LEGION"},
		{"no_cursors", `delete from issue_facts_cursor`, "cursors_missing"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := newConsumer(t, 1)
			settle(t, run)
			requireOwed(t, run)
			run.exec(t, row.name, row.statement)
			requireOwed(t, run, row.debt)
			settle(t, run)
			requireOwed(t, run)
		})
	}
}

// TestLegionFactsOwedAllowsTheYieldToAFutureRecord: a record another build wrote at a moment after
// this process started is a build this process yields to (legionProjects). The consumer reads nothing
// whole for it and keeps the record, and Owed names nothing for it either. A yield owes no whole
// read and nothing else: an event, and a plan write, are still owed until a pass computes them.
func TestLegionFactsOwedAllowsTheYieldToAFutureRecord(t *testing.T) {
	t.Parallel()
	run := newConsumer(t, 1)
	settle(t, run)
	future := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	run.exec(t, "record a later build's whole read", `update issue_facts_computed
		set computed_build = 'dispatch-seed', computed_at = $1`, future)
	run.restart()
	facts := requireOwed(t, run)
	standing := facts.Projects[run.fixture.Project]
	if standing.Whole || !standing.Yielded || standing.Mark == nil || standing.Mark.Build == nil ||
		*standing.Mark.Build != "dispatch-seed" || !standing.Mark.At.Equal(future) {
		t.Fatalf("the future fixture mark did not yield: %+v", facts)
	}
	if changed := run.pass(t); len(changed) != 0 {
		t.Fatalf("the yielding consumer changed %q", changed)
	}
	if build, recorded := markedBuild(t, run); !recorded || build != "dispatch-seed" {
		t.Fatalf("the yielding consumer left the record naming %q (recorded %t), want dispatch-seed", build, recorded)
	}
	requireOwed(t, run)

	issue := run.fixture.Open[0]
	run.at = run.at.Add(time.Minute)
	run.writeEvent(t, issue, "implementer", "comment.created", `{}`, run.at)
	requireOwed(t, run, "events_tail")
	settle(t, run)
	requireOwed(t, run)
	writePlan(t, run, ownerPlan(run, issue, 1, "implementer", "reviewer", "acceptance:owner"), run.at)
	requireOwed(t, run, "workflow:"+issue)
	run.deps.Workflow = &WorkflowSignals{compare: true}
	settle(t, run)
	requireOwed(t, run)

	// A mark between the real start and the observation still yields. Keep the cursor's age
	// within retention so only a real restart, not lost-cursor recovery, can owe the whole read.
	run.exec(t, "record the other build after the original start but before this observation",
		`update issue_facts_computed set computed_at = $1`, run.sched.started.Add(time.Second))
	run.at = run.at.Add(time.Minute)
	facts = requireOwed(t, run)
	if standing := facts.Projects[run.fixture.Project]; !standing.Yielded || standing.Whole {
		t.Fatalf("moving only the clock changed the original process's yield: %+v", facts)
	}
	run.restart()
	facts = requireOwed(t, run, "project_whole:"+run.fixture.Project)
	if standing := facts.Projects[run.fixture.Project]; standing.Yielded || !standing.Whole {
		t.Fatalf("the actual restarted consumer did not owe the older mark whole: %+v", facts)
	}
	settle(t, run)
	facts = requireOwed(t, run)
	if mark := facts.Projects[run.fixture.Project].Mark; mark == nil || mark.Build == nil || *mark.Build != run.deps.Build || !mark.At.Equal(run.at) {
		t.Fatalf("the restarted consumer did not record its real whole pass: %+v", facts)
	}
}

// TestLegionFactsOwedNeedsABuildOnlyForComputedProjects: a database with no project the consumer
// computes owes nothing whatever the server's build, and one with such a project refuses a server
// that reports no commit rather than judge it under a name of its own.
func TestLegionFactsOwedNeedsABuildOnlyForComputedProjects(t *testing.T) {
	t.Run("no_project", func(t *testing.T) {
		t.Parallel()
		at := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
		run := startConsumer(history{database: storetest.Open(t)}, "", at)
		if facts, err := observeOwed(t, run, ""); err != nil || len(facts.Debt) != 0 || len(facts.Projects) != 0 {
			t.Fatalf("an unstamped server over no project the consumer computes observed %+v (%v), want no projects or debt", facts, err)
		}
	})
	t.Run("computed_project", func(t *testing.T) {
		t.Parallel()
		run := newConsumer(t, 1)
		settle(t, run)
		if _, err := observeOwed(t, run, ""); err == nil {
			t.Fatalf("an unstamped server over a project the consumer computes: %v, want the refusal of an empty commit", err)
		}
		requireOwed(t, run)
	})
}

// TestLegionFactsOwedNamesEachFeedsTailAndTheWorkflowCompare: an input each feed carries is owed
// until a pass reads it, a change left in the outbox until a pass drains it and reads it, and a
// plan or run write until the compare a starting consumer makes computes its issue.
func TestLegionFactsOwedNamesEachFeedsTailAndTheWorkflowCompare(t *testing.T) {
	for _, row := range []struct {
		name string
		// owe writes the input and answers the debt Owed names for it.
		owe func(*testing.T, *consumer) string
	}{
		{"event", func(t *testing.T, run *consumer) string {
			run.writeEvent(t, run.fixture.Open[0], "implementer", "comment.created", `{}`, run.at)
			return "events_tail"
		}},
		{"observation", func(t *testing.T, run *consumer) string {
			run.observe(t, run.fixture.Open[0], legion.FieldPhase, legion.PhaseTesting, run.at)
			return "observations_tail"
		}},
		{"outbox", func(t *testing.T, run *consumer) string {
			// Through the pool, since run.exec drains the outbox into the change log at once.
			if _, err := run.database.Pool.Exec(t.Context(), `insert into delivery_changes_pending (kind, repo, ref)
				values ('issue_facts', $1, $2)`, run.fixture.Project, run.fixture.Open[0]); err != nil {
				t.Fatalf("leave a change in the outbox: %v", err)
			}
			return "delivery_changes_pending"
		}},
		{"change_log", func(t *testing.T, run *consumer) string {
			run.exec(t, "log a change", `insert into delivery_changes (kind, repo, ref) values ('session_group', null, 'owed')`)
			return "delivery_changes_tail"
		}},
		{"plan", func(t *testing.T, run *consumer) string {
			writePlan(t, run, ownerPlan(run, run.fixture.Open[0], 1, "implementer", "reviewer", "acceptance:owner"), run.at)
			return "workflow:" + run.fixture.Open[0]
		}},
		{"run", func(t *testing.T, run *consumer) string {
			started := planStep(run, run.fixture.Open[0], 1, "checker")
			started.StartedAt = new(run.at)
			writeRun(t, run, started, run.at)
			return "workflow:" + run.fixture.Open[0]
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := newConsumer(t, 1)
			settle(t, run)
			requireOwed(t, run)
			run.at = run.at.Add(time.Minute)
			requireOwed(t, run, row.owe(t, run))
			run.deps.Workflow = &WorkflowSignals{compare: true}
			settle(t, run)
			requireOwed(t, run)
		})
	}
}

// TestLegionFactsOwedReadsTheObservationsCursorNotTheOneAhead: an observation stamped after the
// moment of the pass that reads it is held (readObservationPage): the cursor of the rows read
// ahead stands at the feed's head, and the observations cursor below the held row. That row is
// still owed, until a pass whose moment is past it reads it.
func TestLegionFactsOwedReadsTheObservationsCursorNotTheOneAhead(t *testing.T) {
	t.Parallel()
	run := newConsumer(t, 1)
	settle(t, run)
	run.at = run.at.Add(time.Minute)
	stamped := run.at.Add(time.Hour)
	run.observe(t, run.fixture.Open[0], legion.FieldPhase, legion.PhaseTesting, stamped)
	if _, held := passHolding(t, run); !held {
		t.Fatalf("the pass at %s held no observation stamped %s", run.at.UTC(), stamped.UTC())
	}
	cursors, heads := run.cursors(t), run.feedHeads(t)
	if cursors[observationsAheadCursor].position != heads[observationsCursor] || cursors[observationsCursor].position >= heads[observationsCursor] {
		t.Fatalf("the cursors stand at %d ahead and %d through, want the head %d ahead and below it through",
			cursors[observationsAheadCursor].position, cursors[observationsCursor].position, heads[observationsCursor])
	}
	requireOwed(t, run, "observations_tail")
	run.at = stamped.Add(time.Minute)
	settle(t, run)
	requireOwed(t, run)
}

// TestLegionFactsOwedNamesRowsAndFilingsAnotherBuildWrote: a row or a filing another build wrote,
// of a project whose record names this build, is owed until this build computes it again
// (otherBuildsRows, otherBuildsFilings). A process of that other build, which yields to this
// build's record, reads the changes its write logged and computes nothing of it.
func TestLegionFactsOwedNamesRowsAndFilingsAnotherBuildWrote(t *testing.T) {
	for _, row := range []struct{ table, debt string }{
		{"issue_facts", "other_build_rows:LEGION"},
		{"issue_filings", "other_build_filings:LEGION"},
	} {
		t.Run(row.table, func(t *testing.T) {
			t.Parallel()
			run := newConsumer(t, 1)
			settle(t, run)
			requireOwed(t, run)
			changed, err := run.database.Pool.Exec(t.Context(), `update `+row.table+`
				set written_build = $1 where issue_key = $2`, otherBuild, run.fixture.Open[0])
			if err != nil || changed.RowsAffected() != 1 {
				t.Fatalf("write %s's %s row under another build: %d rows (%v)", run.fixture.Open[0], row.table, changed.RowsAffected(), err)
			}
			other := startConsumer(run.history, otherBuild, run.at.Add(-time.Hour))
			other.at = run.at
			settle(t, other)
			requireOwed(t, run, row.debt)
			settle(t, run)
			requireOwed(t, run)
		})
	}
}

// TestLegionFactsOwedJudgesTheChangeCursorByTheConsumersRule: a change cursor that may have passed
// over changes it never read (delivery.CursorLost) owes every project's whole read, and a change
// pruned after its retention while the consumer read the log to its end within it owes nothing.
func TestLegionFactsOwedJudgesTheChangeCursorByTheConsumersRule(t *testing.T) {
	for _, row := range []struct {
		name string
		lose func(*testing.T, *consumer)
		lost bool
	}{
		{"deleted_young", func(t *testing.T, run *consumer) {
			run.exec(t, "delete the change the cursor rests on", `delete from delivery_changes
				where seq = (select position from issue_facts_cursor where name = $1)`, changesCursor)
		}, true},
		{"replaced", func(t *testing.T, run *consumer) {
			run.exec(t, "move the change the cursor rests on", `update delivery_changes set at = at + interval '1 second'
				where seq = (select position from issue_facts_cursor where name = $1)`, changesCursor)
		}, true},
		{"sequence_restarted", func(t *testing.T, run *consumer) {
			run.exec(t, "restart the change log's sequence", `truncate delivery_changes restart identity`)
			run.exec(t, "log a change below the cursor", `insert into delivery_changes (kind, repo, ref) values ('session_group', null, 'restarted')`)
		}, true},
		{"pruned_in_its_time", func(t *testing.T, run *consumer) {
			pruneTheRestingChange(t, run)
		}, false},
		{"pruned_after_a_stall", func(t *testing.T, run *consumer) {
			pruneTheRestingChange(t, run)
			run.at = run.at.Add(25 * time.Hour)
		}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := newConsumer(t, 1)
			settle(t, run)
			requireOwed(t, run)
			row.lose(t, run)
			if row.lost {
				requireOwed(t, run, "delivery_cursor_lost", "project_whole:"+run.fixture.Project)
			} else {
				requireOwed(t, run)
			}
			settle(t, run)
			requireOwed(t, run)
		})
	}
}

// pruneTheRestingChange has a pass read a change recorded 25 hours ago, which the change cursor
// then rests on, and prunes the log past its retention (delivery.PruneChanges), as a quiet day's
// prune takes it.
func pruneTheRestingChange(t *testing.T, run *consumer) {
	t.Helper()
	run.exec(t, "log a change a day old", `insert into delivery_changes (kind, repo, ref, at)
		values ('session_group', null, 'quiet', now() - interval '25 hours')`)
	run.at = run.at.Add(time.Minute)
	run.pass(t)
	run.exec(t, "age the log past its retention", `update delivery_changes set at = now() - interval '25 hours'`)
	if _, err := delivery.PruneChanges(t.Context(), run.database.Pool); err != nil {
		t.Fatalf("prune the change log: %v", err)
	}
	if head, err := delivery.ChangesHead(t.Context(), run.database.Pool); err != nil || head.Seq != 0 {
		t.Fatalf("the change log's head after the prune is %d (%v), want an empty log", head.Seq, err)
	}
}

// TestLegionFactsOwedNamesARollAndTheWholeReadItsEndOwes: while a process of another stamped build
// serves beside this one, the roll is owed; once it stops, the consumer owes the whole read the
// roll's end calls for (legionProjects), until its pass makes it.
//
//nolint:paralleltest // it registers processes (roll_test.go's register).
func TestLegionFactsOwedNamesARollAndTheWholeReadItsEndOwes(t *testing.T) {
	run := newConsumer(t, 1)
	run.deps.Build = newRelease
	settle(t, run)
	requireOwed(t, run)
	stopPrevious := register(t, startConsumer(run.history, previousRelease, run.at), previousRelease)
	run.at = run.at.Add(time.Minute)
	requireOwed(t, run, "stamped_builds_roll")
	settle(t, run)
	stopPrevious()
	run.at = run.at.Add(time.Minute)
	run.restart()
	requireOwed(t, run, "project_whole:"+run.fixture.Project)
	settle(t, run)
	requireOwed(t, run)
}

// TestLegionFactsOwedReadsOneSnapshot: a write that commits while Owed reads is no part of what it
// answers. Owed reads the cursors first and the registry of live processes after them
// (legionProjects); the test holds the registry's table locked, deletes the project's record of
// its whole read while Owed waits on that lock, and commits. Owed answers nothing owed, as of its
// snapshot, and the next observation names the whole read.
//
//nolint:paralleltest // it holds a lock.
func TestLegionFactsOwedReadsOneSnapshot(t *testing.T) {
	run := newConsumer(t, 1)
	settle(t, run)
	requireOwed(t, run)
	write, err := run.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("open the write: %v", err)
	}
	defer func() { _ = write.Rollback(context.Background()) }()
	if _, err := write.Exec(t.Context(), `lock table server_processes in access exclusive mode`); err != nil {
		t.Fatalf("lock the registry: %v", err)
	}
	type observation struct {
		facts Observation
		err   error
	}
	answer := make(chan observation, 1)
	go func() {
		facts, err := Owed(poolguard.WithTransactionTracking(t.Context()), run.database.Pool,
			owedIdentity(t, run, run.deps.Build), run.at)
		answer <- observation{facts, err}
	}()
	testwait.Until(t, "Owed to wait on the registry's lock", func() (bool, bool) {
		var waiting bool
		if err := write.QueryRow(t.Context(), `select exists (select from pg_locks
			where database = (select oid from pg_database where datname = current_database())
			  and relation = 'server_processes'::regclass and not granted)`).Scan(&waiting); err != nil {
			t.Fatalf("read the registry's lock: %v", err)
		}
		// An answer before the wait can only be a failure, which Receive reports below.
		return waiting, waiting || len(answer) > 0
	})
	if _, err := write.Exec(t.Context(), `delete from issue_facts_computed`); err != nil {
		t.Fatalf("delete the record of the whole read: %v", err)
	}
	if err := write.Commit(t.Context()); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	got := testwait.Receive(t, "Owed's answer", answer)
	if got.err != nil || len(got.facts.Debt) != 0 || got.facts.Projects[run.fixture.Project].Mark == nil {
		t.Fatalf("Owed answered %+v (%v) with a write committed after its snapshot, want the old mark and nothing owed", got.facts, got.err)
	}
	requireOwed(t, run, "project_whole:"+run.fixture.Project)
	settle(t, run)
	requireOwed(t, run)
}

func TestLegionFactsOwedRequiresPassEvidenceEvenWithoutProjects(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 12, 0, 0, 0, 123456789, time.UTC)
	run := startConsumer(history{database: storetest.Open(t)}, "", at)
	identity := owedIdentity(t, run, "")
	for _, row := range []struct {
		name string
		omit func(*ProcessIdentity)
	}{
		{"identity", func(p *ProcessIdentity) { p.ID = "" }},
		{"registry_start", func(p *ProcessIdentity) { p.StartedAt = time.Time{} }},
		{"raw_pass", func(p *ProcessIdentity) { p.FactsPassStartedRaw = "" }},
		{"pass_bound", func(p *ProcessIdentity) { p.FactsLoopStartUpperBound = time.Time{} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			missing := identity
			row.omit(&missing)
			if facts, err := Owed(t.Context(), run.database.Pool, missing, at); err == nil || facts.Process != missing {
				t.Fatalf("Owed accepted missing %s evidence or lost the supplied identity: %+v (%v)", row.name, facts, err)
			}
		})
	}
}
