package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type historyFillEvent struct {
	kind    string
	project bool
	payload string
}

var historySelected = map[string]historyFillEvent{
	"issues":               {kind: "issue.updated", payload: `{"title": "Issue", "status": "open"}`},
	"issue_links":          {kind: "issue.updated", payload: `{"title": "Issue", "blocked_by": ["HF-2"]}`},
	"issue_external_links": {kind: "issue.updated", payload: `{"external_links": [{"url": "https://example.com/a", "kind": "doc"}]}`},
	"issue_components":     {kind: "issue.updated", payload: `{"components": {"mode": "inherit"}}`},
	"projects":             {kind: "project.updated", project: true, payload: `{"gated_steps": []}`},
	"asks":                 {kind: "ask.opened", payload: `{"id": "ask-1", "question": "Why?"}`},
	"ask_followers":        {kind: "ask.follower_added", payload: `{"ask_id": "ask-1", "session_id": "ses_a"}`},
	"comments":             {kind: "comment.created", payload: `{"id": "00000000-0000-4000-8000-000000000001", "body": "A comment"}`},
	"messages":             {kind: "message.created", payload: `{"id": "00000000-0000-4000-8000-000000000002", "body": "A message"}`},
	"comment_deliveries":   {kind: "comment.delivery", payload: `{"comment_id": "00000000-0000-4000-8000-000000000001", "target": "ses_a", "attempt": 1}`},
	"message_deliveries":   {kind: "message.delivery", payload: `{"message_id": "00000000-0000-4000-8000-000000000002", "attempt": 1}`},
	"artifacts":            {kind: "artifact.renamed", payload: `{"artifact": {"id": "00000000-0000-4000-8000-000000000003"}, "previous_name": "old.md"}`},
}

func historyLeftOut(entity string) historyFillEvent {
	if historySelected[entity].project {
		return historyFillEvent{kind: "issue.updated", payload: `{"title": "Left out"}`}
	}
	return historyFillEvent{kind: "project.updated", project: true, payload: `{"gated_steps": []}`}
}

func historyFillVersion(t *testing.T, entity string) int {
	t.Helper()
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		digits, name, _ := strings.Cut(entry.Name(), "_")
		if name == entity+"_history_fill.up.sql" {
			version, err := strconv.Atoi(digits)
			if err != nil {
				t.Fatalf("%s: %v", entry.Name(), err)
			}
			return version
		}
	}
	t.Fatalf("no embedded migration creates the progress row of the %s history fill", entity)
	return 0
}

func historyFillFixture(t *testing.T, events []historyFillEvent) (*Store, []int64) {
	t.Helper()
	ctx := context.Background()
	database := openMigratedTestStore(t, migrationBefore(t, historyFillVersion(t, HistoryEntities[0])))
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(what, sql string, arguments ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, arguments...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	for _, entity := range HistoryEntities {
		exec("turn the "+entity+" history's trigger off", `alter table public.events disable trigger `+entity+`_history_capture`)
	}
	exec("seed the project", `insert into projects (key, name, default_assignee) values ('HF', 'History Fill', 'alice@d.example')`)
	exec("seed the issue", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('HF-1', 'HF', 1, 'Issue', '{"kind":"user","id":"alice"}', '00000001')`)
	ids := make([]int64, len(events))
	var issueSeq, projectSeq int
	for place, event := range events {
		issueKey, projectKey, seq := any("HF-1"), any(nil), 0
		if event.project {
			issueKey, projectKey = nil, "HF"
			projectSeq++
			seq = projectSeq
		} else {
			issueSeq++
			seq = issueSeq
		}
		if err := tx.QueryRow(ctx, `
			insert into events (issue_key, project_key, seq, type, actor, payload, notify)
			values ($1, $2, $3, $4, '{"kind":"user","id":"alice"}', $5::jsonb, false)
			returning id`, issueKey, projectKey, seq, event.kind, event.payload).Scan(&ids[place]); err != nil {
			t.Fatalf("store event %d (%s): %v", place, event.kind, err)
		}
	}
	for _, entity := range HistoryEntities {
		exec("turn the "+entity+" history's trigger on", `alter table public.events enable trigger `+entity+`_history_capture`)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture: %v", err)
	}
	if len(ids) > 0 && ids[0] != 1 {
		t.Fatalf("the fixture's first event has id %d, want 1: the ranges the test names count from it", ids[0])
	}
	return database, ids
}

func migrateHistoryFills(t *testing.T, database *Store) {
	t.Helper()
	migrateHistoryFillsWaiting(t, database)
	for _, entity := range HistoryEntities {
		if _, err := database.Pool.Exec(context.Background(), `update `+historyFillTable(entity)+` set migration_xid = '0'::xid8`); err != nil {
			t.Fatalf("let the %s history fill wait for no transaction: %v", entity, err)
		}
	}
}

func migrateHistoryFillsWaiting(t *testing.T, database *Store) {
	t.Helper()
	if err := database.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate through the history fills' progress rows: %v", err)
	}
}

type historyFillRecord struct {
	cursor, endID int64
	done          bool
	passedAt      *time.Time
	passedID      *int64
}

// String reads the row's pass as its values rather than pointers, for a failure message.
func (r historyFillRecord) String() string {
	pass := "none"
	if r.passedID != nil && r.passedAt != nil {
		pass = fmt.Sprintf("event %d at %s", *r.passedID, r.passedAt.Format(time.RFC3339Nano))
	}
	return fmt.Sprintf("cursor %d of %d, done %t, pass %s", r.cursor, r.endID, r.done, pass)
}

func readHistoryFillRecord(t *testing.T, database *Store, entity string) historyFillRecord {
	t.Helper()
	var record historyFillRecord
	if err := database.Pool.QueryRow(context.Background(), `
		select cursor, end_id, done, passed_at, passed_id from `+historyFillTable(entity)).Scan(
		&record.cursor, &record.endID, &record.done, &record.passedAt, &record.passedID); err != nil {
		t.Fatalf("read the %s history fill's progress row: %v", entity, err)
	}
	return record
}

func historyRowsOf(t *testing.T, database *Store, entity string, ids []int64) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select event_id from public.`+entity+`_history where event_id = any($1) order by event_id`, ids)
	if err != nil {
		t.Fatalf("read the %s history's rows: %v", entity, err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the %s history's rows: %v", entity, err)
	}
	return held
}

func selectedOf(events []historyFillEvent, ids []int64, selected historyFillEvent) []int64 {
	var picked []int64
	for place, event := range events {
		if event == selected {
			picked = append(picked, ids[place])
		}
	}
	return picked
}

func repeatedHistoryEvent(event historyFillEvent, count int) []historyFillEvent {
	events := make([]historyFillEvent, count)
	for place := range events {
		events[place] = event
	}
	return events
}

func errorLines(records *logtest.Recorder) []slog.Record {
	var errs []slog.Record
	for _, record := range records.Records() {
		if record.Level >= slog.LevelError {
			errs = append(errs, record)
		}
	}
	return errs
}

type historyRanges struct {
	mu     sync.Mutex
	ranges []historyRange
}

func (h *historyRanges) add(r historyRange) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ranges = append(h.ranges, r)
}

func (h *historyRanges) all() []historyRange {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ranges)
}

