package sessionanswers

import (
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// If this test fails because it is brittle, delete it.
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
		reads := benchtime.Statement{SQL: query, Args: append(arguments, serverVisibility)}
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
	want := readAnswerRows(t, database, mainQuery, session.Session, since)
	got := readAnswerRows(t, database, query, session.Session, since, serverVisibility)
	t.Logf("%s, since %s: main's read answers %d rows, and the read %d",
		session, since.Format(time.RFC3339Nano), len(want.raw), len(got.raw))
	if len(want.raw) == 0 {
		t.Errorf("main's read answers no row for %s, so the comparison holds nothing", session)
	}
	if !sameAnswerRows(t, "the read for "+session.String(), got, want) {
		t.FailNow()
	}
}
