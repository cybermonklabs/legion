//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
)

func splitReceipt(t *testing.T, id int64, delivery string, epoch int64, rawSeq, receiptSeq uint64, receiptEpoch int64) Raw {
	t.Helper()
	subject := cievidence.ReceiptsSubjectPrefix + "octo-org.octo-repo.check_run.completed"
	payload := fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":%q,"kind":"check_run","object_id":%d,"raw_stream":%q,"raw_epoch":%d,"raw_sequence":%d}`,
		readerSHA, id, cievidence.CopiesStream, epoch, rawSeq)
	item := contracts.Envelope{Source: "envoy", SourceEventID: delivery, Topic: subject, Payload: payload,
		DedupeKey: contracts.GitHubCIReceiptDedupeKey(delivery)}
	raw := envelopeRaw(t, item, receiptEpoch, receiptSeq)
	raw.Stream = cievidence.ReceiptsStream
	return raw
}

func TestDedicatedReceiptKeepsCopyCoordinates(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	// The raw sequence exceeds the receipt sequence; neither is an ordering bound for the other.
	raw := splitReceipt(t, 91, "split-receipt", 700, 33, 1, 900)
	results := applyCommitted(t, pool, NewRegistry(), raw)
	if r := results[0]; r.Refused != "" || r.Parked != "" || len(r.Applied) != 1 {
		t.Fatalf("apply dedicated receipt: %+v", r)
	}
	var epoch, copySeq, receiptSeq int64
	var rawStream string
	if err := pool.QueryRow(t.Context(), `select stream_epoch, raw_seq, receipt_seq, raw_stream from ci_receipt_debts where delivery_guid='split-receipt'`).
		Scan(&epoch, &copySeq, &receiptSeq, &rawStream); err != nil {
		t.Fatal(err)
	}
	if epoch != 700 || copySeq != 33 || receiptSeq != 1 || rawStream != cievidence.CopiesStream {
		t.Fatalf("saved copy position and receipt sequence = %s %d/%d and %d; want %s 700/33 and 1",
			rawStream, epoch, copySeq, receiptSeq, cievidence.CopiesStream)
	}
	for _, bad := range []Raw{splitReceipt(t, 92, "no-copy-epoch", 0, 33, 2, 900),
		splitReceipt(t, 92, "no-receipt-epoch", 700, 33, 2, 0)} {
		if r := applyCommitted(t, pool, NewRegistry(), bad)[0]; r.Refused != RefusedReceipt {
			t.Errorf("receipt with missing stream identity: %+v, want receipt refusal", r)
		}
	}
	raw.Stream = bus.Stream
	if r := applyCommitted(t, pool, NewRegistry(), raw)[0]; r.Refused != RefusedSubject {
		t.Errorf("dedicated receipt on notification transport: %+v, want subject refusal", r)
	}
}

