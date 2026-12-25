package sessionanswers

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Both texts run against the same schema, which keeps the time-only index used by main
// alongside the destination-and-time index.
//
//nolint:paralleltest // concurrent work on the measurement server would change the timings
func TestStatementTimings(t *testing.T) {
	database := openAnswersMeasurement(t)
	runner := benchtime.OpenUnbound(t, database.Pool.Config().ConnString())
	since, sessions := runner.AnswerSubjects(t)
	for _, session := range sessions {
		name := "the answers read for " + session.Name
		arguments := []any{session.Session, since, agentTopic(session.Session)}
		mains := benchtime.Statement{SQL: mainQuery, Args: arguments}
		reads := benchtime.Statement{SQL: query, Args: append(arguments, serverVisibility)}
		t.Run(name+", its rows", func(t *testing.T) {
			requireTheSameAnswerRows(t, database, session, since)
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
