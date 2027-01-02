package delivery

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The listener stores a receipt before it publishes the copy (receipt_first). A receipt whose copy
// the broker never accepts holds its context until the receipt intake has applied a receipt
// published more than a minute after it (ci_receipt_uncovered, 20270101091002). The intake's
// position watch records its acknowledgement floor with the broker's clock, so an intake that
// stops after it acknowledges the first receipt, and whose watch sees that acknowledgement only two
// minutes later, writes a time two minutes past the receipt with no later receipt applied: the
// accepted copy's own receipt can still wait in the next batch. The hold stands through that watch,
// marks no check state, and ends only with the commit of a receipt published two minutes after it,
// which marks the check state of the receipt's head owed.
// Control: the watch writes the broker's clock past the receipt's minute, so a hold read from the
// position's last_applied_published_at ends there.
// Mutants: the view reads last_applied_published_at (the hold ends at the watch; fails); the commit
// does not raise applied_receipt_published_at (the hold stands after the later receipt; fails); the
// commit marks no head (no mark after the later receipt; fails).
func TestAFirstReceiptHoldsItsContextUntilTheIntakeAppliesAReceiptAMinuteLater(t *testing.T) {
	t.Parallel()
	r := newDedicatedRepairRig(t)
	ctx := t.Context()
	sha, other := repairSHA(131), repairSHA(132)
	issue := seedHeadIssue(t, ctx, r.pool, 131)
	at := time.Now()
	if err := UpsertPullRequestHead(ctx, r.pool, nil, PullRequestHead{
		Repo: repairRepo, Number: 131, HeadSHA: sha, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/" + repairRepo + "/pull/131", EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatal(err)
	}
	defer r.startDedicated()()
	// The copy lane, the one lane with a replayer, marks every issue with an open head once after its bind
	// (CIIntake.tryBind); a mark counted below is not that one.
	testwait.Until(t, "the copy lane's marks of the issues with an open head after its bind", func() (string, bool) {
		return r.logs.String(), len(r.logged("dispatch ci intake: marked every issue with an open head after the bind")) >= 1
	})
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := r.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	firstReceipt := func(guid, head string) contracts.Envelope {
		t.Helper()
		run := runSeed{id: 1310 + int64(len(guid)), suite: 13100, sha: head, status: "completed", conclusion: "success", at: at}
		body := run.delivery("completed")
		raw := ciEnvelope(contracts.GithubCheckRun, guid, body)
		input := contracts.GithubEnvelopeInput{Event: contracts.GithubCheckRun, Delivery: guid, EventID: raw.EventID, TraceID: raw.TraceID}
		if err := json.Unmarshal([]byte(body), &input.Body); err != nil {
			t.Fatal(err)
		}
		stream, err := r.js.StreamInfo(cievidence.CopiesStream)
		if err != nil {
			t.Fatal(err)
		}
		item, err := contracts.GitHubCIReceiptFirstForCopy(input, stream.State.LastSeq+1, r.copyEpoch())
		if err != nil {
			t.Fatal(err)
		}
		return contracts.GitHubCIReceiptForDispatch(raw, item)
	}
	held := func() bool {
		t.Helper()
		var n int
		if err := r.pool.QueryRow(ctx, `select count(*) from ci_receipt_uncovered where delivery_guid = 'never-accepted'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	marks := func() int {
		t.Helper()
		var n int
		if err := r.pool.QueryRow(ctx, `select count(*) from check_states_owed where issue_key = $1`, issue).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	first := r.publishReceipt(firstReceipt("never-accepted", sha))
	r.awaitReceipts(first)
	if !held() {
		t.Fatalf("control: the first receipt of a copy that the broker has not accepted holds nothing once the intake applied it\n%s", r.logs.String())
	}

	// The intake applied the first receipt two minutes after it was published, and its watch has not
	// yet seen the acknowledgement.
	exec(`update ci_receipt_debts set received_at = received_at - interval '2 minutes' where delivery_guid = 'never-accepted'`)
	exec(`update ci_event_positions set last_applied_seq = $2,
			last_applied_published_at = last_applied_published_at - interval '2 minutes',
			applied_receipt_published_at = applied_receipt_published_at - interval '2 minutes'
		where durable = $1 and worker = 0`, cievidence.ReceiptsDurable, int64(first-1))
	exec(`delete from check_states_owed`)
	testwait.Until(t, "the receipts watch to see the first receipt's acknowledgement again, at the broker's clock", func() (string, bool) {
		var seq int64
		var watched bool
		if err := r.pool.QueryRow(ctx, `select p.last_applied_seq, p.last_applied_published_at > d.received_at + interval '1 minute'
			from ci_event_positions p, ci_receipt_debts d
			where p.durable = $1 and p.worker = 0 and d.delivery_guid = 'never-accepted'`, cievidence.ReceiptsDurable).Scan(&seq, &watched); err != nil {
			t.Fatal(err)
		}
		return r.logs.String(), seq >= int64(first) && watched
	})
	if !held() {
		t.Errorf("after the watch alone saw the first receipt's acknowledgement two minutes late, the receipt holds nothing; want it held until a receipt published a minute after it is applied")
	}
	if n := marks(); n != 0 {
		t.Errorf("the watch alone marked the check state of the receipt's head %d times; want none", n)
	}

	// The first receipt of another delivery, at another head, published now.
	later := r.publishReceipt(firstReceipt("published-later", other))
	r.awaitReceipts(later)
	testwait.Until(t, "the receipt published two minutes after the first receipt to end its hold", func() (string, bool) {
		return r.logs.String(), !held()
	})
	if n := marks(); n == 0 {
		t.Errorf("the commit that ended the first receipt's hold marked the check state of its head %d times; want it marked", n)
	}
}
