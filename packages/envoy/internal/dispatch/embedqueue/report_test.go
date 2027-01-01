package embedqueue

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

var (
	overWindowRule = regexp.MustCompile(`"message":"dispatch embedqueue: search coverage of a kind","kind":"(\w+)",.*"over_window":true`)
	failedRule     = regexp.MustCompile(`"message":"dispatch embedqueue: search coverage of a kind","kind":"(\w+)",.*"failed":[1-9]`)
	wholeRule      = regexp.MustCompile(`"severity":"INFO","message":"dispatch embedqueue: search coverage reported"`)
	refusedRule    = regexp.MustCompile(`"severity":"ERROR","message":"dispatch embedqueue: search coverage not reported"`)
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
			ReportDeps{Window: row.window, Log: &logs}.write(t.Context(), report, nil)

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
			if says := `"cause":"` + errKindWithoutAge.Error() + `"`; strings.Contains(logged, says) != row.withoutAge {
				t.Errorf("the log says %s: %t, want %t", says, !row.withoutAge, row.withoutAge)
			}
			if windows := strings.Count(logged, `"window_seconds":`+row.seconds); windows != len(coverageKinds)+whole {
				t.Errorf("%d lines give the window %s, want %d", windows, row.seconds, len(coverageKinds)+whole)
			}
			if t.Failed() {
				t.Logf("the log:\n%s", logged)
			}
		})
	}
}

type losingWriter struct {
	kept         logtest.Buffer
	lose, writes int
}

func (w *losingWriter) Write(lines []byte) (int, error) {
	w.writes++
	if w.writes == w.lose {
		return len(lines), nil
	}
	return w.kept.Write(lines)
}

func TestAReportThatLosesAWriteNeverKeepsItsLastLineWithoutEveryKind(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		lacking int64
		last    *regexp.Regexp
	}{
		{name: "a whole report", last: wholeRule},
		{name: "a report with a kind that has no age", lacking: 1, last: refusedRule},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var report model.SearchCoverage
			countsByKind(&report.Kinds)["ask_part"].Lacking = row.lacking
			for lose := range len(coverageKinds) + 2 {
				log := &losingWriter{lose: lose}
				ReportDeps{Window: DefaultCoverageWindow, Log: log}.write(t.Context(), report, nil)
				kinds, last := strings.Count(log.kept.String(), reportKindLine), linesFound(row.last, log.kept.String())
				if lose == 0 && last != 1 {
					t.Errorf("with no write lost, the log holds %d last lines, want 1:\n%s", last, log.kept.String())
				}
				if last != 0 && kinds != len(coverageKinds) {
					t.Errorf("with write %d lost, the log holds the last line and %d of the %d kinds", lose, kinds, len(coverageKinds))
				}
			}
		})
	}
}

type reportWorker struct {
	logs logtest.Buffer
	stop func()
}

func holdOnlyConnection(t *testing.T, database *store.Store) (stalled *store.Store, release func()) {
	t.Helper()
	stalled = storetest.SingleConnection(t, database)
	held, err := stalled.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("hold the worker's one connection: %v", err)
	}
	return stalled, held.Release
}

func startReport(t *testing.T, ticks *clocktest.Fake, leases, database *store.Store) *reportWorker {
	t.Helper()
	return startReportOn(t, ticks, storetest.Leases(t, leases.Pool), database)
}

