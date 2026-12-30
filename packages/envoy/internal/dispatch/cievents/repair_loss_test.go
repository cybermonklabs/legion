package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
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
	raw.Stream = testnatsstream.NotificationsStream
	if r := applyCommitted(t, pool, NewRegistry(), raw)[0]; r.Refused != RefusedSubject {
		t.Errorf("dedicated receipt on notification transport: %+v, want subject refusal", r)
	}
}

// A receipt names a lower bound of its copy's sequence, so a loss range of the copy stream reads
// every object whose delivery is still uncovered and whose receipt names a sequence at or before the
// range's last copy: one named just before the range may have lost its copy in it. Where the stream
// retained copies past the range when it was recorded, it reads them only once the copy intake has
// applied through those copies or the stream no longer holds any of them, so a copy that landed just
// after the range has been applied, and its delivery covered, or is itself lost. An applied
// delivery, a receipt of another copy stream incarnation and one naming a retained copy are not
// read, and each object is read once.
// Mutants: the range read as the receipts it holds alone (check run 94, named at copy 4 before the
// range 5-7, is not read; fails); no wait for the retained copies (the range is read at copy 4;
// fails); retained copies that expired unapplied waited for (nothing is read; fails).
func TestDedicatedLossUsesReceiptCoverageAndCopyEpoch(t *testing.T) {
	t.Parallel()
	recoverDedicatedLoss(t, false)
}

func TestALostRangeWithoutItsSettledReceiptsEndsTheSame(t *testing.T) {
	t.Parallel()
	recoverDedicatedLoss(t, true)
}

