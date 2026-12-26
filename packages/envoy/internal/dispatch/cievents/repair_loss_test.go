//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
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
	"github.com/sjawhar/envoy/internal/testwait"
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

func TestCIAllowanceExitRetriesUnsentRepairsBeforeLaterUnknown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		receipts []exactCIReceipt
		unknown  uint64
		targets  []uint64
	}{
		{
			name: "adjacentUnknown",
			receipts: []exactCIReceipt{
				{raw: 4, receipt: 7, id: 91, guid: "allowance-first"},
				{raw: 5, receipt: 8, id: 92, guid: "allowance-second"},
				{raw: 6, receipt: 9, id: 93, guid: "allowance-unknown"},
			},
			unknown: 6,
			targets: []uint64{4, 5, 6},
		},
		{
			name: "interveningReadable",
			receipts: []exactCIReceipt{
				{raw: 4, receipt: 8, id: 91, guid: "allowance-first"},
				{raw: 5, receipt: 9, id: 92, guid: "allowance-second"},
				{raw: 6, receipt: 10, id: 93, guid: "allowance-readable"},
				{raw: 7, receipt: 11, id: 94, guid: "allowance-unknown"},
			},
			unknown: 7,
			targets: []uint64{4, 5, 6, 7},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIAllowanceRepairRig(t, row.receipts, row.unknown)
			err := passCIAllowance(t, rig, row.unknown, row.targets)
			if err != nil {
				requireUnresolvedCISequence(t, row.unknown, err)
			}
			requireCIAllowanceRequests(t, rig, 0,
				"GET /repos/octo-org/octo-repo/installation",
				"POST /app/installations/1/access_tokens")
			if got := rig.objects.Load(); got != 0 {
				t.Errorf("cold credentials left %d object requests sent, want zero", got)
			}
			requireCIAllowanceDebts(t, rig, 0, 0)
			if got := ciAllowanceCursor(t, rig); got.after != (lossPosition{}) || got.through != 0 && got.through != int64(rig.tail) {
				t.Errorf("cold allowance exit saved cursor %+v past unsent repairs 4 and 5", got)
			}

			err = passCIAllowance(t, rig, row.unknown, row.targets)
			if err != nil {
				requireUnresolvedCISequence(t, row.unknown, err)
			}
			requireCIAllowanceRequests(t, rig, 2,
				"GET /repos/octo-org/octo-repo/check-runs/91",
				"GET /repos/octo-org/octo-repo/check-runs/92")
			requireCIAllowanceDebts(t, rig, 2, 0)
			afterWarm := ciAllowanceCursor(t, rig)
			want := interiorCursor{through: int64(rig.tail), after: lossPosition{5, int64(row.receipts[1].receipt), "allowance-second"}}
			allowed := []interiorCursor{want}
			remaining := []uint64{6}
			if row.unknown == 7 {
				readable := interiorCursor{through: 11, after: lossPosition{6, 10, "allowance-readable"}}
				allowed = append(allowed, readable)
				remaining = []uint64{6, 7}
				if afterWarm == readable {
					remaining = []uint64{7}
				}
			}
			if !slices.Contains(allowed, afterWarm) {
				t.Errorf("warm retry cursor = %+v, want legitimate sent progress at one of %+v", afterWarm, allowed)
			}
			requireUnresolvedCISequence(t, row.unknown, passCIAllowance(t, rig, row.unknown, remaining))
			requireCIAllowanceRequests(t, rig, 4)
			requireCIAllowanceDebts(t, rig, 2, 0)
			afterUnknown := ciAllowanceCursor(t, rig)
			if !slices.Contains(allowed, afterUnknown) || afterUnknown.after.raw < afterWarm.after.raw {
				t.Errorf("unknown retry cursor = %+v after %+v, want no backward movement or progress past unknown", afterUnknown, afterWarm)
			}
			settleCIAllowanceAnswers(t, rig)
		})
	}
}

