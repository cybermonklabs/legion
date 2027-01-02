package cievents

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The committed copy position is the highest copy the intake committed, so it passes a lower copy
// that the intake handed back. The range's lost receipt is then read once, and not again.
func TestALossRangeIsReadOnceWhenTheCommittedPositionPassesAHandedBackCopy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	_, url := testnats.Start(t)
	client := envoybustest.TestClient(t, url, envoybustest.Answered(t, envoybustest.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	cfg := envoybustest.StreamConfig()
	cfg.Replicas, cfg.MaxBytes = 1, 1<<20
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	copyInfo, err := client.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	receiptInfo, err := client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	copyTopic := cievidence.CopiesSubjectPrefix + "octo-org.octo-repo.check_run.completed"
	for seq := uint64(1); seq <= 9; seq++ {
		if ack, err := js.Publish(copyTopic, []byte("copy")); err != nil || ack.Sequence != seq {
			t.Fatalf("store copy %d: %v, %v", seq, ack, err)
		}
	}
	receipt := splitReceipt(t, 91, "lost-copy", copyInfo.Epoch, 5, 1, receiptInfo.Epoch)
	if ack, err := js.Publish(receipt.Subject, receipt.Data); err != nil || ack.Sequence != receipt.StreamSeq {
		t.Fatalf("store the receipt: %v, %v", ack, err)
	}
	if r := applyCommitted(t, pool, NewRegistry(), receipt)[0]; r.Refused != "" || r.Parked != "" || len(r.Applied) != 1 {
		t.Fatalf("commit the receipt: %+v", r)
	}
	fetched, err := client.FetchCIFrom(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable, 1, 5*time.Second)
	if err != nil || len(fetched) != 1 {
		t.Fatalf("fetch the receipt: %d messages, %v", len(fetched), err)
	}
	if err := fetched[0].Ack(); err != nil {
		t.Fatal(err)
	}
	receipts := testwait.Until(t, "the receipt durable's floor at the receipt", func() (envoybustest.CIConsumerState, bool) {
		state, err := client.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
		return state, err == nil && state.AckFloorStreamSeq == receipt.StreamSeq
	})
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,
		consumer_created,ledger_from,ledger_checked_epoch,ledger_checked_consumer_created,ledger_checked_seq)
		values ($1,0,$2,$3,now(),now(),$4,0,$2,$4,$3)`, cievidence.ReceiptsDurable, receiptInfo.Epoch, int64(receipt.StreamSeq), receipts.Created); err != nil {
		t.Fatal(err)
	}
	if err := js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 8}); err != nil {
		t.Fatal(err)
	}
	stream, err := client.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil || stream.FirstSeq != 8 || stream.LastSeq != 9 {
		t.Fatalf("purge left copy state %+v, %v; want copies 8 and 9", stream, err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := CaptureCILoss(ctx, tx, envoybustest.DispatchCIDurable, copyInfo.Epoch, 4, receiptInfo.Now, stream)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe(cievidence.CopiesSubjects, "", natsgo.Bind(cievidence.CopiesStream, envoybustest.DispatchCIDurable))
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	streamSeq := func(msg *natsgo.Msg) uint64 {
		t.Helper()
		meta, err := msg.Metadata()
		if err != nil {
			t.Fatal(err)
		}
		return meta.Sequence.Stream
	}
	copies, err := sub.Fetch(2, natsgo.Context(ctx))
	if err != nil || len(copies) != 2 || streamSeq(copies[0]) != 8 || streamSeq(copies[1]) != 9 {
		t.Fatalf("fetch the retained copies: %d messages, %v; want copies 8 and 9", len(copies), err)
	}
	if err := copies[0].Nak(); err != nil {
		t.Fatal(err)
	}
	if err := copies[1].AckSync(natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	durable, err := client.CIConsumerInfoOn(ctx, cievidence.CopiesStream, envoybustest.DispatchCIDurable)
	if err != nil || !durable.Exists || durable.DeliveredStreamSeq != 9 || durable.AckFloorStreamSeq != 7 {
		t.Fatalf("copy durable with copy 8 handed back and copy 9 acknowledged: %+v, %v; want delivered 9 and floor 7", durable, err)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,$2,9,now(),now())`, envoybustest.DispatchCICopiesPosition, copyInfo.Epoch); err != nil {
		t.Fatal(err)
	}
	var reads atomic.Int32
	app := newReaderRig(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /repos/octo-org/octo-repo/installation":
			fmt.Fprint(w, `{"id":1,"app_slug":"cievents","permissions":{"checks":"read","metadata":"read"}}`)
		case "POST /app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_cievents","expires_at":%q,"permissions":{"checks":"read","metadata":"read"}}`,
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case "GET /rate_limit":
			reset := time.Now().Add(time.Hour).Unix()
			fmt.Fprintf(w, `{"resources":{"core":{"limit":15000,"used":1,"remaining":14999,"reset":%d},"graphql":{"limit":12500,"used":1,"remaining":12499,"reset":%d}}}`, reset, reset)
		case "GET /repos/octo-org/octo-repo/check-runs/91":
			reads.Add(1)
			fmt.Fprintf(w, `{"id":91,"head_sha":%q,"status":"completed"}`, readerSHA)
		default:
			reads.Add(1)
			t.Errorf("unexpected recovery request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}, githubapp.WithRateCounter(githubrate.NewCounter()))
	step := NewRepairStep(pool, &lanerepair.Publisher{Bus: client, GitHub: app.client, Readers: Readers()},
		DefaultWaits, nil, metrics.New())
	pass := func(want int32) {
		t.Helper()
		if err := step.recoverLoss(ctx, newRepairPass(time.Now(), time.Minute)); err != nil {
			t.Fatal(err)
		}
		var claimed int64
		if err := pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where claimed_through > 0`).Scan(&claimed); err != nil {
			t.Fatal(err)
		}
		if got := reads.Load(); got != want || claimed != int64(want) {
			t.Fatalf("cumulative GitHub object reads = %d and claimed receipts = %d, want %d of each", got, claimed, want)
		}
	}
	pass(1)
	redelivered, err := sub.Fetch(1, natsgo.Context(ctx))
	if err != nil || len(redelivered) != 1 || streamSeq(redelivered[0]) != 8 {
		t.Fatalf("fetch the handed-back copy again: %d messages, %v; want copy 8", len(redelivered), err)
	}
	if err := redelivered[0].AckSync(natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	pass(1)
}

