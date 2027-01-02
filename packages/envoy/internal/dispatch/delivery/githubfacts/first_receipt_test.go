package githubfacts_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/githubfacts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The listener stores a receipt before it publishes the copy. A first receipt with no accepted copy
// (copy_seq 0) holds the head as main's one receipt holds it at the same position of the receipt
// stream, so the proxy reads GitHub for the head as main's does. Such a receipt can stay where the
// listener ended between its two receipts, so the stored facts name the head's revision (its evidence
// generation), and the proxy keeps GitHub's answer while that revision stands: the polls cost one read,
// and a receipt or a copy that changes the head (a new generation) names a new revision, which costs
// one more read past the fresh window (githubapi, TestAHeldHeadsAnswerIsKeptWhileItsRevisionStands). A
// receipt of an accepted copy that the intake has not applied holds the head as main's receipt does
// and names no revision, so the proxy keeps the answer for its fresh window only, as main's does.
// Controls: the first receipt is uncovered (ci_receipt_uncovered holds it, so the check selection holds
// its context); the accepted copy's receipt names no revision; with no receipt the polls are answered
// from the record with no read.
// Mutants: the proxy answers a head held by first receipts from the record (no read; fails); the stored
// facts name no revision for it (HeadOrRevision; fails); the revision names no generation (the same
// revision after the head changed; fails).
func TestAPollOfAHeadHeldByAFirstReceiptReadsGitHubOncePerRevision(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		copySeq  int64
		revision bool
	}{
		{"a first receipt with no accepted copy", 0, true},
		{"control: a receipt of an accepted copy that is not applied", 7, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			cieventstest.New(t, database.Pool).Head(ciRecordRuns()...)
			cieventstest.ServeForTest(t, database.Pool)
			client, fake := newGitHub(t)
			whole := `{"check_runs":[` + buildRun + `,` + lintRun + `,` + scanRun + `]}`
			wantAnswer(t, "control: the check runs with no receipt", poll(t, client, database.Pool, checksPath), whole)
			wantGitHubReads(t, fake, 0, "control: the record answers a whole head")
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
			_, ok, revision, err := githubfacts.Store{DB: database.Pool}.HeadOrRevision(t.Context(), "acme/web", headSHA)
			if err != nil || ok || (revision != "") != row.revision || row.revision && !strings.HasPrefix(revision, "ci_head_evidence ") {
				t.Fatalf("HeadOrRevision answered %t with revision %q, %v; want no answer, and a revision %t", ok, revision, err, row.revision)
			}
			for range 3 {
				wantAnswer(t, "the check runs", poll(t, client, database.Pool, checksPath), gitHubCheckRuns)
			}
			wantGitHubReads(t, fake, 1, "the receipt holds the head as main's receipt does, and the proxy keeps the answer")
			if !row.revision {
				return
			}
			if _, err := database.Pool.Exec(t.Context(), `insert into ci_head_evidence (repo, head_sha, generation) values ('acme/web', $1, 1)
				on conflict (repo, head_sha) do update set generation = ci_head_evidence.generation + 1`, headSHA); err != nil {
				t.Fatal(err)
			}
			_, _, changed, err := githubfacts.Store{DB: database.Pool}.HeadOrRevision(t.Context(), "acme/web", headSHA)
			if err != nil || changed == revision {
				t.Fatalf("after a receipt changed the head, the revision is %q, %v; want other than %q", changed, err, revision)
			}
		})
	}
}
