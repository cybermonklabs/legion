package mergewindow

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// leaseApplication names the pool of the lease connection a test's evaluator writes on.
const leaseApplication = "merge-window-lease"

// lostCreate is a database holding one unresolved create of a success at acme/widgets@head-sha
// whose answer was lost, GitHub's read of that head, which lists the create's run by its
// external_id as the latest run, and a lease connection named leaseApplication.
type lostCreate struct {
	database *store.Store
	e        *Evaluator
	attempt  int64
	observed publicationObservation
	lease    *pgxpool.Conn
}

func newLostCreate(t *testing.T) lostCreate {
	t.Helper()
	database := storetest.Open(t)
	var attempt int64
	if err := database.Pool.QueryRow(t.Context(), `insert into merge_window_post_attempts (installation, attempted_at, repo, head_sha, unresolved, creates_run)
		values ('installation-lost', now(), 'acme/widgets', 'head-sha', true, true) returning id`).Scan(&attempt); err != nil {
		t.Fatal(err)
	}
	run := verdictRow{id: 900, conclusion: "success", title: "Ready", summary: "summary"}
	lease, err := storetest.InvocationStore(t, database, leaseApplication).Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(lease.Release)
	return lostCreate{
		database: database,
		e:        &Evaluator{Pool: database.Pool},
		attempt:  attempt,
		observed: publicationObservation{latest: run, ids: []int64{run.id}, highestID: run.id, byExternalID: map[string]int64{createExternalID("head-sha", attempt): run.id}},
		lease:    lease,
	}
}

// recover runs the recovery of c's lost create on lease.
func (c lostCreate) recover(ctx context.Context, lease *pgxpool.Conn) ([]int64, error) {
	return windowJournal.recoverLostCreates(c.e, ctx, lease, "acme/widgets", "head-sha", []int64{c.attempt}, nil, false, c.observed, map[string]verdictRow{}, time.Now())
}

// heldAttempt holds c's attempt's row, as a lost session's receipt (publicationReceipt) holds it
// for its statement.
func (c lostCreate) heldAttempt() storetest.InvocationHold {
	return storetest.InvocationRows(`select 1 from merge_window_post_attempts where id = ` + strconv.FormatInt(c.attempt, 10) + ` for update`)
}

// requireRecovered fails t unless the attempt holds the run as its receipt and the head's verdict
// row names the run.
func requireRecovered(t *testing.T, c lostCreate) {
	t.Helper()
	var received, posted int64
	if err := c.database.Pool.QueryRow(t.Context(), `select (select received_run_id from merge_window_post_attempts where id = $1),
		coalesce((select check_run_id from merge_window_verdicts where repo = 'acme/widgets' and head_sha = 'head-sha'), 0)`, c.attempt).Scan(&received, &posted); err != nil {
		t.Fatal(err)
	}
	if received != 900 || posted != 900 {
		t.Fatalf("the attempt's receipt is run %d and the head's posted run %d, want 900 and 900", received, posted)
	}
}

// The recovery of a lost create, beside a lost session's receipt that holds the create's attempt
// for 6 s, waits for nothing inside a transaction: it answers at once with an error, writes
// nothing, and every transaction of its lease connection ends within 5 s, so the pass leaves the
// head unread; once the receipt has gone, a recovery records the run as the attempt's receipt and
// adopts it as the head's posted run. The receipt that holds the attempt, which beginPublication,
// refusePublication and confirmPublication also wait for with no bound of their own, reads the
// attempts by their primary key alone, which keeps it one probe of one row at any size of the
// table. Not parallel: the witness's samplers judge gaps of 100 ms.
func TestALostCreatesRecoveryAnswersAtOnceBesideAHeldAttempt(t *testing.T) {
	c := newLostCreate(t)
	storetest.RecordInvocationWrites(t, c.database, "merge_window_post_attempts", "merge_window_verdicts")
	err, invocation := storetest.WitnessInvocation(t, c.database, leaseApplication, c.heldAttempt(), func(ctx context.Context) error {
		_, err := c.recover(ctx, c.lease)
		return err
	})
	if err == nil {
		t.Error("the recovery beside the held attempt answered no error, want a busy row")
	}
	invocation.RequireNoWait(t)
	if found, err := c.recover(t.Context(), c.lease); err != nil || len(found) != 1 {
		t.Fatalf("the recovery once the receipt is gone found %v, %v; want the attempt", found, err)
	}
	requireRecovered(t, c)
	requireReceiptReadsTheAttemptByItsKey(t, c.database)
}

