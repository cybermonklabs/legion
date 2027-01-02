package delivery

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
// A receipt the intake parks or refuses moves nothing.
// Control: the watch writes the broker's clock past the receipt's minute, so a hold read from the
// position's last_applied_published_at ends there.
// Mutants: the view reads last_applied_published_at (the hold ends at the watch; fails); the commit
// does not raise applied_receipt_published_at (the hold stands after the later receipt; fails); the
// commit marks no head (no mark after the later receipt; fails); the commit raises it to the newest
// receipt of the batch, parked or not (the parked receipt ends the hold; fails).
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
	exec(`update ci_receipt_debts set received_at = received_at - interval '2 minutes',
			first_receipt_at = first_receipt_at - interval '2 minutes'
		where delivery_guid = 'never-accepted'`)
	exec(`update ci_event_positions set last_applied_seq = $2,
			last_applied_published_at = last_applied_published_at - interval '2 minutes',
			applied_receipt_published_at = applied_receipt_published_at - interval '2 minutes'
		where durable = $1 and worker = 0`, cievidence.ReceiptsDurable, int64(first-1))
	exec(`delete from check_states_owed`)
	testwait.Until(t, "the receipts watch to see the first receipt's acknowledgement again, at the broker's clock", func() (string, bool) {
		var seq int64
		var watched bool
		if err := r.pool.QueryRow(ctx, `select p.last_applied_seq, p.last_applied_published_at > d.first_receipt_at + interval '1 minute'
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

	// A receipt published now that the intake parks (its payload is no receipt) is no receipt applied.
	parked := firstReceipt("parked", other)
	parked.Payload = "not a receipt"
	r.awaitReceipts(r.publishReceipt(parked))
	if !held() {
		t.Errorf("a receipt the intake parked, published two minutes after the first receipt, ended its hold; want only an applied receipt to end it")
	}
	if n := marks(); n != 0 {
		t.Errorf("the commit of a receipt the intake parked marked the check state of the first receipt's head %d times; want none", n)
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

// A first receipt that no withdrawal and no later receipt ends holds its context, at any age, until the
// reconcile's prune deletes its row 72 hours (contracts.GitHubCIReceiptTTL) after it was stored; the
// commit that deletes it marks the check states of its head owed, as the commit that ends a hold by the
// one-minute rule does, so the check selection reads the context again. A receipt that names its
// accepted copy holds at any age until the copy is applied, as main's does, and the prune keeps it; a
// first receipt that holds nothing (answered through its bound) goes with no mark.
// Controls: the 71-hour row holds and the prune keeps it with no mark; the 73-hour row holds before the
// prune (the view reads no age).
// Mutants: the prune keeps a first receipt that holds (the 73-hour row stays held; fails); the prune
// marks no head (no mark; fails); the prune also removes a receipt of an accepted copy (fails); the view
// ends the hold by age (the 73-hour control fails).
func TestThePruneEndsAFirstReceiptsHoldAt72HoursAndMarksItsHead(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	sha, accepted, answered := repairSHA(141), repairSHA(142), repairSHA(143)
	issue := seedHeadIssue(t, ctx, pool, 141)
	at := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: repairRepo, Number: 141, HeadSHA: sha, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/" + repairRepo + "/pull/141", EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		delivery, sha   string
		copySeq, answer int64
	}{{"stuck", sha, 0, 0}, {"accepted", accepted, 7, 0}, {"answered", answered, 0, 5}} {
		exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch,
				raw_seq, received_at, raw_stream, copy_seq, answered_through, receipt_seq, first_receipt_at, first_receipt_epoch, first_receipt_seq)
			values ($1, 1, $2, 'check_run', 7, '', 0, $3, 2, 5, now(), $4, $5::bigint, $6, 1, case when $5::bigint = 0 then now() end,
				case when $5::bigint = 0 then 900 end, case when $5::bigint = 0 then 1 end)`,
			repairRepo, row.sha, row.delivery, cievidence.CopiesStream, row.copySeq, row.answer)
	}
	age := func(by time.Duration) {
		t.Helper()
		exec(`update ci_receipt_debts set received_at = $1::timestamptz, first_receipt_at = case when copy_seq = 0 then $1::timestamptz end`, time.Now().Add(-by))
	}
	held := func() []string {
		t.Helper()
		rows, err := pool.Query(ctx, `select delivery_guid from ci_receipt_uncovered order by delivery_guid`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	stored := func() []string {
		t.Helper()
		rows, err := pool.Query(ctx, `select delivery_guid from ci_receipt_debts order by delivery_guid`)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	marks := func() int {
		t.Helper()
		return count(t, ctx, pool, `select count(*) from check_states_owed where issue_key = $1`, issue)
	}
	prune := func() {
		t.Helper()
		if _, err := PruneAppliedDeliveries(ctx, pool, time.Now().Add(-AppliedDeliveriesKept)); err != nil {
			t.Fatal(err)
		}
	}
	wantHeld := []string{"accepted", "stuck"}

	age(contracts.GitHubCIReceiptTTL - time.Hour)
	exec(`delete from check_states_owed`)
	if got := held(); !slices.Equal(got, wantHeld) {
		t.Fatalf("control: at 71 hours the view holds %v, want %v", got, wantHeld)
	}
	prune()
	if got := stored(); !slices.Equal(got, []string{"accepted", "answered", "stuck"}) {
		t.Errorf("at 71 hours the prune left %v, want every row", got)
	}
	if n := marks(); n != 0 {
		t.Errorf("at 71 hours the prune marked the stuck receipt's head %d times, want none", n)
	}

	age(contracts.GitHubCIReceiptTTL + time.Hour)
	if got := held(); !slices.Equal(got, wantHeld) {
		t.Fatalf("control: at 73 hours, before the prune, the view holds %v, want %v (the view reads no age)", got, wantHeld)
	}
	prune()
	if got := stored(); !slices.Equal(got, []string{"accepted"}) {
		t.Errorf("at 73 hours the prune left %v, want only the receipt of the accepted copy", got)
	}
	if got := held(); !slices.Equal(got, []string{"accepted"}) {
		t.Errorf("after the prune the view holds %v, want only the receipt of the accepted copy", got)
	}
	if n := marks(); n == 0 {
		t.Errorf("the prune that ended the stuck receipt's hold marked its head %d times, want it marked", n)
	}
}

// The commit that ends first receipts' holds reads the rows with no accepted copy (copy_seq 0) whose
// newest first receipt was published in the minute the batch passes. It reads them as a range of
// ci_receipt_debts_first_receipts (20270101091006), which orders those rows by first_receipt_at, so
// the rows with no accepted copy outside that minute cost the read nothing, however many there are.
// Control: the plan reads ci_receipt_debts (the statement was planned).
// Mutant: the index orders the rows by received_at (the plan scans the index with no condition on
// first_receipt_at; fails).
func TestTheCommitThatEndsFirstReceiptsHoldsReadsARangeOfItsIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	tx, err := storetest.Open(t).Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range []string{"set local enable_seqscan = off", "set local enable_bitmapscan = off"} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	rows, err := tx.Query(ctx, "explain (costs off) "+recordAppliedReceiptsSQL, "ci-receipts", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(lines, "\n")
	if !strings.Contains(plan, "ci_receipt_debts") {
		t.Fatalf("control: the plan reads no ci_receipt_debts:\n%s", plan)
	}
	var ranged bool
	for i, line := range lines {
		if !strings.Contains(line, "using ci_receipt_debts_first_receipts") {
			continue
		}
		for _, next := range lines[i+1:] {
			if strings.Contains(next, "->") {
				break
			}
			ranged = ranged || strings.Contains(next, "Index Cond:") && strings.Contains(next, "first_receipt_at")
		}
	}
	if !ranged {
		t.Errorf("the commit reads the rows with no accepted copy with no range of ci_receipt_debts_first_receipts on first_receipt_at:\n%s", plan)
	}
}

// A redelivery's first receipt moves its row's newest first receipt (first_receipt_at) and leaves the
// row's received_at at the first delivery's publish. The commit that raises the intake's
// applied_receipt_published_at marks the row's head when that raise ends the row's hold: at the first
// raise past the redelivery's minute, and not at the first delivery's minute, when the redelivery's
// first receipt still holds the context.
// Control: the row is held before the last raise (ci_receipt_uncovered).
// Mutant: the commit reads the rows by received_at (it marks at the first delivery's minute and not at
// the redelivery's; fails).
func TestTheCommitThatEndsARedeliverysHoldMarksAtTheRedeliverysMinute(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	sha := repairSHA(151)
	issue := seedHeadIssue(t, ctx, pool, 151)
	at := time.Now()
	if err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: repairRepo, Number: 151, HeadSHA: sha, HeadRef: "legion/" + issue, BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionComplete: true, Title: "the work",
		URL: "https://github.com/" + repairRepo + "/pull/151", EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%v\n%s", err, sql)
		}
	}
	exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch,
			raw_seq, received_at, raw_stream, copy_seq, answered_through, receipt_seq, first_receipt_at, first_receipt_epoch, first_receipt_seq,
			first_receipt_stored_at)
		values ($1, 1, $2, 'check_run', 7, '', 0, 'redelivered', 2, 5, $3, $4, 0, 0, 1, $5, 900, 3, $5)`,
		repairRepo, sha, now.Add(-10*time.Minute), cievidence.CopiesStream, now.Add(-30*time.Second))
	exec(`insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq, last_applied_published_at, last_commit_at,
			applied_receipt_published_at)
		values ($1, 0, 900, 0, $2, now(), $2)`, cievidence.ReceiptsDurable, now.Add(-11*time.Minute))
	exec(`delete from check_states_owed`)
	raise := func(step string, newest time.Time, wantMarks int) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := recordAppliedReceipts(ctx, tx, cievidence.ReceiptsDurable, newest); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if n := count(t, ctx, pool, `select count(*) from check_states_owed where issue_key = $1`, issue); n != wantMarks {
			t.Errorf("%s: the head is marked %d times, want %d", step, n, wantMarks)
		}
		exec(`delete from check_states_owed`)
	}
	raise("a raise past the first delivery's minute, inside the redelivery's", now, 0)
	if n := count(t, ctx, pool, `select count(*) from ci_receipt_uncovered where delivery_guid = 'redelivered'`); n != 1 {
		t.Fatalf("control: before the raise past the redelivery's minute the view holds %d rows, want 1", n)
	}
	raise("a raise past the redelivery's minute", now.Add(31*time.Second), 1)
}