func recoverDedicatedLoss(t *testing.T, discard bool) {
	t.Helper()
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
		{92, "old-incarnation", copyInfo.Epoch - 1, 7}, {93, "still-present", copyInfo.Epoch, 9},
		{94, "bound-before-range", copyInfo.Epoch, 4}, {95, "applied-before-range", copyInfo.Epoch, 3},
		{96, "applied-in-the-range", copyInfo.Epoch, 7}} {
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
		case "GET /repos/octo-org/octo-repo/check-runs/91", "GET /repos/octo-org/octo-repo/check-runs/94":
			reads.Add(1)
			fmt.Fprintf(w, `{"id":%s,"head_sha":%q,"status":"completed"}`, path.Base(r.URL.Path), readerSHA)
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
	if _, err := pool.Exec(ctx, `insert into applied_deliveries (delivery_id, effect) values ('applied-before-range', 'ci_check_run')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,$2,4,now(),now())`, envoybustest.DispatchCIDurable, copyInfo.Epoch); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into applied_deliveries (delivery_id, effect) values ('applied-in-the-range', 'ci_check_run')`); err != nil {
		t.Fatal(err)
	}
	if discard {
		if discarded, err := DiscardSettledReceipts(ctx, pool, time.Now().Add(-time.Hour)); err != nil || discarded != 2 {
			t.Fatalf("discarded %d settled receipts, %v; want 2", discarded, err)
		}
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
		_, err := CaptureCILoss(ctx, tx, envoybustest.DispatchCIDurable, copyInfo.Epoch, 4, receiptInfo.Now, stream)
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
	if err != nil || consumer.AckFloorStreamSeq != uint64(len(raws)) {
		t.Fatalf("receipt durable before recording checkpoint: %+v, %v", consumer, err)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,
		consumer_created,ledger_from,ledger_checked_epoch,ledger_checked_consumer_created,ledger_checked_seq)
		values ($1,0,$2,$3,now(),now(),$4,0,$2,$4,$3)`, cievidence.ReceiptsDurable, receiptInfo.Epoch, len(raws), consumer.Created); err != nil {
		t.Fatal(err)
	}
	pass(0) // A notification checkpoint cannot authorize a dedicated copy repair, even at the same epoch and sequence.
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,$2,4,now(),now())`, envoybustest.DispatchCICopiesPosition, copyInfo.Epoch); err != nil {
		t.Fatal(err)
	}
	pass(0)
	if err := js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 10}); err != nil {
		t.Fatal(err)
	}
	pass(2)
	pass(2)
	for seq := uint64(1); seq <= 2; seq++ {
		var data []byte
		answer, err := js.GetMsg(testnatsstream.NotificationsStream, seq)
		if err == nil {
			data = answer.Data
		}
		var envelope contracts.Envelope
		if err != nil || json.Unmarshal(data, &envelope) != nil {
			t.Fatalf("read repair response %d from notification stream: %s, %v", seq, data, err)
		}
		r, err := contracts.DecodeCIRepair([]byte(envelope.Payload))
		if err != nil || r.Boundary != 9 || r.BoundaryEpoch != copyInfo.Epoch {
			t.Fatalf("repair answer %d has %+v, %v; want copy boundary epoch %d, sequence 9", seq, r, err, copyInfo.Epoch)
		}
		msg := envelopeRaw(t, envelope, copyInfo.Epoch+100, seq)
		msg.Stream = testnatsstream.NotificationsStream
		decoded, err := Decode(msg)
		if err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			return finishReceipt(ctx, tx, decoded, []Applied{{Repo: "octo-org/octo-repo", SHA: readerSHA}})
		}); err != nil {
			t.Fatal(err)
		}
	}
	var answered int
	if err := pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where answered_through >= raw_seq`).Scan(&answered); err != nil || answered != 3 {
		t.Fatalf("settled %d receipt debts (err=%v), want both lost copies of check run 91 and the one of 94", answered, err)
	}
	var phase, reason string
	if err := pool.QueryRow(ctx, `select phase, unknown_reason from ci_loss_recovery`).Scan(&phase, &reason); err != nil || phase != "ready" || reason != "" {
		t.Fatalf("the lost range ended %s %q, %v; want ready", phase, reason, err)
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
	stream := envoybustest.NotificationStreamState{Epoch: 701, FirstSeq: 5, LastSeq: 8, Now: now}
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

// Receipt coverage is proved only through a receipt durable that delivers every retained receipt,
// is acknowledged one receipt at a time, and redelivers without limit, as the declared topology
// creates it: a durable re-created with DeliverNew starts at the tail and skips retained receipts,
// one with no acknowledgements moves its floor as it delivers, and one with a delivery limit moves
// its floor past a receipt whose deliveries ran out, so each can show a floor at the tail that
// Dispatch never read. Each keeps the coverage unproved, though the floor and Dispatch's position
// reach the tail. A durable set back to these policies in place keeps the floor its limit moved, so
// a declared durable whose floor the intake once found past a receipt it never committed
// (ack_unproved_at) also proves nothing until it is created again, nor does one whose commit ledger
// starts at or past the stream's first retained receipt (ledger_from), since the receipts below the
// ledger's start were never checked.
// Mutants: the consumer's policies not read (the DeliverNew durable proves coverage; fails); the
// delivery limit not read (the durable limited to one delivery proves coverage; fails); the
// unproved floor or the ledger start not read (fails).
func TestReceiptCoverageNeedsADurableThatDeliversAllAndIsAcknowledged(t *testing.T) {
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
	if err := js.DeleteConsumer(cievidence.ReceiptsStream, cievidence.ReceiptsDurable); err != nil {
		t.Fatalf("remove the provisioned receipt durable: %v", err)
	}
	for range 3 {
		if _, err := js.Publish(cievidence.ReceiptsSubjectPrefix+"octo-org.octo-repo.check_run.completed", []byte("receipt")); err != nil {
			t.Fatal(err)
		}
	}
	step := NewRepairStep(pool, &lanerepair.Publisher{Bus: client, RawStream: cievidence.CopiesStream}, nil)
	for _, row := range []struct {
		name       string
		deliver    natsgo.DeliverPolicy
		ack        natsgo.AckPolicy
		maxDeliver int
		caughtUp   bool
	}{
		{"DeliverNew with explicit acknowledgements", natsgo.DeliverNewPolicy, natsgo.AckExplicitPolicy, 0, false},
		{"DeliverAll with no acknowledgements", natsgo.DeliverAllPolicy, natsgo.AckNonePolicy, 0, false},
		{"DeliverAll with explicit acknowledgements and one delivery each", natsgo.DeliverAllPolicy, natsgo.AckExplicitPolicy, 1, false},
		{"DeliverAll with explicit acknowledgements", natsgo.DeliverAllPolicy, natsgo.AckExplicitPolicy, 0, true},
	} {
		if _, err := js.AddConsumer(cievidence.ReceiptsStream, &natsgo.ConsumerConfig{Durable: cievidence.ReceiptsDurable,
			FilterSubject: cievidence.ReceiptsSubjects, DeliverPolicy: row.deliver, AckPolicy: row.ack, MaxDeliver: row.maxDeliver}); err != nil {
			t.Fatal(err)
		}
		if row.deliver == natsgo.DeliverAllPolicy {
			msgs, err := client.FetchCIFrom(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable, 3, 5*time.Second)
			if err != nil || len(msgs) != 3 {
				t.Fatalf("%s: fetched %d receipts, %v; want 3", row.name, len(msgs), err)
			}
			for _, msg := range msgs {
				if row.ack == natsgo.AckExplicitPolicy {
					if err := msg.Ack(); err != nil {
						t.Fatal(err)
					}
				}
			}
		}
		state, err := client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
		if err != nil {
			t.Fatal(err)
		}
		var consumer envoybustest.CIConsumerState
		testwait.Until(t, row.name+": the durable's floor at the tail", func() (envoybustest.CIConsumerState, bool) {
			consumer, err = client.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
			return consumer, err == nil && consumer.AckFloorStreamSeq == state.LastSeq
		})
		if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,consumer_created,ledger_from)
			values ($1,0,$2,$3,now(),now(),$4,0)`, cievidence.ReceiptsDurable, state.Epoch, int64(state.LastSeq), consumer.Created); err != nil {
			t.Fatal(err)
		}
		if row.caughtUp {
			if r, err := step.readReceiptCoverage(ctx); err != nil || r.caughtUp {
				t.Errorf("a checkpoint written by the previous build proves coverage %t, %v; want false", r.caughtUp, err)
			}
		}
		if _, err := pool.Exec(ctx, `update ci_event_positions set ledger_checked_epoch = stream_epoch,
			ledger_checked_consumer_created = consumer_created, ledger_checked_seq = last_applied_seq where durable = $1`,
			cievidence.ReceiptsDurable); err != nil {
			t.Fatal(err)
		}
		r, err := step.readReceiptCoverage(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if r.caughtUp != row.caughtUp {
			t.Errorf("a receipt durable with %s proves coverage %t, want %t", row.name, r.caughtUp, row.caughtUp)
		}
		if row.caughtUp {
			if _, err := pool.Exec(ctx, `update ci_event_positions set last_applied_seq = 2, ledger_checked_seq = 2 where durable = $1`,
				cievidence.ReceiptsDurable); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `update ci_event_positions set last_applied_seq = 3 where durable = $1`,
				cievidence.ReceiptsDurable); err != nil {
				t.Fatal(err)
			}
			if r, err := step.readReceiptCoverage(ctx); err != nil || r.caughtUp {
				t.Errorf("an old writer advanced the position past the verified floor: coverage %t, %v; want false", r.caughtUp, err)
			}
			for _, set := range []string{
				`ledger_checked_seq = 3, ledger_checked_epoch = stream_epoch - 1`,
				`ledger_checked_epoch = stream_epoch, ledger_checked_consumer_created = consumer_created - 1`,
			} {
				if _, err := pool.Exec(ctx, `update ci_event_positions set `+set+` where durable = $1`, cievidence.ReceiptsDurable); err != nil {
					t.Fatal(err)
				}
				if r, err := step.readReceiptCoverage(ctx); err != nil || r.caughtUp {
					t.Errorf("a receipt ledger with %s proves coverage %t, %v; want false", set, r.caughtUp, err)
				}
			}
			if _, err := pool.Exec(ctx, `update ci_event_positions set ledger_checked_consumer_created = consumer_created where durable = $1`,
				cievidence.ReceiptsDurable); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `update ci_event_positions set ack_unproved_at = now() where durable = $1`, cievidence.ReceiptsDurable); err != nil {
				t.Fatal(err)
			}
			if r, err := step.readReceiptCoverage(ctx); err != nil || r.caughtUp {
				t.Errorf("a receipt durable whose floor once passed a receipt Dispatch never committed proves coverage %t, %v; want false", r.caughtUp, err)
			}
			for _, ledger := range []string{"null", "1"} {
				if _, err := pool.Exec(ctx, `update ci_event_positions set ack_unproved_at = null, ledger_from = `+ledger+` where durable = $1`, cievidence.ReceiptsDurable); err != nil {
					t.Fatal(err)
				}
				if r, err := step.readReceiptCoverage(ctx); err != nil || r.caughtUp {
					t.Errorf("a receipt durable whose ledger starts at %s, not before the stream's first receipt 1, proves coverage %t, %v; want false", ledger, r.caughtUp, err)
				}
			}
		}
		if err := js.DeleteConsumer(cievidence.ReceiptsStream, cievidence.ReceiptsDurable); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `delete from ci_event_positions where durable = $1`, cievidence.ReceiptsDurable); err != nil {
			t.Fatal(err)
		}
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
		stream: envoybustest.NotificationStreamState{Epoch: now.Add(-2 * time.Hour).UnixMicro(),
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

// The listener stores a receipt before its copy, up to a minute earlier, and each hub server's
// clock may be up to the 5-minute margin off the database's, so the receipt stream's clock may run
// up to ten minutes behind the copy stream's: a receipt stream whose oldest retained receipt is
// less than eleven minutes older than a range's earliest copy may have dropped that copy's receipt,
// and the first proof of the range's coverage reads it unknown. A stream that still holds a receipt
// more than eleven minutes older proves it, and so does a later pass, which starts from the coverage
// the first proved. A range that starts at a copy stream's first sequence counts its earliest copy
// from the stream's creation, since Dispatch may first observe the stream long after its first
// copies, so it needs the receipts from eleven minutes before that.
// Mutants: the oldest retained receipt compared with the earliest copy alone (the range becomes
// ready; fails); a lead of one minute with no clock skew (three minutes reads ready; fails); a skew
// of one server's margin alone (eight minutes reads ready; fails); the observed earliest copy taken
// for a range from the first sequence (fails).
func TestDedicatedLossNeedsTheReceiptsStoredBeforeItsEarliestCopy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := storetest.Open(t).Pool
	step := &RepairStep{Pool: pool}
	now := time.Now().UTC().Truncate(time.Microsecond)
	earliest := now.Add(-time.Hour)
	for _, row := range []struct {
		name   string
		oldest time.Time
		want   string
	}{
		{"ten seconds before the earliest copy", earliest.Add(-10 * time.Second), "unknown"},
		{"three minutes before the earliest copy", earliest.Add(-3 * time.Minute), "unknown"},
		{"eight minutes before the earliest copy", earliest.Add(-8 * time.Minute), "unknown"},
		{"twelve minutes before the earliest copy", earliest.Add(-12 * time.Minute), "ready"},
	} {
		var id int64
		if err := pool.QueryRow(ctx, `insert into ci_loss_recovery
			(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
			values (701,5,7,8,$1,$2,'waiting') returning id`, earliest, now).Scan(&id); err != nil {
			t.Fatal(err)
		}
		r := receiptCoverage{stream: envoybustest.NotificationStreamState{Epoch: now.Add(-2 * time.Hour).UnixMicro(),
			FirstSeq: 2, LastSeq: 4, FirstTime: row.oldest, Now: now}, caughtUp: true, coveredAt: now}
		if _, err := step.dedicatedReceiptsReady(ctx, lossCursor{id: id, epoch: 701, first: 5, last: 7, earliest: earliest,
			receiptThrough: earliest, phase: "waiting"}, r); err != nil {
			t.Fatal(err)
		}
		var phase string
		if err := pool.QueryRow(ctx, `select phase from ci_loss_recovery where id=$1`, id).Scan(&phase); err != nil {
			t.Fatal(err)
		}
		if phase != row.want {
			t.Errorf("a receipt stream whose oldest receipt is %s leaves the range %s, want %s", row.name, phase, row.want)
		}
		if row.want == "ready" {
			r.stream.FirstTime, r.stream.Now, r.coveredAt = now.Add(-10*time.Second), now.Add(time.Minute), now.Add(time.Minute)
			if _, err := step.dedicatedReceiptsReady(ctx, lossCursor{id: id, epoch: 701, first: 5, last: 7, earliest: earliest,
				receiptThrough: now, receiptEpoch: r.stream.Epoch, phase: "ready"}, r); err != nil {
				t.Fatal(err)
			}
			if err := pool.QueryRow(ctx, `select phase from ci_loss_recovery where id=$1`, id).Scan(&phase); err != nil || phase != "ready" {
				t.Errorf("a later pass from the proved coverage leaves the range %s, %v; want ready", phase, err)
			}
		}
		if _, err := pool.Exec(ctx, `delete from ci_loss_recovery`); err != nil {
			t.Fatal(err)
		}
	}
	created := earliest.Add(-30 * time.Minute)
	var id int64
	if err := pool.QueryRow(ctx, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values ($1,1,3,4,$2,$3,'waiting') returning id`, created.UnixMicro(), earliest, now).Scan(&id); err != nil {
		t.Fatal(err)
	}
	r := receiptCoverage{stream: envoybustest.NotificationStreamState{Epoch: now.Add(-2 * time.Hour).UnixMicro(),
		FirstSeq: 2, LastSeq: 4, FirstTime: earliest.Add(-2 * time.Minute), Now: now}, caughtUp: true, coveredAt: now}
	if _, err := step.dedicatedReceiptsReady(ctx, lossCursor{id: id, epoch: created.UnixMicro(), first: 1, last: 3, earliest: earliest,
		receiptThrough: earliest, phase: "waiting"}, r); err != nil {
		t.Fatal(err)
	}
	var phase string
	if err := pool.QueryRow(ctx, `select phase from ci_loss_recovery where id=$1`, id).Scan(&phase); err != nil || phase != "unknown" {
		t.Errorf("a range from a copy stream's first sequence, created 30 minutes before Dispatch observed it, with receipts kept from 2 minutes before, is %s, %v; want unknown", phase, err)
	}
	if _, err := pool.Exec(ctx, `delete from ci_loss_recovery`); err != nil {
		t.Fatal(err)
	}
	recent := now.Add(-2 * time.Minute)
	if err := pool.QueryRow(ctx, `insert into ci_loss_recovery
		(stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values (701,5,7,8,$1,$2,'waiting') returning id`, recent, now).Scan(&id); err != nil {
		t.Fatal(err)
	}
	r = receiptCoverage{stream: envoybustest.NotificationStreamState{Epoch: now.Add(-2 * time.Hour).UnixMicro(),
		FirstSeq: 1, LastSeq: 4, MaxAge: 5 * time.Minute, Now: now}, caughtUp: true, coveredAt: now}
	if _, err := step.dedicatedReceiptsReady(ctx, lossCursor{id: id, epoch: 701, first: 5, last: 7, earliest: recent,
		receiptThrough: recent, phase: "waiting"}, r); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `select phase from ci_loss_recovery where id=$1`, id).Scan(&phase); err != nil || phase != "ready" {
		t.Errorf("a receipt stream that dropped no receipt, with a retention shorter than the lead, leaves the range %s, %v; want ready", phase, err)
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
		stream:   envoybustest.NotificationStreamState{Epoch: now.Add(-2 * time.Hour).UnixMicro(), FirstSeq: 1, LastSeq: 1, Now: now},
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
		stream:   envoybustest.NotificationStreamState{Epoch: replacement, FirstSeq: 1, LastSeq: 4, Now: now},
		caughtUp: true, coveredAt: now,
	}
	if ready, err := step.dedicatedReceiptsReady(ctx, c, r); err != nil || ready {
		t.Fatalf("a caught-up durable on a different receipt incarnation cannot extend the proof: ready=%t, %v", ready, err)
	}
}

