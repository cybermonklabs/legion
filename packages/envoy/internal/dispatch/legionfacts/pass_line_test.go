package legionfacts

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The messages of a pass's two lines (pass, passLine), and of the Warn line the loop writes for a
// pass that failed (runPass).
const (
	passStartedLine = "dispatch: Legion facts pass started"
	passEndLine     = "dispatch: Legion facts pass"
	passFailedLine  = "dispatch: the Legion facts pass failed"
)

// TestEachPassLogsItsStartAndItsEndWithItsEventsCursorAndTheAgeOfItsOldestEvent: each pass as the
// loop runs it (runPass) writes a start line before its horizon read and an end line when it
// returns, on success and on failure (pass, passLine), both read on the clock the loop runs on.
// Here that clock is a clocktest.Fake whose Now the test steps a second at each reading, so the
// pass's start, the commit of each of its pages and its return each stand at a moment the test
// knows.
//
// Five events at known created_at values are read two to a page, so three pages commit them. The
// pass's oldest event is on the first page and the largest age is the third page's, so the end
// line's max_event_age, the largest of each page's commit less that page's oldest event, is
// neither the pass's oldest event at its first commit nor at its last. A pass that then reads no
// event says 0 for events and max_event_age. A pass whose write the table refuses
// (refuseRowWrites) writes its end line with failed true and the events cursor it started with,
// and the loop's Warn line after it.
func TestEachPassLogsItsStartAndItsEndWithItsEventsCursorAndTheAgeOfItsOldestEvent(t *testing.T) {
	run := newConsumer(t, 2)
	run.pass(t)
	// The second pass reads the changes the first one's whole read logged, so each pass below
	// reads the events this test writes and the changes its own writes log.
	run.pass(t)
	run.sched.page = 2

	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	// readings is every reading of the lines' clock, a second after the one before: each pass's
	// start, the commit of each of its pages and its return, in that order.
	var readings []time.Time
	lines := clocktest.WithNow(clocktest.New(run.at), func() time.Time {
		at := run.at.Add(time.Duration(len(readings)) * time.Second)
		readings = append(readings, at)
		return at
	})
	retry := heldBackoff(PassRetry)
	// loopPass is one pass as the loop runs it, on the lines' clock, once the horizon has passed
	// every event written before it: the records logged while it ran, the readings of the clock
	// taken while it ran, and the due time it answered.
	loopPass := func() ([]slog.Record, []time.Time, time.Time) {
		t.Helper()
		if _, err := run.deps.Horizon.Await(t.Context()); err != nil {
			t.Fatalf("await the event log's safe horizon: %v", err)
		}
		logged, read := len(recorder.Records()), len(readings)
		due := runPass(t.Context(), run.deps, run.sched, retry, lines)
		return recorder.Records()[logged:], readings[read:], due
	}
	storedCursor := func() int64 { return run.cursors(t)[eventsCursor].position }

	open := run.fixture.Open[0]
	head := run.head(t, `select coalesce(max(id), 0) from events`)
	if stood := storedCursor(); stood != head {
		t.Fatalf("the events cursor stands at %d, below the log's head %d, so the pass below would read more events than this test writes", stood, head)
	}
	// The events' created_at before the pass's moment, in id order, so in the order the pages
	// read them.
	created := []time.Duration{-10 * time.Second, -9 * time.Second, -time.Second, -500 * time.Millisecond, -9500 * time.Millisecond}
	for _, ago := range created {
		run.writeEvent(t, open, "implementer", "comment.created", `{}`, run.at.Add(ago))
	}

	records, read, due := loopPass()
	if !due.IsZero() {
		t.Fatalf("the pass over %d events asks for its next at %s, so it failed or held an input back", len(created), due)
	}
	started, end := passLines(t, "the pass over the events", records, false)
	pages := len(read) - 2
	if want := (len(created) + run.sched.page - 1) / run.sched.page; pages < want {
		t.Fatalf("the pass over %d events read %d to a page and committed %d pages, want at least %d", len(created), run.sched.page, pages, want)
	}
	// A page's age is its commit, the reading of the clock after the start's and those of the
	// pages before it, less the oldest created_at among its events.
	ages := []time.Duration{}
	for first := 0; first < len(created); first += run.sched.page {
		oldest := slices.Min(created[first:min(first+run.sched.page, len(created))])
		ages = append(ages, read[1+len(ages)].Sub(run.at.Add(oldest)))
	}
	largest := slices.Max(ages)
	if slices.Index(ages, largest) == 0 {
		t.Fatalf("the pages' ages are %v, the largest the first page's, which holds the pass's oldest event: this test examined nothing", ages)
	}
	stood := storedCursor()
	if newest := run.head(t, `select max(id) from events`); stood != newest {
		t.Errorf("the pass left the events cursor at %d, want the newest event %d", stood, newest)
	}
	for _, check := range []struct {
		what      string
		got, want any
	}{
		{"the start line's started", started, read[0]},
		{"started", end.started, read[0]},
		{"took", end.took, read[len(read)-1].Sub(read[0])},
		{"failed", end.failed, false},
		{"events", end.events, int64(len(created))},
		{"max_event_age", end.maxAge, largest},
		{"events_cursor", end.cursor, stood},
	} {
		if !sameValue(check.got, check.want) {
			t.Errorf("the pass over the events logs %s %v, want %v", check.what, check.got, check.want)
		}
	}
	t.Logf("the pass over %d events in %d committed pages: the pages' ages %v, max_event_age %s, took %s, events_cursor %d",
		len(created), pages, ages, end.maxAge, end.took, end.cursor)

	records, read, due = loopPass()
	if !due.IsZero() {
		t.Fatalf("the pass over no event asks for its next at %s, so it failed or held an input back", due)
	}
	started, end = passLines(t, "the pass over no event", records, false)
	for _, check := range []struct {
		what      string
		got, want any
	}{
		{"the start line's started", started, read[0]},
		{"started", end.started, read[0]},
		{"took", end.took, read[len(read)-1].Sub(read[0])},
		{"failed", end.failed, false},
		{"events", end.events, int64(0)},
		{"max_event_age", end.maxAge, time.Duration(0)},
		{"events_cursor", end.cursor, storedCursor()},
	} {
		if !sameValue(check.got, check.want) {
			t.Errorf("the pass over no event logs %s %v, want %v", check.what, check.got, check.want)
		}
	}

	run.refuseRowWrites(t)
	run.at = run.at.Add(10 * time.Minute)
	run.writeEvent(t, open, "implementer", "issue.updated", `{"status":"in_progress"}`, run.at.Add(-time.Minute))
	stood = storedCursor()
	records, read, due = loopPass()
	if due.IsZero() {
		t.Fatal("the pass over a table that refuses every write asks for no next pass, so it did not fail")
	}
	started, end = passLines(t, "the pass whose write is refused", records, true)
	for _, check := range []struct {
		what      string
		got, want any
	}{
		{"the start line's started", started, read[0]},
		{"started", end.started, read[0]},
		// The last reading is the loop's own, after the pass returned, for the retry it asks for.
		{"took", end.took, read[len(read)-2].Sub(read[0])},
		{"failed", end.failed, true},
		{"events", end.events, int64(0)},
		{"max_event_age", end.maxAge, time.Duration(0)},
		{"events_cursor", end.cursor, stood},
	} {
		if !sameValue(check.got, check.want) {
			t.Errorf("the pass whose write is refused logs %s %v, want %v", check.what, check.got, check.want)
		}
	}
	if after := storedCursor(); after != stood {
		t.Errorf("the pass whose write is refused moved the events cursor from %d to %d", stood, after)
	}
}