// TestPickTakesAnOwedFillWithNoPassBeforeADuePassedOne holds the order RunHistoryFills takes the
// owed fills in: a fill with no pass first, even beside a passed fill whose retry time has come;
// a passed fill only once no fill without a pass is owed, and then the one passed longest ago;
// and a rest, where every owed fill passed over an event too recently to try again.
func TestPickTakesAnOwedFillWithNoPassBeforeADuePassedOne(t *testing.T) {
	t.Parallel()
	const retry = 5 * time.Minute
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	at := func(ago time.Duration) *time.Time { passed := now.Add(-ago); return &passed }
	owed := historyFillRow{present: true, now: now}
	passed := func(ago time.Duration) historyFillRow { row := owed; row.passedAt = at(ago); return row }
	done := historyFillRow{present: true, done: true, now: now}
	for _, row := range []struct {
		name string
		rows []historyFillRow
		want int
		rest time.Duration
	}{
		{"a due passed fill read first, and an owed fill with no pass", []historyFillRow{passed(2 * retry), owed}, 1, 0},
		{"a due passed fill, and the fill with no pass done", []historyFillRow{passed(2 * retry), done}, 0, 0},
		{"a passed fill not yet due, and nothing else owed", []historyFillRow{passed(retry / 4), done}, -1, retry * 3 / 4},
		{"two due passed fills", []historyFillRow{passed(2 * retry), passed(3 * retry)}, 1, 0},
		{"no fill owed, and one whose progress row is absent", []historyFillRow{done, {}}, -1, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			var rows [len(HistoryEntities)]historyFillRow
			candidates := make([]int, len(row.rows))
			for index, fill := range row.rows {
				rows[index] = fill
				candidates[index] = index
			}
			filler := &historyFiller{opts: HistoryFillOptions{passedRetry: retry}, candidates: candidates}
			if got, rest := filler.pick(&rows); got != row.want || rest != row.rest {
				t.Errorf("pick takes %d with a rest of %v, want %d with a rest of %v", got, rest, row.want, row.rest)
			}
		})
	}
}

// TestAnAbsentProgressRowOrTableReadsOwed holds ReadHistoryDone's reading of what is not there, as
// a CursorFill's absent row reads: a fill whose progress row was deleted, and one whose progress
// table was dropped, each read owed, so the gate keeps that entity on its payload derivation, while
// every other fill still reads done.
func TestAnAbsentProgressRowOrTableReadsOwed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, _ := historyFillFixture(t, nil)
	migrateHistoryFills(t, database)
	if read, err := database.ReadHistoryDone(ctx); err != nil || read != AllHistoriesDone {
		t.Fatalf("over a log of no event ReadHistoryDone = %b (%v), want every fill done, %b", read, err, AllHistoriesDone)
	}
	rowless, tableless := HistoryEntities[1], HistoryEntities[2]
	want := AllHistoriesDone &^ (1 << HistoryIndex(rowless))
	if _, err := database.Pool.Exec(ctx, `delete from `+historyFillTable(rowless)); err != nil {
		t.Fatalf("delete the %s fill's progress row: %v", rowless, err)
	}
	if read, err := database.ReadHistoryDone(ctx); err != nil || read != want {
		t.Errorf("with the %s fill's progress row deleted ReadHistoryDone = %b (%v), want %b: every fill but that one", rowless, read, err, want)
	}
	want &^= 1 << HistoryIndex(tableless)
	if _, err := database.Pool.Exec(ctx, `drop table `+historyFillTable(tableless)); err != nil {
		t.Fatalf("drop the %s fill's progress table: %v", tableless, err)
	}
	if read, err := database.ReadHistoryDone(ctx); err != nil || read != want {
		t.Errorf("with the %s fill's progress table dropped ReadHistoryDone = %b (%v), want %b: every fill but %s and %s", tableless, read, err, want, rowless, tableless)
	}
}

// TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd runs each history's fill as the server runs it,
// over events stored before its trigger: the progress row reads done only once every event the
// fill selects up to end_id has its row, over a fixture whose event at end_id it selects. It runs
// each history that no test below runs, and fails where a test below names a history no entity
// holds or two name one; each test below runs one history's fill, or one way a fill runs.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, historyFillsOfNoTestOfTheirOwn(t))
}

// TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd's run for the issues.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfIssues(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{"issues"})
}

// TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd's run for the issues' links.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfIssueLinks(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{"issue_links"})
}

// TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd's run for the issues' external links.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfIssueExternalLinks(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{"issue_external_links"})
}

// TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd's run for the issues' components.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfIssueComponents(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{"issue_components"})
}

// TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd's run for the projects.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfProjects(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{"projects"})
}

// TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd's run for the asks.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfAsks(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{"asks"})
}

// TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd's run for the asks' followers.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfAskFollowers(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{"ask_followers"})
}

// TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd's run for the comments.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfComments(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{"comments"})
}

// TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd's run for the messages.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfMessages(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{"messages"})
}

// TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd's run for the comments' delivery attempts.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfCommentDeliveries(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{"comment_deliveries"})
}

// TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd's run for the messages' delivery attempts.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfMessageDeliveries(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{"message_deliveries"})
}

var historyFillsWithATestOfTheirOwn = []string{
	"issues", "issue_links", "issue_external_links", "issue_components", "projects", "asks", "ask_followers",
	"comments", "messages", "comment_deliveries", "message_deliveries",
}

func historyFillsOfNoTestOfTheirOwn(t *testing.T) []string {
	t.Helper()
	named := map[string]bool{}
	for _, entity := range historyFillsWithATestOfTheirOwn {
		if HistoryIndex(entity) < 0 {
			t.Fatalf("a test of TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd names %s, which no history holds", entity)
		}
		if named[entity] {
			t.Fatalf("two tests of TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd name %s, which would run twice", entity)
		}
		named[entity] = true
	}
	var rest []string
	for _, entity := range HistoryEntities {
		if !named[entity] {
			rest = append(rest, entity)
		}
	}
	return rest
}

func historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t *testing.T, entities []string) {
	ctx := context.Background()
	for _, entity := range entities {
		t.Run("done only past its end, "+entity, func(t *testing.T) {
			selected, leftOut := historySelected[entity], historyLeftOut(entity)
			events := []historyFillEvent{selected, leftOut, selected, selected, leftOut, selected, leftOut, selected}
			database, ids := historyFillFixture(t, events)
			migrateHistoryFills(t, database)
			want := selectedOf(events, ids, selected)
			endID := ids[len(ids)-1]
			if record := readHistoryFillRecord(t, database, entity); record.done || record.endID != endID || record.cursor != 0 {
				t.Fatalf("after the migrations the %s fill's row reads done=%t end_id=%d cursor=%d, want an owed fill ending at %d from 0",
					entity, record.done, record.endID, record.cursor, endID)
			}
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)

			gate := NewHistoryGate()
			ranges := 0
			opts := HistoryFillOptions{Width: 3, ranged: func(r historyRange) {
				if r.held || r.err != nil {
					t.Errorf("the %s fill met %+v, want ranges that each write", entity, r)
					return
				}
				ranges++
				done := readHistoryFillRecord(t, database, entity).done
				held := historyRowsOf(t, database, entity, want)
				if done && !slices.Equal(held, want) {
					t.Errorf("after the range [%d, %d] the %s fill reads done while its history holds the rows of %v of %v",
						r.from, r.to, entity, held, want)
				}
				if done != (r.to >= endID) {
					t.Errorf("after the range [%d, %d] the %s fill reads done=%t, want done exactly once a range reaches end_id %d",
						r.from, r.to, entity, done, endID)
				}
			}}
			if err := database.FillHistory(ctx, entity, gate, opts); err != nil {
				t.Fatalf("fill the %s history: %v", entity, err)
			}
			if !readHistoryFillRecord(t, database, entity).done {
				t.Errorf("the %s fill returned with its row not done", entity)
			}
			if held := historyRowsOf(t, database, entity, want); !slices.Equal(held, want) {
				t.Errorf("the %s history holds the rows of %v, want %v", entity, held, want)
			}
			if held := historyRowsOf(t, database, entity, selectedOf(events, ids, leftOut)); len(held) != 0 {
				t.Errorf("the %s history holds the rows of %v, events its trigger leaves out", entity, held)
			}
			if !gate.Done().Of(entity) {
				t.Errorf("the gate of the process that recorded the %s fill done does not hold it", entity)
			}
			if read, err := database.ReadHistoryDone(ctx); err != nil || !read.Of(entity) {
				t.Errorf("ReadHistoryDone = %b (%v), want it to hold the %s fill", read, err, entity)
			}
			if ranges != 3 {
				t.Errorf("the %s fill ran %d ranges of three ids over eight, want 3", entity, ranges)
			}

			began := oneLine(t, records, historyFillLine(entity, "began"))
			if cursor, end, width := loggedAttr(t, began, "cursor").Int64(), loggedAttr(t, began, "end_id").Int64(), loggedAttr(t, began, "width").Int64(); cursor != 0 || end != endID || width != 3 {
				t.Errorf("the began line reads cursor=%d end_id=%d width=%d, want 0, %d and 3", cursor, end, width, endID)
			}
			finished := oneLine(t, records, historyFillLine(entity, "finished"))
			if cursor, rows, ranges := loggedAttr(t, finished, "cursor").Int64(), loggedAttr(t, finished, "rows").Int64(), loggedAttr(t, finished, "ranges").Int64(); cursor != endID || rows != int64(len(want)) || ranges != 3 {
				t.Errorf("the finished line reads cursor=%d rows=%d ranges=%d, want %d, %d and 3", cursor, rows, ranges, endID, len(want))
			}
			if duration, slowest := loggedAttr(t, finished, "duration").Duration(), loggedAttr(t, finished, "slowest_range").Duration(); duration <= 0 || slowest <= 0 {
				t.Errorf("the finished line reads duration=%v slowest_range=%v, want both above zero", duration, slowest)
			}
			if errs := errorLines(records); len(errs) != 0 {
				t.Errorf("the %s fill logged %d ERROR lines, first %q", entity, len(errs), errs[0].Message)
			}

			again := &logtest.Recorder{}
			restore := logtest.Swap(t, again)
			defer restore()
			if err := database.FillHistory(ctx, entity, NewHistoryGate(), HistoryFillOptions{}); err != nil {
				t.Fatalf("fill the done %s history again: %v", entity, err)
			}
			oneLine(t, again, historyFillLine(entity, "has nothing to do: every event stored before its trigger has its row"))
		})
	}
}

func refuseHistoryEvent(t *testing.T, database *Store, id int64) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), fmt.Sprintf(
		`alter table public.issue_links_history add constraint history_fill_test_refused check (event_id <> %d)`, id)); err != nil {
		t.Fatalf("refuse event %d: %v", id, err)
	}
}

// A history fill stopped and started again goes on from its cursor.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndWhenStoppedAndStartedAgain(t *testing.T) {
	ctx := context.Background()
	t.Run("a fill stopped and started again goes on from its cursor", func(t *testing.T) {
		const entity = "issue_links"
		events := repeatedHistoryEvent(historySelected[entity], 8)
		database, ids := historyFillFixture(t, events)
		migrateHistoryFills(t, database)
		logtest.SetDefault(t, &logtest.Recorder{})

		gate := NewHistoryGate()
		if err := database.FillHistory(ctx, entity, gate, HistoryFillOptions{Width: 2}.RangesForTest(2)); err != nil {
			t.Fatalf("fill two ranges: %v", err)
		}
		if record := readHistoryFillRecord(t, database, entity); record.done || record.cursor != 4 {
			t.Fatalf("after two ranges of two the row reads done=%t cursor=%d, want an owed fill at 4", record.done, record.cursor)
		}
		if held := historyRowsOf(t, database, entity, ids); !slices.Equal(held, ids[:4]) {
			t.Fatalf("after two ranges of two the history holds the rows of %v, want %v", held, ids[:4])
		}
		if gate.Done().Of(entity) {
			t.Fatal("the gate holds a fill stopped part way")
		}

		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)
		seen := &historyRanges{}
		if err := database.FillHistory(ctx, entity, gate, HistoryFillOptions{Width: 2, ranged: seen.add}); err != nil {
			t.Fatalf("fill the rest: %v", err)
		}
		ranges := seen.all()
		if len(ranges) == 0 || ranges[0].from != 5 {
			t.Fatalf("the fill started again ran %+v, want a first range from 5, past its cursor", ranges)
		}
		if cursor := loggedAttr(t, oneLine(t, records, historyFillLine(entity, "began")), "cursor").Int64(); cursor != 4 {
			t.Errorf("the fill started again began at cursor %d, want 4", cursor)
		}
		if held := historyRowsOf(t, database, entity, ids); !slices.Equal(held, ids) || !readHistoryFillRecord(t, database, entity).done {
			t.Errorf("after the fill started again the history holds the rows of %v, want %v, done", held, ids)
		}
	})
}

