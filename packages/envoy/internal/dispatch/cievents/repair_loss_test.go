package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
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
		case "GET /rate_limit":
			reset := time.Now().Add(time.Hour).Unix()
			fmt.Fprintf(w, `{"resources":{"core":{"limit":15000,"used":1,"remaining":14999,"reset":%d},"graphql":{"limit":12500,"used":1,"remaining":12499,"reset":%d}}}`, reset, reset)
		case "GET /repos/octo-org/octo-repo/commits/" + readerSHA + "/check-runs":
			reads.Add(1)
			fmt.Fprint(w, listOf("check_runs", []githubObject{checkAt(readerSHA, 91), checkAt(readerSHA, 94)}, 2).body)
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
		if got := reads.Load(); got != want {
			t.Fatalf("cumulative GitHub reads = %d, want %d", got, want)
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
	pass(0)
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
	pass(0)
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
	pass(0)
	consumer, err := client.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil || consumer.AckFloorStreamSeq != uint64(len(raws)) {
		t.Fatalf("receipt durable before recording checkpoint: %+v, %v", consumer, err)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,
		consumer_created,ledger_from,ledger_checked_epoch,ledger_checked_consumer_created,ledger_checked_seq)
		values ($1,0,$2,$3,now(),now(),$4,0,$2,$4,$3)`, cievidence.ReceiptsDurable, receiptInfo.Epoch, len(raws), consumer.Created); err != nil {
		t.Fatal(err)
	}
	pass(0)
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,$2,4,now(),now())`, envoybustest.DispatchCICopiesPosition, copyInfo.Epoch); err != nil {
		t.Fatal(err)
	}
	pass(0)
	if err := js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 10}); err != nil {
		t.Fatal(err)
	}
	pass(1)
	pass(1)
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

