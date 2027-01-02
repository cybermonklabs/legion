package githubfacts_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The listener stores a receipt before it publishes the copy; main publishes its one receipt after the
// broker accepts the copy. So a first receipt alone (copy_seq 0) holds nothing, at any age: the proxy
// answers the whole head from the record, with no request to GitHub, on every poll, as main does with
// no receipt. A receipt of an accepted copy that the intake has not applied holds the head, as main's
// receipt does, and the polls read GitHub (once: the proxy keeps the answer for its fresh window).
// Controls: the accepted copy's receipt is uncovered and costs a read (the hold and the counter see it).
// Mutants: the view holds a first receipt (the first receipt costs a read; fails); a receipt of an
// accepted copy holds nothing (the control reads nothing; fails).
func TestAPollOfAHeadAtAFirstReceiptAloneMakesNoGitHubCall(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		copySeq int64
		held    bool
		reads   int
	}{
		{"a first receipt, just stored", 0, false, 0},
		{"control: a receipt of an accepted copy that is not applied", 7, true, 1},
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
			if err := database.Pool.QueryRow(t.Context(), `select exists (select from ci_receipt_uncovered where delivery_guid = 'first-receipt')`).Scan(&held); err != nil || held != row.held {
				t.Fatalf("the receipt is uncovered %t, %v; want %t", held, err, row.held)
			}
			client, fake := newGitHub(t)
			for range 3 {
				want := `{"check_runs":[` + buildRun + `,` + lintRun + `,` + scanRun + `]}`
				if row.reads > 0 {
					want = gitHubCheckRuns
				}
				wantAnswer(t, "the check runs", poll(t, client, database.Pool, checksPath), want)
			}
			wantGitHubReads(t, fake, row.reads, "only a receipt of an accepted copy holds the head, as main's receipt does")
		})
	}
}
