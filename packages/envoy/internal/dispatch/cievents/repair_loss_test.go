//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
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

// A receipt stream created less than a minute before a range's earliest copy cannot prove that
// range's receipts: the listener stores a delivery's receipt up to the length of its request before
// the copy, and a receipt stored in the stream it replaced is gone. The range becomes unknown. A
// receipt stream created earlier than that proves it.
// Mutant: the stream's creation compared with the earliest copy alone (the range becomes ready; fails).
func TestDedicatedLossRefusesAReceiptStreamCreatedJustBeforeItsCopies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	step := &RepairStep{Pool: pool}
	now := time.Now().UTC().Truncate(time.Microsecond)
	earliest := now.Add(-time.Hour)
	for _, row := range []struct {
		name    string
		created time.Time
		want    string
	}{
		{"ten seconds before the earliest copy", earliest.Add(-10 * time.Second), "unknown"},
		{"ten minutes before the earliest copy", earliest.Add(-10 * time.Minute), "ready"},
	} {
		c := lossCursor{epoch: 701, first: 5, last: 7, earliest: earliest, phase: "waiting"}
		if err := pool.QueryRow(ctx, `insert into ci_loss_recovery
			(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
			values (701,5,7,8,$1,$2,'waiting') returning id`, earliest, now).Scan(&c.id); err != nil {
			t.Fatal(err)
		}
		r := receiptCoverage{stream: bus.NotificationStreamState{Epoch: row.created.UnixMicro(), FirstSeq: 1, LastSeq: 4, Now: now},
			caughtUp: true, coveredAt: now}
		if _, err := step.dedicatedReceiptsReady(ctx, c, r); err != nil {
			t.Fatal(err)
		}
		var phase string
		if err := pool.QueryRow(ctx, `select phase from ci_loss_recovery where id=$1`, c.id).Scan(&phase); err != nil {
			t.Fatal(err)
		}
		if phase != row.want {
			t.Errorf("a receipt stream created %s leaves the range %s, want %s", row.name, phase, row.want)
		}
		if _, err := pool.Exec(ctx, `delete from ci_loss_recovery`); err != nil {
			t.Fatal(err)
		}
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

// The listener stores a receipt before its copy, naming the sequence it expects the copy to take,
// and a later receipt naming the copy's own sequence where the copy landed elsewhere: later, or
// earlier where a redelivery found its copy already stored. Dispatch keeps one debt for the delivery
// and takes the copy sequence of the latest receipt the receipt stream stored, by the receipt
// stream's incarnation and then the receipt's sequence, so the loss scan looks for the copy where it
// was stored: a later receipt wins though a new stream leader stamped it with an earlier time, and a
// receipt stream created again numbers its receipts from 1 and its later receipt still wins. A
// receipt the stream stored before the one the debt holds moves nothing, nor does a second receipt
// of a notification stream copy, which is stored after its copy and names it.
// Mutants: the later receipt dropped on conflict (the debt keeps copy 5; fails); the move taken only
// to a greater sequence (copy 6 never replaces 8; fails); the move taken from an earlier receipt
// (the replayed receipt 2 moves it back to 8; fails); receipts ordered by store time (receipt 4,
// stamped earlier, loses; fails); receipts ordered by sequence alone (the re-created stream's
// receipt 1 loses; fails); the move applied to a notification stream copy (fails).
func TestALaterReceiptMovesTheDebtToTheCopysSequence(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	debt := func(guid string) (rawSeq, receiptSeq int64) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), `select raw_seq, receipt_seq from ci_receipt_debts where delivery_guid = $1`, guid).
			Scan(&rawSeq, &receiptSeq); err != nil {
			t.Fatalf("read the debt of %s: %v", guid, err)
		}
		return rawSeq, receiptSeq
	}
	apply := func(raw Raw) {
		t.Helper()
		if r := applyCommitted(t, pool, NewRegistry(), raw)[0]; r.Refused != "" || r.Parked != "" {
			t.Fatalf("apply the receipt at %d: %+v", raw.StreamSeq, r)
		}
	}
	apply(splitReceipt(t, 91, "moved", 700, 5, 1, 900))
	apply(splitReceipt(t, 91, "moved", 700, 8, 2, 900))
	if raw, receipt := debt("moved"); raw != 8 || receipt != 2 {
		t.Fatalf("after the receipt naming copy 8 the debt names copy %d from receipt %d, want copy 8 from receipt 2", raw, receipt)
	}
	apply(splitReceipt(t, 91, "moved", 700, 6, 3, 900))
	if raw, receipt := debt("moved"); raw != 6 || receipt != 3 {
		t.Fatalf("a later receipt naming the earlier copy 6 left the debt at copy %d from receipt %d, want copy 6 from receipt 3", raw, receipt)
	}
	apply(splitReceipt(t, 91, "moved", 700, 8, 2, 900))
	if raw, receipt := debt("moved"); raw != 6 || receipt != 3 {
		t.Fatalf("receipt 2 applied again moved the debt to copy %d from receipt %d, want copy 6 from receipt 3", raw, receipt)
	}
	stampedEarlier := splitReceipt(t, 91, "moved", 700, 9, 4, 900)
	stampedEarlier.PublishedAt = published(1)
	apply(stampedEarlier)
	if raw, receipt := debt("moved"); raw != 9 || receipt != 4 {
		t.Fatalf("receipt 4, stamped before receipt 3, left the debt at copy %d from receipt %d, want copy 9 from receipt 4", raw, receipt)
	}
	apply(splitReceipt(t, 91, "moved", 700, 7, 1, 901))
	if raw, receipt := debt("moved"); raw != 7 || receipt != 1 {
		t.Fatalf("a re-created receipt stream's receipt 1 left the debt at copy %d from receipt %d, want copy 7 from receipt 1", raw, receipt)
	}
	legacy := func(rawSeq, seq uint64) Raw {
		t.Helper()
		subject := contracts.GithubSubject("octo-org", "octo-repo", contracts.GithubCIKind+"."+contracts.GitHubCIReceiptKind)
		payload := fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":%q,"kind":"check_run","object_id":94,"raw_sequence":%d}`,
			readerSHA, rawSeq)
		raw := envelopeRaw(t, contracts.Envelope{Source: "envoy", SourceEventID: "legacy", Topic: subject, Payload: payload,
			DedupeKey: contracts.GitHubCIReceiptDedupeKey("legacy")}, 700, seq)
		raw.Stream = bus.Stream
		return raw
	}
	apply(legacy(3, 10))
	apply(legacy(4, 11))
	if raw, receipt := debt("legacy"); raw != 3 || receipt != 10 {
		t.Fatalf("a second notification stream receipt moved the debt to copy %d from receipt %d, want copy 3 from receipt 10", raw, receipt)
	}
}

