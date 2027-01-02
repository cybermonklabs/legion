package githubfacts_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The listener stores a receipt before it publishes the copy. Main stores its one receipt only once the
// broker accepts the copy, so a first receipt with no accepted copy (copy_seq 0) stands where main
// holds nothing: the proxy answers a whole head past it from the record, with no request to GitHub, on
// every poll, as main does. A receipt of an accepted copy that the intake has not applied stands where
// main's receipt stands: the head is short of whole and the polls read GitHub, as main's do (once: the
// proxy keeps the answer for its fresh window).
// Controls: the first receipt is uncovered (ci_receipt_uncovered holds it, so the check selection holds
// its context); the accepted copy's receipt costs a read (the counter sees the read).
// Mutant: the proxy takes a head with any receipt gap as short of whole (githubfacts reads view.Whole();
// the first receipt costs a read; fails).
func TestAPollOfAHeadPastAFirstReceiptMakesNoGitHubCall(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		copySeq int64
		reads   int
	}{
		{"a first receipt with no accepted copy", 0, 0},
		{"control: a receipt of an accepted copy that is not applied", 7, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			cieventstest.New(t, database.Pool).Head(ciRecordRuns()...)
			cieventstest.ServeForTest(t, database.Pool)
			if _, err := database.Pool.Exec(t.Context(), `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id,
					context, attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream, copy_seq)
				values ('acme/web', 1, $1, 'check_run', 3, 'build', 0, 'first-receipt',
					(select coalesce(max(stream_epoch), 700) from ci_event_positions where durable = 'dispatch-ci-copies'),
					5, now(), 1, 'ENVOY_CI_COPIES', $2)`, headSHA, row.copySeq); err != nil {
				t.Fatalf("store the receipt: %v", err)
			}
			var held bool
			if err := database.Pool.QueryRow(t.Context(), `select exists (select from ci_receipt_uncovered where delivery_guid = 'first-receipt')`).Scan(&held); err != nil || !held {
				t.Fatalf("control: the receipt is uncovered %t, %v; want it held", held, err)
			}
			client, fake := newGitHub(t)
			for range 3 {
				want := `{"check_runs":[` + buildRun + `,` + lintRun + `,` + scanRun + `]}`
				if row.reads > 0 {
					want = gitHubCheckRuns
				}
				wantAnswer(t, "the check runs", poll(t, client, database.Pool, checksPath), want)
			}
			wantGitHubReads(t, fake, row.reads, "main stores a receipt only once the broker accepts the copy")
		})
	}
}