// TestAPassUsesItsLoggerForBothLines: a process can attach its identity to the start and end
// lines without changing the default logger shared by other processes.
func TestAPassUsesItsLoggerForBothLines(t *testing.T) {
	run := newConsumer(t, 1)
	recorder := &logtest.Recorder{}
	run.deps.Logger = slog.New(recorder).With("process", "first")
	run.pass(t)
	records := recorder.Records()
	passLines(t, "the named process", records, false)
	for _, record := range records {
		if record.Message != passStartedLine && record.Message != passEndLine {
			continue
		}
		if got := lineAttrs(record)["process"]; got.Kind() != slog.KindString || got.String() != "first" {
			t.Errorf("%s has process %v, want first", record.Message, got)
		}
	}
}

// TestAPassWhoseFeedReadFailsLogsTheEventsCursorItRead: a page whose read of a feed fails after it
// read the cursors (readPages, passPage) ends its pass with an end line that says failed true and
// reports the events cursor the page read, with no event and no age, and the loop's Warn line
// after it, and the pass moves no cursor. The cursor stands above 0, where the pass before left
// it, and the page's read of the events has already passed a newer event when its read of the
// observations fails, the table renamed away under it: a line that reported 0, which a page that
// read no cursor reports, or where the page's read of the events reached, fails the test.
func TestAPassWhoseFeedReadFailsLogsTheEventsCursorItRead(t *testing.T) {
	run := newConsumer(t, 2)
	run.pass(t)
	before := run.cursors(t)
	stood := before[eventsCursor].position
	if stood == 0 {
		t.Fatal("the pass over the seeded log left the events cursor at 0, so the end line below cannot tell the cursor it read from none")
	}
	run.writeEvent(t, run.fixture.Open[0], "implementer", "issue.updated", `{"status":"in_progress"}`, run.at.Add(-time.Minute))
	newest := run.head(t, `select max(id) from events`)
	if newest <= stood {
		t.Fatalf("the event written after the pass has id %d, not above the events cursor %d, so the page reads no event past it", newest, stood)
	}
	run.exec(t, "rename the Legion observations away from the pass's read of them",
		`alter table legion_observations rename to legion_observations_away`)
	if _, err := run.deps.Horizon.Await(t.Context()); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}

	recorder := &logtest.Recorder{}
	logtest.SetDefault(t, recorder)
	// readings is every reading of the lines' clock, a second after the one before: the pass's
	// start, its return and the loop's own reading for the retry it asks for.
	var readings []time.Time
	lines := clocktest.WithNow(clocktest.New(run.at), func() time.Time {
		at := run.at.Add(time.Duration(len(readings)) * time.Second)
		readings = append(readings, at)
		return at
	})
	due := runPass(t.Context(), run.deps, run.sched, heldBackoff(PassRetry), lines)
	if due.IsZero() {
		t.Fatal("the pass whose read of the observations fails asks for no next pass, so it did not fail")
	}
	records := recorder.Records()
	started, end := passLines(t, "the pass whose read of the observations fails", records, true)
	for _, record := range records {
		if record.Message != passFailedLine {
			continue
		}
		if failure := lineAttrs(record)["error"].String(); !strings.Contains(failure, "read the Legion observations after") {
			t.Fatalf("the pass failed with %q, not in its read of the observations, so its page did not fail after it read the cursors", failure)
		}
	}
	for _, check := range []struct {
		what      string
		got, want any
	}{
		{"the start line's started", started, readings[0]},
		{"started", end.started, readings[0]},
		// The last reading is the loop's own, after the pass returned, for the retry it asks for.
		{"took", end.took, readings[len(readings)-2].Sub(readings[0])},
		{"failed", end.failed, true},
		{"events", end.events, int64(0)},
		{"max_event_age", end.maxAge, time.Duration(0)},
		{"events_cursor", end.cursor, stood},
	} {
		if !sameValue(check.got, check.want) {
			t.Errorf("the pass whose read of the observations fails logs %s %v, want %v", check.what, check.got, check.want)
		}
	}
	after := run.cursors(t)
	if len(after) != len(before) {
		t.Errorf("the pass whose read of the observations fails left %d cursor rows, want the %d the pass before it wrote", len(after), len(before))
	}
	for name, was := range before {
		if is := after[name]; is.position != was.position || !is.updatedAt.Equal(was.updatedAt) {
			t.Errorf("the pass whose read of the observations fails moved the %s cursor from %d (%s) to %d (%s)",
				name, was.position, was.updatedAt.UTC(), is.position, is.updatedAt.UTC())
		}
	}
	t.Logf("the pass whose read of the observations failed, after its page read the events to %d, logged failed %t, events %d, max_event_age %s and events_cursor %d, and left its %d cursors where they stood",
		newest, end.failed, end.events, end.maxAge, end.cursor, len(after))
}

