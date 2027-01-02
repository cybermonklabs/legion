package textversions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheFillContinuesFromItsCursorAfterARestart(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	want := textversionstest.WriteIssue(t, database, broker, 1)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var firstLogs logtest.Buffer
	first := testFiller(database, events.NewHorizon(database.Pool), &firstLogs)
	first.maxEvents = restartBatchEvents
	committed := 0
	first.rest = func(ctx context.Context, _ time.Duration) error {
		if committed++; committed == 2 {
			cancel()
			return ctx.Err()
		}
		return nil
	}
	if err := first.toHorizon(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("the first fill, stopped after its second batch, answered %v; want it cancelled", err)
	}
	left := readCursorRow(t, database)
	firstBatches := batchLines(t, &firstLogs)
	if len(firstBatches) != 2 || firstBatches[1].Cursor != left.eventID {
		t.Fatalf("the first fill logged batches %+v and left the cursor at %d; want two batches, the second ending at the cursor",
			firstBatches, left.eventID)
	}
	if last := want[len(want)-1].ID; left.eventID >= last {
		t.Fatalf("the first fill's cursor is %d, at or past the last event %d: it stopped with nothing left to write", left.eventID, last)
	}

	second := storetest.SecondProcess(t, database)
	var secondLogs logtest.Buffer
	resumed := testFiller(second, events.NewHorizon(second.Pool), &secondLogs)
	resumed.maxEvents = restartBatchEvents
	if err := resumed.toHorizon(t.Context()); err != nil {
		t.Fatalf("the second process's fill: %v", err)
	}
	var next int64
	if err := database.Pool.QueryRow(t.Context(), `select min(id) from events where id > $1`, left.eventID).Scan(&next); err != nil {
		t.Fatalf("read the event after the cursor: %v", err)
	}
	secondBatches := batchLines(t, &secondLogs)
	if len(secondBatches) == 0 || secondBatches[0].First != next {
		t.Fatalf("the second process's fill logged batches %+v; want its first to start at event %d, the one after the cursor %d",
			secondBatches, next, left.eventID)
	}
	if len(secondBatches) < 2 {
		t.Fatalf("the second process's fill logged batches %+v; want more than one after the restart, the case this log is made for", secondBatches)
	}
	textversionstest.RequireOnlyRowsOf(t, database, want)
	end := readCursorRow(t, database)
	if end.eventID != want[len(want)-1].ID || end.rules != RulesVersion {
		t.Fatalf("the cursor row ends at event %d with rules %d; want event %d and rules %d",
			end.eventID, end.rules, want[len(want)-1].ID, RulesVersion)
	}
}

const restartBatchEvents = 5

func TestTheFillWritesANewEventWithinSixtySecondsOfTheHorizon(t *testing.T) {
	t.Parallel()
	if rereadMax > time.Minute {
		t.Fatalf("rereadMax is %v: the fill may write an event's rows more than 60 s after the horizon passed it", rereadMax)
	}
	for _, held := range []bool{true, false} {
		name := "under its hold"
		if !held {
			name = "with no holder"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			textversionstest.SeedIssue(t, database)
			broker := events.NewBroker()
			horizon := events.NewHorizon(database.Pool)
			fill := testFiller(database, horizon, io.Discard)
			holder := uuid.Nil
			if held {
				holder = takeFillHold(t, database)
				fill.holder = holder
			}
			ctx := t.Context()
			commitComment(t, database, broker, textversionstest.Issue)
			if err := fill.toHorizon(ctx); err != nil {
				t.Fatalf("catch the fill up: %v", err)
			}
			fake := clocktest.New(fakeStart)
			fill.clock, fill.rest = fake, fake.Sleep

			holding, _ := textversionstest.BeginTransaction(t, database)
			defer func() { _ = holding.Rollback(context.Background()) }()
			if _, err := holding.Exec(ctx, `select pg_current_xact_id()`); err != nil {
				t.Fatalf("take a transaction id: %v", err)
			}
			if _, err := holding.Exec(ctx, `insert into events (seq, type, actor, payload, notify) values (0, 'test.held', '{"kind":"system","id":"test"}', '{}', false)`); err != nil {
				t.Fatalf("open an event write: %v", err)
			}
			var ids []int64
			for range 3 {
				ids = append(ids, commitComment(t, database, broker, textversionstest.Issue).id)
			}
			done := make(chan error, 1)
			go func() { done <- fill.toHorizon(ctx) }()

			due := fakeStart
			awaitReread := func(wait time.Duration) {
				t.Helper()
				due = due.Add(wait)
				armed := fake.AwaitArmedAt(t, fmt.Sprintf("the fill's next read of the horizon, %v after its last pass", wait), due)
				if len(armed) != 1 {
					t.Fatalf("the fill's clock holds %v; want its next read of the horizon at %s alone", armed, due)
				}
				if rows := textversionstest.RowsOf(t, database, ids...); rows != 0 {
					t.Fatalf("the fill wrote %d rows of events the horizon had not passed", rows)
				}
			}
			for _, wait := range []time.Duration{rereadFirst, 2 * time.Second, 4 * time.Second, rereadMax, rereadMax} {
				awaitReread(wait)
				fake.Set(due)
			}
			awaitReread(rereadMax)

			if err := holding.Rollback(ctx); err != nil {
				t.Fatalf("end the transaction that holds the horizon: %v", err)
			}
			safe, err := horizon.Await(ctx)
			if err != nil {
				t.Fatalf("await the horizon: %v", err)
			}
			if safe < ids[2] {
				t.Fatalf("Await answered %d, below the third event %d", safe, ids[2])
			}
			fake.Set(due)
			var returned error
			if armed := testwait.Until(t, "the fill to return, or to arm another wait, once its read of the horizon past the three events ran", func() ([]time.Time, bool) {
				select {
				case returned = <-done:
					return nil, true
				default:
				}
				armed := fake.Armed()
				return armed, len(armed) > 0
			}); armed != nil {
				t.Fatalf("after its read of the horizon past the three events the fill wrote %d of their rows and armed %v on its clock; want their rows written by that read's pass and the fill returned",
					textversionstest.RowsOf(t, database, ids...), armed)
			}
			if returned != nil {
				t.Fatalf("the fill: %v", returned)
			}
			if rows := textversionstest.RowsOf(t, database, ids...); rows != len(ids) {
				t.Fatalf("the fill returned with %d rows of the three events the horizon passed; want %d", rows, len(ids))
			}
			if got := readCursorRow(t, database); got.eventID != ids[2] || got.holder != holderText(holder) {
				t.Fatalf("the cursor row is at event %d naming holder %q; want event %d and holder %q",
					got.eventID, got.holder, ids[2], holderText(holder))
			}
		})
	}
}

