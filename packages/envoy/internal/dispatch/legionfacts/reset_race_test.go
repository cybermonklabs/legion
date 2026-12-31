package legionfacts

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var resetStatements = []string{
	`delete from events`,
	`delete from session_titles`,
	`delete from issue_sessions`,
	`delete from legion_observations`,
	`delete from issue_facts`,
	`delete from issue_facts_cursor`,
	`delete from issue_facts_computed`,
	`delete from issue_filings`,
	`alter sequence events_id_seq restart`,
	`alter sequence legion_observations_id_seq restart`,
}

const (
	storedPairsSQL = `select issue_key, session_id, first_at from issue_sessions order by 1, 2`
	loggedPairsSQL = `select issue_key, actor->>'id', min(created_at) from events
		where issue_key is not null and actor->>'kind' = 'session' and actor->>'id' is not null
		group by 1, 2 order by 1, 2`
)

type sessionPair struct {
	issue, session string
	at             time.Time
}

func (p sessionPair) String() string {
	return "(" + p.issue + ", " + p.session + ", " + p.at.Format(time.RFC3339Nano) + ")"
}

func (c *consumer) pairs(t *testing.T, statement string) []sessionPair {
	t.Helper()
	rows, err := c.database.Pool.Query(t.Context(), statement)
	if err != nil {
		t.Fatalf("read the (issue, session) pairs: %v", err)
	}
	defer rows.Close()
	var pairs []sessionPair
	for rows.Next() {
		var pair sessionPair
		if err := rows.Scan(&pair.issue, &pair.session, &pair.at); err != nil {
			t.Fatalf("read the (issue, session) pairs: %v", err)
		}
		pair.at = pair.at.UTC()
		pairs = append(pairs, pair)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the (issue, session) pairs: %v", err)
	}
	return pairs
}

func (c *consumer) requirePairsOfTheLog(t *testing.T, when string, old []sessionPair) []sessionPair {
	t.Helper()
	stored := c.pairs(t, storedPairsSQL)
	for _, pair := range stored {
		if slices.Contains(old, pair) {
			t.Errorf("%s issue_sessions holds %v, a pair of an event the reset deleted", when, pair)
		}
	}
	if logged := c.pairs(t, loggedPairsSQL); !slices.Equal(stored, logged) {
		t.Errorf("%s issue_sessions holds %v, want main's group by over the log's events %v", when, stored, logged)
	}
	return stored
}

func (c *consumer) pairsBeforeTheReset(t *testing.T) []sessionPair {
	t.Helper()
	old := c.requirePairsOfTheLog(t, "before the reset,", nil)
	if len(old) == 0 {
		t.Fatalf("the seeded log names no (issue, session) pair, so a reset leaves issue_sessions nothing to forget")
	}
	return old
}

func (c *consumer) requireTheNewLogsPairs(t *testing.T, old []sessionPair) {
	t.Helper()
	if stored := c.requirePairsOfTheLog(t, "after the pass that read the new log's first event,", old); len(stored) == 0 {
		t.Errorf("after the new log's first event, a session's, issue_sessions holds no pair")
	}
}

func (c *consumer) read(t *testing.T) pageRead {
	t.Helper()
	if _, err := c.deps.Horizon.Await(t.Context()); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}
	horizon, err := safeHorizon(t.Context(), c.deps)
	if err != nil {
		t.Fatalf("read the event log's safe horizon: %v", err)
	}
	cursors, committed, err := readCursors(t.Context(), c.deps.Pool)
	if err != nil {
		t.Fatalf("read the Legion facts' cursors: %v", err)
	}
	page, err := readPage(t.Context(), c.deps, c.sched, cursors, committed, horizon, c.sched.now(), true)
	if err != nil {
		t.Fatalf("read a page of the feeds: %v", err)
	}
	return page
}

func (c *consumer) requireNoCursorAboveItsLog(t *testing.T, when string) {
	t.Helper()
	heads := c.feedHeads(t)
	for _, name := range []string{eventsCursor, observationsCursor} {
		if at, has := c.cursors(t)[name]; has && at.position > heads[name] {
			t.Errorf("%s the %s cursor stands at %d, above the reset log's newest id %d, so the new log's rows below it are never read",
				when, name, at.position, heads[name])
		}
	}
}

func (c *consumer) requireTheResetLogsAreRead(t *testing.T) {
	t.Helper()
	issue := c.fixture.PhaseWork[0]
	c.at = c.at.Add(time.Minute)
	c.writeEvent(t, issue, "implementer", "comment.created", `{}`, c.at.Add(-2*time.Second))
	c.observe(t, issue, legion.FieldPhase, legion.PhaseTesting, c.at.Add(-time.Second))
	heads := c.feedHeads(t)
	if heads[eventsCursor] != 1 || heads[observationsCursor] != 1 {
		t.Fatalf("the reset logs' first rows took the ids %d and %d, want 1 and 1: the sequences did not restart",
			heads[eventsCursor], heads[observationsCursor])
	}
	c.pass(t)
	cursors := c.cursors(t)
	for _, name := range []string{eventsCursor, observationsCursor} {
		if cursors[name].position != 1 {
			t.Errorf("the pass after the new log's first row leaves the %s cursor at %d, want 1: it never read that row", name, cursors[name].position)
		}
	}
}

