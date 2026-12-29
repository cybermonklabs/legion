package embedqueue

import (
	"context"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	overWindowRule = regexp.MustCompile(`msg="dispatch embedqueue: search coverage of a kind" kind=(\S+) .*over_window=true`)
	failedRule     = regexp.MustCompile(`msg="dispatch embedqueue: search coverage of a kind" kind=(\S+) .*failed=[1-9]`)
	wholeRule      = regexp.MustCompile(`level=INFO msg="dispatch embedqueue: search coverage reported"`)
	refusedRule    = regexp.MustCompile(`level=ERROR msg="dispatch embedqueue: search coverage not reported"`)
)

func kindsFound(rule *regexp.Regexp, logged string) []string {
	var kinds []string
	for _, match := range rule.FindAllStringSubmatch(logged, -1) {
		kinds = append(kinds, match[1])
	}
	slices.Sort(kinds)
	return kinds
}

func linesFound(rule *regexp.Regexp, logged string) int {
	return len(rule.FindAllString(logged, -1))
}

func TestTheReportFindsTheKindsThatWaitTooLongAndTheFailedOnes(t *testing.T) {
	t.Parallel()
	type counts struct {
		lacking, failed int64
		oldest          *int64
	}
	small := CoverageWindow{RateItemsPerMinute: 1000, FloorSeconds: 100}
	for _, row := range []struct {
		name         string
		window       CoverageWindow
		items        int64
		kinds        map[string]counts
		seconds      string
		over, failed []string
		withoutAge   bool
	}{
		{name: "one second over the window of 1,591,362 items", items: 1591362, seconds: "80372",
			kinds: map[string]counts{"comment_block": {1, 0, new(int64(80373))}}, over: []string{"comment_block"}},
		{name: "exactly at the window of 1,591,362 items", items: 1591362, seconds: "80372",
			kinds: map[string]counts{"comment_block": {1, 0, new(int64(80372))}}},
		{name: "twice the items give twice the window", items: 3182724, seconds: "160744",
			kinds: map[string]counts{"comment_block": {1, 0, new(int64(160744))}}},
		{name: "855,360 items take the floor", items: 855360, seconds: "43200",
			kinds: map[string]counts{"comment_block": {1, 0, new(int64(43201))}}, over: []string{"comment_block"}},
		{name: "855,361 items are one second over the floor", items: 855361, seconds: "43201",
			kinds: map[string]counts{"comment_block": {1, 0, new(int64(43201))}}},
		{name: "855,380 items", items: 855380, seconds: "43202",
			kinds: map[string]counts{"comment_block": {1, 0, new(int64(43203))}}, over: []string{"comment_block"}},
		{name: "no items take the floor", items: 0, seconds: "43200"},
		{name: "fewer than no items take the floor", items: -1, seconds: "43200"},
		{name: "a large report whose longest wait is between the floor and the window", items: 2411228, seconds: "121780",
			kinds: map[string]counts{"document_block": {49, 0, new(int64(100000))}, "comment_block": {11, 0, new(int64(4))}, "message_block": {1, 0, new(int64(4))}}},
		{name: "a large report with nothing waiting", items: 2395191, seconds: "120970"},
		{name: "one second over the floor", items: 40000, seconds: "43200",
			kinds: map[string]counts{"comment_block": {2, 0, new(int64(43201))}}, over: []string{"comment_block"}},
		{name: "exactly at the floor", items: 40000, seconds: "43200",
			kinds: map[string]counts{"comment_block": {1, 0, new(int64(43200))}}},
		{name: "failed items within the window", items: 948, seconds: "43200",
			kinds: map[string]counts{"ask_part": {5, 3, new(int64(120))}}, failed: []string{"ask_part"}},
		{name: "over the window and failed", items: 948, seconds: "43200",
			kinds: map[string]counts{"ask_part": {48, 7, new(int64(90000))}}, over: []string{"ask_part"}, failed: []string{"ask_part"}},
		{name: "a failed item and nothing waiting", items: 37000, seconds: "43200",
			kinds: map[string]counts{"message_block": {0, 1, nil}}, failed: []string{"message_block"}},
		{name: "three kinds over the window", items: 6, seconds: "43200",
			kinds: map[string]counts{"message_block": {2, 0, new(int64(51600))}, "ask_part": {2, 0, new(int64(51600))}, "issue": {2, 0, new(int64(51600))}},
			over:  []string{"ask_part", "issue", "message_block"}},
		{name: "a kind that lacks items and has no age", items: 948, seconds: "43200",
			kinds: map[string]counts{"ask_part": {5, 0, nil}}, withoutAge: true},
		{name: "a kind without an age keeps its failed items", items: 4000, seconds: "43200",
			kinds: map[string]counts{"issue": {3, 2, nil}}, failed: []string{"issue"}, withoutAge: true},
		{name: "a kind without an age beside one over the window and a failed one", items: 41948, seconds: "43200",
			kinds: map[string]counts{"ask_part": {0, 2, nil}, "issue": {1, 0, nil}, "message_block": {2, 0, new(int64(50000))}},
			over:  []string{"message_block"}, failed: []string{"ask_part"}, withoutAge: true},
		{name: "another rate and floor", window: small, items: 10000, seconds: "900",
			kinds: map[string]counts{"issue": {1, 0, new(int64(900))}, "ask_part": {1, 0, new(int64(901))}}, over: []string{"ask_part"}},
		{name: "another floor", window: small, items: -1, seconds: "100",
			kinds: map[string]counts{"issue": {1, 0, new(int64(900))}, "ask_part": {1, 0, new(int64(901))}}, over: []string{"ask_part", "issue"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if row.window == (CoverageWindow{}) {
				row.window = DefaultCoverageWindow
			}
			report := model.SearchCoverage{Total: model.SearchCoverageCounts{Items: row.items}}
			kinds := countsByKind(&report.Kinds)
			for kind, counts := range row.kinds {
				*kinds[kind] = model.SearchCoverageCounts{Lacking: counts.lacking, Failed: counts.failed, OldestLackingSeconds: counts.oldest}
			}
			var logs logtest.Buffer
			ReportDeps{Window: row.window, Logger: slog.New(slog.NewTextHandler(&logs, nil))}.write(t.Context(), report)

			logged := logs.String()
			if over := kindsFound(overWindowRule, logged); !slices.Equal(over, row.over) {
				t.Errorf("over the window: %q, want %q", over, row.over)
			}
			if failed := kindsFound(failedRule, logged); !slices.Equal(failed, row.failed) {
				t.Errorf("failed: %q, want %q", failed, row.failed)
			}
			whole, refused := 1, 0
			if row.withoutAge {
				whole, refused = 0, 1
			}
			if linesFound(wholeRule, logged) != whole || linesFound(refusedRule, logged) != refused {
				t.Errorf("want %d lines of a whole report and %d of a refused one", whole, refused)
			}
			if windows := strings.Count(logged, " window_seconds="+row.seconds); windows != len(coverageKinds)+whole {
				t.Errorf("%d lines give the window %s, want %d", windows, row.seconds, len(coverageKinds)+whole)
			}
			if t.Failed() {
				t.Logf("the log:\n%s", logged)
			}
		})
	}
}

