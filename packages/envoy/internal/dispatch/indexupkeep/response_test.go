package indexupkeep

import (
	"errors"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestALostConnectionIsLeftToALaterPassUntilTheInstancesStartReads (cf-rebuild i): a statement
// whose connection a restart of the instance ended is a restart where the instance's start
// changed and a termination where it did not; where the start cannot be read, as while the
// instance is still restarting, the process decides nothing, and a later pass decides the start it
// left from the record and the instance's start. A statement that answered keeps its own outcome
// whatever the start read would say.
func TestALostConnectionIsLeftToALaterPassUntilTheInstancesStartReads(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 17, 17, 0, 0, 0, time.UTC)
	restarted := started.Add(time.Minute)
	terminating := &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}
	unreadable := func() (time.Time, error) { return time.Time{}, errors.New("the instance is restarting") }
	for _, row := range []struct {
		name      string
		err       error
		closed    bool
		readStart func() (time.Time, error)
		decided   bool
		outcome   Outcome
	}{
		{"a restart read as one", terminating, true, func() (time.Time, error) { return restarted, nil }, true, OutcomeRestart},
		{"a termination read as one", terminating, true, func() (time.Time, error) { return started, nil }, true, OutcomeTerminated},
		{"a lost connection read as a restart", io.ErrUnexpectedEOF, true, func() (time.Time, error) { return restarted, nil }, true, OutcomeRestart},
		{"a start that cannot be read leaves the end undecided", terminating, true, unreadable, false, ""},
		{"a lost connection with no start read leaves the end undecided", io.ErrUnexpectedEOF, true, unreadable, false, ""},
		{"an answered cancel needs no start", &pgconn.PgError{Code: "57014"}, false, unreadable, true, OutcomeCancelled},
		{"a completion needs no start", nil, false, unreadable, true, OutcomeCompleted},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			evidence, decided := responseEvidence(StatementRebuild, row.err, row.closed, started, row.readStart)
			if decided != row.decided {
				t.Fatalf("decided = %v, want %v (evidence %+v)", decided, row.decided, evidence)
			}
			if decided && Classify(evidence) != row.outcome {
				t.Fatalf("Classify = %q, want %q (evidence %+v)", Classify(evidence), row.outcome, evidence)
			}
		})
	}
}
