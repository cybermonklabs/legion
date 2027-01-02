package cievents

import (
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

func TestDedicatedLossUsesReceiptCoverageAndCopyEpoch(t *testing.T) {
	t.Parallel()
	recoverDedicatedLoss(t, false, false)
}

func TestALostRangeWithoutItsSettledReceiptsEndsTheSame(t *testing.T) {
	t.Parallel()
	recoverDedicatedLoss(t, true, false)
}

func TestALostRangesReadAlsoClaimsItsObjectsReceiptPastTheRange(t *testing.T) {
	t.Parallel()
	recoverDedicatedLoss(t, false, true)
}

func recoverDedicatedLoss(t *testing.T, discard, pastTheRange bool) {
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
	type receipt struct {
		id    int64
		guid  string
		epoch int64
		seq   uint64
	}
	receipts := []receipt{{91, "lost-first", copyInfo.Epoch, 5}, {91, "lost-same-object", copyInfo.Epoch, 6},
		{92, "old-incarnation", copyInfo.Epoch - 1, 7}, {93, "still-present", copyInfo.Epoch, 9},
		{94, "applied-in-the-range", copyInfo.Epoch, 7}}
	covered := 2
	if pastTheRange {
		receipts = append(receipts, receipt{91, "past-the-range", copyInfo.Epoch, 8})
		covered = 3
	}
	var raws []Raw
	for _, row := range receipts {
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
		values ($1,0,$2,4,now(),now())`, envoybustest.DispatchCIDurable, copyInfo.Epoch); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into applied_deliveries (delivery_id, effect) values ('applied-in-the-range', 'ci_check_run')`); err != nil {
		t.Fatal(err)
	}
	if discard {
		if discarded, err := DiscardSettledReceipts(ctx, pool, time.Now().Add(-time.Hour)); err != nil || discarded != 1 {
			t.Fatalf("discarded %d settled receipts, %v; want 1", discarded, err)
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
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,consumer_created)
		values ($1,0,$2,$4,now(),now(),$3)`, cievidence.ReceiptsDurable, receiptInfo.Epoch, consumer.Created, len(raws)); err != nil {
		t.Fatal(err)
	}
	pass(0)
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,$2,4,now(),now())`, envoybustest.DispatchCICopiesPosition, copyInfo.Epoch); err != nil {
		t.Fatal(err)
	}
	pass(1)
	pass(1)
	var claims int
	if err := pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where claimed_through = 9`).Scan(&claims); err != nil || claims != covered {
		t.Fatalf("the one read at boundary 9 claimed %d receipt debts (err=%v), want %d of its object", claims, err, covered)
	}
	var data []byte
	answer, err := js.GetMsg(testnatsstream.NotificationsStream, 1)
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
	var answered int
	if err := pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where answered_through >= raw_seq`).Scan(&answered); err != nil || answered != covered {
		t.Fatalf("settled %d receipt debts (err=%v), want %d copies of the one read object", answered, err, covered)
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
				exec(`insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,consumer_created)
					values ($1,0,$2,$3,now(),now(),$4) on conflict (durable,worker) do update set last_applied_seq = excluded.last_applied_seq`,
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
			answered_through, recovery_checked) values ($1, 1, $2, $3, $4, $5, 0, $6, $7, $8, $9, now(), $10, $11)`, repo, sha(head), kind, id, name,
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