type reportWorker struct {
	logs logtest.Buffer
	stop func()
}

type stopAtLine struct {
	slog.Handler
	message string
	stop    context.CancelFunc
}

func (h stopAtLine) Handle(ctx context.Context, record slog.Record) error {
	err := h.Handler.Handle(ctx, record)
	if record.Message == h.message {
		h.stop()
	}
	return err
}

func startReport(t *testing.T, ticks *clocktest.Fake, leases, database *store.Store, stopAt string) *reportWorker {
	t.Helper()
	worker := &reportWorker{}
	ctx, cancel := context.WithCancel(context.Background())
	deps := ReportDeps{
		Store: database, Leases: storetest.Leases(t, leases.Pool), Identity: configuredIdentity,
		Window: DefaultCoverageWindow, Interval: ReportInterval, Clock: ticks,
		Logger: slog.New(stopAtLine{slog.NewTextHandler(&worker.logs, nil), stopAt, cancel}),
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		RunReport(ctx, deps)
	}()
	worker.stop = func() {
		cancel()
		testwait.Receive(t, "the report's loop to end", done)
	}
	t.Cleanup(worker.stop)
	return worker
}

func (w *reportWorker) reported() int { return linesFound(wholeRule, w.logs.String()) }

func (w *reportWorker) kindLines() int {
	return strings.Count(w.logs.String(), `msg="dispatch embedqueue: search coverage of a kind"`)
}

var reportStart = time.Date(2026, 12, 28, 12, 3, 0, 0, time.UTC)

