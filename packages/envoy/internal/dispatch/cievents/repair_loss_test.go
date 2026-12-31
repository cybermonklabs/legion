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
	"testing/synctest"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

func TestAResultsRequestUsesOneReceiptBoundary(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	calls := 0
	unavailable := errors.New("broker unavailable")
	reader := StoreReader{receiptBoundary: func(context.Context) (receiptCheckpoint, error) {
		calls++
		return receiptCheckpoint{}, unavailable
	}}
	for request := 1; request <= 2; request++ {
		scoped, _, err := reader.AtReceiptBoundary(ctx)
		if !errors.Is(err, unavailable) {
			t.Fatalf("request %d: receipt coverage error=%v, want %v", request, err, unavailable)
		}
		for _, head := range []string{readerSHA, headSHA(91)} {
			if _, err := scoped.Read(ctx, testRepo, head); !errors.Is(err, unavailable) {
				t.Errorf("request %d: read %s: error=%v, want %v", request, head, err, unavailable)
			}
		}
		if calls != request {
			t.Fatalf("after %d requests: read broker coverage %d times, want %d", request, calls, request)
		}
	}
	calls = 0
	heads := []HeadRef{{Repo: testRepo, SHA: readerSHA}, {Repo: testRepo, SHA: headSHA(91)}}
	for request := 1; request <= 2; request++ {
		if _, err := reader.ReadHeads(ctx, heads); !errors.Is(err, unavailable) {
			t.Errorf("results request %d: read heads: error=%v, want %v", request, err, unavailable)
		}
		if calls != request {
			t.Fatalf("after %d results requests: read broker coverage %d times, want %d", request, calls, request)
		}
	}
}

func TestAHeadReadsIncompleteWhileACopyIsUnapplied(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		receiptProcessed bool
	}{
		{name: "receipt_still_at_broker"},
		{name: "receipt_processed_into_postgres", receiptProcessed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			testHeldCopyRead(t, row.receiptProcessed)
		})
	}
}