// A loss range whose receipt coverage becomes proved at or after it was observed stops the lane
// gap it holds from marking statuses, though no fact of any head changes, so Dispatch marks every
// open head owed in that step, also when the range was ready already with coverage from before it
// was observed; a pass that only moves the coverage time of a covered range marks nothing, and a
// covered range that becomes unknown marks them again. Coverage proved before the range was
// observed clears no gap and marks nothing.
// Mutants: the coverage step marks nothing (the issue is unmarked; fails); marks only where the
// phase changes (the ready range that becomes covered is unmarked; fails).
func TestReceiptCoverageThatClearsALaneGapMarksEveryOpenHeadOwed(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	ctx := t.Context()
	w.issue("GVUP-61")
	w.exec(`insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ($1, 61, $2, 'open', 'GVUP-61')`, testRepo, headSHA(61))
	step := &RepairStep{Pool: w.pool}
	now := time.Now().UTC().Truncate(time.Microsecond)
	epoch := now.Add(-2 * time.Hour).UnixMicro()
	coverage := func(at time.Time, receiptEpoch int64) receiptCoverage {
		return receiptCoverage{stream: bus.NotificationStreamState{Epoch: receiptEpoch, FirstSeq: 1, LastSeq: 1, Now: at}, caughtUp: true, coveredAt: at}
	}
	c := lossCursor{epoch: 701, first: 5, last: 7, earliest: now.Add(-time.Hour), phase: "waiting"}
	observed := now.Add(time.Hour)
	if err := w.pool.QueryRow(ctx, `insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values (701,5,7,8,$1,$2,'waiting') returning id`, c.earliest, observed).Scan(&c.id); err != nil {
		t.Fatal(err)
	}
	ready := func(c lossCursor, r receiptCoverage) lossCursor {
		t.Helper()
		if _, err := step.dedicatedReceiptsReady(ctx, c, r); err != nil {
			t.Fatal(err)
		}
		if err := w.pool.QueryRow(ctx, `select phase, coalesce(receipt_covered_at, earliest_at), receipt_covered_epoch from ci_loss_recovery where id=$1`, c.id).
			Scan(&c.phase, &c.receiptThrough, &c.receiptEpoch); err != nil {
			t.Fatal(err)
		}
		return c
	}
	w.exec(`delete from check_states_owed`)
	if c = ready(c, coverage(now, epoch)); c.phase != "ready" || w.owed("GVUP-61") != 0 {
		t.Fatalf("coverage proved before the range was observed: phase %s, %d marks; want ready and none", c.phase, w.owed("GVUP-61"))
	}
	if c = ready(c, coverage(observed, epoch)); c.phase != "ready" || w.owed("GVUP-61") == 0 {
		t.Fatalf("coverage that reaches the range's observation: phase %s, %d marks; want ready and the open head marked owed", c.phase, w.owed("GVUP-61"))
	}
	w.exec(`delete from check_states_owed`)
	if c = ready(c, coverage(observed.Add(time.Minute), epoch)); c.phase != "ready" || w.owed("GVUP-61") != 0 {
		t.Fatalf("a later coverage time of a covered range: phase %s, %d marks; want ready and none", c.phase, w.owed("GVUP-61"))
	}
	if c = ready(c, coverage(observed.Add(2*time.Minute), epoch+1)); c.phase != "unknown" || w.owed("GVUP-61") == 0 {
		t.Fatalf("a covered range on a replaced receipt stream: phase %s, %d marks; want unknown and the open head marked owed", c.phase, w.owed("GVUP-61"))
	}
}
