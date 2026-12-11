package benchtime

import (
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// samplePlan is an EXPLAIN (ANALYZE, BUFFERS) answer as Postgres writes one, with the two time
// lines this package reads indented as they are under a plan node's summary.
const samplePlan = `Index Scan using asks_issue_key on asks a  (cost=0.43..8.45 rows=1 width=16) (actual time=0.021..0.023 rows=2 loops=1)
  Index Cond: (issue_key = 'SEED1-1'::text)
  Buffers: shared hit=4
Planning Time: 0.184 ms
Execution Time: 1.250 ms`

func TestPlanTimeIsPlanningPlusExecution(t *testing.T) {
	took, err := planTime(samplePlan)
	if err != nil {
		t.Fatalf("read the plan's times: %v", err)
	}
	if want := 1434 * time.Microsecond; took != want {
		t.Fatalf("planning plus execution = %v, want %v", took, want)
	}
}

// A series run's time is the sum of its statements' planning and execution, and its plan text
// is each statement's plan in the order the run sent them, each under a line naming its place
// and its own time; a run of one statement is that statement's plan alone, as Pair has always
// logged it.
func TestASeriesRunIsTheSumOfItsStatements(t *testing.T) {
	second := "Result  (cost=0.00..0.01 rows=1 width=4) (actual time=0.001..0.001 rows=1 loops=1)\nPlanning Time: 0.016 ms\nExecution Time: 0.050 ms"
	taken, err := runReading([]string{samplePlan, second})
	if err != nil {
		t.Fatalf("read a run of two statements: %v", err)
	}
	if want := 1500 * time.Microsecond; taken.took != want {
		t.Errorf("the run took %v, want the sum of its statements' times, %v", taken.took, want)
	}
	if want := "statement 1 of 2, planning plus execution 1.434ms:\n" + samplePlan + "\nstatement 2 of 2, planning plus execution 66µs:\n" + second; taken.plan != want {
		t.Errorf("the run's plan text is\n%s\nwant\n%s", taken.plan, want)
	}
	one, err := runReading([]string{samplePlan})
	if err != nil {
		t.Fatalf("read a run of one statement: %v", err)
	}
	if one.took != 1434*time.Microsecond || one.plan != samplePlan {
		t.Errorf("a run of one statement read %v/%q, want 1.434ms and its plan alone", one.took, one.plan)
	}
	if _, err := runReading([]string{samplePlan, "Result\nPlanning Time: 0.016 ms"}); err == nil || !strings.Contains(err.Error(), "statement 2 of 2") {
		t.Errorf("a run whose second plan carries no execution time read %v, want a failure naming statement 2 of 2", err)
	}
}

// PairWithin's bound is the before median times 1.10 plus 0.505 ms. Its absolute term is the
// spread of the block loader at 256 ids against itself, 3.871 ms against 3.366 ms, so a before
// median of 3.366 ms bounds the after median at 4.2076 ms.
func TestPairWithinBoundsTheAfterMedianByATenthAndTheSpread(t *testing.T) {
	if got, want := withinBound(3366*time.Microsecond), 4207600*time.Nanosecond; got != want {
		t.Fatalf("withinBound(3.366ms) = %v, want %v", got, want)
	}
}

// A plan with no time at all is what EXPLAIN without ANALYZE answers, and one with only a
// planning time is what a cancelled run leaves. Either must fail the measurement: a missing time
// read as zero would be the fastest run of the eleven and would decide the median.
func TestPlanTimeRefusesAPlanMissingATime(t *testing.T) {
	for _, plan := range []struct{ name, text string }{
		{"no times", "Seq Scan on issues i  (cost=0.00..18.10 rows=810 width=36)"},
		{"planning alone", "Seq Scan on issues i\nPlanning Time: 0.100 ms"},
		{"execution alone", "Seq Scan on issues i\nExecution Time: 0.100 ms"},
	} {
		t.Run(plan.name, func(t *testing.T) {
			if took, err := planTime(plan.text); err == nil {
				t.Fatalf("read %v from a plan carrying %s", took, plan.name)
			}
		})
	}
}

// The median is a whole reading, so the plan a run prints beside a number is the run that gave
// that number rather than whichever run finished last.
func TestMedianIsTheMiddleReadingWithItsPlan(t *testing.T) {
	readings := []reading{
		{took: 5 * time.Millisecond, plan: "fifth"},
		{took: 1 * time.Millisecond, plan: "first"},
		{took: 3 * time.Millisecond, plan: "third"},
		{took: 2 * time.Millisecond, plan: "second"},
		{took: 4 * time.Millisecond, plan: "fourth"},
	}
	middle := median(readings)
	if middle.took != 3*time.Millisecond || middle.plan != "third" {
		t.Fatalf("the median reading is %v/%q, want 3ms/\"third\"", middle.took, middle.plan)
	}
	if readings[0].plan != "fifth" {
		t.Fatalf("median reordered its caller's readings: %q leads them", readings[0].plan)
	}
}

// The runs the median is taken over are eleven: runs 2 to 12, the first left out.
func TestElevenRunsDecideTheMedian(t *testing.T) {
	if counted := runs - discarded; counted != 11 {
		t.Fatalf("%d runs decide the median, want 11", counted)
	}
}

// Every statement-timing test is gated on this one variable, and no other variable turns a
// measurement on: a CI job that sets none runs none.
func TestTheGateIsTheBenchDatabaseURL(t *testing.T) {
	if !strings.HasPrefix(DatabaseURLEnv, "DISPATCH_BENCH_") {
		t.Fatalf("the gate is %q, which is not the bench database variable CI leaves unset", DatabaseURLEnv)
	}
}

// A service level's timing row runs only where TimingEnv is set: unset, the gate skips the row,
// and set, it lets the row run.
func TestTheTimingGateSkipsUnlessTheTimingVariableIsSet(t *testing.T) {
	if !strings.HasPrefix(TimingEnv, "DISPATCH_BENCH_") {
		t.Fatalf("the timing gate is %q, which is not a bench variable CI leaves unset", TimingEnv)
	}
	ran, skipped := map[string]bool{}, map[string]bool{}
	for _, value := range []string{"", "1"} {
		t.Run(fmt.Sprintf("%s=%q", TimingEnv, value), func(t *testing.T) {
			defer func() { skipped[value] = t.Skipped() }()
			Timing(t, value)
			ran[value] = true
		})
	}
	if ran[""] || !skipped[""] || !ran["1"] || skipped["1"] {
		t.Fatalf("the timing gate, unset, ran the row: %t, skipped it: %t; set, ran it: %t, skipped it: %t; want it skipped unset and run set",
			ran[""], skipped[""], ran["1"], skipped["1"])
	}
}

// A row's twin in the timing lane runs only where TimingEnv is set, and runs the row on the clock:
// unset, TimedRow skips it, and set, it runs the row with OnTheClock.
func TestATimedRowRunsOnTheClockOnlyWhereTheTimingVariableIsSet(t *testing.T) {
	ran, skipped := map[string]Lane{}, map[string]bool{}
	for _, value := range []string{"", "1"} {
		t.Run(fmt.Sprintf("%s=%q", TimingEnv, value), func(t *testing.T) {
			defer func() { skipped[value] = t.Skipped() }()
			TimedRow(t, value, func(_ *testing.T, lane Lane) { ran[value] = lane })
		})
	}
	if _, unset := ran[""]; unset || !skipped[""] || skipped["1"] || ran["1"] != OnTheClock {
		t.Fatalf("the timed row's lanes by the timing variable: %v, skipped: %v; want the row skipped unset and run on the clock (%v) only where it is set",
			ran, skipped, OnTheClock)
	}
}

// missedFigureChildEnv names the lane a child run of TestAFigureTheRowMissesFailsOnlyItsTimedTwin
// runs its scene in: set, the test runs that one row instead of starting children.
const missedFigureChildEnv = "BENCHTIME_TEST_MISSED_FIGURE_ROW"

// The two rows of missedFigure's scene a child run makes, by the value of missedFigureChildEnv.
const (
	everyRunRow = "every run"
	timedTwin   = "timed twin"
)

// missedFigure is a scene whose reading misses the figure it is held to. The reading is planted at
// twice the figure rather than read off a clock, so the row's verdict turns on its lane alone:
// every run logs it, and only on the clock (OnTheClock) is it held to the figure.
func missedFigure(t *testing.T, lane Lane) {
	const figure, reading = time.Second, 2 * time.Second
	t.Logf("the planted reading is %v against a figure of %v", reading, figure)
	if lane == OnTheClock && reading > figure {
		t.Errorf("the planted reading is %v, past its figure of %v", reading, figure)
	}
}

// A figure the row misses fails the row's twin in the timing lane alone. The row every run makes
// passes whether TimingEnv is unset or set; its twin (TimedRow) skips while TimingEnv is unset and
// fails on the figure once it is set. Each run is a child: the test binary again, running this one
// test in the row missedFigureChildEnv names with TimingEnv as the run sets it, so go test's own
// verdict on the child is the row's, and the twin's failure does not fail this test.
func TestAFigureTheRowMissesFailsOnlyItsTimedTwin(t *testing.T) {
	switch os.Getenv(missedFigureChildEnv) {
	case everyRunRow:
		missedFigure(t, EveryRun)
		return
	case timedTwin:
		TimedRow(t, os.Getenv(TimingEnv), missedFigure)
		return
	}
	name := t.Name()
	environment := slices.DeleteFunc(os.Environ(), func(variable string) bool {
		return strings.HasPrefix(variable, TimingEnv+"=") || strings.HasPrefix(variable, missedFigureChildEnv+"=")
	})
	for _, run := range []struct {
		row, timing, verdict string
	}{
		{everyRunRow, "", "PASS"},
		{everyRunRow, "1", "PASS"},
		{timedTwin, "", "SKIP"},
		{timedTwin, "1", "FAIL"},
	} {
		t.Run(fmt.Sprintf("%s, %s=%q", run.row, TimingEnv, run.timing), func(t *testing.T) {
			child := exec.Command(os.Args[0], "-test.run=^"+name+"$", "-test.count=1", "-test.v")
			child.Env = append(slices.Clone(environment), missedFigureChildEnv+"="+run.row)
			if run.timing != "" {
				child.Env = append(child.Env, TimingEnv+"="+run.timing)
			}
			output, err := child.CombinedOutput()
			ended := strings.Contains(string(output), "--- "+run.verdict+": "+name+" (")
			if !ended || (err != nil) != (run.verdict == "FAIL") {
				t.Fatalf("the %s row with %s=%q exited %v, want go test's %s of %s:\n%s", run.row, TimingEnv, run.timing, err, run.verdict, name, output)
			}
			if run.verdict == "FAIL" && !strings.Contains(string(output), "past its figure") {
				t.Fatalf("the %s row with %s=%q failed on something other than its figure:\n%s", run.row, TimingEnv, run.timing, output)
			}
		})
	}
}

// The generic plan's EXECUTE takes each argument as a literal of the type the statement is
// prepared with, so the generic plan is read for the values the plan for its values binds: a quote
// in a string is doubled, an array keeps its order and may be empty, a time keeps its
// microseconds, in UTC, and a time that is nil is null of the type a time takes. A value of any
// other type is refused rather than written as a guess.
func TestTheGenericPlanBindsTheArgumentsAsLiterals(t *testing.T) {
	at := time.Date(2026, 12, 29, 1, 2, 3, 456789000, time.FixedZone("", 3600))
	for _, want := range []struct {
		argument         any
		parameter, value string
	}{
		{"it's", "text", `'it''s'`},
		{[]string{"SEED1-1", "o'clock"}, "text[]", `array['SEED1-1', 'o''clock']::text[]`},
		{[]string{}, "text[]", `array[]::text[]`},
		{at, "timestamptz", `'2026-12-29T00:02:03.456789Z'::timestamptz`},
		{&at, "timestamptz", `'2026-12-29T00:02:03.456789Z'::timestamptz`},
		{(*time.Time)(nil), "timestamptz", `null::timestamptz`},
		{true, "boolean", `true`},
		{false, "boolean", `false`},
		{[]int16{0, 3}, "smallint[]", `array[0, 3]::smallint[]`},
		{[]int16{}, "smallint[]", `array[]::smallint[]`},
	} {
		parameter, value, err := sqlLiteral(want.argument)
		if err != nil || parameter != want.parameter || value != want.value {
			t.Errorf("sqlLiteral(%#v) = %q, %q, %v, want %q, %q", want.argument, parameter, value, err, want.parameter, want.value)
		}
	}
	if _, _, err := sqlLiteral(42); err == nil {
		t.Error("sqlLiteral(42) answers a literal, want a refusal of an int")
	}
}

// sampleExplainJSON is an EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) answer as Postgres writes one,
// cut to the fields this package reads: a top Sort node over an index scan, whose buffers and rows
// differ, so a reading of the wrong node shows.
const sampleExplainJSON = `[
  {
    "Plan": {
      "Node Type": "Sort",
      "Actual Rows": 12.00,
      "Actual Loops": 1,
      "Shared Hit Blocks": 7,
      "Shared Read Blocks": 3,
      "Plans": [
        {
          "Node Type": "Index Scan",
          "Parent Relationship": "Outer",
          "Relation Name": "events",
          "Index Name": "events_issue_ask_turns",
          "Actual Rows": 5.00,
          "Actual Loops": 1,
          "Index Cond": "(issue_key = ANY ('{A-1}'::text[]))",
          "Shared Hit Blocks": 6,
          "Shared Read Blocks": 2
        }
      ]
    },
    "Planning Time": 0.181,
    "Execution Time": 1.250
  }
]`

// A plan's reading is its top node's: the node's shared buffers, hit and read, the rows it answered
// and the plan's planning and execution times, each its own. A child's buffers or rows read instead
// would be a statement's part and not its answer.
func TestAPlanReadingCarriesTheTopNodesBuffersRowsAndExecutionTime(t *testing.T) {
	reading := planBuffersOf(t, "readAskTurns", planForValues, []byte(sampleExplainJSON))
	if reading.Hit != 7 || reading.Read != 3 || reading.Shared() != 10 {
		t.Errorf("the top node's buffers are %d hit and %d read (%d shared), want 7 hit and 3 read (10 shared)", reading.Hit, reading.Read, reading.Shared())
	}
	if reading.Rows != 12 {
		t.Errorf("the top node's rows are %d, want 12", reading.Rows)
	}
	if want := 181 * time.Microsecond; reading.Planning != want {
		t.Errorf("the planning time is %v, want %v", reading.Planning, want)
	}
	if want := 1250 * time.Microsecond; reading.Execution != want {
		t.Errorf("the execution time is %v, want %v", reading.Execution, want)
	}
	if reading.Mode != planForValues {
		t.Errorf("the reading is of %q, want %q", reading.Mode, planForValues)
	}
}

// An explain answer with no execution time is what EXPLAIN without ANALYZE answers, and a reading
// of it must be refused for the reason a plan with no time is (TestPlanTimeRefusesAPlanMissingATime):
// a missing time read as zero would be the fastest there is.
func TestAnExplainAnswerWithNoExecutionTimeIsRefused(t *testing.T) {
	withoutExecution := strings.Replace(sampleExplainJSON, `,
    "Execution Time": 1.250`, "", 1)
	if withoutExecution == sampleExplainJSON {
		t.Fatal("the sample still carries its Execution Time, so the refusal below proves nothing")
	}
	for _, answer := range []struct{ name, text string }{
		{"no execution time", withoutExecution},
		{"no plan", `[]`},
		{"not json", `Seq Scan on events`},
	} {
		t.Run(answer.name, func(t *testing.T) {
			if took, err := executionTime([]byte(answer.text)); err == nil {
				t.Fatalf("read an execution time of %v from an answer carrying %s", took, answer.name)
			}
		})
	}
	if took, err := executionTime([]byte(sampleExplainJSON)); err != nil || took != 1250*time.Microsecond {
		t.Fatalf("the sample's execution time is %v, %v, want 1.25ms", took, err)
	}
}

// An explain answer with no planning time is what EXPLAIN (ANALYZE, SUMMARY off) answers, and a
// reading of it must be refused for the reason one with no execution time is
// (TestAnExplainAnswerWithNoExecutionTimeIsRefused): a missing time read as zero would be the
// fastest there is, and a statement planned on every call pays its planning time on every call.
func TestAnExplainAnswerWithNoPlanningTimeIsRefused(t *testing.T) {
	withoutPlanning := strings.Replace(sampleExplainJSON, `
    "Planning Time": 0.181,`, "", 1)
	if withoutPlanning == sampleExplainJSON {
		t.Fatal("the sample still carries its Planning Time, so the refusal below proves nothing")
	}
	for _, answer := range []struct{ name, text string }{
		{"no planning time", withoutPlanning},
		{"a planning time of null", strings.Replace(sampleExplainJSON, `"Planning Time": 0.181`, `"Planning Time": null`, 1)},
		{"no plan", `[]`},
		{"not json", `Seq Scan on events`},
	} {
		t.Run(answer.name, func(t *testing.T) {
			if took, err := planningTime([]byte(answer.text)); err == nil {
				t.Fatalf("read a planning time of %v from an answer carrying %s", took, answer.name)
			}
		})
	}
	if took, err := planningTime([]byte(sampleExplainJSON)); err != nil || took != 181*time.Microsecond {
		t.Fatalf("the sample's planning time is %v, %v, want 181µs", took, err)
	}
}