func TestAPassThatStraddlesAResetWritesNothingAndTheNextPassReadsTheNewLogs(t *testing.T) {
	for _, test := range []struct {
		name  string
		setup func(t *testing.T, run *consumer)
	}{
		{"with the cursor rows of an earlier pass", func(t *testing.T, run *consumer) {
			run.pass(t)
			run.at = run.at.Add(time.Minute)
			run.writeEvent(t, run.fixture.PhaseWork[0], "implementer", "comment.created", `{}`, run.at.Add(-time.Second))
		}},
		{"with no cursor row at either moment", func(t *testing.T, run *consumer) {}},
	} {
		t.Run(test.name, func(t *testing.T) {
			run := newConsumer(t, 1)
			test.setup(t, run)
			page := run.read(t)
			if len(page.computed) == 0 {
				t.Fatalf("the page computed no project, so its write has nothing for a reset to make untrue")
			}
			old := run.pairsBeforeTheReset(t)
			for _, statement := range resetStatements {
				run.exec(t, "reset the logs as e2e/reset.ts does: "+statement, statement)
			}
			run.requirePairsOfTheLog(t, "after the reset,", old)

			changed, next, err := writePage(t.Context(), run.deps, run.sched, page)
			if err != nil {
				t.Fatalf("the write of a page that straddled the reset failed: %v", err)
			}
			if !next.held || next.more {
				t.Errorf("the write of a page that straddled the reset answers %+v, want held with no page after it, so the loop runs the next pass soon", next)
			}
			if len(changed) != 0 || len(run.rows(t)) != 0 {
				t.Errorf("the write of a page that straddled the reset changed %v and left %d rows, want nothing written", changed, len(run.rows(t)))
			}
			if cursors := run.cursors(t); len(cursors) != 0 {
				t.Errorf("the write of a page that straddled the reset left the cursors %v, want none", cursors)
			}
			run.requireNoCursorAboveItsLog(t, "after the write of a page that straddled the reset,")

			run.pass(t)
			run.requireNoCursorAboveItsLog(t, "after the pass that follows it,")
			run.requireTheResetLogsAreRead(t)
			run.requireTheNewLogsPairs(t, old)
		})
	}
}

func TestAWriteWaitsOutAResetThatHasDeletedTheCursorsAndWritesNothingAfterIt(t *testing.T) {
	run := newConsumer(t, 1)
	run.pass(t)
	run.at = run.at.Add(time.Minute)
	page := run.read(t)
	if len(page.computed) != 0 || !page.committed {
		t.Fatalf("the page read after a pass with no input after it computed %d projects with cursor rows %t, want none and true: its write would wait on more than the cursors",
			len(page.computed), page.committed)
	}

	reset, err := run.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the reset: %v", err)
	}
	t.Cleanup(func() { _ = reset.Rollback(context.Background()) })
	var resetBackend int
	if err := reset.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&resetBackend); err != nil {
		t.Fatalf("read the reset's backend: %v", err)
	}
	for _, statement := range resetStatements {
		if _, err := reset.Exec(t.Context(), statement); err != nil {
			t.Fatalf("reset the logs as e2e/reset.ts does: %s: %v", statement, err)
		}
	}

	type write struct {
		changed []string
		next    nextPage
		err     error
	}
	done := make(chan write, 1)
	go func() {
		changed, next, err := writePage(t.Context(), run.deps, run.sched, page)
		done <- write{changed, next, err}
	}()
	testwait.Until(t, "the pass's write to wait on the reset's locks", func() (bool, bool) {
		select {
		case early := <-done:
			t.Fatalf("the pass's write ended while the reset was open, answering %+v, so it did not wait for it", early)
		default:
		}
		var blocked bool
		if err := run.database.Pool.QueryRow(t.Context(), `
			select exists (
				select 1 from pg_locks lock join pg_stat_activity backend on backend.pid = lock.pid
				where not lock.granted and lock.pid <> $1 and backend.datname = current_database())
		`, resetBackend).Scan(&blocked); err != nil {
			t.Fatalf("read the locks the database waits on: %v", err)
		}
		return blocked, blocked
	})
	if err := reset.Commit(t.Context()); err != nil {
		t.Fatalf("commit the reset: %v", err)
	}

	written := testwait.Receive(t, "the pass's write to end once the reset committed", done)
	if written.err != nil {
		t.Fatalf("the write that waited out the reset failed: %v", written.err)
	}
	if !written.next.held || len(written.changed) != 0 {
		t.Errorf("the write that waited out the reset changed %v and answers %+v, want nothing changed and held", written.changed, written.next)
	}
	if cursors := run.cursors(t); len(cursors) != 0 {
		t.Errorf("the write that waited out the reset left the cursors %v, want none: it wrote the old logs' positions after the reset", cursors)
	}
	run.requireNoCursorAboveItsLog(t, "after the write that waited out the reset,")
}