func TestARoundCountsTheItemsOfEveryProjectAndNamesNone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mustExec(t, database.Pool, `insert into people (email, member_kind) values ('wrenfield@example.com', 'full')`)
	mustExec(t, database.Pool, `insert into projects (key, name, default_assignee, owner, visibility)
		values ('QUILLHID', 'Marrowglass', 'wrenfield@example.com', 'wrenfield@example.com', 'private')`)
	planted := []string{"QUILL", "Marrowglass", "wrenfield", "alice", "Ünïcödé", "notes", "Ship it", "Which region", "Latest", configuredIdentity}
	for _, project := range []string{"QUILLHID", "QUILLPUB"} {
		seedEveryKind(t, database.Pool, project)
	}
	mustExec(t, database.Pool, `update projects set name = 'Marrowglass' where key = 'QUILLPUB'`)
	rows, err := database.Pool.Query(t.Context(), `select id::text from comments union all select id::text from messages
		union all select id::text from asks union all select id::text from artifacts`)
	if err != nil {
		t.Fatalf("read the seeded ids: %v", err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan a seeded id: %v", err)
		}
		planted = append(planted, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the seeded ids: %v", err)
	}
	mustExec(t, database.Pool, `update embeddings set embedding = $1::vector, model = $2, embedded_hash = content_hash, embedded_at = now()
		where kind in ('document_block', 'ask_part')`, embed.Literal(oneVector()), configuredIdentity)
	mustExec(t, database.Pool, `update embeddings set pending_since = now() - interval '13 hours' where kind = 'comment_block'`)
	mustExec(t, database.Pool, `update embeddings set dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = $1
		where kind = 'message_block'`, configuredIdentity)
	recountCounts(t, database)

	ticks := clocktest.New(reportStart)
	worker := startReport(t, ticks, database, database, "")
	ticks.AwaitArmedAt(t, "the round after the first", reportStart.Add(ReportInterval))
	worker.stop()

	logged := worker.logs.String()
	stripped := regexp.MustCompile(`(?m)^time=\S+ | oldest_lacking_seconds=\d+`).ReplaceAllStringFunc(logged, func(part string) string {
		if strings.HasPrefix(part, "time=") {
			return ""
		}
		return " oldest_lacking_seconds=AGE"
	})
	var got strings.Builder
	for line := range strings.Lines(stripped) {
		if strings.Contains(line, `msg="dispatch embedqueue: `) {
			got.WriteString(line)
		}
	}
	want := `level=INFO msg="dispatch embedqueue: search coverage of a kind" kind=issue items=2 current=0 lacking=2 failed=0 oldest_lacking_seconds=AGE window_seconds=43200 over_window=false
level=INFO msg="dispatch embedqueue: search coverage of a kind" kind=document_block items=2 current=2 lacking=0 failed=0 window_seconds=43200 over_window=false
level=ERROR msg="dispatch embedqueue: search coverage of a kind" kind=comment_block items=2 current=0 lacking=2 failed=0 oldest_lacking_seconds=AGE window_seconds=43200 over_window=true
level=ERROR msg="dispatch embedqueue: search coverage of a kind" kind=message_block items=2 current=0 lacking=0 failed=2 window_seconds=43200 over_window=false
level=INFO msg="dispatch embedqueue: search coverage of a kind" kind=ask_part items=4 current=4 lacking=0 failed=0 window_seconds=43200 over_window=false
level=INFO msg="dispatch embedqueue: search coverage reported" items=12 current=6 lacking=4 failed=2 window_seconds=43200
`
	if got.String() != want {
		t.Errorf("the round wrote\n%s\nwant\n%s", got.String(), want)
	}
	report, err := Coverage(t.Context(), database, configuredIdentity)
	if err != nil {
		t.Fatalf("read the report as the database's owner: %v", err)
	}
	if total := report.Total; total.Items != 12 || total.Current != 6 || total.Lacking != 4 || total.Failed != 2 {
		t.Errorf("the owner's report totals %+v, want the 12, 6, 4 and 2 of the round", total)
	}
	for _, name := range planted {
		if strings.Contains(logged, name) {
			t.Errorf("the log names %q:\n%s", name, logged)
		}
	}
}

func TestTwoWorkersWriteEachRoundOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ticks := clocktest.New(reportStart)
	first := startReport(t, ticks, database, database, "")
	second := storetest.SecondProcess(t, database)
	other := startReport(t, ticks, second, second, "")
	const rounds = 5
	for round := 1; round <= rounds; round++ {
		next := reportStart.Add(time.Duration(round) * ReportInterval)
		ticks.AwaitArmedCountAt(t, "both workers' next rounds", next, 2)
		if reported := first.reported() + other.reported(); reported != round {
			t.Fatalf("%d rounds are reported whole after %d quarter hours, want one for each:\n%s\n%s", reported, round, first.logs.String(), other.logs.String())
		}
		if lines := first.kindLines() + other.kindLines(); lines != round*len(coverageKinds) {
			t.Fatalf("%d lines of kinds after %d rounds, want %d", lines, round, round*len(coverageKinds))
		}
		ticks.Set(next)
	}
}