func TestCIAllowanceExitKeepsSentProgressBeforeUnknown(t *testing.T) {
	t.Parallel()
	rig := newCIAllowanceRepairRig(t, []exactCIReceipt{
		{raw: 4, receipt: 7, id: 91, guid: "allowance-first"},
		{raw: 5, receipt: 8, id: 92, guid: "allowance-second"},
		{raw: 6, receipt: 9, id: 93, guid: "allowance-unknown"},
	}, 6)
	if _, err := rig.app.client.RepositoryToken(testwait.Context(t), "octo-org", "octo-repo"); err != nil {
		t.Fatal(err)
	}
	requireCIAllowanceRequests(t, rig, 0,
		"GET /repos/octo-org/octo-repo/installation",
		"POST /app/installations/1/access_tokens")
	if err := passCIAllowance(t, rig, 6, []uint64{4, 5, 6}); err != nil {
		requireUnresolvedCISequence(t, 6, err)
	}
	requireCIAllowanceRequests(t, rig, 2,
		"GET /repos/octo-org/octo-repo/check-runs/91",
		"GET /repos/octo-org/octo-repo/check-runs/92")
	requireCIAllowanceDebts(t, rig, 2, 0)
	want := interiorCursor{through: 9, after: lossPosition{5, 8, "allowance-second"}}
	if got := ciAllowanceCursor(t, rig); got != want {
		t.Errorf("sent allowance exit cursor = %+v, want %+v", got, want)
	}
	requireUnresolvedCISequence(t, 6, passCIAllowance(t, rig, 6, []uint64{6}))
	requireCIAllowanceRequests(t, rig, 4)
	requireCIAllowanceDebts(t, rig, 2, 0)
	if got := ciAllowanceCursor(t, rig); got != want {
		t.Errorf("unknown retry lost sent progress: cursor = %+v, want %+v", got, want)
	}
	settleCIAllowanceAnswers(t, rig)
}

func TestCIAllowanceExitWithoutLaterUnknownKeepsCleanProgress(t *testing.T) {
	t.Parallel()
	rig := newCIAllowanceRepairRig(t, []exactCIReceipt{
		{raw: 4, receipt: 7, id: 91, guid: "allowance-first"},
		{raw: 5, receipt: 8, id: 92, guid: "allowance-second"},
		{raw: 6, receipt: 9, id: 93, guid: "allowance-readable"},
	}, 0)
	if err := passCIAllowance(t, rig, 0, []uint64{4, 5, 6}); err != nil {
		t.Errorf("clean allowance exit: %v", err)
	}
	requireCIAllowanceRequests(t, rig, 0,
		"GET /repos/octo-org/octo-repo/installation",
		"POST /app/installations/1/access_tokens")
	requireCIAllowanceDebts(t, rig, 0, 0)
	want := interiorCursor{through: 9, after: lossPosition{5, 8, "allowance-second"}}
	if got := ciAllowanceCursor(t, rig); got != want {
		t.Errorf("no later unknown: cursor = %+v, want clean progress at %+v", got, want)
	}
	if err := rig.pass(t); err != nil {
		t.Errorf("readable remainder: %v", err)
	}
	requireCIAllowanceRequests(t, rig, 2)
	if got := ciAllowanceCursor(t, rig); got != (interiorCursor{}) {
		t.Errorf("clean sweep cursor = %+v, want reset", got)
	}
	if err := passCIAllowance(t, rig, 0, []uint64{4, 5, 6}); err != nil {
		t.Errorf("warm retry after clean sweep: %v", err)
	}
	requireCIAllowanceRequests(t, rig, 2,
		"GET /repos/octo-org/octo-repo/check-runs/91",
		"GET /repos/octo-org/octo-repo/check-runs/92")
	requireCIAllowanceDebts(t, rig, 2, 0)
	settleCIAllowanceAnswers(t, rig)
}

func newCIAllowanceRepairRig(t *testing.T, receipts []exactCIReceipt, unknown uint64) *exactCIRepairRig {
	t.Helper()
	rig := newExactCIRepairRig(t, receipts...)
	for _, seq := range []uint64{4, 5} {
		if err := rig.js.DeleteMsg(bus.Stream, seq); err != nil {
			t.Fatal(err)
		}
	}
	rig.step.ReadsPerPass = 2
	rig.fault.Before(func(read bustest.StoredRead) {
		if read.Kind != bustest.SequenceRead {
			return
		}
		rig.fault.Heal()
		if read.Seq+1 == unknown {
			rig.fault.Fail(bustest.SequenceRead, "", -1)
		}
	})
	return rig
}