// Two processes filling one history write each row once, pass over no event when one finds the row
// held by the other's range under a small statement timeout, and leave as long between two ranges
// as the first of them ran.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndWithTwoProcesses(t *testing.T) {
	ctx := context.Background()
	t.Run("two processes write each row once and rest rather than wait for each other", func(t *testing.T) {
		const entity = "issue_links"
		const timeout = 300 * time.Millisecond
		events := repeatedHistoryEvent(historySelected[entity], 8)
		database, ids := historyFillFixture(t, events)
		migrateHistoryFills(t, database)
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)

		type processRange struct {
			process string
			historyRange
		}
		var mu sync.Mutex
		var seen []processRange
		record := func(process string) func(historyRange) {
			return func(r historyRange) {
				mu.Lock()
				defer mu.Unlock()
				seen = append(seen, processRange{process, r})
			}
		}
		aHolds, release := make(chan uint32, 1), make(chan struct{})
		var holdOnce sync.Once
		bLooks := make(chan historyRange, 64)
		optsA := HistoryFillOptions{Width: 2, Timeout: timeout, ranged: record("A"),
			holding: func(ctx context.Context, tx pgx.Tx, _ string, _, _ int64) {
				holdOnce.Do(func() {
					var pid uint32
					if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
						t.Errorf("read process A's backend: %v", err)
					}
					aHolds <- pid
					select {
					case <-release:
					case <-ctx.Done():
					}
				})
			}}
		optsB := HistoryFillOptions{Width: 2, Timeout: timeout, ranged: func(r historyRange) {
			record("B")(r)
			select {
			case bLooks <- r:
			default:
			}
		}}
		gateA, gateB := NewHistoryGate(), NewHistoryGate()
		errA, errB := make(chan error, 1), make(chan error, 1)
		go func() { errA <- database.FillHistory(ctx, entity, gateA, optsA) }()
		holder := testwait.Receive(t, "process A to hold its first range open", aHolds)
		go func() { errB <- database.FillHistory(ctx, entity, gateB, optsB) }()
		looks, waits := 0, false
		testwait.Until(t, "process B to look at the row A's range holds twice, or to wait on it", func() (struct{}, bool) {
			for {
				select {
				case r := <-bLooks:
					if !r.held {
						t.Errorf("process B's look %d at the row A's range holds met %+v, want the row held and no range run", looks+1, r)
						return struct{}{}, true
					}
					if looks++; looks == 2 {
						return struct{}{}, true
					}
					continue
				default:
				}
				break
			}
			var blocked bool
			err := database.Pool.QueryRow(context.Background(),
				`select exists (select from pg_stat_activity where $1 = any(pg_blocking_pids(pid)))`, holder).Scan(&blocked)
			waits = err == nil && blocked
			return struct{}{}, waits
		})
		if waits {
			t.Errorf("process B waits on the progress row process A's range holds, want it to rest rather than wait")
			testwait.Span(t, 3*timeout, "a process that waits on the row under a statement timeout meets it only while A still holds the row, and shows nothing until its wait ends")
		}
		close(release)
		if err := testwait.Receive(t, "process A's fill", errA); err != nil {
			t.Fatalf("process A's fill: %v", err)
		}
		if err := testwait.Receive(t, "process B's fill", errB); err != nil {
			t.Fatalf("process B's fill: %v", err)
		}

		mu.Lock()
		ranges := slices.Clone(seen)
		mu.Unlock()
		var written []processRange
		var rows int64
		for _, r := range ranges {
			switch {
			case r.err != nil:
				t.Errorf("process %s's range [%d, %d] failed (%v), want no range failed: no event here fails, and a held row is rested on",
					r.process, r.from, r.to, r.err)
			case !r.held:
				written = append(written, r)
				rows += r.rows
			}
		}
		slices.SortFunc(written, func(a, b processRange) int { return a.started.Compare(b.started) })
		next := int64(1)
		for _, r := range slices.SortedFunc(slices.Values(written), func(a, b processRange) int { return cmp.Compare(a.from, b.from) }) {
			if r.from != next {
				t.Errorf("process %s's range [%d, %d] follows the ranges through %d, want each id written by one range", r.process, r.from, r.to, next-1)
			}
			next = r.to + 1
		}
		if end := ids[len(ids)-1]; next != end+1 {
			t.Errorf("the ranges end at %d, want %d", next-1, end)
		}
		for place := 1; place < len(written); place++ {
			before, after := written[place-1], written[place]
			if gap, ran := after.started.Sub(before.ended), before.ended.Sub(before.started); gap < ran {
				t.Errorf("process %s's range [%d, %d] started %v after process %s's range [%d, %d] ended, which ran %v; want at least as long between them",
					after.process, after.from, after.to, gap, before.process, before.from, before.to, ran)
			}
		}
		if len(written) > 0 && written[0].ended.Sub(written[0].started) < 3*timeout {
			t.Errorf("process A's held range ran %v, want at least %v", written[0].ended.Sub(written[0].started), 3*timeout)
		}
		if rows != int64(len(ids)) {
			t.Errorf("the ranges wrote %d rows, want %d, each row once", rows, len(ids))
		}
		if held := historyRowsOf(t, database, entity, ids); !slices.Equal(held, ids) {
			t.Errorf("the history holds the rows of %v, want %v", held, ids)
		}
		if record := readHistoryFillRecord(t, database, entity); !record.done || record.passedAt != nil {
			t.Errorf("the row reads done=%t passed_at=%v, want done with no event passed over", record.done, record.passedAt)
		}
		if errs := errorLines(records); len(errs) != 0 {
			t.Errorf("the fills logged %d ERROR lines, first %q, want none", len(errs), errs[0].Message)
		}
		if !gateA.Done().Of(entity) || !gateB.Done().Of(entity) {
			t.Errorf("the gates hold %b and %b, want both to hold the fill", gateA.Done(), gateB.Done())
		}
	})
}

