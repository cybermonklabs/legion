package legionfacts

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAPassAfterTheEventLogIsResetReadsTheEventsTheNewLogWrites(t *testing.T) {
	run := newConsumer(t, 1)
	run.pass(t)
	old := run.cursors(t)[eventsCursor].position
	if old == 0 {
		t.Fatalf("the first pass leaves the events cursor at 0, so the old log gives the horizon no id to stand above the new log's")
	}
	oldPairs := run.pairsBeforeTheReset(t)

	run.exec(t, "reset the event log as e2e/reset.ts does", `
		delete from events;`+storetest.ClearEventHistory+`
		delete from session_titles;
		delete from issue_sessions;
		delete from issue_facts;
		delete from issue_facts_cursor;
		delete from issue_facts_computed;
		delete from issue_filings;
		alter sequence events_id_seq restart;
	`)
	run.requirePairsOfTheLog(t, "after the reset,", oldPairs)
	run.at = run.at.Add(time.Minute)
	run.pass(t)
	if at, newest := run.cursors(t)[eventsCursor].position, run.head(t, `select coalesce(max(id), 0) from events`); at > newest {
		t.Errorf("the first pass after the reset leaves the events cursor at %d, above the reset log's newest event %d: it took the old log's horizon for the new log's head", at, newest)
	}

	run.at = run.at.Add(time.Minute)
	run.writeEvent(t, run.fixture.PhaseWork[0], "implementer", "comment.created", `{}`, run.at.Add(-time.Second))
	written := run.head(t, `select max(id) from events`)
	run.pass(t)
	if at := run.cursors(t)[eventsCursor].position; at != written {
		t.Errorf("the pass after the new log's first event %d leaves the events cursor at %d, so it never read that event (the old log's cursor stood at %d)", written, at, old)
	}
	run.requireTheNewLogsPairs(t, oldPairs)
}
