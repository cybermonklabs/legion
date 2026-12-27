package store

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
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
	if err := testdb.RepeatStatementTimeouts(context.Background(), database.Migrate); err != nil {
		t.Fatalf("migrate through the history fills' progress rows and the removals: %v", err)
	}
}

type historyFillRecord struct {
	cursor, endID int64
	done          bool
	passedAt      *time.Time
	passedID      *int64
}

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

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, historyFillsOfNoTestOfTheirOwn(t))
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfIssues(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{historyFillIssues})
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfIssueLinks(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{historyFillIssueLinks})
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfIssueExternalLinks(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{historyFillIssueExternalLinks})
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfIssueComponents(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{historyFillIssueComponents})
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfProjects(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{historyFillProjects})
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfAsks(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{historyFillAsks})
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfAskFollowers(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{historyFillAskFollowers})
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfComments(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{historyFillComments})
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfMessages(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{historyFillMessages})
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfCommentDeliveries(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{historyFillCommentDeliveries})
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault), whose lines it reads.
func TestAHistoryFillRecordsItselfDoneOnlyPastItsEndOfMessageDeliveries(t *testing.T) {
	historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t, []string{historyFillMessageDeliveries})
}

const (
	historyFillIssues             = "issues"
	historyFillIssueLinks         = "issue_links"
	historyFillIssueExternalLinks = "issue_external_links"
	historyFillIssueComponents    = "issue_components"
	historyFillProjects           = "projects"
	historyFillAsks               = "asks"
	historyFillAskFollowers       = "ask_followers"
	historyFillComments           = "comments"
	historyFillMessages           = "messages"
	historyFillCommentDeliveries  = "comment_deliveries"
	historyFillMessageDeliveries  = "message_deliveries"
)

var historyFillsWithATestOfTheirOwn = []string{
	historyFillIssues, historyFillIssueLinks, historyFillIssueExternalLinks, historyFillIssueComponents,
	historyFillProjects, historyFillAsks, historyFillAskFollowers, historyFillComments, historyFillMessages,
	historyFillCommentDeliveries, historyFillMessageDeliveries,
}

func historyFillsOfNoTestOfTheirOwn(t *testing.T) []string {
	t.Helper()
	named := historyFillSelection(t, historyFillsWithATestOfTheirOwn)
	var rest []string
	for _, entity := range HistoryEntities {
		if !named[entity] {
			rest = append(rest, entity)
		}
	}
	return rest
}

func historyFillSelection(t *testing.T, entities []string) map[string]bool {
	t.Helper()
	named := make(map[string]bool, len(entities))
	for _, entity := range entities {
		if HistoryIndex(entity) < 0 {
			t.Fatalf("a test of TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd names %s, which no history holds", entity)
		}
		if named[entity] {
			t.Fatalf("two tests of TestAHistoryFillRecordsItselfDoneOnlyPastItsEnd name %s, which would run twice", entity)
		}
		if _, ok := historySelected[entity]; !ok {
			t.Fatalf("the %s history fill has no selected event fixture", entity)
		}
		named[entity] = true
	}
	return named
}

func historyFillsRecordThemselvesDoneOnlyPastTheirEnds(t *testing.T, entities []string) {
	t.Helper()
	historyFillSelection(t, entities)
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
