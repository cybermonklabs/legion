package githubfacts_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The listener stores a receipt before it publishes the copy, and within 11 seconds the receipt of the
// accepted copy or a withdrawal. In its first minute in the record a first receipt with no accepted
// copy (copy_seq 0) holds the head as main's receipt holds it at the same position of the receipt
// stream: the head is short of whole and the polls read GitHub, as main's do (once: the proxy keeps the
// answer for its fresh window). After that minute its listener is known to have ended between its two
// receipts, where main stores no receipt, so the proxy answers the whole head past it from the record,
// with no request to GitHub, on every poll, as main does. A receipt of an accepted copy that the intake
// has not applied holds at any age, as main's receipt does.
// Controls: each receipt is uncovered (ci_receipt_uncovered holds it, so the check selection holds its
// context); the accepted copy's receipt costs a read (the counter sees the read).
// Mutants: the proxy holds at a first receipt at any age (the stuck receipt costs a read; fails); the
// proxy holds at no first receipt (no read in its first minute; fails); a receipt of an accepted copy
// ends its hold after a minute (no read for the old one; fails).
func TestAPollOfAHeadPastAStuckFirstReceiptMakesNoGitHubCall(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		copySeq int64
		stored  string
		reads   int
	}{
		{"a first receipt in its first minute in the record", 0, "0 seconds", 1},
		{"a first receipt the intake stored two minutes ago", 0, "2 minutes", 0},
		{"control: a receipt of an accepted copy that is not applied, stored two minutes ago", 7, "2 minutes", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			cieventstest.New(t, database.Pool).Head(ciRecordRuns()...)
			cieventstest.ServeForTest(t, database.Pool)
			if _, err := database.Pool.Exec(t.Context(), `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id,
					context, attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream, copy_seq, first_receipt_stored_at)
				values ('acme/web', 1, $1, 'check_run', 3, 'build', 0, 'first-receipt',
					(select coalesce(max(stream_epoch), 700) from ci_event_positions where durable = 'dispatch-ci-copies'),
					5, now(), 1, 'ENVOY_CI_COPIES', $2, now() - $3::interval)`, headSHA, row.copySeq, row.stored); err != nil {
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
			wantGitHubReads(t, fake, row.reads, "a first receipt holds the head in its first minute in the record, as main's receipt does")
		})
	}
}