// A history fill's range past a small statement timeout runs again at half its width, once it has
// rested as long as it ran, and the fill finishes.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndPastAStatementTimeout(t *testing.T) {
	ctx := context.Background()
	t.Run("a range past its statement timeout runs again at half its width and the fill finishes", func(t *testing.T) {
		const entity = "issue_links"
		events := repeatedHistoryEvent(historySelected[entity], 4)
		database, ids := historyFillFixture(t, events)
		migrateHistoryFills(t, database)
		for _, statement := range []string{
			`create function public.history_fill_test_slow() returns trigger language plpgsql as $$
			 begin
			   if (select count(*) from inserted) > 2 then perform pg_sleep(60); end if;
			   return null;
			 end $$`,
			`create trigger history_fill_test_slow after insert on public.issue_links_history
			 referencing new table as inserted for each statement execute function public.history_fill_test_slow()`,
		} {
			if _, err := database.Pool.Exec(ctx, statement); err != nil {
				t.Fatalf("slow the wide writes: %v", err)
			}
		}
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)
		seen := &historyRanges{}
		if err := database.FillHistory(ctx, entity, NewHistoryGate(), HistoryFillOptions{Width: 4, Timeout: time.Second, ranged: seen.add}); err != nil {
			t.Fatalf("fill: %v", err)
		}
		ranges := seen.all()
		if len(ranges) < 2 || ranges[0].from != 1 || ranges[0].to != 4 || !ReadSQLState(ranges[0].err).Is(pgerrcode.QueryCanceled) {
			t.Fatalf("the fill ran %+v, want a first range [1, 4] past its statement timeout (%s)", ranges, pgerrcode.QueryCanceled)
		}
		if ranges[1].from != 1 || ranges[1].to != 2 || ranges[1].err != nil {
			t.Errorf("after the range [1, 4] timed out the fill ran %+v, want [1, 2], half its width, written", ranges[1])
		}
		if gap, ran := ranges[1].started.Sub(ranges[0].ended), ranges[0].ended.Sub(ranges[0].started); gap < ran {
			t.Errorf("the range [1, 2] started %v after the failed range [1, 4] ended, which ran %v; want it to rest at least as long as the failed range ran", gap, ran)
		}
		halved := oneLine(t, records, historyFillLine(entity, "failed a range, which runs again at half its width"))
		if timedOut, width := loggedAttr(t, halved, "timed_out").Bool(), loggedAttr(t, halved, "width").Int64(); !timedOut || width != 2 {
			t.Errorf("the halving line reads timed_out=%t width=%d, want true and 2", timedOut, width)
		}
		if held := historyRowsOf(t, database, entity, ids); !slices.Equal(held, ids) {
			t.Errorf("the history holds the rows of %v, want %v", held, ids)
		}
		if record := readHistoryFillRecord(t, database, entity); !record.done || record.passedAt != nil {
			t.Errorf("the row reads done=%t passed_at=%v, want done with no event passed over", record.done, record.passedAt)
		}
	})
}

// A history fill's range whose write pgx refuses before Postgres sees it runs again at half its
// width.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndWhenPgxRefusesAWrite(t *testing.T) {
	ctx := context.Background()
	t.Run("a range whose write pgx refuses before Postgres sees it runs again at half its width", func(t *testing.T) {
		const entity = "issue_links"
		events := repeatedHistoryEvent(historySelected[entity], 4)
		database, ids := historyFillFixture(t, events)
		migrateHistoryFills(t, database)
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)

		refusedOnce := false
		write := func(ctx context.Context, tx pgx.Tx, sql string, from, to int64) (pgconn.CommandTag, error) {
			if !refusedOnce {
				refusedOnce = true
				return tx.Exec(ctx, sql, from, make(chan int))
			}
			return tx.Exec(ctx, sql, from, to)
		}
		seen := &historyRanges{}
		if err := database.FillHistory(ctx, entity, NewHistoryGate(), HistoryFillOptions{Width: 4, write: write, ranged: seen.add}); err != nil {
			t.Fatalf("fill: %v", err)
		}
		ranges := seen.all()
		var postgres *pgconn.PgError
		if len(ranges) < 2 || ranges[0].from != 1 || ranges[0].to != 4 || ranges[0].err == nil || errors.As(ranges[0].err, &postgres) {
			t.Fatalf("the fill ran %+v, want a first range [1, 4] whose write pgx refused before Postgres saw it", ranges)
		}
		if ranges[1].from != 1 || ranges[1].to != 2 || ranges[1].err != nil {
			t.Errorf("after pgx refused the write of [1, 4] (%v) the fill ran [%d, %d] (error %v), want [1, 2], half its width, written: only a range whose connection was lost runs again whole",
				ranges[0].err, ranges[1].from, ranges[1].to, ranges[1].err)
		}
		if lost := loggedLines(records, historyFillLine(entity, "lost its connection in a range, which runs again")); len(lost) != 0 {
			t.Errorf("the fill logged %d lines that a range lost its connection, for a write pgx refused on a connection that holds", len(lost))
		}
		halved := oneLine(t, records, historyFillLine(entity, "failed a range, which runs again at half its width"))
		if timedOut, width := loggedAttr(t, halved, "timed_out").Bool(), loggedAttr(t, halved, "width").Int64(); timedOut || width != 2 {
			t.Errorf("the halving line reads timed_out=%t width=%d, want false and 2", timedOut, width)
		}
		if held := historyRowsOf(t, database, entity, ids); !slices.Equal(held, ids) || !readHistoryFillRecord(t, database, entity).done {
			t.Errorf("the history holds the rows of %v, want %v, done", held, ids)
		}
	})
}

// A running history fill logs that it is filling at each interval, with its cursor, rows, ranges,
// time and slowest range.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndLoggingAtEachInterval(t *testing.T) {
	ctx := context.Background()
	t.Run("a running fill logs that it is filling at each interval, with its cursor, rows, ranges, time and slowest range", func(t *testing.T) {
		const entity = "issue_links"
		events := repeatedHistoryEvent(historySelected[entity], 8)
		database, _ := historyFillFixture(t, events)
		migrateHistoryFills(t, database)
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)

		if err := database.FillHistory(ctx, entity, NewHistoryGate(), HistoryFillOptions{Width: 2, progressEvery: time.Nanosecond}); err != nil {
			t.Fatalf("fill: %v", err)
		}
		lines := loggedLines(records, historyFillLine(entity, "is filling"))
		if len(lines) != 3 {
			t.Fatalf("the fill of four ranges of two logged %d lines that it is filling, want 3, one after each range but the last", len(lines))
		}
		for place, line := range lines {
			ranges := int64(place + 1)
			cursor, rows, logged := loggedAttr(t, line, "cursor").Int64(), loggedAttr(t, line, "rows").Int64(), loggedAttr(t, line, "ranges").Int64()
			elapsed, slowest := loggedAttr(t, line, "elapsed").Duration(), loggedAttr(t, line, "slowest_range").Duration()
			if cursor != 2*ranges || rows != 2*ranges || logged != ranges || elapsed <= 0 || slowest <= 0 {
				t.Errorf("filling line %d reads cursor=%d rows=%d ranges=%d elapsed=%v slowest_range=%v, want %d, %d, %d and both times above zero",
					place+1, cursor, rows, logged, elapsed, slowest, 2*ranges, 2*ranges, ranges)
			}
		}
	})
}

