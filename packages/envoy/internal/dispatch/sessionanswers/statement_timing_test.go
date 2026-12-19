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

// TestStatementTimings measures the agents' answers read (query) beside main's (mainQuery) on
// the seeded measurement database (benchtime), which DISPATCH_BENCH_DATABASE_URL names. CI never
// sets that variable, so CI never runs a measurement.
//
// It is protocol 1: the two texts differ in SQL alone, and one schema runs both, since the schema
// keeps events_person_words_with_declines, which main's text reads, beside
// events_person_words_destinations, which the read's generic plan reads. The plan for the read's
// values can read events_person_words_with_declines on the --scale 1 seed's window too, as the
// read before the session's forms did there. The test reads whichever database
// DISPATCH_BENCH_DATABASE_URL names. There is one pair for each of the three sessions benchtime
// binds by the rule the seed's report prints them by (answerswindow.Read): the session with old
// deliveries, and the sessions with the most and the fewest deliveries in the window. Each side is
// bound as its reader binds the read: the session, the start of the seed's answers window, read
// from the database by its one rule, and main's text the session's one old-form topic
// (mainArguments) where the read takes every form of the session's topic, as List binds it
// (readArguments).
//
// For each session, the two texts must answer the same rows, at least one, compared as
// TestTheAnswersReadAnswersMainsRows compares them (requireTheSameAnswerRows); the pair is timed
// and each side's shared buffers at its top plan node are read under the plan made for its values
// and under the generic plan, with every count and both plans of each side logged
// (benchtime.Runner.Report, ReportBuffers), and none of these bounds the read against main's text:
// the read's own bar is its median beside the median the pull request's base logs on the same
// database, which the run's reader compares. The read's generic plan must read the session's events
// in the window through the destinations index (readsTheSessionsWindow), and neither plan may read
// events by a sequential scan (readsNoEventsBySequentialScan). Each of these is a subtest, so one
// that fails leaves the rest of the run to log its own numbers.
func TestStatementTimings(t *testing.T) {
	// Not parallel: its readings are timings, and a reading taken beside another test's work is
	// that test's reading too.
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	subjects := runner.Subjects()
	database := benchtime.OpenStore(t, os.Getenv(benchtime.DatabaseURLEnv))
	for _, session := range subjects.AnswerSessions {
		name := "the answers read for " + session.Name
		reading, err := readArguments(database, session.Session, subjects.AnswersSince)
		if err != nil {
			t.Fatal(err)
		}
		mains := benchtime.Statement{SQL: mainQuery, Args: mainArguments(session.Session, subjects.AnswersSince)}
		reads := benchtime.Statement{SQL: query, Args: reading}
		t.Run(name+", its rows", func(t *testing.T) {
			requireTheSameAnswerRows(t, database, session, subjects.AnswersSince)
		})
		runner.Report(t, name, mains, reads)
		t.Run(name+", its plans", func(t *testing.T) {
			read := runner.ReportBuffers(t, name, runner.ReadBuffers(t, name+": the before text", mains), reads)
			if window := readsTheSessionsWindow(t, read.Generic.Plan, name+" under the generic plan"); window != nil {
				t.Logf("%s under the generic plan reads %v rows through %s on `%s`", name, window.Bitmap.Rows, destinationsIndex, window.Bitmap.IndexCond)
			}
			for _, plan := range read.Plans() {
				readsNoEventsBySequentialScan(t, plan.Plan, name+" under "+plan.Mode)
			}
		})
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
	reading, err := readArguments(database, session.Session, since)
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
