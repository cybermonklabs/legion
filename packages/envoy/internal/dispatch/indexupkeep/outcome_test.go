package indexupkeep

import (
	"context"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// TestEachEndIsClassifiedByTheFirstMatchingRow holds Classify to the Design's table "How a rebuild
// or a cleanup vacuum ends", one row of evidence for each of its rows and each statement, and to
// the rows added beside it: a 53100 from a rebuild with workers is a refused shared-memory segment,
// not a failure, and from a serial rebuild a failure; a cycle's cleanup that no process saw end, on
// an unchanged instance with no backend holding the key, is completed where its table's
// vacuum_count advanced by more than the freeze's own count of its vacuums, and unknown where the
// two advanced alike (a freeze vacuumed the table after the cleanup died) or neither did; a
// statement timeout, which CleanupVacuum alone sets, is a failure while another 57014 is a cancel;
// and the end of the caller's context, which cancels the statement, is a cancel too. A
// cleanup_vacuum takes the cleanup's rows but the found completion, since it does not outlive its
// call.
func TestEachEndIsClassifiedByTheFirstMatchingRow(t *testing.T) {
	t.Parallel()
	pgErr := func(code, message string) error {
		return fmt.Errorf("migration reindex: %w", &pgconn.PgError{Code: code, Message: message})
	}
	cancelled := pgErr("57014", "canceling statement due to user request")
	timedOut := pgErr("57014", "canceling statement due to statement timeout")
	terminated := pgErr("57P01", "terminating connection due to administrator command")
	lost := fmt.Errorf("read the response: %w", io.ErrUnexpectedEOF)
	refusedSegment := pgErr("53100", `could not resize shared memory segment "/PostgreSQL.1" to 47244640256 bytes: No space left on device`)
	failed := pgErr("XX000", "something broke")

	type row struct {
		evidence Evidence
		rebuild  Outcome
		cleanup  Outcome
		call     Outcome
	}
	for name, r := range map[string]row{
		"a backend holds the key": {Evidence{KeyHeld: true}, OutcomeRunning, OutcomeRunning, OutcomeRunning},
		"a backend holds the key, whatever else the record says": {Evidence{KeyHeld: true, InstanceStartChanged: true, OIDChanged: true, OwnVacuumCounted: true},
			OutcomeRunning, OutcomeRunning, OutcomeRunning},
		"response: success":                                {Evidence{Responded: true}, OutcomeCompleted, OutcomeCompleted, OutcomeCompleted},
		"response: a statement timeout":                    {Evidence{Responded: true, Err: timedOut, StatementTimeout: true}, OutcomeFailure, OutcomeFailure, OutcomeFailure},
		"response: a statement timeout read from its text": {Evidence{Responded: true, Err: timedOut}, OutcomeFailure, OutcomeFailure, OutcomeFailure},
		"response: 57014":                                  {Evidence{Responded: true, Err: cancelled}, OutcomeCancelled, OutcomeCancelled, OutcomeCancelled},
		"response: the caller's context ended":             {Evidence{Responded: true, Err: fmt.Errorf("vacuum: %w", context.Canceled)}, OutcomeCancelled, OutcomeCancelled, OutcomeCancelled},
		"response: 57P01 on a restarted instance":          {Evidence{Responded: true, Err: terminated, InstanceStartChanged: true}, OutcomeRestart, OutcomeRestart, OutcomeRestart},
		"response: 57P01":                                  {Evidence{Responded: true, Err: terminated}, OutcomeTerminated, OutcomeTerminated, OutcomeTerminated},
		"response: a lost connection on a restarted instance": {Evidence{Responded: true, Err: lost, InstanceStartChanged: true},
			OutcomeRestart, OutcomeRestart, OutcomeRestart},
		"response: a lost connection": {Evidence{Responded: true, Err: lost}, OutcomeTerminated, OutcomeTerminated, OutcomeTerminated},
		"response: 53100 with workers": {Evidence{Responded: true, Err: refusedSegment, Parallel: true},
			OutcomeSharedMemoryRefused, OutcomeFailure, OutcomeFailure},
		"response: 53100 with no worker": {Evidence{Responded: true, Err: refusedSegment}, OutcomeFailure, OutcomeFailure, OutcomeFailure},
		"response: any other error":      {Evidence{Responded: true, Err: failed}, OutcomeFailure, OutcomeFailure, OutcomeFailure},
		"no response, the instance restarted": {Evidence{InstanceStartChanged: true, OIDChanged: true, OwnVacuumCounted: true},
			OutcomeRestart, OutcomeRestart, OutcomeRestart},
		"no response, the index's OID changed":           {Evidence{OIDChanged: true}, OutcomeCompletedFound, OutcomeUnknown, OutcomeUnknown},
		"no response, the cleanup's own vacuum counted":  {Evidence{OwnVacuumCounted: true}, OutcomeUnfinished, OutcomeCompletedFound, OutcomeUnknown},
		"no response, the advances equal or none at all": {Evidence{}, OutcomeUnfinished, OutcomeUnknown, OutcomeUnknown},
	} {
		for statement, want := range map[Statement]Outcome{StatementRebuild: r.rebuild, StatementCleanup: r.cleanup, StatementCleanupVacuum: r.call} {
			evidence := r.evidence
			evidence.Statement = statement
			if got := Classify(evidence); got != want {
				t.Errorf("%s, %s: Classify = %q, want %q", name, statement, got, want)
			}
		}
	}
	if errors.Is(cancelled, context.Canceled) {
		t.Fatal("control: the server's 57014 must not read as the context's own end")
	}
}