func TestDedicatedLossUsesReceiptCoverageAndCopyEpoch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	_, url := testnats.Start(t)
	client := bustest.Client(t, url, bustest.Answered(t, bus.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	cfg := bus.StreamConfig()
	cfg.Replicas, cfg.MaxBytes = 1, 1<<20
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(cievidence.ReceiptsStream, &natsgo.ConsumerConfig{
		Durable: cievidence.ReceiptsDurable, FilterSubject: cievidence.ReceiptsSubjects, AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatal(err)
	}
	copyTopic := cievidence.CopiesSubjectPrefix + "octo-org.octo-repo.check_run.completed"
	copyInfo, err := client.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	receiptInfo, err := client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil || receiptInfo.Epoch == copyInfo.Epoch {
		t.Fatalf("independent receipt stream state: %+v (copy epoch=%d), %v", receiptInfo, copyInfo.Epoch, err)
	}
	for seq := uint64(1); seq <= 9; seq++ {
		if ack, err := js.Publish(copyTopic, []byte("copy")); err != nil || ack.Sequence != seq {
			t.Fatalf("store copy %d: %v, %v", seq, ack, err)
		}
	}
	var raws []Raw
	for _, row := range []struct {
		id    int64
		guid  string
		epoch int64
		seq   uint64
	}{{91, "lost-first", copyInfo.Epoch, 5}, {91, "lost-same-object", copyInfo.Epoch, 6},
		{92, "old-incarnation", copyInfo.Epoch - 1, 7}, {93, "still-present", copyInfo.Epoch, 9}} {
		raw := splitReceipt(t, row.id, row.guid, row.epoch, row.seq, uint64(len(raws)+1), receiptInfo.Epoch)
		if ack, err := js.Publish(raw.Subject, raw.Data); err != nil || ack.Sequence != raw.StreamSeq {
			t.Fatalf("store receipt %s: %v, %v", row.guid, ack, err)
		}
		raws = append(raws, raw)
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
		case "GET /repos/octo-org/octo-repo/check-runs/91":
			reads.Add(1)
			fmt.Fprintf(w, `{"id":91,"head_sha":%q,"status":"completed"}`, readerSHA)
		default:
			reads.Add(1)
			t.Errorf("unexpected recovery request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	step := NewRepairStep(pool, &lanerepair.Publisher{Bus: client, GitHub: app.client, Readers: Readers(), RawStream: cievidence.CopiesStream}, nil)
	pass := func(want int32) {
		t.Helper()
		if err := step.recoverLoss(githubreads.WithBudget(ctx, step.readsPerPass())); err != nil {
			t.Fatal(err)
		}
		if got := reads.Load(); got != want {
			t.Fatalf("cumulative GitHub object reads = %d, want %d", got, want)
		}
	}
	for _, r := range applyCommitted(t, pool, NewRegistry(), raws...) {
		if r.Refused != "" || r.Parked != "" || len(r.Applied) != 1 {
			t.Fatalf("commit retained receipt: %+v", r)
		}
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,$2,4,now(),now())`, bus.DispatchCIDurable, copyInfo.Epoch); err != nil {
		t.Fatal(err)
	}
	pass(0) // Receipt debt alone does not prove a raw loss.
	if err := js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 8}); err != nil {
		t.Fatal(err)
	}
	stream, err := client.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil || stream.FirstSeq != 8 {
		t.Fatalf("purge left copy state %+v, %v; want first sequence 8", stream, err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, err := CaptureCILoss(ctx, tx, bus.DispatchCIDurable, copyInfo.Epoch, 4, receiptInfo.Now, stream)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	pass(0) // Raw loss is known, but the receipt durable and checkpoint are behind.
	sub, err := js.PullSubscribe(cievidence.ReceiptsSubjects, "", natsgo.Bind(cievidence.ReceiptsStream, cievidence.ReceiptsDurable))
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Unsubscribe()
	batch, err := sub.Fetch(len(raws), natsgo.Context(ctx))
	if err != nil || len(batch) != len(raws) {
		t.Fatalf("fetch dedicated receipts: %d messages, %v", len(batch), err)
	}
	for _, msg := range batch {
		if err := msg.AckSync(natsgo.Context(ctx)); err != nil {
			t.Fatal(err)
		}
	}
	pass(0) // The broker has caught up, but the durable receipt checkpoint has not.
	consumer, err := client.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil || consumer.AckFloorStreamSeq != 4 {
		t.Fatalf("receipt durable before recording checkpoint: %+v, %v", consumer, err)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,consumer_created)
		values ($1,0,$2,4,now(),now(),$3)`, cievidence.ReceiptsDurable, receiptInfo.Epoch, consumer.Created); err != nil {
		t.Fatal(err)
	}
	pass(0) // A notification checkpoint cannot authorize a dedicated copy repair, even at the same epoch and sequence.
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,$2,4,now(),now())`, bus.DispatchCICopiesPosition, copyInfo.Epoch); err != nil {
		t.Fatal(err)
	}
	pass(1)
	pass(1)
	var data []byte
	answer, err := js.GetMsg(bus.Stream, 1)
	if err == nil {
		data = answer.Data
	}
	var envelope contracts.Envelope
	if err != nil || json.Unmarshal(data, &envelope) != nil {
		t.Fatalf("read repair response from notification stream: %s, %v", data, err)
	}
	r, err := contracts.DecodeCIRepair([]byte(envelope.Payload))
	if err != nil || r.Boundary != 9 || r.BoundaryEpoch != copyInfo.Epoch {
		t.Fatalf("repair answer has %+v, %v; want copy boundary epoch %d, sequence 9", r, err, copyInfo.Epoch)
	}
	msg := envelopeRaw(t, envelope, copyInfo.Epoch+100, 1)
	msg.Stream = bus.Stream
	decoded, err := Decode(msg)
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return finishReceipt(ctx, tx, decoded, []Applied{{Repo: "octo-org/octo-repo", SHA: readerSHA}})
	}); err != nil {
		t.Fatal(err)
	}
	var answered int
	if err := pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where answered_through >= raw_seq`).Scan(&answered); err != nil || answered != 2 {
		t.Fatalf("settled %d receipt debts (err=%v), want both lost copies of the one read object", answered, err)
	}
}

func TestRecordedPurgeRequiresLostCopyPrefix(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	step := &RepairStep{Pool: pool}
	now := time.Now().UTC()
	if _, err := pool.Exec(ctx, `insert into ci_event_gaps (stream_epoch,first_seq,last_seq,gap_from,gap_to,closed_at,operator_purge)
		values (701,5,7,$1,$2,$2,true), (700,5,7,$1,$2,$2,true), (701,6,7,$1,$2,$2,false)`, now.Add(-time.Minute), now); err != nil {
		t.Fatal(err)
	}
	requireRanges := func(want int) {
		t.Helper()
		var got int
		if err := pool.QueryRow(ctx, `select count(*) from ci_loss_recovery`).Scan(&got); err != nil || got != want {
			t.Fatalf("recovery ranges = %d (err=%v), want %d", got, err, want)
		}
	}
	stream := bus.NotificationStreamState{Epoch: 701, FirstSeq: 5, LastSeq: 8, Now: now}
	if err := step.captureRecordedPurges(ctx, stream); err != nil {
		t.Fatal(err)
	}
	requireRanges(0) // A committed operator gap does not prove the purge succeeded.
	stream.FirstSeq = 8
	if err := step.captureRecordedPurges(ctx, stream); err != nil {
		t.Fatal(err)
	}
	requireRanges(1)
	var epoch, first, last int64
	if err := pool.QueryRow(ctx, `select stream_epoch,first_seq,last_seq from ci_loss_recovery`).Scan(&epoch, &first, &last); err != nil {
		t.Fatal(err)
	}
	if epoch != 701 || first != 5 || last != 7 {
		t.Fatalf("recorded recovery range = %d:%d..%d, want 701:5..7", epoch, first, last)
	}
}

func TestDedicatedLossRefusesAnUncoveredReceiptWindow(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	step := &RepairStep{Pool: pool}
	now := time.Now().UTC()
	earliest := now.Add(-time.Hour)
	var id int64
	if err := pool.QueryRow(ctx, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values (701,5,7,8,$1,$2,'waiting') returning id`, earliest, now).Scan(&id); err != nil {
		t.Fatal(err)
	}
	ready, err := step.dedicatedReceiptsReady(ctx, lossCursor{id: id, epoch: 701, first: 5, last: 7, earliest: earliest, phase: "waiting"}, receiptCoverage{
		stream: bus.NotificationStreamState{Epoch: now.Add(-2 * time.Hour).UnixMicro(),
			FirstSeq: 2, LastSeq: 4, FirstTime: now.Add(-time.Minute), Now: now},
		caughtUp: true,
	})
	if err != nil || ready {
		t.Fatalf("receipt durable is caught up but the retained window starts after the loss: ready=%t, %v", ready, err)
	}
	var phase, reason string
	if err := pool.QueryRow(ctx, `select phase,unknown_reason from ci_loss_recovery where id=$1`, id).Scan(&phase, &reason); err != nil {
		t.Fatal(err)
	}
	if phase != "unknown" || reason != "receipt_window_incomplete" {
		t.Fatalf("loss is %s/%s, want unknown/receipt_window_incomplete", phase, reason)
	}
}

func TestDedicatedLossRechecksCoverageAfterAnotherOutage(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	step := &RepairStep{Pool: pool}
	now := time.Now().UTC().Truncate(time.Microsecond)
	earliest := now.Add(-time.Hour)
	c := lossCursor{epoch: 701, first: 5, last: 7, earliest: earliest, phase: "waiting"}
	if err := pool.QueryRow(ctx, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values (701,5,7,8,$1,$2,'waiting') returning id`, earliest, now).Scan(&c.id); err != nil {
		t.Fatal(err)
	}
	first := receiptCoverage{
		stream:   bus.NotificationStreamState{Epoch: now.Add(-2 * time.Hour).UnixMicro(), FirstSeq: 1, LastSeq: 1, Now: now},
		caughtUp: true, coveredAt: now,
	}
	if ready, err := step.dedicatedReceiptsReady(ctx, c, first); err != nil || !ready {
		t.Fatalf("first receipt window should be covered: ready=%t, %v", ready, err)
	}
	if err := pool.QueryRow(ctx, `select phase, receipt_covered_at, receipt_covered_epoch from ci_loss_recovery where id=$1`, c.id).
		Scan(&c.phase, &c.receiptThrough, &c.receiptEpoch); err != nil || c.phase != "ready" ||
		!c.receiptThrough.Equal(now) || c.receiptEpoch != first.stream.Epoch {
		t.Fatalf("first proof not recorded: %s/%v/%d (%v)", c.phase, c.receiptThrough, c.receiptEpoch, err)
	}
	after := first
	after.stream.FirstSeq, after.stream.LastSeq = 2, 2
	after.stream.FirstTime = now.Add(time.Hour)
	after.stream.Now = now.Add(73 * time.Hour)
	after.coveredAt = after.stream.Now
	if ready, err := step.dedicatedReceiptsReady(ctx, c, after); err != nil || ready {
		t.Fatalf("a second outage lost overlap with the first receipt window: ready=%t, %v", ready, err)
	}
	if err := pool.QueryRow(ctx, `select phase from ci_loss_recovery where id=$1`, c.id).Scan(&c.phase); err != nil || c.phase != "unknown" {
		t.Fatalf("range is %s (%v), want unknown", c.phase, err)
	}
}

func TestDedicatedLossRejectsAReplacementReceiptStream(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	step := &RepairStep{Pool: pool}
	now := time.Now().UTC()
	lossAt, coveredAt := now.Add(-time.Hour), now.Add(-time.Minute)
	original := now.Add(-2 * time.Hour).UnixMicro()
	replacement := now.Add(-90 * time.Minute).UnixMicro()
	c := lossCursor{epoch: 701, first: 5, last: 7, earliest: lossAt, phase: "ready", receiptThrough: coveredAt, receiptEpoch: original}
	if err := pool.QueryRow(ctx, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,receipt_covered_at,receipt_covered_epoch)
		values (701,5,7,8,$1,$1,'ready',$2,$3) returning id`, lossAt, coveredAt, original).Scan(&c.id); err != nil {
		t.Fatal(err)
	}
	r := receiptCoverage{
		stream:   bus.NotificationStreamState{Epoch: replacement, FirstSeq: 1, LastSeq: 4, Now: now},
		caughtUp: true, coveredAt: now,
	}
	if ready, err := step.dedicatedReceiptsReady(ctx, c, r); err != nil || ready {
		t.Fatalf("a caught-up durable on a different receipt incarnation cannot extend the proof: ready=%t, %v", ready, err)
	}
}

// TestAFreshProofRearmsAWaitingRangeWhoseBoundAgedOut pins a loss range recorded again while it
// still waits. The first record dated the span from a bound just inside the 72-hour receipt
// window; the repair has not checked it since, and that bound has aged out. A fresh proof of the
// same span, dated inside the window, must be the bound the repair checks the receipts from, so
// the repair readies the range. Mutant: the range keeps the older bound, and the repair marks it
// unknown (fails).
func TestAFreshProofRearmsAWaitingRangeWhoseBoundAgedOut(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	step := &RepairStep{Pool: pool}
	now := time.Now().UTC().Truncate(time.Microsecond)
	record := func(capture func(context.Context, pgx.Tx, int64, uint64, uint64, time.Time, time.Time) (string, error),
		earliest, observed time.Time) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			unknown, err := capture(ctx, tx, 701, 5, 6, earliest, observed)
			if err == nil && unknown != "" {
				err = fmt.Errorf("the capture at %v reported %s", observed, unknown)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	record(CaptureCIUnprovedRange, now.Add(-contracts.GitHubCIReceiptTTL-time.Hour), now.Add(-2*time.Hour))
	record(CaptureCILossRange, now.Add(-time.Hour), now)
	cursors, err := collect(ctx, pool, pendingLossRanges, func(c *lossCursor) []any {
		return []any{&c.id, &c.epoch, &c.first, &c.last, &c.watermark, &c.earliest, &c.observed, &c.phase, &c.proved,
			&c.after.raw, &c.after.receipt, &c.after.guid, &c.receiptThrough, &c.receiptEpoch}
	}, lossRangesPerPass)
	if err != nil || len(cursors) != 1 || !cursors[0].proved {
		t.Fatalf("pending loss ranges %+v (%v), want the one proved range", cursors, err)
	}
	ready, err := step.dedicatedReceiptsReady(ctx, cursors[0], receiptCoverage{
		stream:   bus.NotificationStreamState{Epoch: now.Add(-100 * time.Hour).UnixMicro(), FirstSeq: 1, LastSeq: 4, Now: now},
		caughtUp: true, coveredAt: now,
	})
	var phase, reason string
	if err == nil {
		err = pool.QueryRow(ctx, `select phase, unknown_reason from ci_loss_recovery where id=$1`, cursors[0].id).Scan(&phase, &reason)
	}
	if err != nil || !ready || phase != "ready" {
		t.Fatalf("the repair left the range %s/%s from bound %v (ready=%t, %v), want ready from the fresh proof's bound %v",
			phase, reason, cursors[0].earliest, ready, err, now.Add(-time.Hour))
	}
}

func recordLossRange(t *testing.T, pool *store.Pool, capture func(context.Context, pgx.Tx, int64, uint64, uint64, time.Time, time.Time) (string, error),
	first, last uint64, earliest, observed time.Time) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		_, err := capture(t.Context(), tx, 701, first, last, earliest, observed)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func pendingLossCursors(t *testing.T, pool *store.Pool) []lossCursor {
	t.Helper()
	cursors, err := collect(t.Context(), pool, pendingLossRanges, func(c *lossCursor) []any {
		return []any{&c.id, &c.epoch, &c.first, &c.last, &c.watermark, &c.earliest, &c.observed, &c.phase, &c.proved,
			&c.after.raw, &c.after.receipt, &c.after.guid, &c.receiptThrough, &c.receiptEpoch}
	}, lossRangesPerPass)
	if err != nil {
		t.Fatal(err)
	}
	return cursors
}

func lossRow(t *testing.T, pool *store.Pool, id int64) (phase, reason string, earliest time.Time) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select phase, unknown_reason, earliest_at from ci_loss_recovery where id=$1`, id).
		Scan(&phase, &reason, &earliest); err != nil {
		t.Fatal(err)
	}
	return phase, reason, earliest
}