// A loss page reads a range's receipt rows through ci_receipt_debts_exact_scan, in the order that
// index keeps them: with sequential and bitmap scans off, a page of 10 from the middle of a range of
// 4,000 rows of one copy stream walks the index from the page's place by the exact copy sequence, and
// reads no more rows than the page and the rows a claim covers between them. A row whose copy names
// its own sequence (copy_seq null) and one whose accepted copy fills copy_seq share the order.
// Mutants: no ci_receipt_debts_exact_scan (the scan goes through ci_receipt_debts_loss_scan or the
// primary key; fails); the index keyed by raw_seq (its condition names no exact sequence; fails).
func TestALossPageReadsItsRowsThroughTheExactSequenceIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt,
			delivery_guid, stream_epoch, raw_seq, received_at, claimed_through, answered_through, receipt_seq, raw_stream, copy_seq)
		select 'octo-org/octo-repo', 1, $1, 'check_run', g, '', 0, 'd-' || g, 701, g, now(),
			case when g % 4 = 0 then g else 0 end, 0, g, $2, case when g % 3 = 0 then g end
		from generate_series(1, 4000) g`, readerSHA, cievidence.CopiesStream); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `analyze ci_receipt_debts`); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range []string{"enable_seqscan", "enable_bitmapscan"} {
		if _, err := tx.Exec(ctx, `set local `+setting+` = off`); err != nil {
			t.Fatalf("turn %s off: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `explain (analyze, format json) `+rangeReceipts, int64(701), int64(1000), int64(3000), int64(1500), int64(0), "",
		10, cievidence.CopiesStream, "octo-org", false, false, []string{}).Scan(&raw); err != nil {
		t.Fatalf("explain a loss page: %v", err)
	}
	var plan []map[string]any
	if err := json.Unmarshal(raw, &plan); err != nil || len(plan) != 1 {
		t.Fatalf("decode the plan: %v", err)
	}
	scans := 0
	var walk func(node map[string]any)
	walk = func(node map[string]any) {
		// The page's own scan (alias r); the checks of each page row (prior, the uncovered view) are
		// keyed lookups of their own.
		if node["Relation Name"] == "ci_receipt_debts" && node["Alias"] == "r" {
			scans++
			index, _ := node["Index Name"].(string)
			condition, _ := node["Index Cond"].(string)
			// PostgreSQL inlines ci_receipt_exact_copy_seq, so the condition can name its body.
			exact := strings.Contains(condition, "ci_receipt_exact_copy_seq(") ||
				strings.Contains(condition, "CASE WHEN (copy_seq IS NULL) THEN raw_seq ELSE NULLIF(copy_seq, 0) END")
			if index != "ci_receipt_debts_exact_scan" || !exact {
				t.Errorf("a %s of ci_receipt_debts goes through %q with condition %q, want ci_receipt_debts_exact_scan by the exact copy sequence:\n%s",
					node["Node Type"], index, condition, nodeText(node))
			}
			// The page's 10 rows and the claimed rows between them: every fourth row is claimed and
			// out of the index, so the walk passes no row it does not return.
			if read := planCount(node["Actual Rows"]) + planCount(node["Rows Removed by Filter"]); read > 10 {
				t.Errorf("a %s of ci_receipt_debts reads %.0f rows for a page of 10:\n%s", node["Node Type"], read, nodeText(node))
			}
		}
		children, _ := node["Plans"].([]any)
		for _, child := range children {
			walk(child.(map[string]any))
		}
	}
	walk(plan[0]["Plan"].(map[string]any))
	if scans == 0 {
		t.Fatalf("the plan of a loss page holds no scan of ci_receipt_debts as r; the check saw nothing:\n%s", raw)
	}
}
