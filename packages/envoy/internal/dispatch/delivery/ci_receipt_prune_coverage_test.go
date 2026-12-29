package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// pruneCoverageEpoch is the copy stream epoch of the prune coverage tests' receipts and answers.
const pruneCoverageEpoch int64 = 1_797_000_000_000_101

// pruneCoverage is a database whose CI intake applies receipts of octo-org/octo-repo's check run 91
// and its commit statuses at sha, and the receipt repair's verified answers of them, through
// cievents.ApplyBatch, as the intakes do.
type pruneCoverage struct {
	t    *testing.T
	pool *store.Pool
	sha  string
	seq  uint64
}

func newPruneCoverage(t *testing.T, sha string) *pruneCoverage {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	// The copy stream's position in the epoch, which a dedicated answer needs (cievents.finishReceipt).
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq,
			last_applied_published_at, last_commit_at, consumer_created, ledger_from)
		values ($1, 0, $2, 0, now(), now(), 0, null)`, bus.DispatchCICopiesPosition, pruneCoverageEpoch); err != nil {
		t.Fatal(err)
	}
	return &pruneCoverage{t: t, pool: pool, sha: sha}
}

func (p *pruneCoverage) raw(env contracts.Envelope, stream string) cievents.Raw {
	p.t.Helper()
	data, err := json.Marshal(env)
	if err != nil {
		p.t.Fatal(err)
	}
	p.seq++
	return cievents.Raw{Subject: env.Topic, Data: data, Stream: stream, StreamEpoch: pruneCoverageEpoch + 1, StreamSeq: p.seq,
		PublishedAt: time.Now(), CanHold: func() bool { return true }, Hold: func(string, string, func(cievents.HeldMessage)) {}}
}

// receiptRaw is the receipt of delivery guid, a check run 91 receipt where context is empty and a
// receipt of the status context otherwise, whose copy took raw; a status receipt names the version
// (created, id) where id is not 0.
func (p *pruneCoverage) receiptRaw(guid, context string, raw int64, created time.Time, id uint64) cievents.Raw {
	p.t.Helper()
	receipt := contracts.GitHubCIReceipt{Kind: contracts.GithubCheckRun, ObjectID: 91, RawSequence: uint64(raw),
		RawEpoch: pruneCoverageEpoch, RawStream: cievidence.CopiesStream, ReceiptFirst: true, HeadSHA: p.sha,
		Repository: contracts.GitHubCIReceiptRepository{FullName: repairRepo, ID: repairRepoID}}
	if context != "" {
		receipt.Kind, receipt.ObjectID, receipt.Context = contracts.GithubStatusKind, 0, context
		if id != 0 {
			receipt.StatusCreatedAt, receipt.StatusID = created.UTC().Format(time.RFC3339), id
		}
	}
	payload, err := json.Marshal(receipt)
	if err != nil {
		p.t.Fatal(err)
	}
	owner, repo, _ := strings.Cut(repairRepo, "/")
	return p.raw(contracts.Envelope{Source: "envoy", SourceEventID: guid,
		Topic:   cievidence.ReceiptsSubjectPrefix + owner + "." + repo + "." + receipt.Kind + ".completed",
		Payload: string(payload), DedupeKey: contracts.GitHubCIReceiptDedupeKey(guid)}, cievidence.ReceiptsStream)
}

// apply applies raws in one transaction of the intake and fails the test on a refusal or a park.
func (p *pruneCoverage) apply(raws ...cievents.Raw) {
	p.t.Helper()
	ctx := p.t.Context()
	if err := pgx.BeginFunc(ctx, p.pool, func(tx pgx.Tx) error {
		results, err := cievents.ApplyBatch(ctx, tx, pruneCoverageRegistry(), raws)
		for i, r := range results {
			if err == nil && (r.Refused != "" || r.Parked != "") {
				err = fmt.Errorf("message %d was refused or parked: %+v", i, r)
			}
		}
		return err
	}); err != nil {
		p.t.Fatalf("apply %d messages: %v", len(raws), err)
	}
}

// pruneCoverageRegistry applies a check run answer as one that changes no stored check run, and a
// status answer as the CI intake does.
func pruneCoverageRegistry() *cievents.Registry {
	return cievents.NewRegistry(cievents.Handler{Kind: contracts.GithubCheckRun, Effect: "ci_check_run", Version: 2,
		Apply: func(_ context.Context, _ pgx.Tx, msg cievents.Message) (cievents.Applied, error) {
			if msg.Repair == nil {
				return cievents.Applied{}, nil
			}
			return cievents.Applied{Repo: strings.ToLower(msg.Repair.Repo), SHA: msg.Repair.HeadSHA}, nil
		}}, cievents.StatusHandler())
}

// answer is the receipt repair's verified answer of check run 91 (context empty) or the status
// context, read through boundary, with body.
func (p *pruneCoverage) answer(context string, boundary int64, body string) cievents.Raw {
	p.t.Helper()
	in := contracts.RepairInput{Kind: contracts.GithubCheckRun, Repo: repairRepo, ObjectID: 91, Need: "11", HeadSHA: p.sha,
		Reason: contracts.RepairOverdue, Boundary: uint64(boundary), BoundaryEpoch: pruneCoverageEpoch, ReadAt: time.Now(),
		Status: http.StatusOK, Phase: contracts.RepairPhaseObject, Body: json.RawMessage(body)}
	if context != "" {
		in.Kind, in.ObjectID, in.ObjectName = contracts.GithubStatusKind, 0, context
	}
	return p.raw(contracts.GithubCIRepairEnvelope(in), bus.Stream)
}

func (p *pruneCoverage) runBody() string {
	return fmt.Sprintf(`{"id":91,"name":"build","head_sha":%q,"status":"completed","conclusion":"success"}`, p.sha)
}

func (p *pruneCoverage) exec(query string, args ...any) {
	p.t.Helper()
	if _, err := p.pool.Exec(p.t.Context(), query, args...); err != nil {
		p.t.Fatalf("%s: %v", query, err)
	}
}

func (p *pruneCoverage) uncovered(guid string) int {
	p.t.Helper()
	return count(p.t, p.t.Context(), p.pool, `select count(*) from ci_receipt_uncovered where delivery_guid = $1`, guid)
}

func (p *pruneCoverage) rows(guid string) int {
	p.t.Helper()
	return count(p.t, p.t.Context(), p.pool, `select count(*) from ci_receipt_debts where delivery_guid = $1`, guid)
}

func (p *pruneCoverage) prune() {
	p.t.Helper()
	if _, err := PruneAppliedDeliveries(p.t.Context(), p.pool, time.Now().Add(-AppliedDeliveriesKept)); err != nil {
		p.t.Fatalf("prune: %v", err)
	}
}

// An answer covers its object's receipts after the receipt it was read for is pruned. Receipt-1 of
// check run 91 (copy 1) holds a claim through 5 (so the release before applies the answer to it), and
// the answer through 5 covers it. Receipt-1 ages past the receipt window and the prune deletes it.
// Receipt-2 of the run, copy 4, then arrives and is covered. The release before keeps an answer only
// on the rows it saw, so the new row has none (fails: receipt-2 uncovered 1 times).
func TestAnAnswerOutlivesThePruneOfTheReceiptItCovered(t *testing.T) {
	t.Parallel()
	p := newPruneCoverage(t, repairSHA(131))
	p.apply(p.receiptRaw("receipt-1", "", 1, time.Time{}, 0))
	p.exec(`update ci_receipt_debts set claimed_through = 5 where delivery_guid = 'receipt-1'`)
	p.apply(p.answer("", 5, p.runBody()))
	if n := p.uncovered("receipt-1"); n != 0 {
		t.Fatalf("after the answer through 5 receipt-1 is uncovered %d times, want 0", n)
	}
	p.exec(`update ci_receipt_debts set received_at = now() - interval '4 days' where delivery_guid = 'receipt-1'`)
	p.prune()
	if n := p.rows("receipt-1"); n != 0 {
		t.Fatalf("the prune kept %d rows of covered receipt-1 past the receipt window, want 0", n)
	}
	p.apply(p.receiptRaw("receipt-2", "", 4, time.Time{}, 0))
	if n := p.rows("receipt-2"); n != 1 {
		t.Fatalf("ci_receipt_debts holds %d rows of receipt-2, want 1", n)
	}
	if n := p.uncovered("receipt-2"); n != 0 {
		t.Errorf("receipt-2 is uncovered %d times, want 0: the answer through 5 covers copy 4", n)
	}
}

// A receipt's own-delivery mark covers that receipt alone. Receipt-5 of check run 91 (copy 5) had its
// delivery applied 8 days ago, so the prune marks it covered through 5 as it deletes the applied
// record. Receipt-3 of the same run (copy 3) then arrives and is uncovered; an answer through 5 then
// covers it. The release before copies receipt-5's mark onto receipt-3 (fails: receipt-3 uncovered 0
// times).
func TestAnOwnDeliveryMarkCoversNoOtherReceipt(t *testing.T) {
	t.Parallel()
	p := newPruneCoverage(t, repairSHA(132))
	p.apply(p.receiptRaw("receipt-5", "", 5, time.Time{}, 0))
	p.exec(`insert into applied_deliveries (delivery_id, effect, applied_at) values ('receipt-5', 'ci_check_run', now() - interval '8 days')`)
	p.prune()
	if n, rows := p.uncovered("receipt-5"), p.rows("receipt-5"); n != 0 || rows != 1 {
		t.Fatalf("after the prune receipt-5 is uncovered %d times in %d rows, want one covered row", n, rows)
	}
	p.apply(p.receiptRaw("receipt-3", "", 3, time.Time{}, 0))
	if n := p.uncovered("receipt-3"); n != 1 {
		t.Fatalf("receipt-3 is uncovered %d times, want 1: receipt-5's own delivery says nothing of copy 3", n)
	}
	p.apply(p.answer("", 5, p.runBody()))
	if n := p.uncovered("receipt-3"); n != 0 {
		t.Errorf("after the answer through 5 receipt-3 is uncovered %d times, want 0", n)
	}
}

// The prune deletes a receipt only while the row it deletes is covered. Status receipt st of ci/p
// names no version, was received 4 days ago, and a REST answer through 5 that shows status 9 of ci/p,
// created at c, covers it (with a claim through 5, so the release before applies the answer too). A
// receipts transaction then gives st a newer version, status 12 at c plus a minute, and holds the
// row's lock; the prune waits on it, the transaction commits, and st is kept, uncovered. Control: a
// version older than the answer's (status 3 a minute before c) is still covered, and the prune
// deletes it. The release before judges coverage by its snapshot (fails: st deleted).
func TestPruneKeepsAReceiptReopenedDuringItsLockWait(t *testing.T) {
	t.Parallel()
	c := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		created time.Time
		id      uint64
		kept    bool
	}{
		{"a newer version", c.Add(time.Minute), 12, true},
		{"an older version", c.Add(-time.Minute), 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p := newPruneCoverage(t, repairSHA(133))
			p.apply(p.receiptRaw("st", "ci/p", 1, time.Time{}, 0))
			p.exec(`update ci_receipt_debts set claimed_through = 5, received_at = now() - interval '4 days' where delivery_guid = 'st'`)
			body := string(contracts.StatusListAnswerBody([]map[string]any{{"id": 9, "context": "ci/p", "state": "success",
				"created_at": c.Format(time.RFC3339), "description": nil, "target_url": nil}}))
			p.apply(p.answer("ci/p", 5, body))
			if n := p.uncovered("st"); n != 0 {
				t.Fatalf("after the answer through 5 st is uncovered %d times, want 0", n)
			}
			tx, err := p.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := cievents.ApplyBatch(ctx, tx, pruneCoverageRegistry(), []cievents.Raw{p.receiptRaw("st", "ci/p", 1, tc.created, tc.id)}); err != nil {
				t.Fatal(err)
			}
			var holder int32
			if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holder); err != nil {
				t.Fatal(err)
			}
			pruned := make(chan error, 1)
			go func() {
				_, err := PruneAppliedDeliveries(ctx, p.pool, time.Now().Add(-AppliedDeliveriesKept))
				pruned <- err
			}()
			waited := pruneWaitsOn(ctx, p.pool, holder, 20*time.Second)
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-pruned; err != nil {
				t.Fatalf("prune: %v", err)
			}
			if waited != nil {
				t.Fatalf("the prune did not wait on the receipt's lock: %v", waited)
			}
			if rows := p.rows("st"); (rows == 1) != tc.kept {
				t.Fatalf("after the prune st has %d rows, want kept %t", rows, tc.kept)
			}
			if tc.kept {
				if n := p.uncovered("st"); n != 1 {
					t.Errorf("st, of a version no answer showed, is uncovered %d times, want 1", n)
				}
			}
		})
	}
}

// pruneWaitsOn returns once a session of pool's database waits on a lock backend holder holds
// (pg_blocking_pids), or an error once within has passed.
func pruneWaitsOn(ctx context.Context, pool *store.Pool, holder int32, within time.Duration) error {
	end := time.Now().Add(within)
	for {
		var blocked bool
		if err := pool.QueryRow(context.WithoutCancel(ctx), `select exists (select from pg_stat_activity
			where datname = current_database() and $1 = any(pg_blocking_pids(pid)))`, holder).Scan(&blocked); err != nil {
			return err
		}
		if blocked {
			return nil
		}
		if time.Now().After(end) {
			return fmt.Errorf("no session waited on backend %d within %s", holder, within)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