// TestAStalePassLeavesARangeAFreshProofRearmed pins the order the serial rearm test misses. A
// repair pass loads a waiting range whose bound has aged out of the receipt window; a fresh proof
// of the same span then rearms the row with a bound inside the window; the stale pass, still
// holding the old bound, judges the old window closed. Its unknown verdict is about a bound the row
// no longer holds, so the row must stay waiting under the fresh bound, and the next pass readies
// it. Mutant: the unknown write by id and phase alone (the row goes unknown and no pass loads it
// again; fails).
func TestAStalePassLeavesARangeAFreshProofRearmed(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	step := &RepairStep{Pool: pool}
	now := time.Now().UTC().Truncate(time.Microsecond)
	recordLossRange(t, pool, CaptureCIUnprovedRange, 5, 6, now.Add(-contracts.GitHubCIReceiptTTL-time.Hour), now.Add(-2*time.Hour))
	stale := pendingLossCursors(t, pool)
	if len(stale) != 1 {
		t.Fatalf("pending loss ranges %+v, want one", stale)
	}
	fresh := now.Add(-time.Hour)
	recordLossRange(t, pool, CaptureCILossRange, 5, 6, fresh, now)
	coverage := receiptCoverage{
		stream:   bus.NotificationStreamState{Epoch: now.Add(-100 * time.Hour).UnixMicro(), FirstSeq: 1, LastSeq: 4, Now: now},
		caughtUp: true, coveredAt: now,
	}
	if ready, err := step.dedicatedReceiptsReady(t.Context(), stale[0], coverage); err != nil || ready {
		t.Fatalf("the stale pass readied the range from its old bound: ready=%t, %v", ready, err)
	}
	if phase, reason, earliest := lossRow(t, pool, stale[0].id); phase != "waiting" || !earliest.Equal(fresh) {
		t.Fatalf("after the stale verdict the range is %s/%s from %v, want waiting from the fresh bound %v", phase, reason, earliest, fresh)
	}
	again := pendingLossCursors(t, pool)
	if len(again) != 1 {
		t.Fatalf("pending loss ranges after the stale verdict %+v, want the rearmed one", again)
	}
	if ready, err := step.dedicatedReceiptsReady(t.Context(), again[0], coverage); err != nil || !ready {
		t.Fatalf("the next pass left the rearmed range unready: ready=%t, %v", ready, err)
	}
}

