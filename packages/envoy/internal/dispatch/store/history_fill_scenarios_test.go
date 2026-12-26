package store

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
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

//nolint:paralleltest // it replaces the process-wide default logger with a discarding recorder.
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

//nolint:paralleltest // it replaces the process-wide default logger with a discarding recorder.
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

//nolint:paralleltest // it replaces the process-wide default logger with a discarding recorder.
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