// The listener stores one receipt each time it takes a delivery, before the copy, naming the
// sequence after the copy stream's last as it read it: a lower bound of the sequence the copy takes,
// for the attempt that stores the copy and for every earlier one, and past the copy for an attempt
// that finds it stored already. Dispatch keeps one debt for the delivery and the lowest copy sequence
// any of its receipts names, with that receipt's sequence, so the loss scan holds a lower bound of
// the copy whatever order the receipts arrive in. The lowest bound is kept also while the repair
// has claimed the debt's read or answered it, so a claim given back without a read leaves the debt
// at the lowest copy any receipt named; a lower bound cannot open an answered debt again, and a
// receipt of an answered delivery into a replaced copy stream adds no debt.
// Mutants: a lower receipt dropped on conflict (the debt keeps copy 8; fails); a higher receipt
// taken (copy 9 replaces 5; fails); a lower bound refused while the read is claimed (the debt keeps
// copy 7 after the claim is given back; fails); a lower bound refused once answered (the debt keeps
// copy 5; fails); an answered delivery given a debt in a replaced copy stream (fails); the move
// applied to a notification stream copy (fails).
func TestADeliverysLowestReceiptBoundsItsCopy(t *testing.T) {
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
	apply(splitReceipt(t, 91, "bounded", 700, 8, 1, 900))
	apply(splitReceipt(t, 91, "bounded", 700, 5, 2, 900))
	if raw, receipt := debt("bounded"); raw != 5 || receipt != 2 {
		t.Fatalf("an earlier attempt's receipt naming copy 5 left the debt at copy %d from receipt %d, want copy 5 from receipt 2", raw, receipt)
	}
	apply(splitReceipt(t, 91, "bounded", 700, 9, 3, 900))
	if raw, receipt := debt("bounded"); raw != 5 || receipt != 2 {
		t.Fatalf("a later attempt's receipt naming copy 9 moved the debt to copy %d from receipt %d, want copy 5 from receipt 2", raw, receipt)
	}
	apply(splitReceipt(t, 91, "bounded", 700, 5, 1, 901))
	if raw, receipt := debt("bounded"); raw != 5 || receipt != 2 {
		t.Fatalf("a receipt naming the same copy 5 moved the debt to copy %d from receipt %d, want copy 5 from receipt 2", raw, receipt)
	}
	if _, err := pool.Exec(t.Context(), `update ci_receipt_debts set answered_through = 5 where delivery_guid = 'bounded'`); err != nil {
		t.Fatal(err)
	}
	apply(splitReceipt(t, 91, "bounded", 700, 3, 4, 901))
	var uncovered bool
	if err := pool.QueryRow(t.Context(), `select exists (select 1 from ci_receipt_uncovered where delivery_guid = 'bounded')`).Scan(&uncovered); err != nil {
		t.Fatal(err)
	}
	if raw, receipt := debt("bounded"); raw != 3 || receipt != 4 || uncovered {
		t.Fatalf("a receipt naming copy 3 after the repair answered copy 5 left the debt at copy %d from receipt %d, uncovered %t; want copy 3 from receipt 4, answered", raw, receipt, uncovered)
	}
	apply(splitReceipt(t, 91, "bounded", 702, 3, 5, 901))
	var debts int
	if err := pool.QueryRow(t.Context(), `select count(*) from ci_receipt_debts where delivery_guid = 'bounded'`).Scan(&debts); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `select exists (select 1 from ci_receipt_uncovered where delivery_guid = 'bounded')`).Scan(&uncovered); err != nil {
		t.Fatal(err)
	}
	if debts != 1 || uncovered {
		t.Fatalf("a receipt into a replaced copy stream after the repair answered the delivery left %d debts, uncovered %t; want the one answered debt", debts, uncovered)
	}
	apply(splitReceipt(t, 96, "claimed", 700, 7, 6, 901))
	if _, err := pool.Exec(t.Context(), `update ci_receipt_debts set claimed_through = 7 where delivery_guid = 'claimed'`); err != nil {
		t.Fatal(err)
	}
	apply(splitReceipt(t, 96, "claimed", 700, 4, 7, 901))
	if raw, receipt := debt("claimed"); raw != 4 || receipt != 7 {
		t.Fatalf("a receipt naming copy 4 while the repair's read of copy 7 is claimed left the debt at copy %d from receipt %d, want copy 4 from receipt 7", raw, receipt)
	}
	if _, err := pool.Exec(t.Context(), `update ci_receipt_debts set claimed_through = 0 where delivery_guid = 'claimed'`); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `select exists (select 1 from ci_receipt_uncovered where delivery_guid = 'claimed' and raw_seq = 4)`).Scan(&uncovered); err != nil {
		t.Fatal(err)
	}
	if !uncovered {
		t.Fatalf("the claim given back without a read left the debt of copy 4 covered or moved; want it open at copy 4")
	}
	legacy := func(rawSeq, seq uint64) Raw {
		t.Helper()
		subject := contracts.GithubSubject("octo-org", "octo-repo", contracts.GithubCIKind+"."+contracts.GitHubCIReceiptKind)
		payload := fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":%q,"kind":"check_run","object_id":94,"raw_sequence":%d}`,
			readerSHA, rawSeq)
		raw := envelopeRaw(t, contracts.Envelope{Source: "envoy", SourceEventID: "legacy", Topic: subject, Payload: payload,
			DedupeKey: contracts.GitHubCIReceiptDedupeKey("legacy")}, 700, seq)
		raw.Stream = testnatsstream.NotificationsStream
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
		return receiptCoverage{stream: envoybustest.NotificationStreamState{Epoch: receiptEpoch, FirstSeq: 1, LastSeq: 1, Now: at}, caughtUp: true, coveredAt: at}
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

func TestCIAllowanceExitRetriesUnsentRepairsBeforeLaterUnknown(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		receipts    []exactCIReceipt
		unknown     uint64
		targets     []uint64
		coldCursor  interiorCursor
		warmCursor  interiorCursor
		stallCursor interiorCursor
		remaining   []uint64
	}{
		{
			name: "adjacentUnknown",
			receipts: []exactCIReceipt{
				{raw: 4, receipt: 7, id: 91, guid: "allowance-first"},
				{raw: 5, receipt: 8, id: 92, guid: "allowance-second"},
				{raw: 6, receipt: 9, id: 93, guid: "allowance-unknown"},
			},
			unknown:     6,
			targets:     []uint64{4, 5, 6},
			coldCursor:  interiorCursor{through: 9},
			warmCursor:  interiorCursor{through: 9, after: lossPosition{5, 8, "allowance-second"}},
			stallCursor: interiorCursor{through: 9, after: lossPosition{5, 8, "allowance-second"}},
			remaining:   []uint64{6},
		},
		{
			name: "interveningReadable",
			receipts: []exactCIReceipt{
				{raw: 4, receipt: 8, id: 91, guid: "allowance-first"},
				{raw: 5, receipt: 9, id: 92, guid: "allowance-second"},
				{raw: 6, receipt: 10, id: 93, guid: "allowance-readable"},
				{raw: 7, receipt: 11, id: 94, guid: "allowance-unknown"},
			},
			unknown:     7,
			targets:     []uint64{4, 5, 6, 7},
			coldCursor:  interiorCursor{through: 11},
			warmCursor:  interiorCursor{through: 11, after: lossPosition{5, 9, "allowance-second"}},
			stallCursor: interiorCursor{through: 11, after: lossPosition{6, 10, "allowance-readable"}},
			remaining:   []uint64{6, 7},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIAllowanceRepairRig(t, row.receipts, row.unknown, 4, 5)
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
			if got := ciAllowanceCursor(t, rig); got != row.coldCursor {
				t.Errorf("cold allowance exit cursor = %+v, want %+v", got, row.coldCursor)
			}

			err = passCIAllowance(t, rig, row.unknown, row.targets)
			if err != nil {
				requireUnresolvedCISequence(t, row.unknown, err)
			}
			requireCIAllowanceRequests(t, rig, 2,
				"GET /repos/octo-org/octo-repo/check-runs/91",
				"GET /repos/octo-org/octo-repo/check-runs/92")
			requireCIAllowanceDebts(t, rig, 2, 0)
			if got := ciAllowanceCursor(t, rig); got != row.warmCursor {
				t.Errorf("warm retry cursor = %+v, want %+v", got, row.warmCursor)
			}
			requireUnresolvedCISequence(t, row.unknown, passCIAllowance(t, rig, row.unknown, row.remaining))
			requireCIAllowanceRequests(t, rig, 4)
			requireCIAllowanceDebts(t, rig, 2, 0)
			if got := ciAllowanceCursor(t, rig); got != row.stallCursor {
				t.Errorf("unknown retry cursor = %+v, want %+v", got, row.stallCursor)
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
	}, 6, 4, 5)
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
	}, 0, 4, 5)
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

func newCIAllowanceRepairRig(t *testing.T, receipts []exactCIReceipt, unknown uint64, deleted ...uint64) *exactCIRepairRig {
	t.Helper()
	rig := newExactCIRepairRig(t, receipts...)
	for _, seq := range deleted {
		if err := rig.js.DeleteMsg(testnatsstream.NotificationsStream, seq); err != nil {
			t.Fatal(err)
		}
	}
	rig.step.ReadsPerPass = 2
	rig.fault.Before(func(read envoybustest.StoredRead) {
		if read.Kind != envoybustest.SequenceRead {
			return
		}
		rig.fault.Heal()
		if read.Seq+1 == unknown {
			rig.fault.Fail(envoybustest.SequenceRead, "", -1)
		}
	})
	return rig
}

func passCIAllowance(t *testing.T, rig *exactCIRepairRig, unknown uint64, wantReads []uint64) error {
	t.Helper()
	return passCIAllowanceWithBudget(t, rig, unknown, wantReads, rig.step.readsPerPass())
}