// TestAnUnprovedRangeNeverExtendsAProvedRow pins same-start coalescing. A proved span 5..5 goes
// unknown because its bound is outside the receipt window; an unproved replacement span 5..9 with
// an equally old bound follows; a fresh unproved record of 5..9 then rearms the row it lands on.
// The durable proved only copy 5, so no row the repair reads before the stream has passed it may
// be marked proved and name copies 6 to 9, which the durable can still deliver. Mutant: the
// unproved span extends the proved row (5..9 proved and waiting; fails).
func TestAnUnprovedRangeNeverExtendsAProvedRow(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	now := time.Now().UTC().Truncate(time.Microsecond)
	old := now.Add(-contracts.GitHubCIReceiptTTL - time.Hour)
	recordLossRange(t, pool, CaptureCILossRange, 5, 5, old, now)
	recordLossRange(t, pool, CaptureCIUnprovedRange, 5, 9, old, now)
	recordLossRange(t, pool, CaptureCIUnprovedRange, 5, 9, now.Add(-time.Hour), now)
	rows, err := pool.Query(t.Context(), `select first_seq, last_seq, durable_proved, phase from ci_loss_recovery order by first_seq, last_seq`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
		var first, last int64
		var proved bool
		var phase string
		err := row.Scan(&first, &last, &proved, &phase)
		return fmt.Sprintf("%d..%d proved=%t %s", first, last, proved, phase), err
	})
	want := []string{"5..5 proved=true unknown", "5..9 proved=false waiting"}
	if err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("loss ranges %v (%v), want %v: a row marked proved names copies only an unproved record named", got, err, want)
	}
}