// TestAHeldHorizonsWakesDoNotHurryTheFill: a write that drew an event id stays open below a
// committed event, and the fill is woken every 250 ms, as a process's own read of the log wakes it
// then. The fill passes only on its schedule (rereadBackoff). Once the write commits, the next wake
// starts a pass at once, on a clock that stands still. The write is open for less than the hold
// lasts with no renewal, so the hold stands however slowly the renewals answer.
func TestAHeldHorizonsWakesDoNotHurryTheFill(t *testing.T) {
	t.Parallel()
	const (
		wakeEvery = 250 * time.Millisecond
		heldFor   = 8 * time.Second
	)
	if lasts := holdOptions.TTL - holdOptions.Margin; lasts <= heldFor {
		t.Fatalf("the hold lasts %v with no renewal, so it can end in the %v that the write is open", lasts, heldFor)
	}
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	commitComment(t, database, broker, textversionstest.Issue)
	fake := clocktest.New(fakeStart)
	waits, wakes := make(chan time.Duration, 1000), make(chan (<-chan struct{}), 1)
	fill := startFillWith(t, database, nil, true, func(config *Config) {
		config.Clock = fake
		setBeforeWait(t, config, func(due time.Duration) {
			select {
			case wakes <- config.Events:
			default:
			}
			waits <- due
		})
	})
	wake := testwait.Receive(t, "the fill to wait after its first pass", wakes)
	if due := testwait.Receive(t, "the wait after the fill's first pass", waits); due != 0 {
		t.Fatalf("the fill waits %v after it caught up, want a wake alone", due)
	}

	holding, _ := textversionstest.BeginTransaction(t, database)
	defer func() { _ = holding.Rollback(context.Background()) }()
	if _, err := holding.Exec(t.Context(), `insert into events (seq, type, actor, payload, notify) values (0, 'test.held', '{"kind":"system","id":"test"}', '{}', false)`); err != nil {
		t.Fatalf("open an event write: %v", err)
	}
	above := commitComment(t, database, broker, textversionstest.Issue).id
	fill.Wake()
	deadline := fakeStart.Add(testwait.Receive(t, "the wait after the pass that the commit woke", waits))
	passes := 1
	for fake.Now().Before(fakeStart.Add(heldFor)) {
		fake.Advance(wakeEvery)
		if !fake.Now().Before(deadline) {
			deadline = fake.Now().Add(testwait.Receive(t, "the wait after the pass that the clock started", waits))
			passes++
		}
		fill.Wake()
		testwait.Until(t, "the fill to take its wake (the wakes that stand)", func() (int, bool) { return len(wake), len(wake) == 0 })
	}
	if passes += len(waits); passes != 4 {
		t.Fatalf("the fill made %d passes in the %v that the write was open, want 4: at once and after 1, 2 and 4 s", passes, heldFor)
	}
	if rows := textversionstest.RowsOf(t, database, above); rows != 0 {
		t.Fatalf("the fill wrote %d rows of an event above an open write", rows)
	}

	if err := holding.Commit(t.Context()); err != nil {
		t.Fatalf("commit the write that held the horizon: %v", err)
	}
	fill.Wake()
	testwait.Until(t, "the rows of the event that the horizon passed, with the clock standing still", func() (int, bool) {
		rows := textversionstest.RowsOf(t, database, above)
		return rows, rows == 1
	})
}

func TestTheFillStartsAgainAfterTheEventLogIsReset(t *testing.T) {
	t.Parallel()
	for _, form := range []struct {
		name       string
		reset      []string
		issues     int
		pastCursor bool
	}{
		{name: "truncate restart identity", reset: []string{`truncate events restart identity cascade`}, issues: 2},
		{name: "delete and restart the sequence", reset: []string{`delete from events`, `alter sequence events_id_seq restart`}, issues: 9, pastCursor: true},
	} {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			textversionstest.SeedProject(t, database)
			broker := events.NewBroker()
			var logs logtest.Buffer
			fill := testFiller(database, events.NewHorizon(database.Pool), &logs)
			ctx := t.Context()
			const oldIssues = 8
			var before []textversionstest.Written
			for n := 1; n <= oldIssues; n++ {
				before = append(before, textversionstest.WriteIssue(t, database, broker, n)...)
			}
			if err := fill.toHorizon(ctx); err != nil {
				t.Fatalf("fill the old log: %v", err)
			}
			textversionstest.RequireOnlyRowsOf(t, database, before)
			if _, err := SweepToEnd(ctx, database); err != nil {
				t.Fatalf("sweep the old log's rows: %v", err)
			}
			if marks := countMarks(t, database); marks == 0 {
				t.Fatal("the sweep of the old log's rows marked none, so the check that the reset empties the marks cannot fail")
			}
			left := readCursorRow(t, database)

			for _, statement := range form.reset {
				if _, err := database.Pool.Exec(ctx, statement); err != nil {
					t.Fatalf("reset the event log (%s): %v", statement, err)
				}
			}
			var after []textversionstest.Written
			for n := oldIssues + 1; n <= oldIssues+form.issues; n++ {
				after = append(after, textversionstest.WriteIssue(t, database, broker, n)...)
			}
			if past := after[len(after)-1].ID > left.eventID; past != form.pastCursor {
				t.Fatalf("the new log ends at event %d against the old cursor %d; the test meant it past the cursor: %t",
					after[len(after)-1].ID, left.eventID, form.pastCursor)
			}
			if err := fill.toHorizon(ctx); err != nil {
				t.Fatalf("fill the new log: %v", err)
			}

			var oldRows int
			oldKeys := make([]string, 0, oldIssues)
			for n := 1; n <= oldIssues; n++ {
				oldKeys = append(oldKeys, fmt.Sprintf("ACME-%d", n))
			}
			if err := database.Pool.QueryRow(ctx, `select count(*) from search_text_versions where issue_key = any($1)`, oldKeys).
				Scan(&oldRows); err != nil {
				t.Fatalf("count the old log's rows: %v", err)
			}
			if oldRows != 0 {
				t.Fatalf("%d rows of the old log's items are left", oldRows)
			}
			if marks := countMarks(t, database); marks != 0 {
				t.Fatalf("search_text_versions_spec holds %d marks of the old log's rows; want none", marks)
			}
			textversionstest.RequireOnlyRowsOf(t, database, after)
			end := readCursorRow(t, database)
			var lastAt time.Time
			if err := database.Pool.QueryRow(ctx, `select created_at from events where id = $1`, after[len(after)-1].ID).Scan(&lastAt); err != nil {
				t.Fatalf("read the new log's last event: %v", err)
			}
			if end.eventID != after[len(after)-1].ID || end.eventAt == nil || !end.eventAt.Equal(lastAt) || end.reach == nil {
				t.Fatalf("the cursor row is at event %d of %v with reach %v; want event %d of %s and a reach",
					end.eventID, end.eventAt, end.reach, after[len(after)-1].ID, lastAt)
			}
			var firstNew int64
			if err := database.Pool.QueryRow(ctx, `select min(id) from events`).Scan(&firstNew); err != nil {
				t.Fatalf("read the new log's first event: %v", err)
			}
			lines := logLines(t, &logs)
			reset := slices.IndexFunc(lines, func(line logLine) bool { return line.Msg == resetMessage })
			if reset < 0 {
				t.Fatalf("the fill logged no reset: %+v", lines)
			}
			next := slices.IndexFunc(lines[reset:], func(line logLine) bool { return line.Msg == batchMessage })
			if next < 0 || lines[reset+next].First != firstNew {
				t.Fatalf("after the reset the fill logged %+v; want a batch starting at the new log's first event %d", lines[reset:], firstNew)
			}
		})
	}
}