func passCIAllowanceWithBudget(t *testing.T, rig *exactCIRepairRig, unknown uint64, wantReads []uint64, budget int) error {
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
		rig.fault.Fail(envoybustest.SequenceRead, "", -1)
	}
	before, snapshots := len(rig.fault.Reads()), rig.info.Detailed()
	passErr := rig.step.recoverLoss(githubreads.WithBudget(testwait.Context(t), budget))
	reads := rig.fault.Reads()[before:]
	if len(reads) != len(wantReads) {
		t.Errorf("allowance presence reads = %+v, want raw sequences %v", reads, wantReads)
	}
	for i, read := range reads {
		if i < len(wantReads) && (read.Kind != envoybustest.SequenceRead || read.Seq != wantReads[i] ||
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
	stream, err := rig.js.StreamInfo(testnatsstream.NotificationsStream)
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
	stream, err := rig.js.StreamInfo(testnatsstream.NotificationsStream)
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

func TestCICrossPageUnknownWrapsToRetryUnsentRepair(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		deleted       uint64
		checkedBefore uint64
		recreate      bool
		transient     bool
		firstReads    []uint64
		warmReads     []uint64
		warmUnknown   bool
	}{
		{name: "firstRow", deleted: 4, firstReads: ciPageSequences(4, 131), warmReads: ciPageSequences(4, 131)},
		{name: "savedTupleEquality", deleted: 131, checkedBefore: 131, firstReads: []uint64{131}, warmReads: []uint64{131, 132}, warmUnknown: true},
		{name: "recreatedStep", deleted: 4, recreate: true, firstReads: ciPageSequences(4, 131), warmReads: ciPageSequences(4, 131)},
		{name: "transientFinalSnapshot", deleted: 4, transient: true, firstReads: ciPageSequences(4, 131), warmReads: ciPageSequences(4, 131)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIAllowanceRepairRig(t, ciPageReceipts(129), 132, row.deleted)
			if row.checkedBefore != 0 {
				coverCIPageReceipts(t, rig, 4, 130)
			}
			if err := passCIAllowance(t, rig, 132, row.firstReads); err != nil {
				t.Fatalf("full page before later Unknown: %v", err)
			}
			first := interiorCursor{through: 261, after: lossPosition{131, 260, "page-127"}}
			requireCIPageCursor(t, rig, first)
			requireCIAllowanceRequests(t, rig, 0,
				"GET /repos/octo-org/octo-repo/installation", "POST /app/installations/1/access_tokens")
			requireCIPageDebts(t, rig, 0, false, row.checkedBefore)
			if row.recreate {
				recreateCIPageStep(rig)
			}
			if row.transient {
				rig.info.Hooks(nil, func(detailed bool, data []byte) ([]byte, error) {
					if detailed {
						return []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","state":`), nil
					}
					return data, nil
				})
			}
			requireUnresolvedCISequence(t, 132, passCIAllowance(t, rig, 132, []uint64{132}))
			requireCIPageCursor(t, rig, interiorCursor{through: 261})
			requireCIAllowanceRequests(t, rig, 2)
			requireCIPageDebts(t, rig, 0, false, row.checkedBefore)
			rig.info.Hooks(nil, nil)
			if row.recreate {
				recreateCIPageStep(rig)
			}
			err := passCIAllowance(t, rig, 132, row.warmReads)
			if row.warmUnknown {
				requireUnresolvedCISequence(t, 132, err)
			} else if err != nil {
				t.Fatalf("warm retry after wrap: %v", err)
			}
			requireCIPageCursor(t, rig, first)
			requireCIAllowanceRequests(t, rig, 2, fmt.Sprintf("GET /repos/octo-org/octo-repo/check-runs/%d", row.deleted+87))
			if got := rig.objects.Load(); got != 1 {
				t.Errorf("warm wrapped retry sent %d object requests, want one", got)
			}
			requireCIPageDebts(t, rig, row.deleted, false, row.checkedBefore)
			rig.applyRepairAnswers(t, 1)
			requireCIPageDebts(t, rig, row.deleted, true, row.checkedBefore)
		})
	}
}

func TestCICrossPageWithoutUnknownKeepsCleanProgress(t *testing.T) {
	t.Parallel()
	rig := newCIAllowanceRepairRig(t, ciPageReceipts(129), 0, 4)
	if err := passCIAllowance(t, rig, 0, ciPageSequences(4, 131)); err != nil {
		t.Fatal(err)
	}
	requireCIPageCursor(t, rig, interiorCursor{through: 261, after: lossPosition{131, 260, "page-127"}})
	requireCIPageDebts(t, rig, 0, false, 0)
	before, snapshots := len(rig.fault.Reads()), rig.info.Detailed()
	if err := rig.pass(t); err != nil {
		t.Fatalf("readable second page: %v", err)
	}
	reads := rig.fault.Reads()[before:]
	if len(reads) != 1 || reads[0].Seq != 132 || reads[0].Unread || !reads[0].NoHeader {
		t.Errorf("readable second page exact reads = %+v, want only readable 132", reads)
	}
	if got := rig.info.Detailed() - snapshots; got != 0 {
		t.Errorf("readable second page used %d detailed snapshots, want zero", got)
	}
	requireCIPageCursor(t, rig, interiorCursor{})
	requireCIAllowanceRequests(t, rig, 0,
		"GET /repos/octo-org/octo-repo/installation", "POST /app/installations/1/access_tokens")
	if err := passCIAllowance(t, rig, 0, ciPageSequences(4, 131)); err != nil {
		t.Fatalf("warm retry after normal sweep completion: %v", err)
	}
	requireCIAllowanceRequests(t, rig, 2, "GET /repos/octo-org/octo-repo/check-runs/91")
	rig.applyRepairAnswers(t, 1)
	requireCIPageDebts(t, rig, 4, true, 0)
}

func TestCICrossPageUnknownDoesNotRepeatSentRepair(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		status    int32
		completed bool
	}{
		{name: "sentFailure", status: http.StatusForbidden},
		{name: "completed", completed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIAllowanceRepairRig(t, ciPageReceipts(129), 132, 4)
			rig.status.Store(row.status)
			if _, err := rig.app.client.RepositoryToken(testwait.Context(t), "octo-org", "octo-repo"); err != nil {
				t.Fatal(err)
			}
			if err := passCIAllowance(t, rig, 132, ciPageSequences(4, 131)); err != nil {
				t.Fatal(err)
			}
			requireCIAllowanceRequests(t, rig, 0,
				"GET /repos/octo-org/octo-repo/installation", "POST /app/installations/1/access_tokens",
				"GET /repos/octo-org/octo-repo/check-runs/91")
			first := interiorCursor{through: 261, after: lossPosition{131, 260, "page-127"}}
			requireCIPageCursor(t, rig, first)
			if row.completed {
				rig.applyRepairAnswers(t, 1)
			}
			requireCIPageDebts(t, rig, 4, row.completed, 0)
			requireUnresolvedCISequence(t, 132, passCIAllowance(t, rig, 132, []uint64{132}))
			requireCIPageCursor(t, rig, interiorCursor{through: 261})
			requireUnresolvedCISequence(t, 132, passCIAllowance(t, rig, 132, ciPageSequences(5, 132)))
			requireCIPageCursor(t, rig, first)
			requireCIAllowanceRequests(t, rig, 3)
			if got := rig.objects.Load(); got != 1 {
				t.Errorf("wrapped sent repair made %d object requests, want one", got)
			}
			requireCIPageDebts(t, rig, 4, row.completed, 0)
		})
	}
}

func TestCIInteriorErrorsWithUnknownDoNotWrap(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"cancellation", "databaseFailure"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			count, unknown := 129, uint64(132)
			if name == "databaseFailure" {
				count, unknown = 130, 133
			}
			rig := newCIAllowanceRepairRig(t, ciPageReceipts(count), unknown, 4)
			if err := passCIAllowance(t, rig, unknown, ciPageSequences(4, 131)); err != nil {
				t.Fatal(err)
			}
			first := interiorCursor{through: int64(rig.tail), after: lossPosition{131, int64(rig.receipts[127].receipt), "page-127"}}
			requireCIPageCursor(t, rig, first)
			before, snapshots := len(rig.fault.Reads()), rig.info.Detailed()
			if name == "cancellation" {
				ctx, cancel := context.WithCancel(testwait.Context(t))
				defer cancel()
				rig.fault.Before(func(read envoybustest.StoredRead) {
					if read.Kind == envoybustest.SequenceRead && read.Seq == 132 {
						cancel()
					}
				})
				if err := rig.step.recoverLoss(githubreads.WithBudget(ctx, 2)); !errors.Is(err, context.Canceled) {
					t.Errorf("cancelled interior pass = %v, want context cancellation", err)
				}
				if got := rig.info.Detailed() - snapshots; got != 0 {
					t.Errorf("cancelled collection used %d final snapshots, want zero", got)
				}
			} else {
				coverCIPageReceipts(t, rig, 132, 132)
				if _, err := rig.pool.Exec(testwait.Context(t), `create function refuse_ci_checked() returns trigger language plpgsql as $$
					begin raise exception 'checked write refused by test' using errcode = 'P0001'; end $$;
					create trigger refuse_ci_checked before update of recovery_checked on ci_receipt_debts
					for each row execute function refuse_ci_checked()`); err != nil {
					t.Fatal(err)
				}
				rig.fault.Fail(envoybustest.SequenceRead, "", -1)
				var pgErr *pgconn.PgError
				if err := rig.pass(t); !errors.As(err, &pgErr) || pgErr.Code != "P0001" {
					t.Errorf("covered-row database failure = %v, want injected P0001 error", err)
				}
				if got := rig.info.Detailed() - snapshots; got != 1 {
					t.Errorf("database failure pass used %d final snapshots, want one", got)
				}
			}
			reads := rig.fault.Reads()[before:]
			if len(reads) != 1 || reads[0].Seq != unknown || !reads[0].NoHeader || !reads[0].Unread {
				t.Errorf("failed interior pass exact reads = %+v, want only unreadable %d", reads, unknown)
			}
			requireCIPageCursor(t, rig, first)
			requireCIPageDebts(t, rig, 0, false, 0)
			requireCIAllowanceRequests(t, rig, 0,
				"GET /repos/octo-org/octo-repo/installation", "POST /app/installations/1/access_tokens")
		})
	}
}

func ciPageReceipts(count int) []exactCIReceipt {
	receipts := make([]exactCIReceipt, count)
	for i := range receipts {
		receipts[i] = exactCIReceipt{raw: uint64(i + 4), receipt: uint64(i + count + 4), id: int64(i + 91), guid: fmt.Sprintf("page-%03d", i)}
	}
	return receipts
}

func ciPageSequences(first, last uint64) []uint64 {
	seqs := make([]uint64, last-first+1)
	for i := range seqs {
		seqs[i] = first + uint64(i)
	}
	return seqs
}

func coverCIPageReceipts(t *testing.T, rig *exactCIRepairRig, first, last uint64) {
	t.Helper()
	if _, err := rig.pool.Exec(testwait.Context(t), `insert into applied_deliveries (delivery_id,effect)
		select delivery_guid,'ci_' || kind from ci_receipt_debts where stream_epoch=$1 and raw_seq between $2 and $3`,
		rig.epoch, int64(first), int64(last)); err != nil {
		t.Fatal(err)
	}
}