func startReportOn(t *testing.T, ticks *clocktest.Fake, leases duty.Leases, database *store.Store) *reportWorker {
	t.Helper()
	worker := &reportWorker{}
	ctx, cancel := context.WithCancel(context.Background())
	deps := ReportDeps{
		Store: database, Leases: leases, Identity: configuredIdentity,
		Window: DefaultCoverageWindow, Interval: ReportInterval, Clock: ticks,
		Log: &worker.logs,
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
	return strings.Count(w.logs.String(), `"message":"dispatch embedqueue: search coverage of a kind"`)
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
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the seeded ids: %v", err)
	}
	planted = append(planted, ids...)
	mustExec(t, database.Pool, `update embeddings set embedding = $1::vector, model = $2, embedded_hash = content_hash, embedded_at = now()
		where kind in ('document_block', 'ask_part')`, embed.Literal(oneVector()), configuredIdentity)
	mustExec(t, database.Pool, `update embeddings set pending_since = now() - interval '13 hours' where kind = 'comment_block'`)
	mustExec(t, database.Pool, `update embeddings set dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = $1
		where kind = 'message_block'`, configuredIdentity)
	recountCounts(t, database)

	ticks := clocktest.New(reportStart)
	worker := startReport(t, ticks, database, database)
	ticks.AwaitArmedAt(t, "the round after the first", reportStart.Add(ReportInterval))
	worker.stop()

	logged := worker.logs.String()
	got := regexp.MustCompile(`(?m)^\{"time":"[^"]+",`).ReplaceAllString(worker.logs.Lines(`"message":"dispatch embedqueue: `), "{")
	got = regexp.MustCompile(`"oldest_lacking_seconds":\d+`).ReplaceAllString(got, `"oldest_lacking_seconds":AGE`)
	want := `{"severity":"INFO","message":"dispatch embedqueue: search coverage of a kind","kind":"issue","items":2,"current":0,"lacking":2,"failed":0,"oldest_lacking_seconds":AGE,"window_seconds":43200,"over_window":false}
{"severity":"INFO","message":"dispatch embedqueue: search coverage of a kind","kind":"document_block","items":2,"current":2,"lacking":0,"failed":0,"window_seconds":43200,"over_window":false}
{"severity":"ERROR","message":"dispatch embedqueue: search coverage of a kind","kind":"comment_block","items":2,"current":0,"lacking":2,"failed":0,"oldest_lacking_seconds":AGE,"window_seconds":43200,"over_window":true}
{"severity":"ERROR","message":"dispatch embedqueue: search coverage of a kind","kind":"message_block","items":2,"current":0,"lacking":0,"failed":2,"window_seconds":43200,"over_window":false}
{"severity":"INFO","message":"dispatch embedqueue: search coverage of a kind","kind":"ask_part","items":4,"current":4,"lacking":0,"failed":0,"window_seconds":43200,"over_window":false}
{"severity":"INFO","message":"dispatch embedqueue: search coverage reported","items":12,"current":6,"lacking":4,"failed":2,"window_seconds":43200}
`
	if got != want {
		t.Errorf("the round wrote\n%s\nwant\n%s", got, want)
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

func openCoverageBesideKeptCounts(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	stop := headCoverageWorker(t, database, nil)()
	waitForHeadCoverage(t, database)
	stop()
	return database
}

// Once the search upkeep's counts answer, a round asks nothing of the kept counts: no recount of
// them has ended in the first case, and the contract step has dropped their table in the second.
func TestARoundNeedsNoKeptCountsOnceTheUpkeepAnswers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		open func(t *testing.T) *store.Store
	}{
		{"no recount of the kept counts has ended", openCoverageBesideKeptCounts},
		{"the kept counts are dropped", openHeadCoverage},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := row.open(t)
			seedIssue(t, database, "QUILLHID", "QUILLHID-1", "Marrowglass")
			ticks := clocktest.New(reportStart)
			worker := startReport(t, ticks, database, database)
			ticks.AwaitArmedAt(t, "the round after the first", reportStart.Add(ReportInterval))
			worker.stop()
			logged := worker.logs.String()
			if worker.reported() != 1 || linesFound(refusedRule, logged) != 0 || !strings.Contains(logged, `"kind":"issue","items":1,"current":0,"lacking":1,"failed":0,`) {
				t.Errorf("the round wrote\n%s\nwant one whole report whose one issue lacks its vector", logged)
			}
		})
	}
}

type gateReadKey struct{}

type afterGateRead struct {
	once sync.Once
	do   func()
}

func (*afterGateRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "from search_upkeep_state") {
		return context.WithValue(ctx, gateReadKey{}, true)
	}
	return ctx
}

func (a *afterGateRead) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(gateReadKey{}) == true {
		a.once.Do(a.do)
	}
}