// A NATS server that sees no leader answers for a stream from its own copy. That copy can lack the newest
// messages, or belong to a stream that was deleted and made again since. The recovery never opens a range
// again that it has ended, so a range that ends on such an answer leaves its lost runs unread for good. The
// pass refuses the answer instead, and the first pass that the leader answers reads the lost run. In the
// first row 72 hours have passed since the loss, and the copy lacks the one receipt that the intake has not
// applied. In the second row it is the copy of an earlier stream. Mutants: the pass takes such an answer
// for the receipts (the first row), or for the copies (the second).
func TestAnAnswerThatNamesNoLeaderEndsNoLostRange(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, stream string
		old          func(answer map[string]any)
	}{
		{"the copy lacks a receipt", cievidence.ReceiptsStream, func(answer map[string]any) {
			state := answer["state"].(map[string]any)
			state["messages"], state["last_seq"] = 1, 1
		}},
		{"the copy is of an earlier stream", cievidence.CopiesStream, func(answer map[string]any) {
			answer["created"] = time.Now().Add(-240 * time.Hour).UTC().Format(time.RFC3339Nano)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, pool := t.Context(), storetest.Open(t).Pool
			_, url := testnats.Start(t)
			options := func() []envoybustest.ConnectOption {
				return envoybustest.Answered(t, envoybustest.WithEnvironment(testnats.SeedOnly("")))
			}
			js, err := envoybustest.TestClient(t, url, options()...).Connection().JetStream()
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
			var leaderless atomic.Bool
			created := time.Now().Add(-120 * time.Hour).UTC().Format(time.RFC3339Nano)
			for _, stream := range []string{cievidence.ReceiptsStream, cievidence.CopiesStream} {
				url = testnats.ChangeAnswersOn(t, url, "$JS.API.STREAM.INFO."+stream, func(_ []byte, answer map[string]any) error {
					if stream == cievidence.ReceiptsStream {
						answer["created"] = created
					}
					if stream == row.stream && leaderless.Load() {
						answer["cluster"] = map[string]any{"name": "envoy-nats"}
						row.old(answer)
					}
					return nil
				})
			}
			client := envoybustest.TestClient(t, url, options()...)
			copies, err := client.CIStreamInfo(ctx, cievidence.CopiesStream)
			if err != nil {
				t.Fatal(err)
			}
			receipts, err := client.CIStreamInfo(ctx, cievidence.ReceiptsStream)
			if err != nil {
				t.Fatal(err)
			}
			for range 9 {
				if _, err := js.Publish(cievidence.CopiesSubjectPrefix+"octo-org.octo-repo.check_run.completed", []byte("copy")); err != nil {
					t.Fatal(err)
				}
			}
			if err := js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: 8}); err != nil {
				t.Fatal(err)
			}
			raws := []Raw{splitReceipt(t, 93, "still-present", copies.Epoch, 9, 1, receipts.Epoch), splitReceipt(t, 91, "lost", copies.Epoch, 5, 2, receipts.Epoch)}
			for _, raw := range raws {
				if ack, err := js.Publish(raw.Subject, raw.Data); err != nil || ack.Sequence != raw.StreamSeq {
					t.Fatalf("store a receipt: %v, %v", ack, err)
				}
			}
			consumer, err := client.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
			if err != nil {
				t.Fatal(err)
			}
			sub, err := js.PullSubscribe(cievidence.ReceiptsSubjects, "", natsgo.Bind(cievidence.ReceiptsStream, cievidence.ReceiptsDurable))
			if err != nil {
				t.Fatal(err)
			}
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			applyNext := func(raw Raw) {
				t.Helper()
				if r := applyCommitted(t, pool, NewRegistry(), raw)[0]; r.Refused != "" || r.Parked != "" || len(r.Applied) != 1 {
					t.Fatalf("apply a receipt: %+v", r)
				}
				batch, err := sub.Fetch(1, natsgo.Context(ctx))
				if err != nil {
					t.Fatal(err)
				}
				settle(t, batch, (*natsgo.Msg).AckSync)
				exec(`insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,consumer_created,
						ledger_from,ledger_checked_epoch,ledger_checked_consumer_created,ledger_checked_seq)
					values ($1,0,$2,$3,now(),now(),$4,0,$2,$4,$3) on conflict (durable,worker) do update
						set last_applied_seq = excluded.last_applied_seq, ledger_checked_seq = excluded.ledger_checked_seq`,
					cievidence.ReceiptsDurable, receipts.Epoch, int64(raw.StreamSeq), consumer.Created)
			}
			exec(`insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
				values ($1,0,$2,9,now(),now())`, envoybustest.DispatchCICopiesPosition, copies.Epoch)
			applyCopies(t, client, pool)
			exec(`insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase,receipt_covered_at,receipt_covered_epoch)
				values ($1,5,7,9,now()-interval '74 hours',now()-interval '73 hours','ready',now()-interval '1 hour',$2)`, copies.Epoch, receipts.Epoch)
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
				default:
					reads.Add(1)
					fmt.Fprintf(w, `{"id":91,"head_sha":%q,"status":"completed"}`, readerSHA)
				}
			}, githubapp.WithRateCounter(githubrate.NewCounter()))
			step := NewRepairStep(pool, &lanerepair.Publisher{Bus: client, GitHub: app.client, Readers: Readers()},
				DefaultWaits, nil, metrics.New())
			applyNext(raws[0])
			leaderless.Store(true)
			err = step.recoverLoss(ctx, newRepairPass(time.Now(), time.Minute))
			var phase string
			if scanErr := pool.QueryRow(ctx, `select phase from ci_loss_recovery`).Scan(&phase); scanErr != nil {
				t.Fatal(scanErr)
			}
			if !errors.Is(err, envoybustest.ErrNotFromLeader) || phase != "ready" {
				t.Errorf("the pass on an answer that names no leader = %v and leaves the range %s, want %v and ready", err, phase, envoybustest.ErrNotFromLeader)
			}
			leaderless.Store(false)
			applyNext(raws[1])
			for range 2 {
				if err := step.recoverLoss(ctx, newRepairPass(time.Now(), time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			if got := reads.Load(); got != 1 {
				t.Fatalf("with the leader's answers the recovery read the lost run %d times, want once", got)
			}
		})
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
	requireRanges(0)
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
	step := NewRepairStep(pool, &lanerepair.Publisher{Bus: client}, DefaultWaits, nil, metrics.New())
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
	ready, err := step.dedicatedReceiptsReady(ctx, lossCursor{id: id, epoch: 701, first: 5, last: 7, earliest: earliest}, receiptCoverage{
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
			receiptThrough: earliest}, r); err != nil {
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
				receiptThrough: now, receiptEpoch: r.stream.Epoch}, r); err != nil {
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
		receiptThrough: earliest}, r); err != nil {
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
		receiptThrough: recent}, r); err != nil {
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
	c := lossCursor{epoch: 701, first: 5, last: 7, earliest: earliest}
	var phase string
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
		Scan(&phase, &c.receiptThrough, &c.receiptEpoch); err != nil || phase != "ready" ||
		!c.receiptThrough.Equal(now) || c.receiptEpoch != first.stream.Epoch {
		t.Fatalf("first proof not recorded: %s/%v/%d (%v)", phase, c.receiptThrough, c.receiptEpoch, err)
	}
	after := first
	after.stream.FirstSeq, after.stream.LastSeq = 2, 2
	after.stream.FirstTime = now.Add(time.Hour)
	after.stream.Now = now.Add(73 * time.Hour)
	after.coveredAt = after.stream.Now
	if ready, err := step.dedicatedReceiptsReady(ctx, c, after); err != nil || ready {
		t.Fatalf("a second outage lost overlap with the first receipt window: ready=%t, %v", ready, err)
	}
	if err := pool.QueryRow(ctx, `select phase from ci_loss_recovery where id=$1`, c.id).Scan(&phase); err != nil || phase != "unknown" {
		t.Fatalf("range is %s (%v), want unknown", phase, err)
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
	c := lossCursor{epoch: 701, first: 5, last: 7, earliest: lossAt, receiptThrough: coveredAt, receiptEpoch: original}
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
	c := lossCursor{epoch: 701, first: 5, last: 7, earliest: now.Add(-time.Hour)}
	observed := now.Add(time.Hour)
	if err := w.pool.QueryRow(ctx, `insert into ci_loss_recovery (stream_epoch,first_seq,last_seq,retained_through,earliest_at,observed_at,phase)
		values (701,5,7,8,$1,$2,'waiting') returning id`, c.earliest, observed).Scan(&c.id); err != nil {
		t.Fatal(err)
	}
	var phase string
	ready := func(c lossCursor, r receiptCoverage) lossCursor {
		t.Helper()
		if _, err := step.dedicatedReceiptsReady(ctx, c, r); err != nil {
			t.Fatal(err)
		}
		if err := w.pool.QueryRow(ctx, `select phase, coalesce(receipt_covered_at, earliest_at), receipt_covered_epoch from ci_loss_recovery where id=$1`, c.id).
			Scan(&phase, &c.receiptThrough, &c.receiptEpoch); err != nil {
			t.Fatal(err)
		}
		return c
	}
	w.exec(`delete from check_states_owed`)
	if c = ready(c, coverage(now, epoch)); phase != "ready" || w.owed("GVUP-61") != 0 {
		t.Fatalf("coverage proved before the range was observed: phase %s, %d marks; want ready and none", phase, w.owed("GVUP-61"))
	}
	if c = ready(c, coverage(observed, epoch)); phase != "ready" || w.owed("GVUP-61") == 0 {
		t.Fatalf("coverage that reaches the range's observation: phase %s, %d marks; want ready and the open head marked owed", phase, w.owed("GVUP-61"))
	}
	w.exec(`delete from check_states_owed`)
	if c = ready(c, coverage(observed.Add(time.Minute), epoch)); phase != "ready" || w.owed("GVUP-61") != 0 {
		t.Fatalf("a later coverage time of a covered range: phase %s, %d marks; want ready and none", phase, w.owed("GVUP-61"))
	}
	if c = ready(c, coverage(observed.Add(2*time.Minute), epoch+1)); phase != "unknown" || w.owed("GVUP-61") == 0 {
		t.Fatalf("a covered range on a replaced receipt stream: phase %s, %d marks; want unknown and the open head marked owed", phase, w.owed("GVUP-61"))
	}
}

// The receipts of the heads that the caller names come one head after the other, in the order in which
// it names them, and by receipt within a head. A page goes on where the last one ended. A receipt of
// another head, one outside the range and one that is answered or set aside stay out.
func TestTheReceiptsOfAskedHeadsComeOneHeadAfterTheOther(t *testing.T) {
	t.Parallel()
	rig := newAwaitedRig(t)
	step := &RepairStep{Pool: rig.pool, Publisher: &lanerepair.Publisher{}}
	const repo, status = "octo-org/octo-repo", int64(6)
	sha := func(head string) string { return strings.Repeat(head, 40) }
	for i, head := range []string{"b", "a", "c", "a", "b", "a", "a", "b", "b"} {
		seq, kind, id, name := int64(i+1), "check_run", int64(i+1), ""
		if seq == status {
			kind, id, name = "status", 0, "ci/test"
		}
		rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, raw_stream, received_at,
			answered_through, recovery_checked) values ($1, 1, $2, $3, $4, $5, 0, $6, $7, $8, $9, now() - interval '1 hour', $10, $11)`, repo, sha(head), kind, id, name,
			fmt.Sprintf("guid-%d", seq), awaitedStream, seq, cievidence.CopiesStream, map[int64]int64{7: 7}[seq], seq == 8)
	}
	for _, c := range []struct {
		name  string
		after askedPosition
		limit int
		full  gitHubLimits
		want  []int64
	}{
		{"all", askedPosition{}, 10, gitHubLimits{}, []int64{2, 4, 6, 1, 5}},
		{"the first page", askedPosition{}, 2, gitHubLimits{}, []int64{2, 4}},
		{"the page after it", askedPosition{0, lossPosition{raw: 4, guid: "guid-4"}}, 2, gitHubLimits{}, []int64{6, 1}},
		{"the last page", askedPosition{1, lossPosition{raw: 1, guid: "guid-1"}}, 2, gitHubLimits{}, []int64{5}},
		{"a full GraphQL limit", askedPosition{}, 10, gitHubLimits{graphQL: true}, []int64{2, 4, 1, 5}},
		{"a full REST limit", askedPosition{}, 10, gitHubLimits{rest: true}, []int64{6}},
	} {
		t.Run(c.name, func(t *testing.T) {
			page, err := step.askedReceiptPage(t.Context(), []lossHead{{repo, sha("a")}, {repo, sha("b")}},
				[]lossCursor{{epoch: awaitedStream, first: 1, last: 8}}, c.after, c.limit, c.full)
			if err != nil {
				t.Fatal(err)
			}
			var got []int64
			for _, r := range page {
				got = append(got, r.rawSeq)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("the page holds the receipts %v, want %v", got, c.want)
			}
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