// TestAFillUnderWhichTheEventLogIsResetWritesAnEventThatWasOpen: the event log is reset after the
// first pass of a fill has read the old log's horizon. When the fill goes on, the new log has grown
// past that horizon while its first event is still open. The fill writes that event's rows once it
// commits. The first reset takes the log's lock, and the second waits for no reader.
func TestAFillUnderWhichTheEventLogIsResetWritesAnEventThatWasOpen(t *testing.T) {
	t.Parallel()
	for _, window := range []struct {
		name, reset string
		stopAt      func(t *testing.T, database *store.Store, fill *filler, stop func())
	}{
		{"truncated before the first batch", `truncate events restart identity cascade`,
			func(_ *testing.T, _ *store.Store, fill *filler, stop func()) {
				fill.pause = func(context.Context) error {
					stop()
					return nil
				}
			}},
		{"deleted between the first batch's check of the log and its read", `delete from events; alter sequence events_id_seq restart`,
			func(t *testing.T, database *store.Store, fill *filler, stop func()) {
				gate := storetest.NewStatementGate()
				gate.Arm(func(data pgx.TraceQueryStartData) bool { return data.SQL == readEventsQuery },
					func(context.Context, *pgx.Conn) { stop() })
				fill.pool = storetest.TracedStore(t, database, gate).Pool
			}},
	} {
		t.Run(window.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			textversionstest.SeedIssue(t, database)
			seedOtherIssue(t, database)
			broker := events.NewBroker()
			var old int64
			for range 3 {
				old = commitComment(t, database, broker, otherIssue).id
			}
			ctx := t.Context()
			fill := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
			stopped, goOn := make(chan struct{}), make(chan struct{})
			window.stopAt(t, database, fill, sync.OnceFunc(func() {
				close(stopped)
				select {
				case <-goOn:
				case <-ctx.Done():
				}
			}))
			filled := make(chan error, 1)
			go func() { filled <- fill.toHorizon(ctx) }()
			testwait.Receive(t, "the fill to stop with the old log's horizon read", stopped)

			if _, err := database.Pool.Exec(ctx, window.reset); err != nil {
				t.Fatalf("reset the event log: %v", err)
			}
			open := beginComment(t, database)
			low := appendComment(t, open.tx, broker, textversionstest.Issue, open.startedAt)
			ids := []int64{low}
			for ids[len(ids)-1] <= old {
				ids = append(ids, commitComment(t, database, broker, otherIssue).id)
			}
			if low >= old {
				t.Fatalf("the new log's open event is %d, want it below the old log's horizon %d", low, old)
			}
			close(goOn)
			testwait.Eventually(t, "the fill to end its pass or to wait for the open write", func() bool {
				return len(filled) > 0 || fill.horizon.Lag() > 0
			})
			if err := open.tx.Commit(ctx); err != nil {
				t.Fatalf("commit the write that stayed open: %v", err)
			}
			if err := testwait.Receive(t, "the fill to reach the horizon", filled); err != nil {
				t.Fatalf("the fill the reset fell in: %v", err)
			}
			if err := fill.toHorizon(ctx); err != nil {
				t.Fatalf("the fill after it: %v", err)
			}
			textversionstest.RequireOnlyRowsOf(t, database, textversionstest.OneEach(ids...))
		})
	}
}

func TestAFillThatLostItsHoldWritesNothing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	var want []textversionstest.Written
	for n := 1; n <= 3; n++ {
		want = append(want, textversionstest.WriteIssue(t, database, broker, n)...)
	}
	ctx := t.Context()
	holder := uuid.New()
	hold, err := duty.TryHold(ctx, database.Pool, HoldName, holder, holdOptions)
	if err != nil || hold == nil {
		t.Fatalf("take the fill's hold: %v, %v", hold, err)
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	fill := testFiller(database, events.NewHorizon(database.Pool), io.Discard)
	fill.holder, fill.maxEvents = holder, 14
	var afterFirst cursorRow
	var rowsAfterFirst int
	fill.rest = func(ctx context.Context, _ time.Duration) error {
		if afterFirst.eventID != 0 {
			return nil
		}
		if err := hold.Lapse(ctx); err != nil {
			t.Fatalf("let the fill's hold lapse: %v", err)
		}
		taken, err := duty.TryHold(ctx, database.Pool, HoldName, uuid.New(), holdOptions)
		if err != nil || taken == nil {
			t.Fatalf("another holder takes the lapsed hold: %v, %v", taken, err)
		}
		t.Cleanup(func() { _ = taken.Release(context.Background()) })
		afterFirst, rowsAfterFirst = readCursorRow(t, database), countRows(t, database)
		return nil
	}
	if err := fill.toHorizon(ctx); !errors.Is(err, duty.ErrHoldLost) {
		t.Fatalf("the fill whose hold another holder took answered %v; want duty.ErrHoldLost", err)
	}
	if afterFirst.eventID == 0 || afterFirst.eventID >= want[len(want)-1].ID {
		t.Fatalf("the first batch left the cursor at %d; want a batch that leaves events before event %d", afterFirst.eventID, want[len(want)-1].ID)
	}
	if got := readCursorRow(t, database); !got.equal(afterFirst) {
		t.Fatalf("after the hold was taken over the cursor row is %+v; want it as the first batch left it, %+v", got, afterFirst)
	}
	if got := countRows(t, database); got != rowsAfterFirst {
		t.Fatalf("the table holds %d rows; the first batch left %d", got, rowsAfterFirst)
	}
	if afterFirst.holder != holder.String() {
		t.Fatalf("the cursor row names holder %q; want the first holder %s", afterFirst.holder, holder)
	}
}

func TestAFillPassesOverACommentWithNoIssueDocumentOrProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	ctx := t.Context()
	horizon := events.NewHorizon(database.Pool)
	before := textversionstest.WriteIssue(t, database, broker, 1)
	post, reply := uuid.NewString(), uuid.NewString()
	ownerless := []int64{
		insertCommentEvent(t, database, "comment.created", nil, map[string]any{"id": post, "body": "Look at the build."}),
		insertCommentEvent(t, database, "comment.answered", nil, map[string]any{"id": reply, "body": "It is green.", "reply_to": post}),
		insertCommentEvent(t, database, "comment.edited", nil, map[string]any{"id": post, "body": "Look at the nightly build."}),
		insertCommentEvent(t, database, "comment.deleted", nil, map[string]any{"id": post, "body": ""}),
	}
	ofProject := insertCommentEvent(t, database, "comment.created", nil, map[string]any{"id": uuid.NewString(), "body": "The project has its own comment."})
	if _, err := database.Pool.Exec(ctx, `update events set project_key = $2 where id = $1`, ofProject, textversionstest.Project); err != nil {
		t.Fatalf("give the comment's event a project: %v", err)
	}
	after := textversionstest.WriteIssue(t, database, broker, 2)
	want := slices.Concat(before, []textversionstest.Written{{ID: ofProject, Versions: 1}}, after)

	for _, read := range []string{"the first read", "the re-read"} {
		if err := FillToHorizon(ctx, database, horizon, versions.HeadForm); err != nil {
			t.Fatalf("%s answered %v; want it to pass over the comments with no owner", read, err)
		}
		textversionstest.RequireOnlyRowsOf(t, database, want)
		if rows := textversionstest.RowsOf(t, database, ownerless...); rows != 0 {
			t.Fatalf("after %s the comments with no owner have %d rows, want none", read, rows)
		}
		if got := readCursorRow(t, database); got.eventID != after[len(after)-1].ID || got.rules != RulesVersion {
			t.Fatalf("after %s the cursor is at event %d with rules %d; want event %d, the second issue's last, and rules %d",
				read, got.eventID, got.rules, after[len(after)-1].ID, RulesVersion)
		}
		if _, err := database.Pool.Exec(ctx, `update search_text_versions_fill set rules = 1 where id = 1`); err != nil {
			t.Fatalf("lower the cursor row's rules version: %v", err)
		}
	}
}

func insertCommentEvent(t *testing.T, database *store.Store, eventType string, artifact *string, payload map[string]any) int64 {
	t.Helper()
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `
		insert into events (artifact_id, seq, type, actor, payload, notify)
		values ($1::uuid, 0, $2, '{"kind":"user","id":"alice"}', $3, false)
		returning id
	`, artifact, eventType, payload).Scan(&id); err != nil {
		t.Fatalf("insert a %s: %v", eventType, err)
	}
	return id
}