// A process of the release before turns the search upkeep off right after a round has read which
// counts answer. The kept counts are empty, as a restore leaves them, and no recount of them has
// ended. The round still reports the counts it chose, and the next one says that no recount has
// ended: neither reports the empty counts as a whole report.
func TestARoundChoosesAndReadsItsCountsInOneSnapshot(t *testing.T) {
	t.Parallel()
	database := openCoverageBesideKeptCounts(t)
	seedIssue(t, database, "QUILLHID", "QUILLHID-1", "Marrowglass")
	mustExec(t, database.Pool, `truncate search_coverage_counts, search_coverage_deltas`)
	registers := &afterGateRead{do: func() {
		if _, err := database.Pool.Exec(context.Background(), `
			insert into server_processes (instance, signing_keys, schema_version, schema_creatable, embedder_identity, file_store, started_at, heartbeat_at, owner_lock_protocol)
			values (gen_random_uuid(), '{older}', 1, 1, '', false, now(), now() + make_interval(secs => $1), $2)`, stagedAhead.Seconds(), store.OwnerLockProtocol); err != nil {
			t.Errorf("register a process of the release before: %v", err)
		}
	}}
	ticks := clocktest.New(reportStart)
	worker := startReport(t, ticks, database, storetest.TracedStore(t, database, registers))
	ticks.AwaitArmedAt(t, "the round after the first", reportStart.Add(ReportInterval))
	first := worker.logs.String()
	if worker.reported() != 1 || linesFound(refusedRule, first) != 0 || !strings.Contains(first, `"kind":"issue","items":1,"current":0,"lacking":1,"failed":0,`) {
		t.Errorf("the round beside the registration wrote\n%s\nwant one whole report whose one issue lacks its vector", first)
	}
	ticks.Advance(ReportInterval)
	ticks.AwaitArmedAt(t, "the round after the second", reportStart.Add(2*ReportInterval))
	second := strings.TrimPrefix(worker.logs.String(), first)
	if linesFound(wholeRule, second) != 0 || linesFound(refusedRule, second) != 1 || !strings.Contains(second, `"cause":"no recount of the counts has ended yet"`) {
		t.Errorf("the round after the registration wrote\n%s\nwant one error that no recount has ended", second)
	}
}

func TestTwoWorkersWriteEachRoundOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	recountCounts(t, database)
	ticks := clocktest.New(reportStart)
	const later = 5 * time.Minute
	first := startReport(t, ticks, database, database)
	ticks.AwaitArmedAt(t, "the first worker's second round", reportStart.Add(ReportInterval))
	ticks.Advance(later)
	second := storetest.SecondProcess(t, database)
	other := startReport(t, ticks, second, second)
	for round := 1; round <= 5; round++ {
		next := reportStart.Add(time.Duration(round) * ReportInterval)
		ticks.AwaitArmedAt(t, "the later worker's next round", next.Add(later))
		if reported := first.reported() + other.reported(); reported != round {
			t.Fatalf("%d rounds are reported whole after %d quarter hours, want one for each:\n%s\n%s", reported, round, first.logs.String(), other.logs.String())
		}
		if lines := first.kindLines() + other.kindLines(); lines != round*len(coverageKinds) {
			t.Fatalf("%d lines of kinds after %d rounds, want %d", lines, round, round*len(coverageKinds))
		}
		ticks.Set(next)
		ticks.AwaitArmedAt(t, "the first worker's next round", next.Add(ReportInterval))
		ticks.Set(next.Add(later))
	}
}

func TestARoundWhoseWorkerStopsWhileItReadsIsLeftToTheNextWorker(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	recountCounts(t, database)
	ticks := clocktest.New(reportStart)
	stalled, release := holdOnlyConnection(t, database)
	defer release()
	holder := startReport(t, ticks, database, stalled)
	ticks.AwaitArmedAt(t, "the holder's round", reportStart.Add(reportTimeout))
	holder.stop()
	ticks.Advance(5 * time.Minute)
	other := startReport(t, ticks, database, database)
	ticks.AwaitArmedAt(t, "the other worker's next round", reportStart.Add(5*time.Minute+ReportInterval))
	if holder.kindLines()+holder.reported()+linesFound(refusedRule, holder.logs.String()) != 0 || other.reported() != 1 {
		t.Errorf("the stopped worker wrote\n%s\nand the other one reported %d rounds, want nothing and 1", holder.logs.String(), other.reported())
	}
}

type refusedLeases struct{ err error }

func (l refusedLeases) Acquire(context.Context) (*pgxpool.Conn, error) { return nil, l.err }

func TestAFailedTakeOfTheReportsLeaseIsLoggedWithoutTheCredentialItNames(t *testing.T) {
	t.Parallel()
	token := "ds" + "p_" + strings.Repeat("NotA_Secret-", 4)[:43]
	ticks := clocktest.New(reportStart)

	worker := startReportOn(t, ticks, refusedLeases{fmt.Errorf("dial with token %s: connection refused", token)}, nil)
	ticks.AwaitArmedAt(t, "the next round", reportStart.Add(ReportInterval))

	logged := worker.logs.String()
	if strings.Contains(logged, token) {
		t.Errorf("the loop logged the token:\n%s", logged)
	}
	if want := `"error":"dial with token [redacted]: connection refused"`; !strings.Contains(logged, want) {
		t.Errorf("the loop did not log the rest of the failure as %s:\n%s", want, logged)
	}
}