func TestARoundWhoseWorkerStopsIsWrittenByAnotherOrMissing(t *testing.T) {
	t.Parallel()
	next := reportStart.Add(ReportInterval)
	stall := func(t *testing.T, database *store.Store) (stalled *store.Store, release func()) {
		stalled = storetest.SingleConnection(t, database)
		held, err := stalled.Pool.Acquire(t.Context())
		if err != nil {
			t.Fatalf("hold the worker's one connection: %v", err)
		}
		return stalled, held.Release
	}

	t.Run("a new build that starts beside the old one leaves its round alone", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		ticks := clocktest.New(reportStart)
		old := startReport(t, ticks, database, database, "")
		ticks.AwaitArmedAt(t, "the old build's next round", next)
		ticks.Advance(5 * time.Minute)
		started := startReport(t, ticks, database, database, "")
		ticks.AwaitArmedAt(t, "the new build's next round", next.Add(5*time.Minute))
		if old.reported() != 1 || started.reported() != 0 || started.kindLines() != 0 {
			t.Fatalf("the old build reported %d rounds and the new one %d, want 1 and 0:\n%s", old.reported(), started.reported(), started.logs.String())
		}
		old.stop()
		ticks.Set(next.Add(5 * time.Minute))
		ticks.AwaitArmedAt(t, "the new build's second round", next.Add(5*time.Minute+ReportInterval))
		if started.reported() != 1 {
			t.Errorf("the new build reported %d rounds after the old one stopped, want 1:\n%s", started.reported(), started.logs.String())
		}
	})

	t.Run("one that stops while it reads leaves the round to the next worker", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		ticks := clocktest.New(reportStart)
		stalled, release := stall(t, database)
		defer release()
		holder := startReport(t, ticks, database, stalled, "")
		ticks.AwaitArmedAt(t, "the holder's round", reportStart.Add(reportTimeout))
		holder.stop()
		ticks.Advance(5 * time.Minute)
		other := startReport(t, ticks, database, database, "")
		ticks.AwaitArmedAt(t, "the other worker's next round", next.Add(5*time.Minute))
		if holder.kindLines()+holder.reported()+linesFound(refusedRule, holder.logs.String()) != 0 || other.reported() != 1 {
			t.Errorf("the stopped worker wrote\n%s\nand the other one reported %d rounds, want nothing and 1", holder.logs.String(), other.reported())
		}
	})

	t.Run("one that stops after another worker was turned away leaves the round missing", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		ticks := clocktest.New(reportStart)
		stalled, release := stall(t, database)
		defer release()
		holder := startReport(t, ticks, database, stalled, "")
		ticks.AwaitArmedAt(t, "the holder's round", reportStart.Add(reportTimeout))
		ticks.Advance(10 * time.Second)
		other := startReport(t, ticks, database, database, "")
		ticks.AwaitArmedAt(t, "the other worker's next round", next.Add(10*time.Second))
		if !strings.Contains(other.logs.String(), "dispatch duty: leased pass skipped") {
			t.Fatalf("the other worker was not turned away:\n%s", other.logs.String())
		}
		holder.stop()
		if lines := holder.kindLines() + other.kindLines() + holder.reported() + other.reported(); lines != 0 {
			t.Errorf("%d lines of counts for the round that nobody finished, want none", lines)
		}
		ticks.Set(next.Add(10 * time.Second))
		ticks.AwaitArmedAt(t, "the other worker's second round", next.Add(10*time.Second+ReportInterval))
		if other.reported() != 1 {
			t.Errorf("the other worker reported %d rounds in the next quarter hour, want 1:\n%s", other.reported(), other.logs.String())
		}
	})

	t.Run("one that stops between its lines and its record has the round written again", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		ticks := clocktest.New(reportStart)
		holder := startReport(t, ticks, database, database, "dispatch embedqueue: search coverage reported")
		logtest.AwaitLogged(t, &holder.logs, "the holder to be cut short", "leased pass cut short by shutdown")
		holder.stop()
		ticks.Advance(5 * time.Minute)
		other := startReport(t, ticks, database, database, "")
		ticks.AwaitArmedAt(t, "the other worker's next round", next.Add(5*time.Minute))
		if holder.reported() != 1 || other.reported() != 1 {
			t.Errorf("the round is reported %d and %d times, want once by each worker", holder.reported(), other.reported())
		}
	})
}