func TestAFillStopsAtAnEventItsRulesCannotRead(t *testing.T) {
	t.Parallel()
	key := textversionstest.Project + "-1"
	owner, alice := model.Event{IssueKey: &key}, model.Actor{Kind: "user", ID: "alice"}
	edited := func(event model.Event, payload string) func(*testing.T, *store.Store, *events.Broker) int64 {
		return func(t *testing.T, database *store.Store, broker *events.Broker) int64 {
			var id int64
			textversionstest.Commit(t, database, func(tx pgx.Tx) {
				appended, err := broker.Append(t.Context(), tx, event)
				if err != nil {
					t.Fatalf("append the unreadable event: %v", err)
				}
				if _, err := tx.Exec(t.Context(), `update events set payload = `+payload+` where id = $1`, appended.ID); err != nil {
					t.Fatalf("make the event's payload unreadable by %s: %v", payload, err)
				}
				id = appended.ID
			})
			return id
		}
	}
	for _, unreadable := range []struct {
		name   string
		insert func(t *testing.T, database *store.Store, broker *events.Broker) int64
	}{
		{"a comment with no body", edited(model.CommentCreated.New(owner, alice,
			model.CommentEventPayload{Comment: model.Comment{ID: uuid.NewString(), IssueKey: &key}}), `payload - 'body'`)},
		{"an issue's create with no title", edited(model.IssueCreated.New(owner, alice, model.IssueEventPayload{Issue: model.Issue{Key: key}}), `payload - 'title'`)},
		{"an issue's update with no title", edited(model.IssueUpdated.New(owner, alice, model.IssueEventPayload{Issue: model.Issue{Key: key}}), `payload - 'title'`)},
		{"an issue's update whose title is a number", edited(model.IssueUpdated.New(owner, alice, model.IssueEventPayload{Issue: model.Issue{Key: key}}), `payload || '{"title":7}'`)},
		{"a document's version with no document", edited(model.ArtifactVersion.New(owner, alice,
			model.ArtifactVersionEventPayload{Version: model.Version{Number: 3}}), `payload - 'artifact_id'`)},
		{"a document's version with no number", edited(model.ArtifactVersion.New(owner, alice,
			model.ArtifactVersionEventPayload{ArtifactID: uuid.NewString()}), `payload #- '{version,number}'`)},
		{"a document's version whose number is text", edited(model.ArtifactVersion.New(owner, alice,
			model.ArtifactVersionEventPayload{ArtifactID: uuid.NewString()}), `payload || '{"version":{"number":"3"}}'`)},
		{"a comment that names an issue and no project", func(t *testing.T, database *store.Store, _ *events.Broker) int64 {
			return insertCommentEvent(t, database, "comment.created", nil,
				map[string]any{"id": uuid.NewString(), "issue_key": key, "body": "The keys rotate."})
		}},
		{"a comment that names a document and no project", func(t *testing.T, database *store.Store, _ *events.Broker) int64 {
			var artifact string
			if err := database.Pool.QueryRow(t.Context(), `
				insert into artifacts (session_id, slug, name, kind, created_by)
				values ('s-direct', 'notes', 'notes', 'file', '{"kind":"user","id":"alice"}') returning id::text
			`).Scan(&artifact); err != nil {
				t.Fatalf("insert a conversation's file: %v", err)
			}
			return insertCommentEvent(t, database, "comment.created", &artifact, map[string]any{"id": uuid.NewString(), "body": "The keys rotate."})
		}},
	} {
		t.Run(unreadable.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			textversionstest.SeedProject(t, database)
			broker := events.NewBroker()
			before := textversionstest.WriteIssue(t, database, broker, 1)
			stop := unreadable.insert(t, database, broker)
			after := textversionstest.WriteIssue(t, database, broker, 2)

			err := FillToHorizon(t.Context(), database, events.NewHorizon(database.Pool), versions.HeadForm)
			if !errors.Is(err, errUnreadablePayload) || !strings.Contains(err.Error(), fmt.Sprintf("event %d", stop)) {
				t.Fatalf("the fill answered %v; want the rules' unreadable payload, naming event %d", err, stop)
			}
			textversionstest.RequireOnlyRowsOf(t, database, before)
			if got := readCursorRow(t, database).eventID; got != before[len(before)-1].ID {
				t.Fatalf("the cursor is at event %d; want %d, the event before the unreadable one", got, before[len(before)-1].ID)
			}
			if rows := textversionstest.RowsOf(t, database, after[0].ID); rows != 0 {
				t.Fatalf("an event after the unreadable one has %d rows", rows)
			}
		})
	}
}

func TestAFillPassesADirectPostsEvents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	ctx := t.Context()
	before := textversionstest.WriteIssue(t, database, broker, 1)
	session := "s-direct"
	post := uuid.NewString()
	direct := func(eventType, id string, author model.Actor, body string, replyTo *string) model.Event {
		return model.Event{Type: eventType, Actor: author, Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: id, DirectSessionID: &session, Author: author, Body: body, ReplyTo: replyTo,
		}}}
	}
	posted := textversionstest.CommitEvents(t, database, broker,
		direct("comment.created", post, model.Actor{Kind: "user", ID: "alice"}, "Look at the build.", nil),
		direct("comment.answered", uuid.NewString(), model.Actor{Kind: "session", ID: session}, "It is green.", &post))
	after := textversionstest.WriteIssue(t, database, broker, 2)

	if err := FillToHorizon(ctx, database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
		t.Fatalf("the fill answered %v; want it to pass the direct post's events", err)
	}
	textversionstest.RequireOnlyRowsOf(t, database, append(before, after...))
	if rows := textversionstest.RowsOf(t, database, posted...); rows != 0 {
		t.Fatalf("the direct post's events have %d rows, want none", rows)
	}
	if got := readCursorRow(t, database).eventID; got != after[len(after)-1].ID {
		t.Fatalf("the cursor is at event %d; want %d, the second issue's last", got, after[len(after)-1].ID)
	}
}

func TestTheKeywordFillSkipsADirectPostAndMovesPast(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	before := textversionstest.WriteIssue(t, database, broker, 1)
	session := "s-direct"
	target := "session:" + session
	alice, answerer := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "session", ID: session}
	message := func(eventType, id string, author model.Actor, body string, inReplyTo *string) model.Event {
		return model.Event{Type: eventType, Actor: author, Payload: model.MessageEventPayload{Message: model.Message{
			ID: id, Target: &target, Author: author, Body: body, InReplyTo: inReplyTo,
		}}}
	}
	comment := func(eventType, id, body string) model.Event {
		return model.Event{Type: eventType, Actor: alice, Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: id, DirectSessionID: &session, Author: alice, Body: body,
		}}}
	}
	moved, post := uuid.NewString(), uuid.NewString()
	direct := textversionstest.CommitEvents(t, database, broker,
		message("message.created", moved, alice, "Is the build green?", nil),
		message("message.answered", uuid.NewString(), answerer, "It is green.", &moved),
		message("message.edited", moved, alice, "Is the nightly build green?", nil),
		message("message.deleted", moved, alice, "", nil),
		comment("comment.created", post, "Look at the release."),
		comment("comment.edited", post, "Look at the release notes."),
		comment("comment.deleted", post, ""))
	after := textversionstest.WriteIssue(t, database, broker, 2)

	if err := FillToHorizon(t.Context(), database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
		t.Fatalf("the fill answered %v; want it to pass the direct conversations' events", err)
	}
	textversionstest.RequireOnlyRowsOf(t, database, append(before, after...))
	if rows := textversionstest.RowsOf(t, database, direct...); rows != 0 {
		t.Fatalf("the direct conversations' events have %d rows, want none", rows)
	}
	if got := readCursorRow(t, database).eventID; got != after[len(after)-1].ID {
		t.Fatalf("the cursor is at event %d; want %d, the second issue's last", got, after[len(after)-1].ID)
	}
}

