package docs

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A block-index tick reads an event log that was reset under its build's cursor from the new log's
// first event, as the browser end-to-end harness resets the log between scenarios under a server
// process that keeps running (packages/dispatch/e2e/seed.ts): it empties events and restarts their
// ids.
//
// The cursor row never moves back, since the tick's upsert keeps the greater of the stored and the
// new cursor, and the Horizon the tick reads the log through only rises until it is Reset, so after
// the reset both stand at the old log's top. A tick that took neither back would pass over every
// event of the new log below that top: it would read none of them, and a comment the release before
// this one wrote there would never get its node. So the tick checks the log against its cursor
// first (startAgainIfTheEventLogWasReset), and on a reset log moves the row back to 0 and forgets
// its horizon.
//
// The test resets the log under a cursor a tick moved to the old log's top (resetUnderTheCursor).
// The new log holds fewer events than the old top: events that name no document, and a comment the
// release before writes, whose row names no node, so its comment.created event is one the tick must
// act on. Its newest id stands below the cursor, which is a reset whether or not the process
// remembers the cursor. A tick after the reset must read the whole new log
// (requireTheTicksReadTheResetLog).
func TestTheBlockIndexTickReadsAResetEventLogFromItsFirstEvent(t *testing.T) {
	t.Parallel()
	database, service, logs := resetLogService(t)
	oldTop, _ := resetUnderTheCursor(t, database, service)

	// The new log, which stays below the old top.
	appendIssueEvent(t, database)
	appendIssueEvent(t, database)
	comment, _ := commentAsThePreviousRelease(t, database, model.Actor{Kind: "user", ID: "Alice"}, "", "A remark written into the reset log.")
	if newTop := newestEvent(t, database); newTop >= oldTop || commentNamesItsNode(t, database, comment) {
		t.Fatalf("the new log ends at event %d against the old cursor %d, and its comment names its node %t; want it below the cursor and naming none: this test proves nothing",
			newTop, oldTop, commentNamesItsNode(t, database, comment))
	}
	requireTheTicksReadTheResetLog(t, database, service, logs, oldTop, comment)
}

// A block-index tick finds an event log reset under its build's cursor and refilled past it before
// the tick, and reads it from the new log's first event, by the created_at of the event at the
// cursor, which the tick that moved the row there read and this process kept
// (Service.blockIndexCursor).
//
// The new log's newest id then stands above the cursor, so the check of the newest id against the
// row, which is all a process that did not move the row there can make, finds nothing, and the
// cursor names an id of the new log as it named one of the old: only the event at it tells the two
// logs apart, since it carries another created_at (events.EventLogWasReset). A tick that missed the
// reset would read only the new events above the old top, and the Horizon would cap nothing below
// it.
//
// The test resets the log under a cursor a tick moved to the old log's top (resetUnderTheCursor).
// The new log's first event is a comment the release before writes, whose row names no node, below
// the old top, and the events that name no document after it take the new log past that top. A tick
// after the reset must read the whole new log (requireTheTicksReadTheResetLog).
func TestTheBlockIndexTickFindsAResetEventLogRefilledPastItsCursor(t *testing.T) {
	t.Parallel()
	database, service, logs := resetLogService(t)
	oldTop, oldAt := resetUnderTheCursor(t, database, service)

	// The new log: the comment below the old top, then enough events to pass it.
	comment, commented := commentAsThePreviousRelease(t, database, model.Actor{Kind: "user", ID: "Alice"}, "", "A remark written into the reset log.")
	for range oldTop {
		appendIssueEvent(t, database)
	}
	newTop := newestEvent(t, database)
	var refilledAt time.Time
	if err := database.Pool.QueryRow(context.Background(), `select created_at from events where id = $1`, oldTop).Scan(&refilledAt); err != nil {
		t.Fatalf("read the new log's event at the old cursor %d: %v", oldTop, err)
	}
	if newTop <= oldTop || commented >= oldTop || refilledAt.Equal(oldAt) || commentNamesItsNode(t, database, comment) {
		t.Fatalf("the new log ends at event %d, holds the comment at %d and its event at the old cursor %d at %s against the old log's %s, and its comment names its node %t; want it past the cursor, the comment below it, another created_at at it and the comment naming no node: this test proves nothing",
			newTop, commented, oldTop, refilledAt, oldAt, commentNamesItsNode(t, database, comment))
	}
	requireTheTicksReadTheResetLog(t, database, service, logs, oldTop, comment)
}

