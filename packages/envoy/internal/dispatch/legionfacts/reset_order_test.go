package legionfacts

import (
	"testing"
	"time"
)

// TestAPassOverAnEmptiedFactsStoreComputesTheEventsAtItsSafeHorizon: the test reset hook empties
// every table of the facts, the cursor rows (issue_facts_cursor) and the marks of whole reads
// (issue_facts_computed) among them, with the event log, whose ids start again at 1, and resets
// the horizon. The consumer's own first-pass rule then computes the first event written after the
// reset, whichever comes first, that event or the first pass. A pass that finds no cursor row
// starts each cursor at its feed's head, the events cursor at the safe horizon (readFeedHeads), so
// an event at or below that horizon is on no page it reads. But no project holds a mark either, so
// the same pass reads every project in scope whole, from the history itself (legionProjects), and
// that whole read computes the event's effect. A pass that runs before the event writes the
// cursor rows at the heads it read, and the next pass reads the event on its page.
//
// In each order the event is the issue's first phase work, so no row of the issue stands before
// it. Order A writes it, awaits the safe horizon at or above its id and then runs the first pass,
// which already sees the event at its safe horizon; order B runs a pass first, then writes the
// event and runs the next pass. Each requires the issue's row. The two tables are emptied
// together: a reset that emptied the cursor rows and kept a mark of this build that counted no row
// would leave order A's pass no reason to read the project whole, and the event's row missing.
func TestAPassOverAnEmptiedFactsStoreComputesTheEventsAtItsSafeHorizon(t *testing.T) {
	for _, order := range []struct {
		name      string
		passFirst bool
	}{
		{"order A: the first pass sees the event at its safe horizon", false},
		{"order B: a pass runs before the event", true},
	} {
		t.Run(order.name, func(t *testing.T) {
			run := newConsumer(t, 1)
			run.pass(t)
			issue := run.fixture.NoPhaseWork[0]
			if _, has := run.rows(t)[issue]; has {
				t.Fatalf("%s has a stored row before any role worked it", issue)
			}

			for _, statement := range resetStatements {
				run.exec(t, "reset the logs and the facts as the test reset hook does: "+statement, statement)
			}
			run.deps.Horizon.Reset()
			run.exec(t, "name the daemon of "+run.fixture.Project, `
				insert into legion_settings (project, state_url, created_by)
				values ($1, 'http://legion-reset.internal:13370', '{"kind":"user","id":"alice"}'::jsonb)
			`, run.fixture.Project)
			if cursors := run.cursors(t); len(cursors) != 0 {
				t.Fatalf("after the reset the cursors %v stand, want none", cursors)
			}
			if marks := run.head(t, `select count(*) from issue_facts_computed`); marks != 0 {
				t.Fatalf("after the reset %d marks of whole reads stand, want none", marks)
			}

			if order.passFirst {
				run.at = run.at.Add(time.Minute)
				run.pass(t)
				if _, has := run.rows(t)[issue]; has {
					t.Fatalf("%s has a stored row after the reset, before its first phase work", issue)
				}
			}
			run.at = run.at.Add(time.Minute)
			run.writeEvent(t, issue, "implementer", "issue.updated", `{"status":"in_progress"}`, run.at.Add(-time.Second))
			written := run.head(t, `select max(id) from events`)
			if written != 1 {
				t.Fatalf("the first event after the reset took the id %d, want 1: the reset did not start the log's ids again", written)
			}
			safe, err := run.deps.Horizon.Await(t.Context())
			if err != nil {
				t.Fatalf("await the event log's safe horizon: %v", err)
			}
			if safe < written {
				t.Fatalf("the safe horizon is %d, below the event %d", safe, written)
			}
			changed := run.pass(t)

			if _, has := run.rows(t)[issue]; !has {
				t.Errorf("%s holds no stored row after the pass over the reset store, though its first phase work is event %d, at or below the safe horizon %d; the pass changed %v and left the cursors %v",
					issue, written, safe, changed, run.cursors(t))
			}
		})
	}
}