func TestTheKeywordFillReadsAMovedPostsMessageEventsAsItsComment(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	ctx := t.Context()
	horizon := events.NewHorizon(database.Pool)
	if err := FillToHorizon(ctx, database, horizon, versions.HeadForm); err != nil {
		t.Fatalf("the first fill: %v", err)
	}
	const first, second, third = "Can the rotation wait for the freeze?", "Can the rotation wait until Friday?", "The rotation waits until Friday."
	post := writePost(t, database, broker, kindMessage, first)
	created := readLoggedEvents(t, database, post.event)[0]
	if _, err := database.Pool.Exec(ctx, `
		insert into search_text_versions (kind, id, issue_key, project_key, event_id, event_seq, started_at, body_from, search)
		values ('message', $1, $2, $3, $4, $5, $6, 'event', search_vector('', search_text($7::text)))`,
		post.id, textversionstest.Issue, textversionstest.Project, created.ID, created.Seq, created.CreatedAt, first); err != nil {
		t.Fatalf("write the base fill's row of the message: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update search_text_versions_fill set event_id = $1, event_at = $2 where id = 1`,
		created.ID, created.CreatedAt); err != nil {
		t.Fatalf("move the cursor past the message, as the base fill moved it: %v", err)
	}
	kept := correctPost(t, database, broker, kindMessage, post.id, first, false)
	edited := correctPost(t, database, broker, kindMessage, post.id, second, false)
	commented := correctPost(t, database, broker, kindComment, post.id, third, false)
	deleted := correctPost(t, database, broker, kindMessage, post.id, "", true)
	if err := FillToHorizon(ctx, database, horizon, versions.HeadForm); err != nil {
		t.Fatalf("the fill after the moved post's events: %v", err)
	}

	type row struct {
		kind  string
		event int64
		body  string
	}
	rows, err := database.Pool.Query(ctx, `select v.kind, v.event_id, `+store.TextVersionWords("v")+` from search_text_versions v where v.id = $1 order by v.event_seq`, post.id)
	if err != nil {
		t.Fatalf("read the moved post's rows: %v", err)
	}
	got, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (row, error) {
		var read row
		return read, r.Scan(&read.kind, &read.event, &read.body)
	})
	if err != nil {
		t.Fatalf("read the moved post's rows: %v", err)
	}
	want := []row{{kindMessage, post.event, first}, {kindComment, edited, second}, {kindComment, commented, third}, {kindComment, deleted, ""}}
	if !slices.Equal(got, want) {
		t.Fatalf("the moved post's rows are %+v; want %+v (none of event %d, the edit that kept the body)", got, want, kept)
	}

	for _, cut := range []struct {
		event int64
		body  string
	}{{post.event, first}, {edited, second}, {commented, third}, {deleted, ""}} {
		at := readLoggedEvents(t, database, cut.event)[0].CreatedAt
		var kinds, bodies []string
		var marked []bool
		if err := database.Pool.QueryRow(ctx, `
			select coalesce(array_agg(v.kind), '{}'), coalesce(array_agg(`+store.TextVersionWords("v")+`), '{}'), coalesce(array_agg(v.deleted_at is not null), '{}')
			  from `+store.TextVersions{Cut: at}.SQL()+` v
			 where v.id = $1`, post.id).Scan(&kinds, &bodies, &marked); err != nil {
			t.Fatalf("read the keyword table at the cut of event %d: %v", cut.event, err)
		}
		if !slices.Equal(kinds, []string{kindComment}) || !slices.Equal(bodies, []string{cut.body}) || !slices.Equal(marked, []bool{true}) {
			t.Errorf("at the cut of event %d the keyword table answers the moved post as %v holding %q, delete marks %v; want one comment holding %q, marked deleted",
				cut.event, kinds, bodies, marked, cut.body)
		}
	}
}
func TestAnIssueWithAnEmptyPrimaryDocumentIDHasVersionsThatNameNone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	ctx := t.Context()
	key := textversionstest.Issue
	event := func(eventType, title string) model.Event {
		return model.Event{IssueKey: &key, Type: eventType, Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.IssueEventPayload{Issue: model.Issue{Key: key, Title: title}}}
	}
	ids := textversionstest.CommitEvents(t, database, broker,
		event("issue.created", "Rotate the signing keys"), event("issue.updated", "Rotate the signing keys, then audit"))

	if err := FillToHorizon(ctx, database, events.NewHorizon(database.Pool), versions.HeadForm); err != nil {
		t.Fatalf("the fill answered %v; want the issue's two versions written", err)
	}
	textversionstest.RequireOnlyRowsOf(t, database, textversionstest.OneEach(ids...))
	var named int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from search_text_versions where spec_artifact_id is not null or spec_version is not null
	`).Scan(&named); err != nil {
		t.Fatalf("count the versions that name a document version: %v", err)
	}
	if named != 0 {
		t.Fatalf("%d of the issue's versions name a document version; want none", named)
	}
	if got := readCursorRow(t, database).eventID; got != ids[len(ids)-1] {
		t.Fatalf("the cursor is at event %d; want %d, the issue's last", got, ids[len(ids)-1])
	}
}

func TestOnlyAnIDTheFillCastsMustBeAUUID(t *testing.T) {
	t.Parallel()
	const canonical = "a0eebc99-9c0b-4ef8-bb6d-6bb9bd380a11"
	key := otherIssue
	actor := model.Actor{Kind: "user", ID: "alice"}
	issueEvent := func(eventType string) func(primary string) model.Event {
		return func(primary string) model.Event {
			return model.Event{IssueKey: &key, Type: eventType, Actor: actor,
				Payload: model.IssueEventPayload{Issue: model.Issue{Key: key, Title: "Audit the verifiers", PrimaryArtifactID: primary}}}
		}
	}
	artifactVersion := func(artifactID string) model.Event {
		return model.ArtifactVersion.New(model.Event{IssueKey: &key}, actor,
			model.ArtifactVersionEventPayload{ArtifactID: artifactID, Version: model.Version{Number: 1, Size: new(40)}})
	}
	post := func(eventType string, cut bool) func(id string) model.Event {
		return func(id string) model.Event {
			return textversionstest.PostEvent(key, eventType, id, "The verifiers read the old key until Monday.", cut)
		}
	}
	type testCase struct {
		name  string
		event func(id string) model.Event
		id    string
		stops bool
	}
	tests := []testCase{
		{"an issue.created whose primary_artifact_id is no uuid", issueEvent("issue.created"), "spec.md", true},
		{"an artifact.version whose artifact_id is no uuid", artifactVersion, "spec.md", true},
		{"a cut comment.created whose id is no uuid", post("comment.created", true), "comment-1", true},
		{"a cut message.created whose id is no uuid", post("message.created", true), "message-1", true},
		{"a whole comment.created whose id is no uuid", post("comment.created", false), "comment-1", false},
	}
	for _, form := range []struct{ name, id string }{
		{"a urn:uuid:", "urn:uuid:" + canonical},
		{"a uuid between two spaces", " " + canonical + " "},
		{"a uuid between two letters", "x" + canonical + "y"},
		{"a uuid between a brace and a parenthesis", "{" + canonical + ")"},
	} {
		tests = append(tests,
			testCase{"an issue.updated whose primary_artifact_id is " + form.name, issueEvent("issue.updated"), form.id, true},
			testCase{"an artifact.version whose artifact_id is " + form.name, artifactVersion, form.id, true},
			testCase{"a cut comment.created whose id is " + form.name, post("comment.created", true), form.id, true})
	}

	t.Run("Postgres reads as a uuid each id the rules pass", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		ids := []string{canonical, strings.ToUpper(canonical), "a0EEbc99-9C0b-4eF8-Bb6d-6bB9bd380A11"}
		for _, id := range ids {
			if !isUUID(id) {
				t.Errorf("the rules refuse %q, a uuid's canonical form", id)
			}
		}
		for _, test := range tests {
			ids = append(ids, test.id)
		}
		for _, id := range ids {
			var reads bool
			if err := database.Pool.QueryRow(t.Context(), `select pg_input_is_valid($1, 'uuid')`, id).Scan(&reads); err != nil {
				t.Fatalf("ask Postgres whether its uuid input reads %q: %v", id, err)
			}
			if isUUID(id) && !reads {
				t.Errorf("the rules pass %q, which Postgres's uuid input refuses", id)
			}
		}
	})
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			textversionstest.SeedProject(t, database)
			broker := events.NewBroker()
			before := textversionstest.WriteIssue(t, database, broker, 1)
			seedOtherIssue(t, database)
			event := test.event(test.id)
			id := textversionstest.CommitEvents(t, database, broker, event)[0]
			after := textversionstest.WriteIssue(t, database, broker, 3)

			err := FillToHorizon(t.Context(), database, events.NewHorizon(database.Pool), versions.HeadForm)
			if !test.stops {
				if err != nil {
					t.Fatalf("the fill answered %v; want every event's rows written", err)
				}
				textversionstest.RequireOnlyRowsOf(t, database, slices.Concat(before, textversionstest.OneEach(id), after))
				return
			}
			named := fmt.Sprintf("event %d (%s)", id, event.Type)
			if !errors.Is(err, errUnreadablePayload) || !strings.Contains(err.Error(), named) {
				t.Fatalf("the fill answered %v; want the rules' unreadable payload, naming %s", err, named)
			}
			textversionstest.RequireOnlyRowsOf(t, database, before)
			if got := readCursorRow(t, database).eventID; got != before[len(before)-1].ID {
				t.Fatalf("the cursor is at event %d; want %d, the event before the unreadable one", got, before[len(before)-1].ID)
			}
			if rows := textversionstest.RowsOf(t, database, after[0].ID); rows != 0 {
				t.Fatalf("an event after the unreadable one has %d rows", rows)
			}
		})
	}
}

func TestABatchCountsTheSpecMarkdownItsIssueRowsRead(t *testing.T) {
	t.Parallel()
	t.Run("the markdown each issue row reads", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		textversionstest.SeedProject(t, database)
		broker := events.NewBroker()
		issue, created := writeSpecIssue(t, database, broker, 1)
		want := []textversionstest.Written{created, writeSpecVersion(t, database, broker, issue, 2)}
		const retitles = 4
		updates := make([]model.Event, 0, retitles)
		for n := 1; n <= retitles; n++ {
			updates = append(updates, issue.Event("issue.updated", fmt.Sprintf("%s, then audit the verifiers %d times", issue.Title, n)))
		}
		retitled := textversionstest.CommitEvents(t, database, broker, updates...)
		for _, id := range retitled {
			want = append(want, textversionstest.Written{ID: id, Versions: 1})
		}
		batches := fillWithinTheBound(t, database, want)
		if len(batches) < 2 || slices.ContainsFunc(batches, func(b logLine) bool { return b.Events < 2 }) ||
			!slices.ContainsFunc(batches, func(b logLine) bool { return slices.Contains(retitled, b.First) }) {
			t.Fatalf("the fill wrote the issue's %d events in the batches %+v; want two batches at least, each of more than one event, and one that starts at a retitle (events %v), which carries the version an earlier batch wrote: the case this log is made for",
				len(want), batches, retitled)
		}
	})

	t.Run("the payload of an event that starts no row", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		textversionstest.SeedIssue(t, database)
		broker := events.NewBroker()
		body := rotationParagraphs(1, 10_000)
		if _, truncated := model.EventBody(body); truncated {
			t.Fatal("the comment's body is one an event cuts; the case needs one its events carry whole")
		}
		comment := writeComment(t, database, broker, body, true)
		want := []textversionstest.Written{{ID: comment.event, Versions: 1}}
		textversionstest.Commit(t, database, func(tx pgx.Tx) {
			startedAt := textversionstest.TransactionStart(t, tx)
			for range 400 {
				want = append(want, textversionstest.Written{ID: appendCommentEvent(t, tx, broker, "comment.edited", comment.id, body, startedAt)})
			}
		})
		if batches := fillWithinTheBound(t, database, want); len(batches) < 2 {
			t.Fatalf("the fill wrote the comment and its 400 edits in %d batch: their payloads, about 4 MB, take two at least", len(batches))
		}
	})

	t.Run("the revision 1 a cut comment reads", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		textversionstest.SeedIssue(t, database)
		broker := events.NewBroker()
		const comments = 2
		var want []textversionstest.Written
		for n := 1; n <= comments; n++ {
			body := rotationParagraphs(n, cutCommentBytes)
			if _, truncated := model.EventBody(body); !truncated {
				t.Fatal("the comment's body is one an event carries whole; the case needs one its event cuts")
			}
			comment := writeComment(t, database, broker, body, true)
			kept := reviseComment(t, database, broker, comment.id, fmt.Sprintf("Rotated region %d; the plan is in the spec.", n))
			unkept := editComment(t, database, broker, comment.id, fmt.Sprintf("Rotated region %d.", n))
			for _, event := range []int64{comment.event, kept, unkept} {
				want = append(want, textversionstest.Written{ID: event, Versions: 1})
			}
		}
		batches := fillWithinTheBound(t, database, want)
		var fromBlocks int
		if err := database.Pool.QueryRow(t.Context(),
			`select count(*) from search_text_versions where kind = 'comment' and body_from = $1`, bodyFromBlocks).Scan(&fromBlocks); err != nil {
			t.Fatalf("count the rows whose body is revision 1's blocks: %v", err)
		}
		if fromBlocks != comments {
			t.Fatalf("%d of the %d comment.created rows hold revision 1's blocks; the case tests the bodies the rules read from them", fromBlocks, comments)
		}
		if len(batches) < 2 {
			t.Fatalf("the fill wrote the %d comments and their edits in %d batch: their revision 1, over 2 MiB, takes two at least", comments, len(batches))
		}
	})
}

const cutCommentBytes = batchBytes/2 + 10_000

func TestTheCursorKeepsTheLowestRulesVersionThatWroteUpToIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedProject(t, database)
	broker := events.NewBroker()
	ctx := t.Context()
	horizon := events.NewHorizon(database.Pool)
	fill := testFiller(database, horizon, io.Discard)
	first := textversionstest.WriteIssue(t, database, broker, 1)
	if err := fill.toHorizon(ctx); err != nil {
		t.Fatalf("fill the first events: %v", err)
	}
	if created := readCursorRow(t, database); created.eventID != first[len(first)-1].ID || created.rules != RulesVersion {
		t.Fatalf("the cursor row the fill created is at event %d with rules %d; want event %d and rules %d",
			created.eventID, created.rules, first[len(first)-1].ID, RulesVersion)
	}

	older := testFiller(database, horizon, io.Discard)
	older.rules = &rulesVersion1
	later := textversionstest.WriteIssue(t, database, broker, 2)
	if err := older.toHorizon(ctx); err != nil {
		t.Fatalf("fill the later events with rules version 1: %v", err)
	}
	if got := readCursorRow(t, database); got.eventID != later[len(later)-1].ID || got.rules != 1 {
		t.Fatalf("after a fill of rules version 1 wrote past this build's cursor the row is at event %d with rules %d; want event %d and rules 1, the older fill's",
			got.eventID, got.rules, later[len(later)-1].ID)
	}
	if err := fill.toHorizon(ctx); err != nil {
		t.Fatalf("read again what the fill of rules version 1 passed over: %v", err)
	}
	textversionstest.RequireOnlyRowsOf(t, database, append(first, later...))
	if got := readCursorRow(t, database); got.eventID != later[len(later)-1].ID || got.rules != RulesVersion {
		t.Fatalf("after this build read again what rules version 1 passed over the row is at event %d with rules %d; want event %d and rules %d",
			got.eventID, got.rules, later[len(later)-1].ID, RulesVersion)
	}

	if _, err := database.Pool.Exec(ctx, `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	after := textversionstest.WriteIssue(t, database, broker, 3)
	if err := fill.toHorizon(ctx); err != nil {
		t.Fatalf("fill the new log: %v", err)
	}
	textversionstest.RequireOnlyRowsOf(t, database, after)
	if got := readCursorRow(t, database); got.eventID != after[len(after)-1].ID || got.rules != RulesVersion {
		t.Fatalf("after a reset the cursor row is at event %d with rules %d; want event %d and rules %d",
			got.eventID, got.rules, after[len(after)-1].ID, RulesVersion)
	}
}

