package sessionanswers

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// TestStatementTimings measures the agents' answers read (query) against the base's text of it
// (baseQuery), and beside main's (mainQuery), on the seeded measurement database (benchtime), which
// DISPATCH_BENCH_DATABASE_URL names. CI never sets that variable, so CI never runs a measurement.
//
// It is protocol 1: the texts differ in SQL alone, and one schema runs them all, since the schema
// keeps events_person_words_with_declines, which main's text reads, beside
// events_person_words_destinations, which the read's generic plan reads. The plan for the read's
// values can read events_person_words_with_declines on the --scale 1 seed's window, as the base's
// text does there. On a smaller seed, whose window holds fewer deliveries (cmd/dispatch-seed's
// sizes, WindowDeliveries), the generic plan reads that index too and the plan subtests fail, so
// the measurement's seed is --scale 1. The test reads whichever database DISPATCH_BENCH_DATABASE_URL
// names. There is
// one pair for each of the three sessions benchtime binds by the rule the seed's report prints
// them by (answerswindow.Read): the session with old deliveries, and the sessions with the most and
// the fewest deliveries in the window. Each side is bound as its reader binds it: the session, the
// start of the seed's answers window, read from the database by its one rule, and the session's
// one old-form topic for the base's and main's texts (mainArguments), where the read takes every
// form of the session's topic, as List binds it (readArguments); the base's text and the read,
// which gate each item by what the caller may read, also take the server's visibility
// (serverVisibility), which reads every project.
//
// For each session, the read and main's text must answer the same rows, at least one, compared as
// TestTheAnswersReadAnswersMainsRows compares them (requireTheSameAnswerRows); the read's median
// must be at most the base's text's median times 1.10 plus 0.505 ms (benchtime.Runner.PairWithin),
// so reading every form costs the read no more than that; the read is timed beside main's text and
// each side's shared buffers at its top plan node are read under the plan made for its values and
// under the generic plan, with every count and both plans logged (benchtime.Runner.Report,
// ReportBuffers), and of these only the generic plan is bounded: the read's must read fewer
// buffers than main's text's, as PairBuffers holds a pair (readsFewerGenericBuffers); and, under
// the planner's default settings, the read's generic plan must read the session's events in the
// window through the destinations index (readsTheSessionsWindow), and neither plan may read events
// by a sequential scan (readsNoEventsBySequentialScan). Each of these is a subtest, so one that
// fails leaves the rest of the run to log its own numbers.
//
//nolint:paralleltest // its assertion compares two timings. Each pair fails unless the after text's median is below the before text's (benchtime.Pair, PairSeries) or within a bound of it (PairWithin), and a reading taken beside another test's work is that test's reading too.
func TestStatementTimings(t *testing.T) {
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	subjects := runner.Subjects()
	database := benchtime.OpenStore(t, os.Getenv(benchtime.DatabaseURLEnv))
	for _, session := range subjects.AnswerSessions {
		name := "the answers read for " + session.Name
		reading, err := readArguments(database, session.Session, subjects.AnswersSince, serverVisibility)
		if err != nil {
			t.Fatal(err)
		}
		bases := benchtime.Statement{SQL: baseQuery, Args: append(mainArguments(session.Session, subjects.AnswersSince), serverVisibility)}
		mains := benchtime.Statement{SQL: mainQuery, Args: mainArguments(session.Session, subjects.AnswersSince)}
		reads := benchtime.Statement{SQL: query, Args: reading}
		t.Run(name+", its rows", func(t *testing.T) {
			requireTheSameAnswerRows(t, database, session, subjects.AnswersSince)
		})
		runner.PairWithin(t, name+" against the base's text", []benchtime.Statement{bases}, []benchtime.Statement{reads})
		runner.Report(t, name+" beside main's text", mains, reads)
		t.Run(name+", its plans", func(t *testing.T) {
			mainsBuffers := runner.ReadBuffers(t, name+": the before text", mains)
			read := runner.ReportBuffers(t, name, mainsBuffers, reads)
			readsFewerGenericBuffers(t, name, mainsBuffers, read)
			if window := readsTheSessionsWindow(t, read.Generic.Plan, name+" under the generic plan"); window != nil {
				t.Logf("%s under the generic plan reads %v rows through %s on `%s`", name, window.Bitmap.Rows, destinationsIndex, window.Bitmap.IndexCond)
			}
			for _, plan := range read.Plans() {
				readsNoEventsBySequentialScan(t, plan.Plan, name+" under "+plan.Mode)
			}
		})
	}
}

// readsFewerGenericBuffers fails t, as PairBuffers fails a pair, unless the read's generic plan
// reads fewer shared buffers at its top node than main's text's generic plan: the plan a prepared
// statement settles on after its fifth run, which the forms must not make read more of events than
// main's text did.
func readsFewerGenericBuffers(t *testing.T, name string, mains, read benchtime.Buffers) {
	t.Helper()
	if read.Generic.Shared() >= mains.Generic.Shared() {
		t.Errorf("%s: under %s the read's top node reads %d shared buffers, not fewer than main's text's %d",
			name, read.Generic.Mode, read.Generic.Shared(), mains.Generic.Shared())
	}
}

// readsNoEventsBySequentialScan fails t where plan reads events by a sequential scan, which reads
// every event of every session.
func readsNoEventsBySequentialScan(t *testing.T, plan json.RawMessage, subject string) {
	t.Helper()
	for _, node := range explaintest.Nodes(t, plan) {
		if node.Relation == "events" && node.Type == "Seq Scan" {
			t.Errorf("%s reads events by %s:\n%s", subject, node, plan)
		}
	}
}

// requireTheSameAnswerRows holds query to mainQuery's rows for session since since, compared as
// requireMainsRows compares them over the fixture (sameAnswerRows): the same columns, and the same
// rows in the same order, each column the same bytes the server sent. It stops the test where the
// columns or the number of rows differ. main's read must answer some row, so the comparison holds
// something and the pair beside it times a read that lists items.
func requireTheSameAnswerRows(t *testing.T, database *store.Store, session benchtime.AnswerSession, since time.Time) {
	t.Helper()
	want := readAnswerRows(t, database, mainQuery, mainArguments(session.Session, since))
	reading, err := readArguments(database, session.Session, since, serverVisibility)
	if err != nil {
		t.Fatal(err)
	}
	got := readAnswerRows(t, database, query, reading)
	t.Logf("%s, since %s: main's read answers %d rows, and the read %d",
		session, since.Format(time.RFC3339Nano), len(want.raw), len(got.raw))
	if len(want.raw) == 0 {
		t.Errorf("main's read answers no row for %s, so the comparison holds nothing", session)
	}
	if !sameAnswerRows(t, "the read for "+session.String(), got, want) {
		t.FailNow()
	}
}