func recreateCIPageStep(rig *exactCIRepairRig) {
	rig.step = NewRepairStep(rig.pool, &lanerepair.Publisher{
		Bus: rig.step.Publisher.Bus, GitHub: rig.app.client, Readers: Readers(), RawStream: testnatsstream.NotificationsStream,
	}, rig.step.Logger)
	rig.step.ReadsPerPass = 2
}

func requireCIPageCursor(t *testing.T, rig *exactCIRepairRig, want interiorCursor) {
	t.Helper()
	if got := ciAllowanceCursor(t, rig); got != want {
		t.Fatalf("interior cursor = %+v, want %+v", got, want)
	}
}

func requireCIPageDebts(t *testing.T, rig *exactCIRepairRig, repaired uint64, answered bool, checkedBefore uint64) {
	t.Helper()
	rows, err := rig.pool.Query(testwait.Context(t), `select raw_seq,claimed_through,answered_through,recovery_checked
		from ci_receipt_debts where stream_epoch=$1 order by raw_seq`, rig.epoch)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var raw, claimed, settled int64
		var checked bool
		if err := rows.Scan(&raw, &claimed, &settled, &checked); err != nil {
			t.Fatal(err)
		}
		var wantClaimed, wantAnswered int64
		if uint64(raw) == repaired {
			wantClaimed = int64(rig.tail)
			if answered {
				wantAnswered = int64(rig.tail)
			}
		}
		wantChecked := uint64(raw) < checkedBefore
		if claimed != wantClaimed || settled != wantAnswered || checked != wantChecked {
			t.Errorf("debt %d = %d/%d/%v, want %d/%d/%v", raw, claimed, settled, checked, wantClaimed, wantAnswered, wantChecked)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count != len(rig.receipts) {
		t.Errorf("receipt debt count = %d, want %d", count, len(rig.receipts))
	}
}

func TestCIUnknownWithoutEligibleEarlierDebtKeepsSavedCursor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change string
	}{
		{name: "claimed", change: "claimed_through=9"},
		{name: "answered", change: "answered_through=9"},
		{name: "checked", change: "recovery_checked=true"},
		{name: "otherEpoch", change: "stream_epoch=stream_epoch-1"},
		{name: "otherStream", change: "raw_stream='ENVOY_CI_COPIES'"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIAllowanceRepairRig(t, []exactCIReceipt{
				{raw: 4, receipt: 6, id: 91, guid: "earlier-excluded"},
				{raw: 5, receipt: 7, id: 92, guid: "later-unknown"},
			}, 5)
			if _, err := rig.pool.Exec(testwait.Context(t), "update ci_receipt_debts set "+row.change+
				" where delivery_guid='earlier-excluded'"); err != nil {
				t.Fatal(err)
			}
			if _, err := rig.pool.Exec(testwait.Context(t), `insert into ci_loss_interior_scan
				(stream_epoch,through_seq,after_raw,after_receipt,after_guid) values ($1,9,4,6,'earlier-excluded')`, rig.epoch); err != nil {
				t.Fatal(err)
			}
			requireUnresolvedCISequence(t, 5, passCIAllowance(t, rig, 5, []uint64{5}))
			requireCIPageCursor(t, rig, interiorCursor{through: 9, after: lossPosition{4, 6, "earlier-excluded"}})
			requireCIAllowanceRequests(t, rig, 0)
			var changed int
			if err := rig.pool.QueryRow(testwait.Context(t), `select count(*) from ci_receipt_debts
				where delivery_guid='later-unknown' and (claimed_through<>0 or answered_through<>0 or recovery_checked)`).Scan(&changed); err != nil {
				t.Fatal(err)
			}
			if changed != 0 {
				t.Errorf("Unknown changed %d debt rows, want zero", changed)
			}
		})
	}
}

func TestCIUnknownAtSweepStartDoesNotWriteCursor(t *testing.T) {
	t.Parallel()
	rig := newExactCIRepairRig(t)
	rig.fault.Fail(envoybustest.SequenceRead, "", -1)
	requireUnresolvedCISequence(t, 4, rig.pass(t))
	rig.requireUntouchedDebt(t)
	var saved int
	if err := rig.pool.QueryRow(testwait.Context(t), `select count(*) from ci_loss_interior_scan where stream_epoch=$1`, rig.epoch).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	if saved != 0 {
		t.Errorf("Unknown at sweep start wrote %d cursor rows, want none", saved)
	}
	requireCIAllowanceRequests(t, rig, 0)
}

func TestCIStopCauseClaimDatabaseFailureKeepsCheckpoint(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		claimError  bool
		unknown     uint64
		attempts    int
		wantUnknown bool
		wantCursor  interiorCursor
	}{
		{
			name: "claimDatabaseErrorThenUnknown", claimError: true, unknown: 133, attempts: 2, wantUnknown: true,
			wantCursor: interiorCursor{through: 263, after: lossPosition{131, 261, "page-127"}},
		},
		{
			name: "claimDatabaseErrorAllowanceExitBeforeUnknown", claimError: true, unknown: 133, attempts: 1,
			wantCursor: interiorCursor{through: 263, after: lossPosition{131, 261, "page-127"}},
		},
		{
			name: "successfulClaimThenUnknownControl", unknown: 133, attempts: 2, wantUnknown: true,
			wantCursor: interiorCursor{through: 263, after: lossPosition{132, 262, "page-128"}},
		},
		{
			name: "claimDatabaseErrorWithoutUnknownControl", claimError: true, attempts: 2,
			wantCursor: interiorCursor{},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIAllowanceRepairRig(t, ciPageReceipts(130), row.unknown, 132)
			if _, err := rig.app.client.RepositoryToken(testwait.Context(t), "octo-org", "octo-repo"); err != nil {
				t.Fatal(err)
			}
			requireCIAllowanceRequests(t, rig, 0,
				"GET /repos/octo-org/octo-repo/installation", "POST /app/installations/1/access_tokens")
			requireCIStopCauseReadableFirstPage(t, rig)
			if row.claimError {
				if _, err := rig.pool.Exec(testwait.Context(t), `create function refuse_ci_claim() returns trigger language plpgsql as $$
					begin raise exception 'claim update refused by test' using errcode = 'P0001'; end $$;
					create trigger refuse_ci_claim before update of claimed_through on ci_receipt_debts
					for each row when (old.raw_seq=132 and new.claimed_through > old.claimed_through)
					execute function refuse_ci_claim()`); err != nil {
					t.Fatal(err)
				}
			}
			rig.step.ReadsPerPass = row.attempts
			passErr := passCIAllowance(t, rig, row.unknown, []uint64{132, 133})
			if row.wantUnknown {
				requireUnresolvedCISequence(t, row.unknown, passErr)
			} else if passErr != nil {
				if row.unknown == 0 {
					t.Fatalf("logged claim error without Unknown: %v", passErr)
				}
				requireUnresolvedCISequence(t, row.unknown, passErr)
			}
			if row.claimError {
				requireCIStopCauseLoggedError(t, rig, 219, "claim update refused by test", "P0001")
				requireCIAllowanceRequests(t, rig, 2)
				if got := rig.objects.Load(); got != 0 {
					t.Errorf("failed claim sent %d object requests, want zero", got)
				}
				requireCIPageDebts(t, rig, 0, false, 0)
			} else {
				requireCIAllowanceRequests(t, rig, 2, "GET /repos/octo-org/octo-repo/check-runs/219")
				if got := rig.objects.Load(); got != 1 {
					t.Errorf("successful claim sent %d object requests, want one", got)
				}
				requireCIPageDebts(t, rig, 132, false, 0)
				rig.applyRepairAnswers(t, 1)
				requireCIPageDebts(t, rig, 132, true, 0)
			}
			requireCIPageCursor(t, rig, row.wantCursor)
		})
	}
}

func TestCIStopCauseReleaseDatabaseFailureKeepsCheckpoint(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		releaseError bool
		unknown      uint64
		attempts     int
		wantUnknown  bool
		wantClaimed  uint64
		wantCursor   interiorCursor
	}{
		{
			name: "releaseDatabaseErrorThenUnknown", releaseError: true, unknown: 133, attempts: 2,
			wantUnknown: true, wantClaimed: 132,
			wantCursor: interiorCursor{through: 263, after: lossPosition{131, 261, "page-127"}},
		},
		{
			name: "releaseDatabaseErrorAllowanceExitBeforeUnknown", releaseError: true, unknown: 133, attempts: 1,
			wantClaimed: 132,
			wantCursor:  interiorCursor{through: 263, after: lossPosition{131, 261, "page-127"}},
		},
		{
			name: "successfulReleaseThenUnknownControl", unknown: 133, attempts: 2, wantUnknown: true,
			wantCursor: interiorCursor{through: 263},
		},
		{
			name: "releaseDatabaseErrorWithoutUnknownControl", releaseError: true, attempts: 2, wantClaimed: 132,
			wantCursor: interiorCursor{},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIAllowanceRepairRig(t, ciPageReceipts(130), row.unknown, 132)
			if _, err := rig.app.client.RepositoryToken(testwait.Context(t), "octo-org", "octo-repo"); err != nil {
				t.Fatal(err)
			}
			requireCIAllowanceRequests(t, rig, 0,
				"GET /repos/octo-org/octo-repo/installation", "POST /app/installations/1/access_tokens")
			requireCIStopCauseReadableFirstPage(t, rig)
			if row.releaseError {
				if _, err := rig.pool.Exec(testwait.Context(t), `create function refuse_ci_release() returns trigger language plpgsql as $$
					begin raise exception 'claim release refused by test' using errcode = 'P0001'; end $$;
					create trigger refuse_ci_release before update of claimed_through on ci_receipt_debts
					for each row when (old.raw_seq=132 and old.claimed_through > 0 and new.claimed_through=0)
					execute function refuse_ci_release()`); err != nil {
					t.Fatal(err)
				}
			}
			rig.step.ReadsPerPass = row.attempts
			passErr := passCIAllowanceWithBudget(t, rig, row.unknown, []uint64{132, 133}, 0)
			if row.wantUnknown {
				requireUnresolvedCISequence(t, row.unknown, passErr)
			} else if passErr != nil {
				if row.unknown == 0 {
					t.Fatalf("logged release error without Unknown: %v", passErr)
				}
				requireUnresolvedCISequence(t, row.unknown, passErr)
			}
			if row.releaseError {
				requireCIStopCauseLoggedError(t, rig, 219,
					githubreads.ErrBudgetSpent.Error(), "claim release refused by test", "P0001")
			} else {
				requireCIStopCauseLoggedError(t, rig, 219, githubreads.ErrBudgetSpent.Error())
				if strings.Contains(rig.logs.String(), "P0001") {
					t.Errorf("successful release logged a database error: %s", rig.logs.String())
				}
			}
			requireCIAllowanceRequests(t, rig, 2)
			if got := rig.objects.Load(); got != 0 {
				t.Errorf("unsent object read sent %d object requests, want zero", got)
			}
			stream, err := rig.js.StreamInfo(testnatsstream.NotificationsStream)
			if err != nil {
				t.Fatal(err)
			}
			if stream.State.LastSeq != 263 {
				t.Errorf("unsent object read moved stream tail to %d, want 263", stream.State.LastSeq)
			}
			requireCIPageDebts(t, rig, row.wantClaimed, false, 0)
			requireCIPageCursor(t, rig, row.wantCursor)
			if row.releaseError && row.unknown != 0 {
				requireUnresolvedCISequence(t, row.unknown, passCIAllowance(t, rig, row.unknown, []uint64{133}))
				requireCIAllowanceRequests(t, rig, 2)
				requireCIPageDebts(t, rig, 132, false, 0)
			}
		})
	}
}

