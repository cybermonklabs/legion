package delivery

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestACompletedSettlementWinsOverRepeatedRunningCIReads(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, nil)
	ctx := t.Context()
	if err := cievents.SetServing(ctx, r.pool, 0, false); err != nil {
		t.Fatal(err)
	}
	r.WithLegacyCI(windowLegacyRead(func() (cirecord.State, bool, error) {
		return cirecord.State{Generation: 2, Checks: map[string]cirecord.Check{
			"ci-ok": {Name: "ci-ok", CheckRunID: 701, Status: "in_progress"},
		}}, true, nil
	}))
	fake.pulls[0]["reviewDecision"] = "APPROVED"
	pass := func() {
		t.Helper()
		if err := r.Pass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	assertChecks := func(step, want string) {
		t.Helper()
		if got := windowCurrentChecks(t, ctx, r.pool); got != want {
			t.Fatalf("%s: checks = %s, want %s", step, got, want)
		}
	}
	settle := func(generation uint64, conclusion string) {
		t.Helper()
		recordWindowSettlement(t, ctx, r.pool, cirecord.SummaryOf(cirecord.State{
			SHA: "head-7", Generation: generation,
			Checks: map[string]cirecord.Check{"ci-ok": {Name: "ci-ok", CheckRunID: 701, Status: "completed", Conclusion: conclusion}},
		}))
	}
	const running = "checks=head-7 failed=[] passed=[] running=[ci-ok] unread=false"
	pass()
	assertChecks("first pass", running)
	pass()
	assertChecks("second pass", running)

	const failed = "checks=head-7 failed=[ci-ok] passed=[] running=[] unread=false"
	settle(3, "failure")
	assertChecks("completion of the same run", failed)
	pass()
	assertChecks("pass still reading the old in-progress record", failed)

	const passed = "checks=head-7 failed=[] passed=[ci-ok] running=[] unread=false"
	settle(4, "success")
	assertChecks("later conclusion of the same run", passed)
	pass()
	assertChecks("pass still reading the old in-progress record after the correction", passed)
}

const windowLaneEpoch = 1

const windowLaneFloor = 100000

func windowLanePosition(t *testing.T, ctx context.Context, pool *store.Pool) uint64 {
	t.Helper()
	var seq int64
	if err := pool.QueryRow(ctx, `select greatest(coalesce(max(stream_seq), 0), $1::bigint) from ci_check_runs`, windowLaneFloor).Scan(&seq); err != nil {
		t.Fatalf("read the CI record's newest position: %v", err)
	}
	return uint64(seq)
}

func applyWindowLane(t *testing.T, ctx context.Context, pool *store.Pool, window CIWindow, repo, head string, after uint64, messages ...contracts.Envelope) {
	t.Helper()
	raws := make([]cievents.Raw, 0, len(messages))
	for i, message := range messages {
		data, err := json.Marshal(message)
		if err != nil {
			t.Fatal(err)
		}
		raws = append(raws, cievents.Raw{Stream: ciStreamOf(message.Topic), Subject: message.Topic, Data: data, StreamEpoch: windowLaneEpoch, StreamSeq: after + 1 + uint64(i),
			PublishedAt: time.Now().UTC()})
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	results, err := cievents.ApplyBatch(ctx, tx, cievents.Default(), raws)
	if err != nil {
		t.Fatalf("apply the batch: %v", err)
	}
	var applied []cievents.Applied
	for i, result := range results {
		if result.Err != nil || result.Parked != "" || result.Refused != "" {
			t.Fatalf("the record did not apply message %d (%s): parked %q, refused %q: %v", i, messages[i].PayloadSummary, result.Parked,
				result.Refused, result.Err)
		}
		applied = append(applied, result.Applied...)
	}
	if err := cievents.MarkOwed(ctx, tx, applied); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := window.RecordHead(ctx, pool, cievents.StoreReader{Queryer: pool}, repo, head); err != nil {
		t.Fatalf("record the window's view of %s at %s: %v", repo, head, err)
	}
}