// planNode is one node of a plan EXPLAIN (FORMAT JSON) answers, with the nodes below it.
type planNode struct {
	NodeType string     `json:"Node Type"`
	Relation string     `json:"Relation Name"`
	Index    string     `json:"Index Name"`
	Plans    []planNode `json:"Plans"`
}

// requireReceiptReadsTheAttemptByItsKey plans a receipt's statement (publicationReceiptQuery) with
// sequential scans priced out, since on a table of a few rows a sequential scan is the cheaper
// plan, and fails t unless the plan reads the attempts through their primary key's index and holds
// no sequential scan: an index path on the key serves the statement, so it is one probe of one row
// however many attempts the table holds.
func requireReceiptReadsTheAttemptByItsKey(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `set local enable_seqscan = off`); err != nil {
		t.Fatal(err)
	}
	var plan []byte
	if err := tx.QueryRow(ctx, `explain (format json) `+publicationReceiptQuery, int64(1), int64(901), MergeWindowChannel).Scan(&plan); err != nil {
		t.Fatal(err)
	}
	var explained []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal(plan, &explained); err != nil || len(explained) != 1 {
		t.Fatalf("read the receipt's plan %s: %v", plan, err)
	}
	keyed := false
	var walk func(node planNode)
	walk = func(node planNode) {
		switch {
		case node.NodeType == "Seq Scan":
			t.Errorf("the receipt's plan scans %s sequentially: %s", node.Relation, plan)
		case node.Index == "merge_window_post_attempts_pkey" && (node.NodeType == "Index Scan" || node.NodeType == "Bitmap Index Scan"):
			keyed = true
		}
		for _, child := range node.Plans {
			walk(child)
		}
	}
	walk(explained[0].Plan)
	if !keyed {
		t.Errorf("the receipt's plan reads no attempt through merge_window_post_attempts_pkey: %s", plan)
	}
}

// A lost create's hold of its head (holdLostCreate), beside a lost session's write that holds the
// attempt for 6 s, waits for nothing inside a transaction: it answers at once with an error, writes
// nothing, and every transaction of its lease connection ends within 5 s; the hold beginPublication
// set stays. Not parallel: the witness's samplers judge gaps of 100 ms.
func TestALostCreatesHoldAnswersAtOnceBesideAHeldAttempt(t *testing.T) {
	c := newLostCreate(t)
	storetest.RecordInvocationWrites(t, c.database, "merge_window_post_attempts")
	until := time.Now().Add(createLands)
	err, invocation := storetest.WitnessInvocation(t, c.database, leaseApplication, c.heldAttempt(), func(ctx context.Context) error {
		return windowJournal.holdLostCreate(ctx, c.lease, c.attempt, until)
	})
	if err == nil {
		t.Error("the hold beside the held attempt answered no error, want a busy row")
	}
	invocation.RequireNoWait(t)
	if err := windowJournal.holdLostCreate(t.Context(), c.lease, c.attempt, until); err != nil {
		t.Fatalf("the hold once the attempt is free: %v", err)
	}
	var held *time.Time
	if err := c.database.Pool.QueryRow(t.Context(), `select success_held_until from merge_window_post_attempts where id = $1`, c.attempt).Scan(&held); err != nil || held == nil {
		t.Fatalf("the attempt's hold is %v, %v; want one", held, err)
	}
}

// A recovery whose context ends while a lost session's receipt holds the attempt answers, and its
// lease connection is left in no transaction and holding no lock; once the receipt has gone, a
// recovery records the run.
func TestALostCreatesRecoveryCancelledBesideAHeldAttemptLeavesNothing(t *testing.T) {
	c := newLostCreate(t)
	holder, err := c.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(t.Context(), `select 1 from merge_window_post_attempts where id = $1 for update`, c.attempt); err != nil {
		t.Fatal(err)
	}
	pid := c.lease.Conn().PgConn().PID()
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := c.recover(ctx, c.lease); err == nil {
		t.Fatal("the recovery beside the held attempt answered no error")
	}
	var open int
	if err := c.database.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity a where a.pid = $1
		and (a.xact_start is not null or exists (select 1 from pg_locks l where l.pid = a.pid and l.locktype <> 'virtualxid'))`, int32(pid)).Scan(&open); err != nil || open != 0 {
		t.Fatalf("the lease connection %d is in %d transactions holding locks (%v), want none", pid, open, err)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	lease, err := c.database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	if found, err := c.recover(t.Context(), lease); err != nil || len(found) != 1 {
		t.Fatalf("the recovery once the receipt is gone found %v, %v; want the attempt", found, err)
	}
	requireRecovered(t, c)
}