func TestCIStopCauseAllowanceExitRetriesEarlierUnsentDebt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		unknown    uint64
		wantCursor interiorCursor
		warmReads  []uint64
	}{
		{
			name: "ordinaryUnsentAllowanceExitBeforeSelectedUnknown", unknown: 133,
			wantCursor: interiorCursor{through: 263}, warmReads: ciPageSequences(4, 131),
		},
		{
			name:       "noLaterUnknownCleanProgressControl",
			wantCursor: interiorCursor{through: 263, after: lossPosition{132, 262, "page-128"}},
			warmReads:  ciPageSequences(4, 131),
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIAllowanceRepairRig(t, ciPageReceipts(130), row.unknown, 4, 132)
			if err := passCIAllowance(t, rig, row.unknown, ciPageSequences(4, 131)); err != nil {
				t.Fatalf("first page with unsent earlier debt: %v", err)
			}
			saved := interiorCursor{through: 263, after: lossPosition{131, 261, "page-127"}}
			requireCIPageCursor(t, rig, saved)
			requireCIAllowanceRequests(t, rig, 0,
				"GET /repos/octo-org/octo-repo/installation", "POST /app/installations/1/access_tokens")
			requireCIPageDebts(t, rig, 0, false, 0)
			rig.step.ReadsPerPass = 1
			if err := passCIAllowanceWithBudget(t, rig, row.unknown, []uint64{132, 133}, 0); err != nil {
				if row.unknown == 0 {
					t.Fatalf("ordinary unsent allowance exit without Unknown: %v", err)
				}
				requireUnresolvedCISequence(t, row.unknown, err)
			}
			requireCIStopCauseLoggedError(t, rig, 219, githubreads.ErrBudgetSpent.Error())
			requireCIAllowanceRequests(t, rig, 2)
			requireCIPageDebts(t, rig, 0, false, 0)
			requireCIPageCursor(t, rig, row.wantCursor)
			if row.unknown == 0 {
				before, snapshots := len(rig.fault.Reads()), rig.info.Detailed()
				if err := rig.pass(t); err != nil {
					t.Fatalf("readable clean-page remainder: %v", err)
				}
				reads := rig.fault.Reads()[before:]
				if len(reads) != 1 || reads[0].Seq != 133 || reads[0].Unread || !reads[0].NoHeader {
					t.Errorf("clean remainder exact reads = %+v, want readable 133", reads)
				}
				if got := rig.info.Detailed() - snapshots; got != 0 {
					t.Errorf("clean remainder used %d detailed snapshots, want zero", got)
				}
				requireCIPageCursor(t, rig, interiorCursor{})
			}
			rig.step.ReadsPerPass = 2
			if err := passCIAllowance(t, rig, row.unknown, row.warmReads); err != nil {
				t.Fatalf("warm retry of earlier debt: %v", err)
			}
			requireCIAllowanceRequests(t, rig, 2, "GET /repos/octo-org/octo-repo/check-runs/91")
			if got := rig.objects.Load(); got != 1 {
				t.Errorf("warm retry sent %d object requests, want raw 4's one request", got)
			}
			requireCIPageCursor(t, rig, saved)
			requireCIPageDebts(t, rig, 4, false, 0)
			rig.applyRepairAnswers(t, 1)
			requireCIPageDebts(t, rig, 4, true, 0)
		})
	}
}

func TestCIStopCauseAllowanceExitDoesNotRepeatEarlierClaim(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		status    int32
		completed bool
	}{
		{name: "sentClaimControl", status: http.StatusForbidden},
		{name: "answeredClaimControl", completed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIAllowanceRepairRig(t, ciPageReceipts(130), 133, 4, 132)
			rig.status.Store(row.status)
			if _, err := rig.app.client.RepositoryToken(testwait.Context(t), "octo-org", "octo-repo"); err != nil {
				t.Fatal(err)
			}
			if err := passCIAllowance(t, rig, 133, ciPageSequences(4, 131)); err != nil {
				t.Fatal(err)
			}
			saved := interiorCursor{through: 263, after: lossPosition{131, 261, "page-127"}}
			requireCIPageCursor(t, rig, saved)
			requireCIAllowanceRequests(t, rig, 0,
				"GET /repos/octo-org/octo-repo/installation", "POST /app/installations/1/access_tokens",
				"GET /repos/octo-org/octo-repo/check-runs/91")
			if row.completed {
				rig.applyRepairAnswers(t, 1)
			}
			requireCIPageDebts(t, rig, 4, row.completed, 0)
			if _, err := rig.pool.Exec(testwait.Context(t), `update ci_receipt_debts set recovery_checked=true
				where stream_epoch=$1 and raw_seq between 5 and 131`, rig.epoch); err != nil {
				t.Fatal(err)
			}
			rig.step.ReadsPerPass = 1
			if err := passCIAllowanceWithBudget(t, rig, 133, []uint64{132, 133}, 0); err != nil {
				requireUnresolvedCISequence(t, 133, err)
			}
			requireCIStopCauseLoggedError(t, rig, 219, githubreads.ErrBudgetSpent.Error())
			requireCIPageCursor(t, rig, saved)
			requireCIAllowanceRequests(t, rig, 3)
			if got := rig.objects.Load(); got != 1 {
				t.Errorf("allowance exit repeated an earlier claim: %d object requests, want one", got)
			}
			rig.status.Store(0)
			rig.step.ReadsPerPass = 2
			requireUnresolvedCISequence(t, 133, passCIAllowance(t, rig, 133, []uint64{132, 133}))
			requireCIPageCursor(t, rig, interiorCursor{through: 263, after: lossPosition{132, 262, "page-128"}})
			requireCIAllowanceRequests(t, rig, 3, "GET /repos/octo-org/octo-repo/check-runs/219")
			if got := rig.objects.Load(); got != 2 {
				t.Errorf("warm page-head retry sent %d object requests, want two distinct objects", got)
			}
			for _, receipt := range rig.receipts {
				var claimed, answered int64
				var checked bool
				if err := rig.pool.QueryRow(testwait.Context(t), `select claimed_through,answered_through,recovery_checked
					from ci_receipt_debts where stream_epoch=$1 and delivery_guid=$2`, rig.epoch, receipt.guid).
					Scan(&claimed, &answered, &checked); err != nil {
					t.Fatal(err)
				}
				var wantClaimed, wantAnswered int64
				if receipt.raw == 4 {
					wantClaimed = 263
					if row.completed {
						wantAnswered = 263
					}
				} else if receipt.raw == 132 {
					wantClaimed = 264
				}
				wantChecked := receipt.raw >= 5 && receipt.raw <= 131
				if claimed != wantClaimed || answered != wantAnswered || checked != wantChecked {
					t.Errorf("debt %d = %d/%d/%v, want %d/%d/%v",
						receipt.raw, claimed, answered, checked, wantClaimed, wantAnswered, wantChecked)
				}
			}
		})
	}
}

func TestCIStopCauseEligibilityQueryFailureKeepsCheckpoint(t *testing.T) {
	t.Parallel()
	rig := newCIAllowanceRepairRig(t, ciPageReceipts(129), 132, 4)
	if err := passCIAllowance(t, rig, 132, ciPageSequences(4, 131)); err != nil {
		t.Fatal(err)
	}
	saved := interiorCursor{through: 261, after: lossPosition{131, 260, "page-127"}}
	requireCIPageCursor(t, rig, saved)
	gate := storetest.NewStatementGate()
	rig.step.Pool = storetest.Traced(t, rig.pool, gate, nil)
	var failed bool
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.HasPrefix(data.SQL, "select exists (select 1 from ci_receipt_debts") &&
			strings.Contains(data.SQL, "(raw_seq,coalesce(receipt_seq,0),delivery_guid) <=")
	}, func(ctx context.Context, conn *pgx.Conn) {
		if _, err := conn.Exec(ctx, "begin"); err != nil {
			t.Fatal(err)
		}
		var pgErr *pgconn.PgError
		if _, err := conn.Exec(ctx, "select 1/0"); !errors.As(err, &pgErr) || pgErr.Code != "22012" {
			t.Fatalf("prepare failed eligibility transaction: %v", err)
		}
		failed = true
	})
	passErr := passCIAllowance(t, rig, 132, []uint64{132})
	requireUnresolvedCISequence(t, 132, passErr)
	var pgErr *pgconn.PgError
	if !failed || !errors.As(passErr, &pgErr) || pgErr.Code != "25P02" {
		t.Errorf("eligibility query failure = %v (injected=%v), want joined 25P02", passErr, failed)
	}
	requireCIPageCursor(t, rig, saved)
	requireCIPageDebts(t, rig, 0, false, 0)
	requireCIAllowanceRequests(t, rig, 0,
		"GET /repos/octo-org/octo-repo/installation", "POST /app/installations/1/access_tokens")
}