// resetLogService is blockIndexService whose lines go to logs, at WARN, so a test reads the line
// a tick logs where it finds the event log reset (blockIndexResetMessage).
func resetLogService(t *testing.T) (*store.Store, *Service, *storetest.LockedLog) {
	t.Helper()
	logs, logger := testLogger(slog.LevelWarn)
	database, service := blockIndexServiceLogging(t, logger)
	return database, service, logs
}

// resetUnderTheCursor has service's build's first tick start its cursor at the horizon above one
// event and its next tick read the events written after that, so the cursor stands at the old
// log's top, an id a tick of this process moved it to and whose event it read, and then resets the
// log as `truncate events restart identity` does (the reset events.EventLogWasReset names). The
// truncate takes cascade: project_access_changes references events (migration 20261116085957), so
// a truncate of events alone refuses, and that table holds nothing these tests read. It answers the
// old log's top and the created_at of its event there.
func resetUnderTheCursor(t *testing.T, database *store.Store, service *Service) (int64, time.Time) {
	t.Helper()
	ctx := context.Background()
	appendIssueEvent(t, database)
	awaitedBlockIndexTick(t, service)
	started := blockIndexEventCursor(t, database, "")
	const oldEvents = 6
	for range oldEvents {
		appendIssueEvent(t, database)
	}
	tick := awaitedBlockIndexTick(t, service)
	oldTop := blockIndexEventCursor(t, database, "")
	if tick.Events != oldEvents || oldTop != newestEvent(t, database) || oldTop <= started {
		t.Fatalf("the tick before the reset read %d event(s) and moved the cursor from %d to %d, the log's newest event %d; want the %d event(s) after the cursor read and the cursor at the newest: this test proves nothing",
			tick.Events, started, oldTop, newestEvent(t, database), oldEvents)
	}
	var oldAt time.Time
	if err := database.Pool.QueryRow(ctx, `select created_at from events where id = $1`, oldTop).Scan(&oldAt); err != nil {
		t.Fatalf("read the old log's event at the cursor %d: %v", oldTop, err)
	}
	if _, err := database.Pool.Exec(ctx, `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	return oldTop, oldAt
}

// requireTheTicksReadTheResetLog runs the tick after the reset of the log under the cursor oldTop,
// and holds it to the new log as it stands: it reads every event of the new log, from its first,
// gives comment, whose event is among them, its node, leaves the cursor at the new log's top, and
// logs the reset once in logs, naming the old cursor and the new log's newest id.
//
// The horizon the tick forgets is observed again in that tick, and a first observation reaches the
// new log's top only where its own read of the event writers proves it (events.Horizon.Safe), so
// where that tick read no event, one more tick, whose wait for the horizon (awaitedBlockIndexTick)
// proves the new log's top, reads them.
func requireTheTicksReadTheResetLog(t *testing.T, database *store.Store, service *Service, logs *storetest.LockedLog, oldTop int64, comment string) {
	t.Helper()
	newTop := newestEvent(t, database)
	written := countEventsAfter(t, database, 0)
	after := awaitedBlockIndexTick(t, service)
	ticks := 1
	if after.Events == 0 {
		more := awaitedBlockIndexTick(t, service)
		after.Events, after.Comments = more.Events, more.Comments
		ticks++
	}
	t.Logf("%d tick(s) after the reset of the log at %d, whose new top is %d, read %d event(s) and gave %d comment(s) their nodes",
		ticks, oldTop, newTop, after.Events, after.Comments)
	if after.Events != written || after.Comments != 1 {
		t.Errorf("%d tick(s) after the reset read %d event(s) and gave %d comment(s) their nodes; want the new log's %d event(s), from its first, and its one comment",
			ticks, after.Events, after.Comments, written)
	}
	if !commentNamesItsNode(t, database, comment) {
		t.Errorf("the comment the new log's event names still names no node after %d tick(s)", ticks)
	}
	if cursor := blockIndexEventCursor(t, database, ""); cursor != newTop {
		t.Errorf("the cursor stands at %d after the reset, want the new log's newest event %d", cursor, newTop)
	}
	reset := logs.Lines(blockIndexResetMessage)
	wants := []string{fmt.Sprintf("cursor=%d", oldTop), fmt.Sprintf("newest=%d", newTop)}
	if strings.Count(reset, "\n") != 1 || !strings.Contains(reset, wants[0]) || !strings.Contains(reset, wants[1]) {
		t.Errorf("the ticks after the reset logged %q; want one line %q naming %s", reset, blockIndexResetMessage, strings.Join(wants, " and "))
	}
}

// newestEvent is the event log's newest id, 0 when it is empty.
func newestEvent(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var newest int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the event log's newest id: %v", err)
	}
	return newest
}