func fillWithinTheBound(t *testing.T, database *store.Store, want []textversionstest.Written) []logLine {
	t.Helper()
	var logs logtest.Buffer
	fill := testFiller(database, events.NewHorizon(database.Pool), &logs)
	if err := fill.toHorizon(t.Context()); err != nil {
		t.Fatalf("the fill, which a batch past its statement_timeout fails: %v", err)
	}
	batches := batchLines(t, &logs)
	t.Logf("the fill wrote %d events in %d batches", len(want), len(batches))
	textversionstest.RequireOnlyRowsOf(t, database, want)
	var measured int
	for _, b := range batches {
		if b.Events < 2 {
			continue
		}
		measured++
		if read := batchText(t, database, b.First, b.Cursor); read > batchBytes {
			t.Errorf("the batch of the %d events %d to %d reads %d bytes of text into its vectors and its payloads; want at most %d",
				b.Events, b.First, b.Cursor, read, batchBytes)
		}
	}
	if measured == 0 {
		t.Errorf("the fill wrote no batch of two or more events in its %d batches, so no batch's bound was checked", len(batches))
	}
	return batches
}

var batchTextQuery = `
	select coalesce((select sum(octet_length(e.payload::text)) from events e
	                  where e.id between $1 and $2 and e.type = any($3)), 0)
	     + coalesce((select sum(case when v.kind = 'issue' then coalesce(octet_length(a.markdown), 0)
	                                 when v.body_from <> 'event' then octet_length(` + store.TextVersionWords("v") + `)
	                                 else 0 end)
	                   from search_text_versions v
	                   left join artifact_versions a on a.artifact_id = v.spec_artifact_id and a.number = v.spec_version
	                  where v.event_id between $1 and $2), 0)`