func testHeldCopyRead(t *testing.T, receiptProcessed bool) {
	t.Helper()
	pool, ctx := testPool(t)
	_, url := testnats.Start(t)
	client := envoybustest.TestClient(t, url, envoybustest.Answered(t, envoybustest.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := client.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	copyInfo, err := js.StreamInfo(cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	receiptInfo, err := js.StreamInfo(cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	consumer, err := js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		t.Fatal(err)
	}
	var sampledAt time.Time
	if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&sampledAt); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable, worker, stream_epoch, consumer_created,
		last_applied_seq, last_applied_published_at, last_commit_at, covered_at)
		values ($1, 0, $2, $3, 0, now(), now(), $4)`, cievidence.ReceiptsDurable,
		receiptInfo.Created.UnixMicro(), consumer.Created.UnixMicro(), sampledAt); err != nil {
		t.Fatal(err)
	}

	run := newTestRun(91)
	run.sha = readerSHA
	apply(t, pool, delivery(t, recorded(t, "completed", run, nil), 12))
	holdSuite(t, pool, run)
	checkpoint := receiptCheckpoint{epoch: receiptInfo.Created.UnixMicro(), consumerCreated: consumer.Created.UnixMicro(), coveredAt: sampledAt}
	reader := StoreReader{Queryer: pool, receiptBoundary: func(context.Context) (receiptCheckpoint, error) {
		return checkpoint, nil
	}}
	read := func(stage, want string, wantBrokerGap bool) {
		t.Helper()
		single, err := reader.Read(ctx, run.repo, run.sha)
		if err != nil {
			t.Fatalf("%s: read: %v", stage, err)
		}
		many, err := reader.ReadHeads(ctx, []HeadRef{{Repo: run.repo, SHA: run.sha}})
		if err != nil || len(many) != 1 {
			t.Fatalf("%s: read heads: %d heads, err=%v", stage, len(many), err)
		}
		for _, through := range []struct {
			name string
			head Head
		}{{"Read", single}, {"ReadHeads", many[0]}} {
			if !through.head.Known {
				t.Fatalf("%s: %s read the head as unknown", stage, through.name)
			}
			got := "INCOMPLETE"
			if through.head.Whole() {
				got = "WHOLE"
			}
			t.Logf("%s: %s: %s", stage, through.name, got)
			if got != want {
				t.Errorf("%s: %s got %s, want %s (gaps %+v)", stage, through.name, got, want, through.head.Missing)
			}
			brokerGap := slices.ContainsFunc(through.head.Missing, func(gap Gap) bool {
				return gap.Reason == GapCIReceiptsUnprocessed
			})
			if brokerGap != wantBrokerGap {
				t.Errorf("%s: %s has broker receipt gap=%t, want %t (gaps %+v)", stage, through.name, brokerGap, wantBrokerGap, through.head.Missing)
			}
		}
	}
	read("before update", "WHOLE", false)

	const id = "held-head-update"
	updateBody := recorded(t, "completed", run, func(_, checkRun map[string]any) {
		checkRun["output"] = map[string]any{"title": "Updated output"}
	})
	update := delivery(t, updateBody, 1).Envelope
	update.Topic = contracts.GitHubCICopyReferenceStreamSubject(update.Topic)
	update.SourceEventID = id
	copy := envelopeRaw(t, update, copyInfo.Created.UnixMicro(), 1)
	copy.Stream = cievidence.CopiesStream
	receipt := splitReceipt(t, run.id, id, copy.StreamEpoch, copy.StreamSeq, 1, receiptInfo.Created.UnixMicro())
	checkpoint.seq = int64(receipt.StreamSeq)
	ledger := map[string]string{id: run.sha}
	for _, msg := range []*Raw{&copy, &receipt} {
		ack, err := js.Publish(msg.Subject, msg.Data)
		if err != nil || ack.Stream != msg.Stream || ack.Sequence != msg.StreamSeq {
			t.Fatalf("store %s for %s: ack=%+v, err=%v", msg.Stream, id, ack, err)
		}
		stored, err := js.GetMsg(msg.Stream, ack.Sequence)
		if err != nil || stored.Subject != msg.Subject || string(stored.Data) != string(msg.Data) {
			t.Fatalf("read back %s for %s: stored=%+v, err=%v", msg.Stream, id, stored, err)
		}
		msg.Subject, msg.Data, msg.PublishedAt = stored.Subject, stored.Data, stored.Time
	}
	applyStored := func(raw Raw) {
		t.Helper()
		if got := applyCommitted(t, pool, Default(), raw)[0]; got.Refused != "" || got.Parked != "" || len(got.Applied) != 1 {
			t.Fatalf("apply %s: %+v", raw.Stream, got)
		}
	}
	processReceipt := func() {
		t.Helper()
		sub, err := js.PullSubscribe(cievidence.ReceiptsSubjects, "", natsgo.Bind(cievidence.ReceiptsStream, cievidence.ReceiptsDurable))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = sub.Unsubscribe() }()
		messages, err := sub.Fetch(1, natsgo.MaxWait(time.Second))
		if err != nil || len(messages) != 1 || string(messages[0].Data) != string(receipt.Data) {
			t.Fatalf("fetch stored receipt: %d messages, err=%v", len(messages), err)
		}
		applyStored(receipt)
		if err := messages[0].AckSync(); err != nil {
			t.Fatal(err)
		}
		info, err := js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
		if err != nil || info.AckFloor.Stream != receipt.StreamSeq {
			t.Fatalf("receipt acknowledgement: consumer=%+v, err=%v", info, err)
		}
	}
	setCheckpoint := func(epoch, consumerCreated int64) {
		t.Helper()
		tag, err := pool.Exec(ctx, `update ci_event_positions
			set last_applied_seq = $1, stream_epoch = $2, consumer_created = $3, covered_through_seq = $1
			where durable = $4 and worker = 0`,
			receipt.StreamSeq, epoch, consumerCreated, cievidence.ReceiptsDurable)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("update receipt checkpoint: %s, err=%v", tag, err)
		}
	}
	if receiptProcessed {
		processReceipt()
		setCheckpoint(receiptInfo.Created.UnixMicro(), consumer.Created.UnixMicro())
	}
	var debt, applied bool
	if err := pool.QueryRow(ctx, `select
		exists(select from ci_receipt_uncovered where delivery_guid = $1),
		exists(select from applied_deliveries where delivery_id = $1 and effect = 'ci_check_run')`, id).
		Scan(&debt, &applied); err != nil {
		t.Fatal(err)
	}
	if len(ledger) != 1 || ledger[id] != run.sha || debt != receiptProcessed || applied {
		t.Fatalf("during hold: ledger=%v, PostgreSQL receipt debt=%t (want %t), effect applied=%t (want false)", ledger, debt, receiptProcessed, applied)
	}
	t.Logf("during hold: one stored copy, one stored receipt, one ledger entry, PostgreSQL receipt debt=%t, effect applied=%t", debt, applied)
	read("while held", "INCOMPLETE", !receiptProcessed)

	if !receiptProcessed {
		processReceipt()
	}
	applyStored(copy)
	if err := pool.QueryRow(ctx, `select exists(select from applied_deliveries where delivery_id = $1 and effect = 'ci_check_run')`, id).
		Scan(&applied); err != nil || !applied {
		t.Fatalf("after release: effect applied=%t, err=%v", applied, err)
	}
	if !receiptProcessed {
		epoch, created := receiptInfo.Created.UnixMicro(), consumer.Created.UnixMicro()
		read("after apply with a lagging checkpoint", "INCOMPLETE", true)
		setCheckpoint(epoch, created-1)
		read("after apply with another consumer's checkpoint", "INCOMPLETE", true)
		setCheckpoint(epoch-1, created)
		read("after apply with another stream epoch's checkpoint", "INCOMPLETE", true)
		setCheckpoint(epoch, created)
	}
	read("after apply and checkpoint", "WHOLE", false)
}

type receiptWaitPool struct {
	*store.Pool
	checked chan struct{}
}

func (p receiptWaitPool) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	row := p.Pool.QueryRow(ctx, sql, args...)
	if strings.Contains(sql, "last_receipt_fetch_at") {
		return receiptWaitRow{Row: row, checked: p.checked}
	}
	return row
}

type receiptWaitRow struct {
	pgx.Row
	checked chan struct{}
}

func (r receiptWaitRow) Scan(dst ...any) error {
	err := r.Row.Scan(dst...)
	select {
	case r.checked <- struct{}{}:
	default:
	}
	return err
}

func TestReceiptReaderStopsAfterTheNextCompletedFetch(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	ctx := testwait.Context(t)
	for _, covered := range []bool{false, true} {
		if _, err := pool.Exec(ctx, `insert into ci_event_positions
			(durable, worker, stream_epoch, consumer_created, last_applied_seq, last_applied_published_at, last_commit_at, covered_at, last_receipt_fetch_at)
			values ($1, 0, 1, 1, 0, now(), now(), now() - interval '1 minute', now() - interval '1 minute')
			on conflict (durable, worker) do update set covered_at = excluded.covered_at, last_receipt_fetch_at = excluded.last_receipt_fetch_at`,
			cievidence.ReceiptsDurable); err != nil {
			t.Fatal(err)
		}
		query := receiptWaitPool{Pool: pool, checked: make(chan struct{}, 1)}
		wake := &ReceiptCoverageWake{}
		reader := NewServingReader(query, wake)
		recorded := make(chan error, 1)
		go func() {
			<-query.checked
			_, err := pool.Exec(ctx, `update ci_event_positions set last_receipt_fetch_at = clock_timestamp(),
				covered_at = case when $2 then clock_timestamp() else covered_at end where durable = $1 and worker = 0`,
				cievidence.ReceiptsDurable, covered)
			recorded <- err
			wake.Notify()
		}()
		bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, got, err := reader.AtReceiptBoundary(bounded)
		cancel()
		if err := testwait.Receive(t, "record the completed fetch", recorded); err != nil {
			t.Fatal(err)
		}
		if err != nil || got != covered {
			t.Fatalf("next completed fetch has coverage=%t: reader covered=%t, error=%v", covered, got, err)
		}
	}
}

func TestReceiptReaderCoversAReadStartingDuringAnIdlePull(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		wake := &ReceiptCoverageWake{}
		query := &receiptNoticeQuery{t: t}
		if ReceiptFetchWait != time.Second {
			t.Fatalf("the production receipt pull expires after %s, want 1s", ReceiptFetchWait)
		}
		firstPull := time.Now()
		cycle := ReceiptFetchWait + 200*time.Millisecond
		stop := make(chan struct{})
		defer close(stop)
		go func() {
			for _, start := range []time.Time{firstPull, firstPull.Add(cycle)} {
				select {
				case <-time.After(cycle):
				case <-stop:
					return
				}
				payload, err := json.Marshal(receiptFetchOutcome{Epoch: 1, ConsumerCreated: 1, CoveredAt: start, FetchedAt: start})
				if err != nil {
					t.Error(err)
					return
				}
				wake.Observe(string(payload))
			}
		}()
		time.Sleep(time.Millisecond)
		ctx := WithReceiptReadStart(t.Context(), time.Now())
		_, covered, err := NewServingReader(query, wake).AtReceiptBoundary(ctx)
		if err != nil || !covered {
			t.Fatalf("a healthy idle consumer's next pull did not cover the read: covered=%t, error=%v", covered, err)
		}
		if waited := time.Since(firstPull); waited != 2*cycle {
			t.Errorf("the receipt reader answered after %s, want the second pull to finish at %s", waited, 2*cycle)
		}
		if query.reads != 0 {
			t.Errorf("ordinary receipt notices made %d checkpoint reads, want zero", query.reads)
		}
	})
}

func TestReceiptReaderRecoversTheCheckpointAfterReconnect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		present bool
	}{
		{name: "a covering fetch committed while disconnected", present: true},
		{name: "the consumer has not bound"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				wake := &ReceiptCoverageWake{}
				query := &receiptNoticeQuery{t: t, missing: !tc.present}
				start := time.Now()
				ctx := WithReceiptReadStart(t.Context(), start)
				go func() {
					synctest.Wait()
					query.outcome = receiptFetchOutcome{Epoch: 1, ConsumerCreated: 1, Seq: 42, CoveredAt: start, FetchedAt: start}
					wake.Notify()
				}()
				_, covered, err := NewServingReader(query, wake).AtReceiptBoundary(ctx)
				if err != nil || covered != tc.present || query.reads != 1 {
					t.Fatalf("after reconnect: covered=%t, checkpoint reads=%d, error=%v; want covered=%t and one read", covered, query.reads, err, tc.present)
				}
				if waited := time.Since(start); waited != 0 {
					t.Errorf("the committed checkpoint took %s to resolve after reconnect", waited)
				}
			})
		})
	}
}

func TestReceiptReaderHonorsItsBoundAndAnEarlierCallerDeadline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		caller, wait time.Duration
		wantError    error
	}{
		{name: "caller deadline before the receipt bound", caller: time.Second, wait: time.Second, wantError: context.DeadlineExceeded},
		{name: "receipt bound before the caller deadline", caller: 20 * time.Second, wait: 3 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				ctx, cancel := context.WithTimeout(WithReceiptReadStart(t.Context(), start), tc.caller)
				defer cancel()
				query := &receiptNoticeQuery{t: t}
				_, covered, err := NewServingReader(query, &ReceiptCoverageWake{}).AtReceiptBoundary(ctx)
				if covered || !errors.Is(err, tc.wantError) || time.Since(start) != tc.wait || query.reads != 0 {
					t.Fatalf("receipt deadline: covered=%t, error=%v, waited=%s, checkpoint reads=%d; want %s and error %v",
						covered, err, time.Since(start), query.reads, tc.wait, tc.wantError)
				}
			})
		})
	}
}

type receiptNoticeQuery struct {
	store.Queryer
	t       *testing.T
	outcome receiptFetchOutcome
	missing bool
	reads   int
}

func (q *receiptNoticeQuery) QueryRow(_ context.Context, sql string, args ...any) pgx.Row {
	q.t.Helper()
	if sql != ReceiptFetchOutcomeSQL || !slices.Equal(args, []any{cievidence.ReceiptsDurable, false}) {
		q.t.Fatalf("unexpected receipt checkpoint query %q, args %v", sql, args)
	}
	q.reads++
	return q
}

func (q *receiptNoticeQuery) Scan(dest ...any) error {
	if q.missing {
		return pgx.ErrNoRows
	}
	*dest[0].(*int64) = q.outcome.Epoch
	*dest[1].(*int64) = q.outcome.ConsumerCreated
	*dest[2].(*int64) = q.outcome.Seq
	*dest[3].(**time.Time) = &q.outcome.CoveredAt
	*dest[4].(**time.Time) = &q.outcome.FetchedAt
	return nil
}

func TestReceiptCoverageRequiresTheSameLeaderTerm(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	owner := testnats.Connect(t, url)
	js, err := owner.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := envoybustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	stream, err := js.StreamInfo(cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	const replySubject = "test.ci-receipt-leader"
	var replies atomic.Int32
	if _, err := owner.Subscribe(replySubject, func(request *natsgo.Msg) {
		term := stream.Created
		if replies.Add(1) >= 2 {
			term = term.Add(time.Second)
		}
		answer := fmt.Sprintf(`{"created":%q,"ts":%q,"config":{"num_replicas":3},"state":{"last_seq":0},
			"cluster":{"name":"hub","leader":"same-member","leader_since":%q}}`,
			stream.Created.Format(time.RFC3339Nano), time.Now().Format(time.RFC3339Nano), term.Format(time.RFC3339Nano))
		if err := request.Respond([]byte(answer)); err != nil {
			t.Error(err)
		}
	}); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	if err := owner.FlushWithContext(ctx); err != nil {
		t.Fatal(err)
	}
	relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO."+cievidence.ReceiptsStream)
	relay.Misdirect(0, 4, replySubject)
	client, err := envoybustest.Connect([]string{relay.URL()}, envoybustest.WithEnvironment(testnats.SeedOnly("")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	_, changed, _, err := sampleReceiptCoverage(ctx, client)
	if err != nil || changed.epoch != 0 {
		t.Fatalf("different terms produced receipt checkpoint %+v, error=%v", changed, err)
	}
	_, same, _, err := sampleReceiptCoverage(ctx, client)
	if err != nil || same.epoch != stream.Created.UnixMicro() || replies.Load() != 4 {
		t.Fatalf("same-term control: checkpoint=%+v, replies=%d, error=%v", same, replies.Load(), err)
	}
}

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
		{94, "applied-in-the-range", copyInfo.Epoch, 7}} {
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
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,consumer_created)
		values ($1,0,$2,$4,now(),now(),$3)`, cievidence.ReceiptsDurable, receiptInfo.Epoch, consumer.Created, len(raws)); err != nil {
		t.Fatal(err)
	}
	pass(0) // A notification checkpoint cannot authorize a dedicated copy repair, even at the same epoch and sequence.
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,$2,4,now(),now())`, envoybustest.DispatchCICopiesPosition, copyInfo.Epoch); err != nil {
		t.Fatal(err)
	}
	pass(1)
	pass(1)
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
	if err := pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where answered_through >= raw_seq`).Scan(&answered); err != nil || answered != 2 {
		t.Fatalf("settled %d receipt debts (err=%v), want both lost copies of the one read object", answered, err)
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
				if err := rig.pass(t); !store.ReadSQLState(err).Is(pgerrcode.RaiseException) {
					t.Errorf("covered-row database failure = %v, want injected %s error", err, pgerrcode.RaiseException)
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
				requireCIStopCauseLoggedError(t, rig, 219, "claim update refused by test", pgerrcode.RaiseException)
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
					githubreads.ErrBudgetSpent.Error(), "claim release refused by test", pgerrcode.RaiseException)
			} else {
				requireCIStopCauseLoggedError(t, rig, 219, githubreads.ErrBudgetSpent.Error())
				if strings.Contains(rig.logs.String(), pgerrcode.RaiseException) {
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
		if _, err := conn.Exec(ctx, "select 1/0"); !store.ReadSQLState(err).Is(pgerrcode.DivisionByZero) {
			t.Fatalf("prepare failed eligibility transaction: %v", err)
		}
		failed = true
	})
	passErr := passCIAllowance(t, rig, 132, []uint64{132})
	requireUnresolvedCISequence(t, 132, passErr)
	if !failed || !store.ReadSQLState(passErr).Is(pgerrcode.InFailedSQLTransaction) {
		t.Errorf("eligibility query failure = %v (injected=%v), want joined %s", passErr, failed, pgerrcode.InFailedSQLTransaction)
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