// TestAFreshProofRearmsAReadyRangeWhoseCoverageAgedOut pins a fresh proof of a span that is
// already ready: its receipt coverage was proved through a time that has since left the receipt
// window, so the next pass would mark it unknown from that coverage. The fresh bound is inside the
// window and must be the one the repair checks from. Mutant: the rearm skips ready rows (the fresh
// bound is dropped and the pass marks the range unknown; fails).
func TestAFreshProofRearmsAReadyRangeWhoseCoverageAgedOut(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	step := &RepairStep{Pool: pool}
	now := time.Now().UTC().Truncate(time.Microsecond)
	receipts := now.Add(-100 * time.Hour).UnixMicro()
	if _, err := pool.Exec(t.Context(), `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,durable_proved,receipt_covered_at,receipt_covered_epoch)
		values (701,5,7,7,$1,$2,'ready',true,$3,$4)`, now.Add(-80*time.Hour), now.Add(-79*time.Hour), now.Add(-73*time.Hour), receipts); err != nil {
		t.Fatal(err)
	}
	recordLossRange(t, pool, CaptureCILossRange, 5, 7, now.Add(-time.Hour), now)
	cursors := pendingLossCursors(t, pool)
	if len(cursors) != 1 {
		t.Fatalf("pending loss ranges %+v, want one", cursors)
	}
	ready, err := step.dedicatedReceiptsReady(t.Context(), cursors[0], receiptCoverage{
		stream:   bus.NotificationStreamState{Epoch: receipts, FirstSeq: 1, LastSeq: 4, Now: now},
		caughtUp: true, coveredAt: now,
	})
	if phase, reason, earliest := lossRow(t, pool, cursors[0].id); err != nil || !ready || phase != "ready" {
		t.Fatalf("the repair left the range %s/%s from %v (ready=%t, %v), want ready from the fresh proof's bound", phase, reason, earliest, ready, err)
	}
}