func batchText(t *testing.T, database *store.Store, first, last int64) int64 {
	t.Helper()
	var read int64
	if err := database.Pool.QueryRow(t.Context(), batchTextQuery, first, last, ruleTypes).Scan(&read); err != nil {
		t.Fatalf("measure the text of the batch of events %d to %d: %v", first, last, err)
	}
	return read
}

const specBytes = batchBytes/3 + 1_000

func specMarkdown(n, number int) string {
	const paragraph = "Each verifier of the region reads the signing key until the rotation moves it to its successor, and the audit confirms the move.\n\n"
	var b strings.Builder
	fmt.Fprintf(&b, "# Rotation %d, version %d\n\n", n, number)
	for b.Len()+len(paragraph) <= specBytes {
		b.WriteString(paragraph)
	}
	return b.String()
}

func rotationParagraphs(n, size int) string {
	var paragraphs []string
	for total := 0; total < size; {
		var b strings.Builder
		for step := 1; b.Len() < 10_000 && total+b.Len() < size; step++ {
			fmt.Fprintf(&b, "Step %d of region %d moves one signing key to its successor. ", step, n)
		}
		paragraph := strings.TrimSpace(b.String())
		paragraphs = append(paragraphs, paragraph)
		total += len(paragraph) + 2
	}
	return strings.Join(paragraphs, "\n\n")
}

func writeSpecIssue(t *testing.T, database *store.Store, broker *events.Broker, n int) (textversionstest.WrittenIssue, textversionstest.Written) {
	t.Helper()
	spec := specMarkdown(n, 1)
	if len(spec) >= pmdoc.MaxDocumentBytes {
		t.Fatalf("the spec is %d bytes, at or over pmdoc.MaxDocumentBytes, %d", len(spec), pmdoc.MaxDocumentBytes)
	}
	var issue textversionstest.WrittenIssue
	var created []int64
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		issue = textversionstest.InsertIssue(t, tx, n, fmt.Sprintf("Rotate the signing keys of region %d", n), spec)
		created = textversionstest.AppendEvents(t, tx, broker, issue.Event("issue.created", issue.Title))
	})
	return issue, textversionstest.Written{ID: created[0], Versions: 1}
}

func writeSpecVersion(t *testing.T, database *store.Store, broker *events.Broker, issue textversionstest.WrittenIssue, number int) textversionstest.Written {
	t.Helper()
	var appended []int64
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		appended = textversionstest.AppendEvents(t, tx, broker, issue.InsertVersion(t, tx, number, specMarkdown(issue.N, number)))
	})
	return textversionstest.Written{ID: appended[0], Versions: 1}
}

func takeFillHold(t *testing.T, database *store.Store) uuid.UUID {
	t.Helper()
	holder := uuid.New()
	hold, err := duty.TryHold(t.Context(), database.Pool, HoldName, holder, holdOptions)
	if err != nil || hold == nil {
		t.Fatalf("take the fill's hold: %v, %v", hold, err)
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	return holder
}

func holderText(holder uuid.UUID) string {
	if holder == uuid.Nil {
		return ""
	}
	return holder.String()
}

var fakeStart = time.Date(2026, 11, 20, 12, 0, 0, 0, time.UTC)

func testFiller(database *store.Store, horizon *events.Horizon, logs io.Writer) *filler {
	unpaced := func(context.Context, time.Duration) error { return nil }
	fill := NewFiller(database.Pool, horizon, clock.Real(), unpaced, database.TextVersionsReachMargin, versions.HeadForm)
	fill.logger = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return fill
}

type committedEvent struct {
	id        int64
	startedAt time.Time
}

const otherIssue = "ACME-2"

func seedOtherIssue(t *testing.T, database *store.Store) {
	t.Helper()
	textversionstest.Commit(t, database, func(tx pgx.Tx) { textversionstest.InsertIssue(t, tx, 2, "Audit the verifiers") })
}

func commitComment(t testing.TB, database *store.Store, broker *events.Broker, issue string) committedEvent {
	t.Helper()
	var committed committedEvent
	textversionstest.Commit(t, database, func(tx pgx.Tx) {
		startedAt := textversionstest.TransactionStart(t, tx)
		committed = committedEvent{id: appendComment(t, tx, broker, issue, startedAt), startedAt: startedAt}
	})
	return committed
}

func appendComment(t testing.TB, tx pgx.Tx, broker *events.Broker, issue string, startedAt time.Time) int64 {
	t.Helper()
	actor := model.Actor{Kind: "user", ID: "alice"}
	appended, err := broker.Append(t.Context(), tx, model.Event{IssueKey: &issue, Type: "comment.created", Actor: actor,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: uuid.NewString(), IssueKey: &issue, Author: actor, Body: "The signing keys rotate on Monday.", CreatedAt: startedAt,
			Mentions: []model.Mention{}, Deliveries: []model.CommentDelivery{},
		}}})
	if err != nil {
		t.Fatalf("append a comment.created of %s: %v", issue, err)
	}
	return appended.ID
}