// endLine is what a pass's end line carries (passLine.end).
type endLine struct {
	started time.Time
	took    time.Duration
	failed  bool
	events  int64
	maxAge  time.Duration
	cursor  int64
}

// passLines reads one pass's lines from the records logged while it ran: its start line, then
// its end line, and, for a pass that failed, the loop's Warn line after them, and no other line
// of a pass. It answers the start line's started and what the end line carries.
func passLines(t *testing.T, what string, records []slog.Record, failed bool) (time.Time, endLine) {
	t.Helper()
	want := []string{passStartedLine, passEndLine}
	if failed {
		want = append(want, passFailedLine)
	}
	var lines []slog.Record
	for _, record := range records {
		if slices.Contains([]string{passStartedLine, passEndLine, passFailedLine}, record.Message) {
			lines = append(lines, record)
		}
	}
	got := make([]string, len(lines))
	for i, line := range lines {
		got[i] = line.Message
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s logged the lines %q, want %q", what, got, want)
	}
	for i, level := range []slog.Level{slog.LevelInfo, slog.LevelInfo, slog.LevelWarn}[:len(lines)] {
		if lines[i].Level != level {
			t.Errorf("%s logged %q at %s, want %s", what, lines[i].Message, lines[i].Level, level)
		}
	}
	start, end := lineAttrs(lines[0]), lineAttrs(lines[1])
	value := func(attrs map[string]slog.Value, message, key string, kind slog.Kind) slog.Value {
		t.Helper()
		got, has := attrs[key]
		if !has || got.Kind() != kind {
			t.Fatalf("%s logged %q with %s=%v, want a %s", what, message, key, got, kind)
		}
		return got
	}
	return value(start, passStartedLine, "started", slog.KindTime).Time(), endLine{
		started: value(end, passEndLine, "started", slog.KindTime).Time(),
		took:    value(end, passEndLine, "took", slog.KindDuration).Duration(),
		failed:  value(end, passEndLine, "failed", slog.KindBool).Bool(),
		events:  value(end, passEndLine, "events", slog.KindInt64).Int64(),
		maxAge:  value(end, passEndLine, "max_event_age", slog.KindDuration).Duration(),
		cursor:  value(end, passEndLine, "events_cursor", slog.KindInt64).Int64(),
	}
}

// lineAttrs is the attributes of record, by key.
func lineAttrs(record slog.Record) map[string]slog.Value {
	attrs := map[string]slog.Value{}
	record.Attrs(func(attr slog.Attr) bool {
		attrs[attr.Key] = attr.Value
		return true
	})
	return attrs
}

// sameValue is whether got and want are one value: two times the same instant, and any other two
// values equal.
func sameValue(got, want any) bool {
	if at, ok := got.(time.Time); ok {
		other, ok := want.(time.Time)
		return ok && at.Equal(other)
	}
	return got == want
}
