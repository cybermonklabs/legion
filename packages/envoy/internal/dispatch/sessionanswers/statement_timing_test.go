package sessionanswers

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestStatementTimings measures the agents' answers read (query) against main's (mainQuery) on
// the seeded measurement database (benchtime), which DISPATCH_BENCH_DATABASE_URL names. CI never
// sets that variable, so CI never runs a measurement.
//
// It is protocol 1: the two texts differ in SQL alone, and one schema runs both, since the schema
// keeps events_person_words_with_declines, which main's text reads, beside
// events_person_words_destinations, which the read reads on the window of the --scale 1 seed;
// on a smaller seed, whose window holds fewer deliveries (cmd/dispatch-seed's sizes,
// WindowDeliveries), the plan for its values can read events_person_words_with_declines instead.
// The test reads whichever database DISPATCH_BENCH_DATABASE_URL names. There is one pair for each
// of the three sessions benchtime binds by the rule the seed's report prints them by
// (answerswindow.Read): the session with old deliveries, and the sessions with the most and the
// fewest deliveries in the window. Each side is bound as List binds the read: the session, the
// start of the seed's answers window, read from the database by its one rule, and the session's
// topic.
//
// For each session, the two texts must answer the same rows, at least one, compared as
// TestTheAnswersReadAnswersMainsRows compares them (requireTheSameAnswerRows); the pair is timed
// (benchtime.Runner.Pair); and each side's shared buffers at its top plan node are read under the
// plan made for its values and under the generic plan, every count and both plans of each side
// are logged, and the read must read fewer than main's under each plan
// (benchtime.Runner.PairBuffers). The statements List makes where the probe of Dispatch's forms
// finds no item, the read of the project keys (projectKeysQuery), the read of the topic and the
// probe of Dispatch's forms of the session's copy (formsProbeQuery), must stay within the bound of
// the read alone (benchtime.Runner.PairWithin), and the probe must read fewer shared buffers at its
// top node than the read under each plan. Each of these is a subtest, so one that fails leaves the
// rest of the run to log its own numbers.
//
//nolint:paralleltest // its assertion compares two timings. Each pair fails unless the after text's median is below the before text's (benchtime.Pair, PairSeries) or within a bound of it (PairWithin), and a reading taken beside another test's work is that test's reading too.
func TestStatementTimings(t *testing.T) {
	runner := benchtime.Open(t, os.Getenv(benchtime.DatabaseURLEnv))
	subjects := runner.Subjects()
	database := benchtime.OpenStore(t, os.Getenv(benchtime.DatabaseURLEnv))
	for _, session := range subjects.AnswerSessions {
		name := "the answers read for " + session.Name
		arguments := []any{session.Session, subjects.AnswersSince, agentTopic(session.Session)}
		mains := benchtime.Statement{SQL: mainQuery, Args: arguments}
		reads := benchtime.Statement{SQL: queries.of(legacyReader), Args: append(arguments, serverVisibility)}
		forms, err := readDispatchForms(context.Background(), database.Pool, session.Session)
		if err != nil {
			t.Fatal(err)
		}
		probe := benchtime.Statement{SQL: formsProbeQuery, Args: []any{forms, subjects.AnswersSince}}
		t.Run(name+", its rows", func(t *testing.T) {
			requireTheSameAnswerRows(t, database, session, subjects.AnswersSince)
		})
		runner.Pair(t, name, mains, reads)
		t.Run(name+", its top node's buffers", func(t *testing.T) {
			runner.PairBuffers(t, name, mains, reads)
		})
		withForms := name + " with the probe of Dispatch's forms"
		keys := benchtime.Statement{SQL: projectKeysQuery}
		runner.PairWithin(t, withForms, []benchtime.Statement{reads}, []benchtime.Statement{keys, reads, probe})
		t.Run(withForms+", the probe's top node's buffers", func(t *testing.T) {
			runner.PairBuffers(t, withForms, reads, probe)
		})
	}
}

// requireTheSameAnswerRows holds the legacy reader's query to mainQuery's rows for session since
// since, compared as requireMainsRows compares them over the fixture (sameAnswerRows): release 1's
// rule over main's rows, each column the same bytes the server sent but those release 1 sets. It
// stops the test where the columns or the number of rows differ. main's read must answer some row,
// so the comparison holds something and the pair beside it times a read that lists items.
func requireTheSameAnswerRows(t *testing.T, database *store.Store, session benchtime.AnswerSession, since time.Time) {
	t.Helper()
	want := readAnswerRows(t, database, mainQuery, session.Session, since)
	got := readAnswerRows(t, database, queries.of(legacyReader), session.Session, since, serverVisibility)
	t.Logf("%s, since %s: main's read answers %d rows, and the read %d",
		session, since.Format(time.RFC3339Nano), len(want.raw), len(got.raw))
	if len(want.raw) == 0 {
		t.Errorf("main's read answers no row for %s, so the comparison holds nothing", session)
	}
	replies, err := messageReplies(database, want)
	if err != nil {
		t.Fatal(err)
	}
	if !sameAnswerRows(t, "the read for "+session.String(), got, want, replies) {
		t.FailNow()
	}
}
