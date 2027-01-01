package sessionanswers

import (
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestStatementTimings measures the agents' answers read (queries) against main's (mainQuery) on
// the seeded measurement database (benchtime), which DISPATCH_BENCH_DATABASE_URL names. CI never
// sets that variable, so CI never runs a measurement.
//
// It is protocol 1: the two texts differ in SQL alone, and one schema runs both, since the schema
// keeps events_person_words_destinations and events_person_words_with_declines, which main's text
// reads, beside event_recipients_session, which the read reads, and the seed writes the rows of
// event_recipients beside its deliveries (cmd/dispatch-seed's writeDeliveries), as the catch-up
// pass writes those of the events a build before it published. The test reads whichever database
// DISPATCH_BENCH_DATABASE_URL names. There is one pair for each of the three sessions benchtime
// binds by the rule the seed's report prints them by (answerswindow.Read): the session with old
// deliveries, and the sessions with the most and the fewest deliveries in the window. Each side is
// bound as its List binds the read: the session, the start of the seed's answers window, read
// from the database by its one rule, and a viewer that reads every project, and for main's text
// the session's topic too (mainsArguments).
//
// For each session, the two texts must answer the same rows, at least one, compared as
// TestTheAnswersReadAnswersMainsRows compares them (requireTheSameAnswerRows); the pair is timed
// (benchtime.Runner.Pair); and each side's shared buffers at its top plan node are read under the
// plan made for its values and under the generic plan, every count and both plans of each side
// are logged, and the read must read fewer than main's under each plan
// (benchtime.Runner.PairBuffers). Each of these is a subtest, so one that fails leaves the rest of
// the run to log its own numbers.
//
//nolint:paralleltest // its assertion compares two timings. Each pair fails unless the after text's median is below the before text's (benchtime.Pair, PairSeries) or within a bound of it (PairWithin), and a reading taken beside another test's work is that test's reading too.
func TestStatementTimings(t *testing.T) {
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	subjects := runner.Subjects()
	database := storetest.WithTestDeadline(t, benchtime.OpenStore(t, os.Getenv(benchtime.DatabaseURLEnv)))
	for _, session := range subjects.AnswerSessions {
		name := "the answers read for " + session.Name
		mains := benchtime.Statement{SQL: mainQuery, Args: mainsArguments(session.Session, subjects.AnswersSince)}
		reads := benchtime.Statement{SQL: queries.of(legacyReader), Args: []any{session.Session, subjects.AnswersSince, serverVisibility}}
		t.Run(name+", its rows", func(t *testing.T) {
			requireTheSameAnswerRows(t, database, session, subjects.AnswersSince)
		})
		runner.Pair(t, name, mains, reads)
		t.Run(name+", its top node's buffers", func(t *testing.T) {
			runner.PairBuffers(t, name, mains, reads)
		})
	}
}

func requireTheSameAnswerRows(t *testing.T, database *store.Store, session benchtime.AnswerSession, since time.Time) {
	t.Helper()
	want := readAnswerRows(t, database, mainQuery, session.Session, mainsArguments(session.Session, since))
	got := readAnswerRows(t, database, queries.of(legacyReader), session.Session, []any{session.Session, since, serverVisibility})
	t.Logf("%s, since %s: main's read answers %d rows, and the read %d",
		session, since.Format(time.RFC3339Nano), len(want.raw), len(got.raw))
	if len(want.raw) == 0 {
		t.Errorf("main's read answers no row for %s, so the comparison holds nothing", session)
	}
	shapes, err := messageShapes(database, want)
	if err != nil {
		t.Fatal(err)
	}
	if !sameAnswerRows(t, "the read for "+session.String(), session.Session, got, want, shapes) {
		t.FailNow()
	}
}
