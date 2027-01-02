//go:build testhooks

package cievents

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

// A loss repair asks GraphQL for the named context once. An answer from the receipt's own second
// settles it, though it names no numeric status id, as main's answer does: GitHub answers the
// context's newest status, and the receipt names the status GitHub delivered. An answer older than
// that status, which a read begun after the delivery gets only from a stale copy of GitHub's data,
// leaves the receipt open, and the sent read keeps its claim across later passes, so that path costs
// no second request. A context absent from the first REST page still settles on a later GraphQL
// status with one request.
// Mutants: a REST list read before GraphQL (ci/z costs two requests; fails); releasing the claim
// after an older answer (ci/y costs more than one request; fails); leaving a same-second receipt
// unsettled on an ID-less answer (ci/x reads ci_copy_not_applied; fails).
func TestTheLossRepairReadsEachStatusContextOnce(t *testing.T) {
	t.Parallel()
	rig := newVersionRig(t)
	ctx := t.Context()
	tie := stamp(50)
	rig.graphQLAt = func(context string) string {
		if context == "ci/y" {
			return statusContextAt(context, "success", stamp(49))
		}
		return statusContextAt(context, "failure", tie)
	}
	rig.restList = func(string) string {
		body, err := json.Marshal([]map[string]any{
			restStatus(102, "ci/x", "failure", tie), restStatus(101, "ci/x", "success", tie),
			restStatus(201, "ci/y", "success", tie),
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	activatedLongAgo(t, rig.pool)
	insertPullRequest(t, rig.pool, 1, readerSHA, "open")
	held := testStatus{readerSHA, "ci/x", "success", 101, tie, botA}
	applyEach(t, rig.pool, held.delivery(t, 4))
	insertLaneGap(t, rig.pool, stamp(51))
	if gap, ok := readHead(t, rig.pool, testRepo, readerSHA).Touched("ci/x"); !ok || gap.Reason != GapStatusBeforeLaneGap {
		t.Fatalf("control: ci/x before repair reads gap %+v (%t), want %s", gap, ok, GapStatusBeforeLaneGap)
	}
	rig.step.Publisher.Now = func() time.Time { return stamp(52) }
	rig.receipt("tie-x", "ci/x", 5, tie, 102, true)
	rig.receipt("tie-y", "ci/y", 6, tie, 202, true)
	rig.receipt("off-page-z", "ci/z", 6, stamp(40), 301, true)
	if _, err := rig.step.Publisher.GitHub.RepositoryToken(ctx, "octo-org", "octo-repo"); err != nil {
		t.Fatalf("mint the token before the passes: %v", err)
	}

	read := func(t *testing.T, delivery string, passes int) {
		t.Helper()
		debt := rig.debt(delivery).receiptDebt
		for pass := 1; pass <= passes; pass++ {
			if err := rig.read(debt); err != nil {
				t.Fatalf("pass %d of the repair of %s: %v", pass, delivery, err)
			}
			rig.intake()
		}
	}
	t.Run("same second", func(t *testing.T) {
		read(t, "tie-x", 4)
		if graphQL, rest := rig.graphQL.Load(), rig.rest.Load(); graphQL != 1 || rest != 0 {
			t.Errorf("ci/x sent %d GraphQL and %d REST reads, want one GraphQL read", graphQL, rest)
		}
		if r := rig.row("tie-x"); r.answered < r.raw {
			t.Errorf("ci/x holds %+v, want the receipt of status 102 answered by the answer of its own second", r)
		}
		head := readHead(t, rig.pool, testRepo, readerSHA)
		if slices.ContainsFunc(head.Touching("ci/x"), func(gap Gap) bool { return gap.Reason == GapCICopyNotApplied }) {
			t.Errorf("ci/x reads gaps %+v, want no %s once the answer of its own second settles the receipt", head.Touching("ci/x"), GapCICopyNotApplied)
		}
	})

	t.Run("older answer", func(t *testing.T) {
		graphQL, rest := rig.graphQL.Load(), rig.rest.Load()
		read(t, "tie-y", 4)
		if graphQL, rest := rig.graphQL.Load()-graphQL, rig.rest.Load()-rest; graphQL+rest != 1 {
			t.Errorf("ci/y sent %d GraphQL and %d REST reads across four passes, want one read total", graphQL, rest)
		}
		if r := rig.row("tie-y"); r.answered >= r.raw || r.claimed < r.raw {
			t.Errorf("ci/y holds %+v, want a claimed and unanswered receipt of status 202", r)
		}
	})

	t.Run("off-page context", func(t *testing.T) {
		graphQL, rest := rig.graphQL.Load(), rig.rest.Load()
		read(t, "off-page-z", 1)
		if graphQL, rest := rig.graphQL.Load()-graphQL, rig.rest.Load()-rest; graphQL != 1 || rest != 0 {
			t.Errorf("ci/z sent %d GraphQL and %d REST reads, want one GraphQL read", graphQL, rest)
		}
		if r := rig.row("off-page-z"); r.answered < r.raw {
			t.Errorf("GraphQL naming a later status of ci/z left the receipt of status 301 unanswered: %+v", r)
		}
	})
}

// A status receipt stored before its copy, whose copy the broker never accepts (copy_seq 0), holds no
// context: main publishes its one receipt only after the broker accepts the copy, so main's record holds no
// receipt there. Need 12 reads the status that the gap holds once, as main reads it with no receipt, the
// answer serves it and the reads end: one read in all, on the first pass.
// Control: the same row with an accepted copy reads ci_copy_not_applied (the check sees a hold).
// Mutants: the view holds a receipt with no accepted copy (no read on the first pass; fails); need 12 leaves
// out the context of a receipt with no accepted copy (the same; fails).
func TestAStatusReceiptWhoseCopyIsNeverAcceptedHoldsNothingAndIsReadOnce(t *testing.T) {
	t.Parallel()
	s := newLossSeed(t)
	s.gap(s.epoch, s.after(-30), true)
	s.exec(`update ci_loss_recovery set phase = 'finished'`)
	s.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
			stream_epoch, raw_seq, received_at, receipt_seq, raw_stream, copy_seq, status_created_at, status_id)
		values ($1, $2, $3, $4, 0, 'ci/lost', 0, 'never-accepted', $5, 3, $6, 1, $7, 0, $8, 900)`,
		testRepo, testRepoID, s.sha, contracts.GithubStatusKind, s.epoch, s.after(-35), cievidence.CopiesStream,
		time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC))
	s.set(s.read, githubFailure("ci/lost"))
	notApplied := func() bool {
		t.Helper()
		return slices.ContainsFunc(readHead(t, s.pool, testRepo, s.sha).Touching("ci/lost"),
			func(gap Gap) bool { return gap.Reason == GapCICopyNotApplied })
	}
	if notApplied() {
		t.Errorf("B's first receipt alone makes ci/lost read %s; main's record holds no receipt there", GapCICopyNotApplied)
	}
	s.exec(`update ci_receipt_debts set copy_seq = 3 where delivery_guid = 'never-accepted'`)
	if !notApplied() {
		t.Fatalf("control: with B's copy accepted, ci/lost does not read %s", GapCICopyNotApplied)
	}
	s.exec(`update ci_receipt_debts set copy_seq = 0 where delivery_guid = 'never-accepted'`)
	s.wantPass("the first pass", s.after(0), []string{s.read}, []string{"INFO started 1"})
	s.applyWithReceipts()
	s.wantPass("after the answer is applied", s.after(5), nil, []string{"INFO started 1", "INFO ended 0"})
	if notApplied() || s.heldByGap(s.sha, "ci/lost") {
		t.Errorf("after the answer ci/lost reads ci_copy_not_applied %t and status_before_lane_gap %t, want both false",
			notApplied(), s.heldByGap(s.sha, "ci/lost"))
	}
}
