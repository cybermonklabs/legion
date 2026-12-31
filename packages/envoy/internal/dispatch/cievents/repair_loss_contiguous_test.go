package cievents

import (
	"fmt"
	"net/http"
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

// A loss range whose stream retained copies past it is read only once the copy intake has applied
// every retained copy through the range's watermark. The copy position's last applied sequence is
// the highest copy the intake committed, so a lower copy the intake handed back for retry leaves it
// at the watermark while that copy is unapplied; the copy durable's acknowledgement floor is the
// contiguous proof. A floor proves nothing for a position recorded with another durable's creation
// time, nor for a durable with a delivery limit, which moves its floor past a copy whose deliveries
// ran out.
// Mutants: the last applied sequence read alone (the range is read while copy 8 is handed back;
// fails); the durable's creation time not compared (fails); the delivery limit not read (fails).
func TestALossRangeWaitsForARetainedCopyHandedBackBelowTheAppliedPosition(t *testing.T) {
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
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,consumer_created)
		values ($1,0,$2,9,now(),now(),$3)`, envoybustest.DispatchCICopiesPosition, copyInfo.Epoch, durable.Created); err != nil {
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
	step := NewRepairStep(pool, &lanerepair.Publisher{Bus: client, GitHub: app.client, Readers: Readers(), RawStream: cievidence.CopiesStream},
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
	pass(0)
	redelivered, err := sub.Fetch(1, natsgo.Context(ctx))
	if err != nil || len(redelivered) != 1 || streamSeq(redelivered[0]) != 8 {
		t.Fatalf("fetch the handed-back copy again: %d messages, %v; want copy 8", len(redelivered), err)
	}
	if err := redelivered[0].AckSync(natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the copy durable's floor at the range's watermark", func() (envoybustest.CIConsumerState, bool) {
		state, err := client.CIConsumerInfoOn(ctx, cievidence.CopiesStream, envoybustest.DispatchCIDurable)
		return state, err == nil && state.AckFloorStreamSeq == 9
	})
	if _, err := pool.Exec(ctx, `update ci_event_positions set consumer_created = $2 where durable = $1`,
		envoybustest.DispatchCICopiesPosition, durable.Created+1); err != nil {
		t.Fatal(err)
	}
	pass(0)
	if _, err := pool.Exec(ctx, `update ci_event_positions set consumer_created = $2 where durable = $1`,
		envoybustest.DispatchCICopiesPosition, durable.Created); err != nil {
		t.Fatal(err)
	}
	info, err := js.ConsumerInfo(cievidence.CopiesStream, envoybustest.DispatchCIDurable)
	if err != nil {
		t.Fatal(err)
	}
	limited := info.Config
	limited.MaxDeliver = 3
	if _, err := js.UpdateConsumer(cievidence.CopiesStream, &limited); err != nil {
		t.Fatalf("limit the copy durable's deliveries: %v", err)
	}
	pass(0)
	limited.MaxDeliver = -1
	if _, err := js.UpdateConsumer(cievidence.CopiesStream, &limited); err != nil {
		t.Fatalf("lift the copy durable's delivery limit: %v", err)
	}
	pass(1)
	pass(1)
}