func passCIAllowance(t *testing.T, rig *exactCIRepairRig, unknown uint64, wantReads []uint64) error {
	t.Helper()
	cursor := ciAllowanceCursor(t, rig)
	through := cursor.through
	if through == 0 {
		through = int64(rig.tail)
	}
	page, err := rig.step.receiptPage(testwait.Context(t), rig.epoch, 1, through, cursor.after, lossReceiptScanLimit)
	if err != nil || len(page) == 0 {
		t.Fatalf("read selected allowance page after %+v: %d receipts, %v", cursor, len(page), err)
	}
	rig.fault.Heal()
	if uint64(page[0].rawSeq) == unknown {
		rig.fault.Fail(bustest.SequenceRead, "", -1)
	}
	before, snapshots := len(rig.fault.Reads()), rig.info.Detailed()
	passErr := rig.pass(t)
	reads := rig.fault.Reads()[before:]
	if len(reads) != len(wantReads) {
		t.Errorf("allowance presence reads = %+v, want raw sequences %v", reads, wantReads)
	}
	for i, read := range reads {
		if i < len(wantReads) && (read.Kind != bustest.SequenceRead || read.Seq != wantReads[i] ||
			!read.NoHeader || read.Unread != (read.Seq == unknown)) {
			t.Errorf("allowance exact read %d = %+v, want sequence %d and unread=%v", i, read, wantReads[i], wantReads[i] == unknown)
		}
	}
	if got := rig.info.Detailed() - snapshots; got != 1 {
		t.Errorf("allowance pass used %d detailed snapshots, want one", got)
	}
	return passErr
}

func ciAllowanceCursor(t *testing.T, rig *exactCIRepairRig) interiorCursor {
	t.Helper()
	var cursor interiorCursor
	if err := rig.pool.QueryRow(testwait.Context(t), `select coalesce(max(through_seq),0), coalesce(max(after_raw),0),
		coalesce(max(after_receipt),0), coalesce(max(after_guid),'') from ci_loss_interior_scan where stream_epoch=$1`, rig.epoch).
		Scan(&cursor.through, &cursor.after.raw, &cursor.after.receipt, &cursor.after.guid); err != nil {
		t.Fatal(err)
	}
	return cursor
}

func requireCIAllowanceRequests(t *testing.T, rig *exactCIRepairRig, start int, want ...string) {
	t.Helper()
	requests := rig.app.requests()
	var got []string
	if start <= len(requests) {
		for _, request := range requests[start:] {
			got = append(got, request.method+" "+request.path)
		}
	}
	if start > len(requests) || !slices.Equal(got, want) {
		t.Errorf("allowance requests after %d of %d = %v, want %v", start, len(requests), got, want)
	}
}

func requireCIAllowanceDebts(t *testing.T, rig *exactCIRepairRig, claimed, answered int) {
	t.Helper()
	for i, receipt := range rig.receipts {
		var gotClaimed, gotAnswered int64
		var checked bool
		if err := rig.pool.QueryRow(testwait.Context(t), `select claimed_through,answered_through,recovery_checked
			from ci_receipt_debts where stream_epoch=$1 and delivery_guid=$2`, rig.epoch, receipt.guid).
			Scan(&gotClaimed, &gotAnswered, &checked); err != nil {
			t.Fatal(err)
		}
		var wantClaimed, wantAnswered int64
		if i < claimed {
			wantClaimed = int64(rig.tail) + int64(i)
		}
		if i < answered {
			wantAnswered = int64(rig.tail) + int64(i)
		}
		if gotClaimed != wantClaimed || gotAnswered != wantAnswered || checked {
			t.Errorf("allowance debt %s: claimed=%d answered=%d checked=%v, want %d/%d/false",
				receipt.guid, gotClaimed, gotAnswered, checked, wantClaimed, wantAnswered)
		}
	}
	stream, err := rig.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if got := stream.State.LastSeq - rig.tail; got != uint64(claimed) {
		t.Errorf("allowance published %d repair answers, want %d", got, claimed)
	}
	var stored int
	if err := rig.pool.QueryRow(testwait.Context(t), `select count(*) from ci_check_runs`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != answered {
		t.Errorf("allowance canonical object rows = %d, want %d after intake", stored, answered)
	}
}

func settleCIAllowanceAnswers(t *testing.T, rig *exactCIRepairRig) {
	t.Helper()
	stream, err := rig.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	if stream.State.LastSeq != rig.tail+2 {
		t.Errorf("cannot apply two allowance repair answers: stream tail = %d, want %d", stream.State.LastSeq, rig.tail+2)
		return
	}
	rig.applyRepairAnswers(t, 2)
	requireCIAllowanceDebts(t, rig, 2, 2)
}