// An event a history fill cannot write is logged by its id while the fill stays owed and its entity
// stays out of the gate.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOverAnEventItCannotWrite(t *testing.T) {
	ctx := context.Background()
	t.Run("an event the fill cannot write is logged by its id while the fill stays owed", func(t *testing.T) {
		const entity = "issue_links"
		events := repeatedHistoryEvent(historySelected[entity], 6)
		database, ids := historyFillFixture(t, events)
		migrateHistoryFills(t, database)
		refuseHistoryEvent(t, database, 3)
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)

		gate := NewHistoryGate()
		err := database.FillHistory(ctx, entity, gate, HistoryFillOptions{Width: 4})
		if err == nil || !strings.Contains(err.Error(), "event 3") {
			t.Fatalf("the fill answered %v, want the error that it cannot write event 3", err)
		}
		passed := oneLine(t, records, historyFillLine(entity, "cannot write an event, so it stays owed and the next fill runs"))
		if passed.Level != slog.LevelError || loggedAttr(t, passed, "id").Int64() != 3 {
			t.Errorf("the pass is logged at %v with id %d, want ERROR with 3", passed.Level, loggedAttr(t, passed, "id").Int64())
		}
		record := readHistoryFillRecord(t, database, entity)
		if record.done || record.cursor != 2 || record.passedAt == nil || record.passedID == nil || *record.passedID != 3 {
			t.Errorf("the row reads done=%t cursor=%d passed_at=%v passed_id=%v, want an owed fill at 2 that passed over 3",
				record.done, record.cursor, record.passedAt, record.passedID)
		}
		if held := historyRowsOf(t, database, entity, ids); !slices.Equal(held, ids[:2]) {
			t.Errorf("the history holds the rows of %v, want %v, the events before the one it cannot write", held, ids[:2])
		}
		if gate.Done().Of(entity) {
			t.Error("the gate holds a fill that stays owed, so the entity's reads would leave the payload derivation")
		}
		if read, err := database.ReadHistoryDone(ctx); err != nil || read.Of(entity) {
			t.Errorf("ReadHistoryDone = %b (%v), want it to leave the owed fill out", read, err)
		}
	})
}

// A history fill that passed over an event gives way to the next fill, which then runs.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndGivingWayAfterAPass(t *testing.T) {
	ctx := context.Background()
	t.Run("a fill that passed over an event gives way to the next", func(t *testing.T) {
		events := repeatedHistoryEvent(historySelected["issue_links"], 6)
		database, _ := historyFillFixture(t, events)
		migrateHistoryFills(t, database)
		refuseHistoryEvent(t, database, 3)
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)

		running, stop := context.WithCancel(ctx)
		defer stop()
		gate := NewHistoryGate()
		stopped := make(chan struct{})
		go func() {
			RunHistoryFills(running, database, gate)
			close(stopped)
		}()
		others := AllHistoriesDone &^ (1 << HistoryIndex("issue_links"))
		testwait.Eventually(t, "every fill but the one that passed over an event to finish", func() bool { return gate.Done() == others })
		stop()
		testwait.Receive(t, "RunHistoryFills to return", stopped)

		if record := readHistoryFillRecord(t, database, "issue_links"); record.done || record.passedID == nil || *record.passedID != 3 {
			t.Errorf("the issue_links row reads done=%t passed_id=%v, want owed, passed over 3", record.done, record.passedID)
		}
		place := func(message string) int {
			t.Helper()
			index := slices.IndexFunc(records.Records(), func(record slog.Record) bool { return record.Message == message })
			if index < 0 {
				t.Fatalf("no line reads %q", message)
			}
			return index
		}
		issuesFinished := place(historyFillLine("issues", "finished"))
		linksPassed := place(historyFillLine("issue_links", "cannot write an event, so it stays owed and the next fill runs"))
		nextBegan := place(historyFillLine("issue_external_links", "began"))
		if issuesFinished >= linksPassed || linksPassed >= nextBegan {
			t.Errorf("the lines come issues finished at %d, issue_links passed at %d, issue_external_links began at %d; want the fills in their order, the next after the pass",
				issuesFinished, linksPassed, nextBegan)
		}
	})
}

// A passed history fill is tried again once no other fill is owed and no sooner than its retry, and
// the range that writes the event it passed over clears the pass.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndRetryingAPassedFill(t *testing.T) {
	ctx := context.Background()
	t.Run("a passed fill is tried again once its retry time has come, and the range that writes its event clears the pass", func(t *testing.T) {
		const entity = "issue_links"
		events := repeatedHistoryEvent(historySelected[entity], 6)
		database, ids := historyFillFixture(t, events)
		migrateHistoryFills(t, database)
		for _, other := range HistoryEntities {
			if other == entity {
				continue
			}
			if _, err := database.Pool.Exec(ctx, `update `+historyFillTable(other)+` set done = true`); err != nil {
				t.Fatalf("record the %s fill done: %v", other, err)
			}
		}
		refuseHistoryEvent(t, database, 3)
		logtest.SetDefault(t, &logtest.Recorder{})

		const retry = 2 * time.Second
		var pass, written *historyFillRecord
		seen := &historyRanges{}
		opts := HistoryFillOptions{Width: 2, passedRetry: retry, ranged: func(r historyRange) {
			seen.add(r)
			if r.entity != entity || r.from != 3 {
				return
			}
			switch {
			case r.err != nil && r.to == 3 && pass == nil:
				record := readHistoryFillRecord(t, database, entity)
				pass = &record
				if _, err := database.Pool.Exec(ctx,
					`alter table public.issue_links_history drop constraint history_fill_test_refused`); err != nil {
					t.Fatalf("let event 3's row be written: %v", err)
				}
			case r.err == nil && pass != nil && written == nil:
				record := readHistoryFillRecord(t, database, entity)
				written = &record
			}
		}}
		gate := NewHistoryGate()
		running := testwait.Context(t)
		runHistoryFills(running, database, gate, opts)
		if running.Err() != nil {
			t.Fatalf("RunHistoryFills ran until the test's bound (%v), want it to end once no fill is owed", running.Err())
		}

		if pass == nil || pass.passedID == nil || *pass.passedID != 3 || pass.passedAt == nil {
			t.Fatalf("the fill recorded the pass %+v, want event 3 passed over", pass)
		}
		var retried *historyRange
		for _, r := range seen.all() {
			if r.entity == entity && r.from == 3 && r.err == nil {
				retried = &r
				break
			}
		}
		switch {
		case retried == nil:
			t.Fatalf("no range of the %s fill wrote event 3 after its pass; the ranges: %+v", entity, seen.all())
		case retried.started.Before(pass.passedAt.Add(retry)):
			t.Errorf("the %s fill was tried again at %v, %v after its pass at %v, want no sooner than its retry, %v",
				entity, retried.started, retried.started.Sub(*pass.passedAt), *pass.passedAt, retry)
		}
		if written == nil || written.passedAt != nil || written.passedID != nil || written.done || written.cursor != 4 {
			t.Errorf("after the range [3, 4] the row reads %v, want cursor 4, owed, and no pass: the range wrote the event it passed over", written)
		}
		if record := readHistoryFillRecord(t, database, entity); !record.done || record.passedAt != nil || record.passedID != nil {
			t.Errorf("the %s row reads %v, want done with no pass", entity, record)
		}
		if held := historyRowsOf(t, database, entity, ids); !slices.Equal(held, ids) {
			t.Errorf("the history holds the rows of %v, want every event's, %v", held, ids)
		}
		if !gate.Done().Of(entity) {
			t.Errorf("the gate does not hold the %s fill once it is done", entity)
		}
	})
}