// TestAFreshProofRearmsAWaitingRangeTheReceiptRetentionClosed pins one rule for the capture and the
// repair. The first record's bound is inside the fixed 72-hour window but older than the receipt
// stream's own age limit, so the repair would mark the range unknown from it. A fresh proof of the
// same span dated inside both must be the bound the repair checks. Mutant: the capture compares
// the stored bound with the fixed 72 hours only (it keeps the older bound; fails).
func TestAFreshProofRearmsAWaitingRangeTheReceiptRetentionClosed(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	step := &RepairStep{Pool: pool}
	now := time.Now().UTC().Truncate(time.Microsecond)
	recordLossRange(t, pool, CaptureCIUnprovedRange, 5, 6, now.Add(-50*time.Hour), now.Add(-49*time.Hour))
	recordLossRange(t, pool, CaptureCILossRange, 5, 6, now.Add(-time.Hour), now)
	cursors := pendingLossCursors(t, pool)
	if len(cursors) != 1 {
		t.Fatalf("pending loss ranges %+v, want one", cursors)
	}
	ready, err := step.dedicatedReceiptsReady(t.Context(), cursors[0], receiptCoverage{
		stream: bus.NotificationStreamState{Epoch: now.Add(-100 * time.Hour).UnixMicro(), FirstSeq: 1, LastSeq: 4, Now: now,
			MaxAge: 48 * time.Hour},
		caughtUp: true, coveredAt: now,
	})
	if phase, reason, earliest := lossRow(t, pool, cursors[0].id); err != nil || !ready || phase != "ready" {
		t.Fatalf("the repair left the range %s/%s from %v (ready=%t, %v), want ready from the fresh proof's bound", phase, reason, earliest, ready, err)
	}
}