// passPageAcross reads the horizon as a pass does, calls reset, and makes the pass's first page.
func (c *consumer) passPageAcross(t *testing.T, reset func()) (held bool, err error) {
	t.Helper()
	horizon, err := safeHorizon(t.Context(), c.deps)
	if err != nil {
		t.Fatalf("read the event log's safe horizon: %v", err)
	}
	reset()
	_, next, err := passPage(t.Context(), c.deps, c.sched, horizon, c.at, true)
	return next.held, err
}

// TestAPassUnderWhichTheEventLogIsResetPassesNoOpenEvent: the event log is reset after a pass has
// read the old log's horizon. When the pass goes on, the new log has grown past that horizon while
// its first event is still open, so no comparison of ids tells the two logs apart. The pass moves no
// cursor to or past that event, and the pass after the event's commit writes the row it owes. The
// new logs hold one observation, since a project with no observation, setting or stored row gets no
// row (legionProjectsQuery). It is of the other issue, so the open event alone names its own.
func TestAPassUnderWhichTheEventLogIsResetPassesNoOpenEvent(t *testing.T) {
	for _, window := range []struct {
		name string
		pass func(t *testing.T, run *consumer, empty, grow func()) (held bool, err error)
	}{
		{"before the pass reads the log's newest event", func(t *testing.T, run *consumer, empty, grow func()) (bool, error) {
			gate := storetest.NewStatementGate()
			gate.Arm(func(data pgx.TraceQueryStartData) bool {
				return strings.Contains(data.SQL, "max(id)") && strings.Contains(data.SQL, "from events")
			}, func(context.Context, *pgx.Conn) {
				empty()
				grow()
			})
			run.usePool(storetest.Traced(t, run.database.Pool, gate, nil))
			_, held, err := pass(t.Context(), run.deps, run.sched)
			return held, err
		}},
		{"before the pass writes the first cursor", func(t *testing.T, run *consumer, empty, grow func()) (bool, error) {
			return run.passPageAcross(t, func() {
				empty()
				grow()
			})
		}},
		{"before the pass reads the cursors another process wrote in the new log", func(t *testing.T, run *consumer, empty, grow func()) (bool, error) {
			return run.passPageAcross(t, func() {
				empty()
				startConsumer(run.history, testBuild, run.at).pass(t)
				grow()
			})
		}},
	} {
		t.Run(window.name, func(t *testing.T) {
			run := newConsumer(t, 2)
			run.at = run.at.Add(10 * time.Minute)
			held, other := run.fixture.Open[0], run.fixture.Open[1]
			old, err := run.deps.Horizon.Await(t.Context())
			if err != nil {
				t.Fatalf("prove the old log's horizon: %v", err)
			}
			var open pgx.Tx
			var low int64
			empty := func() {
				for _, statement := range resetStatements {
					run.exec(t, "reset the logs as e2e/reset.ts does: "+statement, statement)
				}
			}
			grow := func() {
				open, low = run.openLowerWrite(t, held, "implementer", run.at.Add(-2*time.Minute))
				for range old {
					run.writeEvent(t, other, "implementer", "comment.created", `{}`, run.at.Add(-time.Minute))
				}
				run.observe(t, other, legion.FieldPhase, legion.PhaseTesting, run.at.Add(-time.Minute))
				if newest := run.feedHeads(t)[eventsCursor]; low > old || newest <= old {
					t.Fatalf("the new log's open event is %d and its newest %d, want the open one at or below the old log's horizon %d and the newest above it", low, newest, old)
				}
			}

			heldBack, err := window.pass(t, run, empty, grow)
			if err != nil {
				t.Fatalf("the pass the reset fell in failed: %v", err)
			}
			if !heldBack {
				t.Errorf("the pass the reset fell in says it held no input back, so the loop asks for no pass soon")
			}
			if at := run.cursors(t)[eventsCursor].position; at >= low {
				t.Errorf("the pass the reset fell in leaves the events cursor at %d, at or above the new log's open event %d", at, low)
			}

			if err := open.Commit(t.Context()); err != nil {
				t.Fatalf("commit the write that stayed open: %v", err)
			}
			run.at = run.at.Add(time.Minute)
			run.pass(t)
			got := run.rows(t)[held]
			run.exec(t, "forget what was computed", `delete from issue_facts; delete from issue_facts_computed`)
			run.pass(t)
			want, has := run.rows(t)[held]
			if !has {
				t.Fatalf("a whole read of the new log answers no row for %s, whose event was open, so this test examined nothing", held)
			}
			if !sameRow(got, want) {
				t.Errorf("after the open event's commit %s's row is\n\tgot  %s\n\twant %s", held, show(got), show(want))
			}
		})
	}
}