func countRows(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from search_text_versions`).Scan(&count); err != nil {
		t.Fatalf("count the keyword table's rows: %v", err)
	}
	return count
}

type cursorRow struct {
	eventID   int64
	eventAt   *time.Time
	reach     *time.Time
	holder    string
	rules     int
	updatedAt time.Time
}

func (r cursorRow) equal(other cursorRow) bool {
	sameTime := func(a, b *time.Time) bool {
		if a == nil || b == nil {
			return a == b
		}
		return a.Equal(*b)
	}
	return r.eventID == other.eventID && sameTime(r.eventAt, other.eventAt) && sameTime(r.reach, other.reach) &&
		r.holder == other.holder && r.rules == other.rules && r.updatedAt.Equal(other.updatedAt)
}

func readCursorRow(t *testing.T, database *store.Store) cursorRow {
	t.Helper()
	var row cursorRow
	if err := database.Pool.QueryRow(t.Context(), `
		select event_id, event_at, reach, coalesce(holder::text, ''), rules, updated_at
		  from search_text_versions_fill where id = 1
	`).Scan(&row.eventID, &row.eventAt, &row.reach, &row.holder, &row.rules, &row.updatedAt); err != nil {
		t.Fatalf("read the fill's cursor row: %v", err)
	}
	return row
}

type logLine struct {
	Msg     string
	First   int64
	Cursor  int64
	Events  int
	Entries int64
}

func logLines(t *testing.T, logs *logtest.Buffer) []logLine {
	t.Helper()
	var lines []logLine
	for _, record := range logtest.JSONLines(t, logs.String()) {
		lines = append(lines, logLineOf(record))
	}
	return lines
}

func batchLines(t *testing.T, logs *logtest.Buffer) []logLine {
	t.Helper()
	return messageLines(t, logs, batchMessage)
}

func messageLines(t *testing.T, logs *logtest.Buffer, message string, keys ...string) []logLine {
	t.Helper()
	written := logs.String()
	required := append([]string{"events", "first_event", "cursor"}, keys...)
	var lines []logLine
	for i, record := range logtest.JSONLines(t, written) {
		line := logLineOf(record)
		if line.Msg != message {
			continue
		}
		var missing []string
		for _, key := range required {
			if _, ok := record[key].(float64); !ok {
				missing = append(missing, key)
			}
		}
		if len(missing) > 0 {
			t.Fatalf("line %d of the log, whose message is %q, holds no number at %s:\n%s",
				i+1, message, strings.Join(missing, ", "), strings.TrimSuffix(slices.Collect(strings.Lines(written))[i], "\n"))
		}
		lines = append(lines, line)
	}
	return lines
}

func logLineOf(record map[string]any) logLine {
	msg, _ := record["msg"].(string)
	first, _ := record["first_event"].(float64)
	cursor, _ := record["cursor"].(float64)
	batched, _ := record["events"].(float64)
	entries, _ := record["entries"].(float64)
	return logLine{Msg: msg, First: int64(first), Cursor: int64(cursor), Events: int(batched), Entries: int64(entries)}
}

func TestAnEventStartsAVersionOnlyWithItsStoredText(t *testing.T) {
	t.Parallel()
	for _, read := range []struct {
		member string
		kinds  []string
	}{
		{"body", []string{"comment.created", "comment.edited", "message.created", "message.edited"}},
		{"question", []string{"ask.opened", "ask.edited", "ask.answered"}},
		{"title", []string{"issue.created", "issue.updated", "issue.closed"}},
	} {
		for _, kind := range read.kinds {
			for _, tc := range []struct {
				name, member string
				text         *string
			}{
				{"absent", ``, nil},
				{"null", `,"` + read.member + `":null`, nil},
				{"empty", `,"` + read.member + `":""`, new("")},
				{"present", `,"` + read.member + `":"The keys rotate."`, new("The keys rotate.")},
				{"present under a name in capitals", `,"` + strings.ToUpper(read.member) + `":"The keys rotate."`, new("The keys rotate.")},
			} {
				stored := event{Type: kind, Project: "KEYS", IssueKey: new("KEYS-1"), Payload: []byte(`{"id":"p-1"` + tc.member + `}`), AskBody: tc.text}
				started, starts, err := versionRules[kind](stored, noLatest)
				if tc.text == nil {
					if starts || !errors.Is(err, errUnreadablePayload) || !strings.HasSuffix(err.Error(), "it has no "+read.member) {
						t.Errorf("%s with its %s %s: version %+v (%t), %v; want an unreadable payload that has no %s", kind, read.member, tc.name, started, starts, err, read.member)
					}
					continue
				}
				if err != nil || !starts || started.Body != *tc.text {
					t.Errorf("%s with its %s %s: version %+v (%t), %v; want the text %q", kind, read.member, tc.name, started, starts, err, *tc.text)
				}
			}
		}
	}
	for _, kind := range []string{"comment.deleted", "message.deleted"} {
		stored := event{Type: kind, Project: "KEYS", IssueKey: new("KEYS-1"), Payload: []byte(`{"id":"p-1"}`)}
		if started, starts, err := versionRules[kind](stored, noLatest); err != nil || !starts || started.Body != "" {
			t.Errorf("%s with no body: version %+v (%t), %v; want an empty version", kind, started, starts, err)
		}
	}
}

func TestAVersionEventMovesTheSpecOnlyWithItsDocumentAndNumber(t *testing.T) {
	t.Parallel()
	const document = `"artifact_id":"8f14e45f-ceea-467a-9c1e-000000000001"`
	for _, tc := range []struct{ name, payload, missing string }{
		{"no document", `{"version":{"number":2}}`, "artifact_id"},
		{"a null document", `{"artifact_id":null,"version":{"number":2}}`, "artifact_id"},
		{"no version", `{` + document + `}`, "version.number"},
		{"a null version", `{` + document + `,"version":null}`, "version.number"},
		{"no number", `{` + document + `,"version":{"named":true}}`, "version.number"},
		{"a null number", `{` + document + `,"version":{"number":null}}`, "version.number"},
		{"both", `{` + document + `,"version":{"named":true,"number":2}}`, ""},
	} {
		stored := event{Type: "artifact.version", Project: "KEYS", IssueKey: new("KEYS-1"), Payload: []byte(tc.payload)}
		started, starts, err := versionRules[stored.Type](stored, noLatest)
		if tc.missing != "" {
			if starts || !errors.Is(err, errUnreadablePayload) || !strings.HasSuffix(err.Error(), "it has no "+tc.missing) {
				t.Errorf("%s: version %+v (%t), %v; want an unreadable payload that has no %s", tc.name, started, starts, err, tc.missing)
			}
			continue
		}
		if err != nil || !starts || started.SpecVersion == nil || *started.SpecVersion != 2 {
			t.Errorf("%s: version %+v (%t), %v; want the spec at version 2", tc.name, started, starts, err)
		}
	}
	for _, tc := range []struct{ name, payload, fault string }{
		{"an empty document", `{"artifact_id":"","version":{"number":2}}`, "its artifact_id is not a uuid"},
		{"a number above 32 bits", `{` + document + `,"version":{"number":4294967298}}`, "its version.number 4294967298 is out of range"},
	} {
		stored := event{Type: "artifact.version", Project: "KEYS", IssueKey: new("KEYS-1"), Payload: []byte(tc.payload)}
		if started, starts, err := versionRules[stored.Type](stored, noLatest); starts || !errors.Is(err, errUnreadablePayload) || !strings.HasSuffix(err.Error(), tc.fault) {
			t.Errorf("%s: version %+v (%t), %v; want an unreadable payload: %s", tc.name, started, starts, err, tc.fault)
		}
	}
}
