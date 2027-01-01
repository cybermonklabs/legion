package sessionanswers

import (
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

// TestStatementTimings measures the agents' answers read (query) against the three statements it
// replaces on main: the project keys (mainProjectKeysQuery), the read (mainQuery) and the probe of
// the other forms of the session's topic (mainFormsProbeQuery). It measures them on the seeded
// measurement database (benchtime), which DISPATCH_BENCH_DATABASE_URL names. CI never sets that
// variable, so CI never runs a measurement. Where the probe finds an item that mainQuery did not
// list, main sends a fourth statement, which no side here counts.
//
// It is protocol 1: the two sides differ in SQL alone, and one schema runs both, since the schema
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
// For each session, query and mainQuery must answer the same rows, at least one, compared as
// TestTheAnswersReadAnswersMainsRows compares them (requireTheSameAnswerRows); the read is timed
// against the three together (benchtime.Runner.PairSeries); and each statement's shared buffers at
// its top plan node are read under the plan made for its values and under the generic plan, every
// count and both plans are logged, and the read must read fewer than the three together under each
// plan (benchtime.Runner.PairBuffers). Each of these is a subtest, so one that fails leaves the
// rest of the run to log its own numbers.
//
//nolint:paralleltest // its assertion compares two timings. Each pair fails unless the after text's median is below the before text's (benchtime.Pair, PairSeries) or within a bound of it (PairWithin), and a reading taken beside another test's work is that test's reading too.
func TestStatementTimings(t *testing.T) {
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	subjects := runner.Subjects()
	database := storetest.WithTestDeadline(t, benchtime.OpenStore(t, os.Getenv(benchtime.DatabaseURLEnv)))
	rows, err := database.Pool.Query(t.Context(), mainProjectKeysQuery)
	if err != nil {
		t.Fatalf("read the project keys: %v", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the project keys: %v", err)
	}
	for _, session := range subjects.AnswerSessions {
		name := "the answers read for " + session.Name
		mains := []benchtime.Statement{
			{SQL: mainProjectKeysQuery},
			{SQL: mainQuery, Args: mainsArguments(session.Session, subjects.AnswersSince)},
			{SQL: mainFormsProbeQuery, Args: []any{subjectnames.OtherAgentForms(session.Session, projects), subjects.AnswersSince}},
		}
		reads := []benchtime.Statement{{SQL: query, Args: []any{session.Session, subjects.AnswersSince, serverVisibility}}}
		t.Run(name+", its rows", func(t *testing.T) {
			requireTheSameAnswerRows(t, database, session, subjects.AnswersSince)
		})
		runner.PairSeries(t, name, mains, reads)
		t.Run(name+", its top node's buffers", func(t *testing.T) {
			runner.PairBuffers(t, name, mains, reads)
		})
	}
}

// requireTheSameAnswerRows holds query to mainQuery's rows for session since since, compared as
// requireMainsRows compares them over the fixture (sameAnswerRows): the same columns, and the same
// rows in the same order, each column the same bytes the server sent. It stops the test where the
// columns or the number of rows differ. main's read must answer some row, so the comparison holds
// something and the pair beside it times a read that lists items.
func requireTheSameAnswerRows(t *testing.T, database *store.Store, session benchtime.AnswerSession, since time.Time) {
	t.Helper()
	want := readAnswerRows(t, database, mainQuery, session.Session, mainsArguments(session.Session, since))
	got := readAnswerRows(t, database, query, session.Session, []any{session.Session, since, serverVisibility})
	t.Logf("%s, since %s: main's read answers %d rows, and the read %d",
		session, since.Format(time.RFC3339Nano), len(want.raw), len(got.raw))
	if len(want.raw) == 0 {
		t.Errorf("main's read answers no row for %s, so the comparison holds nothing", session)
	}
	if !sameAnswerRows(t, "the read for "+session.String(), got, want) {
		t.FailNow()
	}
}