// The next history fill's first range starts no sooner than the rest_until the last range of the
// fill before it set.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndAfterThePreviousFillsRest(t *testing.T) {
	ctx := context.Background()
	t.Run("the next fill's first range starts no sooner than the previous fill's rest_until", func(t *testing.T) {
		first, second := HistoryEntities[0], HistoryEntities[1]
		events := repeatedHistoryEvent(historySelected[first], 3)
		database, _ := historyFillFixture(t, events)
		migrateHistoryFills(t, database)
		for _, entity := range HistoryEntities[2:] {
			if _, err := database.Pool.Exec(ctx, `update `+historyFillTable(entity)+` set done = true`); err != nil {
				t.Fatalf("record the %s fill done: %v", entity, err)
			}
		}
		logtest.SetDefault(t, &logtest.Recorder{})

		const hold = 300 * time.Millisecond
		seen := &historyRanges{}
		opts := HistoryFillOptions{ranged: seen.add, holding: func(ctx context.Context, tx pgx.Tx, entity string, _, _ int64) {
			if entity != first {
				return
			}
			if _, err := tx.Exec(ctx, `select pg_sleep($1)`, hold.Seconds()); err != nil {
				t.Errorf("hold the %s fill's range open: %v", first, err)
			}
		}}
		runHistoryFills(ctx, database, NewHistoryGate(), opts)

		ranges := seen.all()
		var last, next *historyRange
		for _, r := range ranges {
			switch {
			case r.held || r.err != nil:
				t.Errorf("the fills met %+v, want ranges that each write", r)
			case r.entity == first:
				last = &r
			case r.entity == second && next == nil:
				next = &r
			}
		}
		if last == nil || next == nil {
			t.Fatalf("the fills ran %+v, want a range of the %s fill and then one of the %s fill", ranges, first, second)
		}
		if ran := last.ended.Sub(last.started); ran < hold {
			t.Fatalf("the %s fill's last range ran %v, want at least the %v it was held open", first, ran, hold)
		}
		var restUntil time.Time
		if err := database.Pool.QueryRow(ctx, `select rest_until from `+historyFillTable(first)).Scan(&restUntil); err != nil {
			t.Fatalf("read the %s fill's rest_until: %v", first, err)
		}
		if next.started.Before(restUntil) {
			t.Errorf("the %s fill's first range started %v before the rest_until the %s fill's last range [%d, %d] set, which ran %v; want it no sooner",
				second, restUntil.Sub(next.started), first, last.from, last.to, last.ended.Sub(last.started))
		}
		if !readHistoryFillRecord(t, database, first).done || !readHistoryFillRecord(t, database, second).done {
			t.Errorf("the %s and %s fills are not both done", first, second)
		}
	})
}

// A process writes no range of a history fill another process passed over after it read the rows.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndWithoutARangeAnotherProcessPassedOver(t *testing.T) {
	ctx := context.Background()
	t.Run("a process writes no range of a fill another process passed over after it read the rows", func(t *testing.T) {
		const passed, next = "issue_links", "issue_external_links"
		events := repeatedHistoryEvent(historySelected[passed], 3)
		database, _ := historyFillFixture(t, events)
		migrateHistoryFills(t, database)
		for _, entity := range HistoryEntities {
			if entity == passed || entity == next {
				continue
			}
			if _, err := database.Pool.Exec(ctx, `update `+historyFillTable(entity)+` set done = true`); err != nil {
				t.Fatalf("record the %s fill done: %v", entity, err)
			}
		}
		refuseHistoryEvent(t, database, 1)
		logtest.SetDefault(t, &logtest.Recorder{})

		bPicked, proceed := make(chan struct{}), make(chan struct{})
		var pickOnce sync.Once
		seen := &historyRanges{}
		optsB := HistoryFillOptions{ranged: seen.add, picked: func(ctx context.Context, entity string) {
			if entity != passed {
				return
			}
			pickOnce.Do(func() {
				close(bPicked)
				select {
				case <-proceed:
				case <-ctx.Done():
				}
			})
		}}
		running, stop := context.WithCancel(ctx)
		defer stop()
		gate := NewHistoryGate()
		stopped := make(chan struct{})
		go func() {
			runHistoryFills(running, database, gate, optsB)
			close(stopped)
		}()
		testwait.Receive(t, "process B to pick the "+passed+" fill", bPicked)

		err := database.FillHistory(ctx, passed, NewHistoryGate(), HistoryFillOptions{Width: 1})
		if err == nil || !strings.Contains(err.Error(), "event 1") {
			t.Fatalf("process A's fill answered %v, want the error that it cannot write event 1", err)
		}
		testwait.Eventually(t, "the rest of process A's failed range to run out", func() bool {
			var over bool
			err := database.Pool.QueryRow(ctx, `select clock_timestamp() >= rest_until from `+historyFillTable(passed)).Scan(&over)
			return err == nil && over
		})
		close(proceed)
		testwait.Eventually(t, "process B to finish the "+next+" fill", func() bool { return gate.Done().Of(next) })
		stop()
		testwait.Receive(t, "process B's fills to return", stopped)

		for _, r := range seen.all() {
			if r.entity == passed && !r.held {
				t.Errorf("process B ran the range [%d, %d] of the %s fill (error %v) after process A recorded its pass, while the %s fill was owed; want no range of a passed fill beside the next",
					r.from, r.to, passed, r.err, next)
			}
		}
		if record := readHistoryFillRecord(t, database, passed); record.done || record.passedID == nil || *record.passedID != 1 {
			t.Errorf("the %s row reads done=%t passed_id=%v, want owed, passed over 1", passed, record.done, record.passedID)
		}
	})
}