func requireCIStopCauseReadableFirstPage(t *testing.T, rig *exactCIRepairRig) {
	t.Helper()
	before, snapshots := len(rig.fault.Reads()), rig.info.Detailed()
	if err := rig.pass(t); err != nil {
		t.Fatalf("first fully readable page: %v", err)
	}
	reads := rig.fault.Reads()[before:]
	if len(reads) != 128 {
		t.Fatalf("first page exact reads = %d, want 128", len(reads))
	}
	for i, read := range reads {
		if read.Kind != envoybustest.SequenceRead || read.Seq != uint64(i+4) || read.Unread || !read.NoHeader {
			t.Errorf("first page exact read %d = %+v, want readable %d", i, read, i+4)
		}
	}
	if got := rig.info.Detailed() - snapshots; got != 0 {
		t.Errorf("first readable page used %d detailed snapshots, want zero", got)
	}
	requireCIPageCursor(t, rig, interiorCursor{through: 263, after: lossPosition{131, 261, "page-127"}})
	requireCIPageDebts(t, rig, 0, false, 0)
	requireCIAllowanceRequests(t, rig, 2)
}

func requireCIStopCauseLoggedError(t *testing.T, rig *exactCIRepairRig, objectID int64, causes ...string) {
	t.Helper()
	for line := range strings.SplitSeq(strings.TrimSpace(rig.logs.String()), "\n") {
		var record struct {
			ObjectID int64  `json:"object_id"`
			Error    string `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record.ObjectID != objectID {
			continue
		}
		matches := true
		for _, cause := range causes {
			matches = matches && strings.Contains(record.Error, cause)
		}
		if matches {
			return
		}
	}
	t.Errorf("object %d has no logged error containing %v: %s", objectID, causes, rig.logs.String())
}

// A claim marks its transaction with the status-version rule (SettleReceiptsByStatusVersion)
// before it writes, so a database failure of that statement is a database failure of the claim,
// as one of its begin, lock, update or commit is: on a page with a selected unknown sequence the
// interior pass saves and wraps nothing (TestCIStopCauseClaimDatabaseFailureKeepsCheckpoint). The
// refusing row runs the pass on a second pool whose search_path finds a set_config that refuses
// that rule alone; the control row makes the same claim on the rig's own pool, in a database that
// holds the same function.
// Mutant: the rule's failure returned as an ordinary error (the pass wraps its cursor back to the
// sweep's start; fails).
func TestCIStopCauseStatusVersionRuleFailureKeepsCheckpoint(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		refuse     bool
		wantCursor interiorCursor
	}{
		{
			name: "statusVersionRuleRefusedThenUnknown", refuse: true,
			wantCursor: interiorCursor{through: 263, after: lossPosition{131, 261, "page-127"}},
		},
		{
			name:       "ownPoolClaimThenUnknownControl",
			wantCursor: interiorCursor{through: 263, after: lossPosition{132, 262, "page-128"}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIAllowanceRepairRig(t, ciPageReceipts(130), 133, 132)
			if _, err := rig.app.client.RepositoryToken(testwait.Context(t), "octo-org", "octo-repo"); err != nil {
				t.Fatal(err)
			}
			requireCIAllowanceRequests(t, rig, 0,
				"GET /repos/octo-org/octo-repo/installation", "POST /app/installations/1/access_tokens")
			requireCIStopCauseReadableFirstPage(t, rig)
			if _, err := rig.pool.Exec(testwait.Context(t), `create schema ci_rule_fault;
				create function ci_rule_fault.set_config(p_name text, p_value text, p_local boolean) returns text
				language plpgsql as $$
				begin
					if p_name = 'dispatch.ci_receipt_rule' then
						raise exception 'status-version rule refused by test' using errcode = 'P0001';
					end if;
					return pg_catalog.set_config(p_name, p_value, p_local);
				end $$`); err != nil {
				t.Fatal(err)
			}
			if row.refuse {
				refusing := storetest.Traced(t, rig.pool, nil, map[string]string{"search_path": "ci_rule_fault, public, pg_catalog"})
				rig.step = NewRepairStep(refusing, rig.step.Publisher, rig.step.Logger)
			}
			rig.step.ReadsPerPass = 2
			requireUnresolvedCISequence(t, 133, passCIAllowance(t, rig, 133, []uint64{132, 133}))
			if row.refuse {
				requireCIStopCauseLoggedError(t, rig, 219, "status-version rule refused by test", "P0001")
				requireCIAllowanceRequests(t, rig, 2)
				if got := rig.objects.Load(); got != 0 {
					t.Errorf("refused claim sent %d object requests, want zero", got)
				}
				requireCIPageDebts(t, rig, 0, false, 0)
			} else {
				if strings.Contains(rig.logs.String(), "status-version rule refused by test") {
					t.Errorf("control: the claim on the rig's own pool met the refusing set_config: %s", rig.logs.String())
				}
				requireCIAllowanceRequests(t, rig, 2, "GET /repos/octo-org/octo-repo/check-runs/219")
				if got := rig.objects.Load(); got != 1 {
					t.Errorf("control claim sent %d object requests, want one", got)
				}
				requireCIPageDebts(t, rig, 132, false, 0)
			}
			requireCIPageCursor(t, rig, row.wantCursor)
		})
	}
}

// A read whose answer settles nothing gives its claim back, as a read never sent does, so a
// database failure of that give-back is a database failure of the repair: on a page with a
// selected unknown sequence the interior pass saves and wraps nothing
// (TestCIStopCauseReleaseDatabaseFailureKeepsCheckpoint). The notification stream receipt here
// names the version of its status, 202, and the REST status list that the repair reads names 201
// as the newest status of that second, so the answer settles nothing. The control row gives the
// claim back, counts the read, and saves the cursor past the receipt.
// Mutant: the give-back's failure returned as an ordinary error (the pass saves its cursor past the
// receipt; fails).
func TestCIStopCauseUnsettledReadGiveBackFailureKeepsCheckpoint(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		refuse       bool
		wantClaimed  bool
		wantAttempts int
		wantCursor   interiorCursor
	}{
		{name: "giveBackRefusedThenUnknown", refuse: true, wantClaimed: true},
		{
			name: "giveBackThenUnknownControl", wantAttempts: 1,
			wantCursor: interiorCursor{through: 9, after: lossPosition{5, 7, "status-version"}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newCIAllowanceRepairRig(t, []exactCIReceipt{{raw: 6, receipt: 8, id: 91, guid: "unknown-check"}}, 6, 5)
			tie := stamp(50)
			var lists atomic.Int32
			rig.app = newReaderRig(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /repos/octo-org/octo-repo/installation":
					fmt.Fprint(w, `{"id":1,"app_slug":"cievents","permissions":{"statuses":"read","metadata":"read"}}`)
				case "POST /app/installations/1/access_tokens":
					w.WriteHeader(http.StatusCreated)
					fmt.Fprintf(w, `{"token":"ghs_cievents","expires_at":%q,"permissions":{"statuses":"read","metadata":"read"}}`,
						time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
				case "GET /repos/octo-org/octo-repo/commits/" + readerSHA + "/statuses":
					lists.Add(1)
					body, err := json.Marshal([]map[string]any{restStatus(201, "ci/s", "success", tie)})
					if err != nil {
						t.Error(err)
					}
					_, _ = w.Write(body)
				default:
					t.Errorf("unexpected repair request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			rig.step = NewRepairStep(rig.pool, &lanerepair.Publisher{Bus: rig.step.Publisher.Bus, GitHub: rig.app.client,
				Readers: Readers(), RawStream: testnatsstream.NotificationsStream}, rig.step.Logger)
			rig.step.ReadsPerPass = 2
			if _, err := rig.app.client.RepositoryToken(testwait.Context(t), "octo-org", "octo-repo"); err != nil {
				t.Fatal(err)
			}
			requireCIAllowanceRequests(t, rig, 0,
				"GET /repos/octo-org/octo-repo/installation", "POST /app/installations/1/access_tokens")
			payload := fmt.Sprintf(`{"repository":{"full_name":"octo-org/octo-repo","id":1},"head_sha":%q,"kind":"status",`+
				`"context":"ci/s","raw_sequence":5,"status_created_at":%q,"status_id":202}`, readerSHA, tie.UTC().Format(time.RFC3339))
			receipt := envelopeRaw(t, contracts.Envelope{Source: "envoy", SourceEventID: "status-version",
				Topic: "notifications.github.octo-org.octo-repo.ci.receipt", Payload: payload,
				DedupeKey: contracts.GitHubCIReceiptDedupeKey("status-version")}, rig.epoch, 7)
			receipt.Stream = testnatsstream.NotificationsStream
			if r := applyCommitted(t, rig.pool, NewRegistry(), receipt)[0]; r.Refused != "" || r.Parked != "" {
				t.Fatalf("apply the status receipt: %+v", r)
			}
			if row.refuse {
				if _, err := rig.pool.Exec(testwait.Context(t), `create function refuse_ci_give_back() returns trigger language plpgsql as $$
					begin raise exception 'give-back refused by test' using errcode = 'P0001'; end $$;
					create trigger refuse_ci_give_back before update of claimed_through on ci_receipt_debts
					for each row when (old.delivery_guid = 'status-version' and old.claimed_through > 0 and new.claimed_through = 0)
					execute function refuse_ci_give_back()`); err != nil {
					t.Fatal(err)
				}
			}
			requireUnresolvedCISequence(t, 6, passCIAllowance(t, rig, 6, []uint64{5, 6}))
			if got := lists.Load(); got != 1 {
				t.Errorf("the pass read the REST status list %d times, want once", got)
			}
			if refused := strings.Contains(rig.logs.String(), "give-back refused by test"); refused != row.refuse {
				t.Errorf("logged give-back refusal = %t, want %t: %s", refused, row.refuse, rig.logs.String())
			}
			var claimed int64
			var attempts int
			if err := rig.pool.QueryRow(testwait.Context(t), `select claimed_through, read_attempts from ci_receipt_debts
				where delivery_guid = 'status-version'`).Scan(&claimed, &attempts); err != nil {
				t.Fatal(err)
			}
			if (claimed != 0) != row.wantClaimed || attempts != row.wantAttempts {
				t.Errorf("status receipt claimed through %d after %d counted reads, want claimed=%t and %d counted reads",
					claimed, attempts, row.wantClaimed, row.wantAttempts)
			}
			requireCIPageCursor(t, rig, row.wantCursor)
		})
	}
}

type ledgerStreams struct {
	stream   envoybustest.NotificationStreamState
	after    *envoybustest.NotificationStreamState
	consumer envoybustest.CIConsumerState
	reads    int
}

func (l *ledgerStreams) CIStreamInfo(context.Context, string) (envoybustest.NotificationStreamState, error) {
	l.reads++
	if l.reads > 1 && l.after != nil {
		return *l.after, nil
	}
	return l.stream, nil
}

func (l *ledgerStreams) CIConsumerInfoOn(context.Context, string, string) (envoybustest.CIConsumerState, error) {
	return l.consumer, nil
}

// The gate of event serving reads the same proof the loss recovery takes: the receipt durable as
// the topology declares it, which delivers every receipt with explicit acknowledgements, no
// delivery limit, no headers-only delivery and no push subject; its floor at the last receipt of
// either stream read; and the receipt intake's position on that stream incarnation and that
// durable, with every receipt of either read applied, none parked unapplied, no unproved floor, and
// a ledger of committed receipts that starts before the stream's first retained receipt. It reads
// the stream on either side of the durable, so a stream replaced during the read proves nothing,
// and a stream that retains no receipt proves nothing either: it enumerates nothing.
// Mutants: a headers-only durable accepted (fails); a floor below the last receipt accepted
// (fails); a position with the tail unapplied accepted (fails); a ledger starting at the first
// retained receipt accepted (fails); an unproved floor accepted (fails); a replaced stream accepted
// (fails); a position of another durable incarnation accepted (fails); the first read's tail proved
// alone (a receipt stored between the reads is accepted unacknowledged and unapplied; fails); an
// empty stream read as proof, whichever read finds it empty (fails); a receipt the intake parked
// during the full backfill read as applied (fails); a receipt parked before the activation refused (fails).
func TestTheReceiptLedgerRefusesUntilItCanProveCoverage(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := t.Context()
	const epoch, created = int64(700), int64(900)
	declared := envoybustest.CIConsumerState{Exists: true, Created: created, AckFloorStreamSeq: 9, Config: natsgo.ConsumerConfig{
		FilterSubject: cievidence.ReceiptsSubjects, DeliverPolicy: natsgo.DeliverAllPolicy, AckPolicy: natsgo.AckExplicitPolicy,
	}}
	stream := envoybustest.NotificationStreamState{Epoch: epoch, FirstSeq: 2, LastSeq: 9}
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable, worker, stream_epoch, last_applied_seq,
			last_applied_published_at, last_commit_at, consumer_created, ledger_from)
		values ($1, 0, $2, 9, now(), now(), $3, 1)`, cievidence.ReceiptsDurable, epoch, created); err != nil {
		t.Fatal(err)
	}
	refusal := func(l *ledgerStreams) string {
		t.Helper()
		got, err := receiptLedgerRefusal(ctx, pool, l)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := refusal(&ledgerStreams{stream: stream, consumer: declared}); !strings.Contains(got, "has not verified the ledger") {
		t.Errorf("a checkpoint written by the previous build is refused with %q, want an unverified ledger", got)
	}
	if _, err := pool.Exec(ctx, `update ci_event_positions set ledger_checked_epoch = stream_epoch,
		ledger_checked_consumer_created = consumer_created, ledger_checked_seq = last_applied_seq where durable = $1`,
		cievidence.ReceiptsDurable); err != nil {
		t.Fatal(err)
	}
	if got := refusal(&ledgerStreams{stream: stream, consumer: declared}); got != "" {
		t.Fatalf("control: a proved ledger is refused: %s", got)
	}
	headersOnly := declared
	headersOnly.Config.HeadersOnly = true
	pushed := declared
	pushed.Config.DeliverSubject = "receipts.push"
	behind := declared
	behind.AckFloorStreamSeq = 8
	for _, row := range []struct {
		name, want string
		streams    ledgerStreams
	}{
		{"a headers-only durable", "is not the one the topology declares", ledgerStreams{stream: stream, consumer: headersOnly}},
		{"a push durable", "is not the one the topology declares", ledgerStreams{stream: stream, consumer: pushed}},
		{"a floor below the stream's last receipt", "has not acknowledged every receipt", ledgerStreams{stream: stream, consumer: behind}},
		{"a stream replaced during the read", "changed while its state was read",
			ledgerStreams{stream: stream, after: &envoybustest.NotificationStreamState{Epoch: epoch + 1, FirstSeq: 1, LastSeq: 9}, consumer: declared}},
		{"a receipt stored between the two stream reads", "has not acknowledged every receipt",
			ledgerStreams{stream: stream, after: &envoybustest.NotificationStreamState{Epoch: epoch, FirstSeq: 2, LastSeq: 10}, consumer: declared}},
		{"a stream that retains no receipt", "UNKNOWN: ENVOY_CI_RECEIPTS retains no receipt",
			ledgerStreams{stream: envoybustest.NotificationStreamState{Epoch: epoch, FirstSeq: 11, LastSeq: 10}, consumer: declared}},
		{"a stream never written", "UNKNOWN: ENVOY_CI_RECEIPTS retains no receipt", ledgerStreams{stream: envoybustest.NotificationStreamState{Epoch: epoch}, consumer: declared}},
		{"a stream emptied between the two reads", "UNKNOWN: ENVOY_CI_RECEIPTS retains no receipt",
			ledgerStreams{stream: stream, after: &envoybustest.NotificationStreamState{Epoch: epoch, FirstSeq: 10, LastSeq: 9}, consumer: declared}},
	} {
		if got := refusal(&row.streams); !strings.Contains(got, row.want) {
			t.Errorf("%s is refused with %q, want a refusal naming %q", row.name, got, row.want)
		}
	}
	for _, row := range []struct {
		name, set, want string
	}{
		{"a tail the intake has not applied", `last_applied_seq = 8`, "not its last receipt 9"},
		{"a ledger starting at the first retained receipt", `last_applied_seq = 9, ledger_from = 2`, "starts at sequence 2"},
		{"a floor past a receipt the intake never committed", `ledger_from = 1, ack_unproved_at = now()`, "never committed"},
		{"no ledger start", `ack_unproved_at = null, ledger_from = null`, "has not started its ledger"},
		{"a position of another durable incarnation", `ledger_from = 1, consumer_created = 901`, "holds no position"},
	} {
		if _, err := pool.Exec(ctx, `update ci_event_positions set `+row.set+` where durable = $1 and worker = 0`,
			cievidence.ReceiptsDurable); err != nil {
			t.Fatal(err)
		}
		if got := refusal(&ledgerStreams{stream: stream, consumer: declared}); !strings.Contains(got, row.want) {
			t.Errorf("%s is refused with %q, want a refusal naming %q", row.name, got, row.want)
		}
	}
	acknowledged := declared
	acknowledged.AckFloorStreamSeq = 10
	appended := envoybustest.NotificationStreamState{Epoch: epoch, FirstSeq: 2, LastSeq: 10}
	if _, err := pool.Exec(ctx, `update ci_event_positions set last_applied_seq = 9, ledger_from = 1, ack_unproved_at = null,
		consumer_created = $2 where durable = $1 and worker = 0`, cievidence.ReceiptsDurable, created); err != nil {
		t.Fatal(err)
	}
	if got := refusal(&ledgerStreams{stream: stream, after: &appended, consumer: acknowledged}); !strings.Contains(got, "not its last receipt 10") {
		t.Errorf("a receipt stored between the reads, acknowledged and unapplied, is refused with %q, want a refusal naming receipt 10", got)
	}
	if _, err := pool.Exec(ctx, `update ci_event_positions set last_applied_seq = 10 where durable = $1 and worker = 0`,
		cievidence.ReceiptsDurable); err != nil {
		t.Fatal(err)
	}
	if got := refusal(&ledgerStreams{stream: stream, after: &appended, consumer: acknowledged}); !strings.Contains(got, "has not verified the ledger") {
		t.Errorf("a checkpoint an old writer advanced to 10 is refused with %q, want an unverified ledger", got)
	}
	if _, err := pool.Exec(ctx, `update ci_event_positions set ledger_checked_seq = 10 where durable = $1 and worker = 0`,
		cievidence.ReceiptsDurable); err != nil {
		t.Fatal(err)
	}
	if got := refusal(&ledgerStreams{stream: stream, after: &appended, consumer: acknowledged}); got != "" {
		t.Fatalf("control: a receipt stored between the reads, acknowledged and applied, is refused: %s", got)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at, parked_at)
		values ($1, 10, 'status', $2, 'parked-receipt', 'undecodable', '{}', now() - interval '3 hours', now() - interval '3 hours')`,
		epoch, cievidence.ReceiptsSubjectPrefix+"octo-org.octo-repo.status.success"); err != nil {
		t.Fatal(err)
	}
	if got := refusal(&ledgerStreams{stream: stream, after: &appended, consumer: acknowledged}); !strings.Contains(got, "parked") {
		t.Errorf("a receipt the intake parked and never applied is refused with %q, want a refusal naming it", got)
	}
	if _, err := pool.Exec(ctx, `insert into ci_lane_controls
			(generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, backfill_completed_at)
		values (1, 'activate', 'ledger-backfill', 'test', now() - interval '2 hours', $1, 0, 'lane-control:1:ledger-backfill', '{}', now() - interval '1 hour')`, epoch); err != nil {
		t.Fatal(err)
	}
	if got := refusal(&ledgerStreams{stream: stream, after: &appended, consumer: acknowledged}); got != "" {
		t.Fatalf("control: the receipt parked before this activation refuses the ledger: %s", got)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at, parked_at)
		values ($1, 9, 'status', $2, 'parked-during-backfill', 'poison', '{}', now() - interval '90 minutes', now() - interval '90 minutes')`,
		epoch, cievidence.ReceiptsSubjectPrefix+"octo-org.octo-repo.status.success"); err != nil {
		t.Fatal(err)
	}
	if got := refusal(&ledgerStreams{stream: stream, after: &appended, consumer: acknowledged}); !strings.Contains(got, "parked") {
		t.Errorf("a receipt parked during full backfill is refused with %q, want a refusal naming it", got)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_parked (stream_epoch, stream_seq, kind, subject, delivery, reason, payload, published_at)
		values ($1, 11, 'check_run', $2, 'parked-copy', 'undecodable', '{}', now())`,
		epoch, cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.check_run.completed"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `delete from ci_event_parked where stream_seq in (9, 10)`); err != nil {
		t.Fatal(err)
	}
	if got := refusal(&ledgerStreams{stream: stream, after: &appended, consumer: acknowledged}); got != "" {
		t.Fatalf("control: a parked copy, which is no receipt, refuses the ledger: %s", got)
	}
}
