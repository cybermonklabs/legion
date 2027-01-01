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

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
	if sql != ReceiptFetchOutcomeSQL || !slices.Equal(args, []any{cievidence.ReceiptsDurable}) {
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
	pool := storetest.Open(t).Pool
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
		answer := fmt.Sprintf(`{"created":%q,"ts":%q,"config":{"name":%q,"num_replicas":3},"state":{"last_seq":0},
			"cluster":{"name":"hub","leader":"same-member","leader_since":%q}}`,
			stream.Created.Format(time.RFC3339Nano), time.Now().Format(time.RFC3339Nano),
			stream.Config.Name, term.Format(time.RFC3339Nano))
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
	consumer, err := js.ConsumerInfo(cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into ci_event_positions (durable, worker, stream_epoch, consumer_created,
		last_applied_seq, last_applied_published_at, last_commit_at)
		values ($1, 0, $2, $3, 0, now(), now())`, cievidence.ReceiptsDurable,
		stream.Created.UnixMicro(), consumer.Created.UnixMicro()); err != nil {
		t.Fatal(err)
	}
	cursor := lossCursor{epoch: 701, first: 5, last: 7, watermark: 8, earliest: stream.Created.Add(time.Microsecond)}
	if err := pool.QueryRow(ctx, `insert into ci_loss_recovery
		(stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase)
		values ($1, $2, $3, $4, $5, now(), 'waiting') returning id`,
		cursor.epoch, cursor.first, cursor.last, cursor.watermark, cursor.earliest).Scan(&cursor.id); err != nil {
		t.Fatal(err)
	}
	copyState := envoybustest.NotificationStreamState{Epoch: cursor.epoch, FirstSeq: 8, LastSeq: 8}
	step := &RepairStep{Pool: pool, Publisher: &lanerepair.Publisher{Bus: client}}
	for _, pass := range []struct {
		phase  string
		ranges int
	}{
		{phase: "waiting", ranges: 0},
		{phase: "ready", ranges: 1},
	} {
		var work lossWork
		if err := step.readyRanges(ctx, &work, copyState, []lossCursor{cursor}); err != nil {
			t.Fatal(err)
		}
		var phase string
		if err := pool.QueryRow(ctx, `select phase from ci_loss_recovery where id=$1`, cursor.id).Scan(&phase); err != nil {
			t.Fatal(err)
		}
		if phase != pass.phase || len(work.ranges) != pass.ranges {
			t.Fatalf("loss range is %s with %d planned ranges; want %s with %d", phase, len(work.ranges), pass.phase, pass.ranges)
		}
	}
	if replies.Load() != 4 {
		t.Fatalf("receipt stream metadata reads = %d, want 4", replies.Load())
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