// A history fill waits for the transactions older than its migration.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndAfterTheTransactionsOlderThanItsMigration(t *testing.T) {
	ctx := context.Background()
	t.Run("the fill waits for the transactions older than its migration", func(t *testing.T) {
		const entity = "issue_links"
		events := repeatedHistoryEvent(historySelected[entity], 3)
		database, ids := historyFillFixture(t, events)
		older, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatalf("connect the older transaction: %v", err)
		}
		defer func() { _ = older.Close(ctx) }()
		olderTx, err := older.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the older transaction: %v", err)
		}
		defer func() { _ = olderTx.Rollback(ctx) }()
		if _, err := olderTx.Exec(ctx, `select pg_current_xact_id()`); err != nil {
			t.Fatalf("give the older transaction an xid: %v", err)
		}
		migrateHistoryFillsWaiting(t, database)
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)

		filled := make(chan error, 1)
		go func() { filled <- database.FillHistory(ctx, entity, NewHistoryGate(), HistoryFillOptions{}) }()
		testwait.Eventually(t, "the fill to wait for the older transaction", func() bool {
			return len(loggedLines(records, historyFillLine(entity, "is waiting for transactions older than the migration"))) > 0
		})
		if held := historyRowsOf(t, database, entity, ids); len(held) != 0 {
			t.Errorf("the history holds the rows of %v while a transaction older than the migration is open, want none", held)
		}
		select {
		case err := <-filled:
			t.Fatalf("the fill returned (%v) while a transaction older than its migration was open", err)
		default:
		}
		if err := olderTx.Commit(ctx); err != nil {
			t.Fatalf("commit the older transaction: %v", err)
		}
		if err := testwait.Receive(t, "the fill to finish", filled); err != nil {
			t.Fatalf("fill: %v", err)
		}
		if held := historyRowsOf(t, database, entity, ids); !slices.Equal(held, ids) || !readHistoryFillRecord(t, database, entity).done {
			t.Errorf("the history holds the rows of %v, want %v, done", held, ids)
		}
	})
}

// A history fill's range that loses its connection runs again whole.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndAfterALostConnection(t *testing.T) {
	ctx := context.Background()
	t.Run("a range that loses its connection runs again whole", func(t *testing.T) {
		const entity = "issue_links"
		events := repeatedHistoryEvent(historySelected[entity], 4)
		database, ids := historyFillFixture(t, events)
		migrateHistoryFills(t, database)
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)

		ended := false
		seen := &historyRanges{}
		opts := HistoryFillOptions{Width: 4, ranged: seen.add, holding: func(ctx context.Context, tx pgx.Tx, _ string, _, _ int64) {
			if ended {
				return
			}
			ended = true
			var pid uint32
			if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the range's backend: %v", err)
			}
			if _, err := database.Pool.Exec(context.Background(), `select pg_terminate_backend($1)`, pid); err != nil {
				t.Fatalf("end the range's backend: %v", err)
			}
			testwait.Eventually(t, "the range's backend to end", func() bool {
				var alive bool
				err := database.Pool.QueryRow(context.Background(), `select exists (select from pg_stat_activity where pid = $1)`, pid).Scan(&alive)
				return err == nil && !alive
			})
		}}
		if err := database.FillHistory(ctx, entity, NewHistoryGate(), opts); err != nil {
			t.Fatalf("fill: %v", err)
		}
		ranges := seen.all()
		if len(ranges) != 2 || ranges[0].from != 1 || ranges[0].to != 4 || ranges[0].err == nil ||
			ranges[1].from != 1 || ranges[1].to != 4 || ranges[1].err != nil {
			t.Fatalf("the fill ran %+v, want [1, 4] losing its connection, then [1, 4] again, written", ranges)
		}
		oneLine(t, records, historyFillLine(entity, "lost its connection in a range, which runs again"))
		if held := historyRowsOf(t, database, entity, ids); !slices.Equal(held, ids) || !readHistoryFillRecord(t, database, entity).done {
			t.Errorf("the history holds the rows of %v, want %v, done", held, ids)
		}
	})
}

// A history fill's range whose socket closes under its write runs again whole, which pgx answers
// with a closed connection and no Postgres error.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndAfterAClosedSocket(t *testing.T) {
	ctx := context.Background()
	t.Run("a range whose socket closes under its write runs again whole", func(t *testing.T) {
		const entity = "issue_links"
		events := repeatedHistoryEvent(historySelected[entity], 4)
		database, ids := historyFillFixture(t, events)
		migrateHistoryFills(t, database)
		records := &logtest.Recorder{}
		logtest.SetDefault(t, records)

		closedOnce := false
		write := func(ctx context.Context, tx pgx.Tx, sql string, from, to int64) (pgconn.CommandTag, error) {
			if !closedOnce {
				closedOnce = true
				if err := tx.Conn().PgConn().Conn().Close(); err != nil {
					t.Fatalf("close the range's socket: %v", err)
				}
			}
			return tx.Exec(ctx, sql, from, to)
		}
		seen := &historyRanges{}
		if err := database.FillHistory(ctx, entity, NewHistoryGate(), HistoryFillOptions{Width: 4, write: write, ranged: seen.add}); err != nil {
			t.Fatalf("fill: %v", err)
		}
		ranges := seen.all()
		var postgres *pgconn.PgError
		if len(ranges) < 1 || ranges[0].from != 1 || ranges[0].to != 4 || ranges[0].err == nil || errors.As(ranges[0].err, &postgres) {
			t.Fatalf("the fill ran %+v, want a first range [1, 4] whose write failed on its closed socket with no Postgres error", ranges)
		}
		if len(ranges) != 2 || ranges[1].from != 1 || ranges[1].to != 4 || ranges[1].err != nil {
			t.Fatalf("after the socket of [1, 4] closed under its write (%v) the fill ran %+v, want [1, 4] again, written: a range whose connection pgx closed runs again whole", ranges[0].err, ranges[1:])
		}
		oneLine(t, records, historyFillLine(entity, "lost its connection in a range, which runs again"))
		if halved := loggedLines(records, historyFillLine(entity, "failed a range, which runs again at half its width")); len(halved) != 0 {
			t.Errorf("the fill logged %d halving lines for a range whose connection pgx closed", len(halved))
		}
		if held := historyRowsOf(t, database, entity, ids); !slices.Equal(held, ids) || !readHistoryFillRecord(t, database, entity).done {
			t.Errorf("the history holds the rows of %v, want %v, done", held, ids)
		}
	})
}
