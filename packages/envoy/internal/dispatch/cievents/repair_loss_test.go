//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logging"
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

type suiteProducerRig struct {
	t                      *testing.T
	pool                   *store.Pool
	client                 *bus.Client
	js                     natsgo.JetStreamContext
	app                    *readerRig
	registry               *Registry
	copyEpoch, repairEpoch int64
	path                   string
	reply                  atomic.Value
}

func newSuiteProducerRig(t *testing.T, suiteID int64) *suiteProducerRig {
	t.Helper()
	pool, ctx := testPool(t)
	if _, err := pool.Exec(ctx, `update ci_lane_controls set serving = true, backfill_completed_at = clock_timestamp() where generation = 1`); err != nil {
		t.Fatal(err)
	}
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
	copyStream, err := client.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil {
		t.Fatal(err)
	}
	repairStream, err := client.NotificationStreamInfo(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rig := &suiteProducerRig{
		t: t, pool: pool, client: client, js: js, copyEpoch: copyStream.Epoch, repairEpoch: repairStream.Epoch,
		path: fmt.Sprintf("/repos/%s/check-suites/%d", testRepo, suiteID),
	}
	rig.app = newReaderRig(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.RequestURI() {
		case "GET /repos/" + testRepo + "/installation":
			fmt.Fprint(w, `{"id":1,"app_slug":"cievents","permissions":{"checks":"read","metadata":"read"}}`)
		case "POST /app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":"ghs_cievents","expires_at":%q,"permissions":{"checks":"read","metadata":"read"}}`,
				time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		case "GET " + rig.path:
			rig.reply.Load().(http.HandlerFunc).ServeHTTP(w, r)
		default:
			t.Errorf("unexpected suite repair request: %s %s", r.Method, r.URL.RequestURI())
			w.WriteHeader(http.StatusNotFound)
		}
	})
	step := NewRepairStep(pool, &lanerepair.Publisher{
		Bus: client, GitHub: rig.app.client, Readers: Readers(), RawStream: cievidence.CopiesStream,
	}, nil)
	rig.registry = NewRegistry(CheckRunHandler(), WorkflowRunHandler(), CheckSuiteHandler()).With(step.SuiteRepairHandlers()...)
	return rig
}

func (r *suiteProducerRig) answer(suite testSuite) {
	r.t.Helper()
	r.answerAfter(suite, nil)
}

func (r *suiteProducerRig) answerAfter(suite testSuite, beforeReply func(context.Context)) {
	r.t.Helper()
	body := string(mustJSON(r.t, suite.object(r.t)))
	r.reply.Store(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if beforeReply != nil {
			beforeReply(req.Context())
		}
		fmt.Fprint(w, body)
	}))
}

func (r *suiteProducerRig) publishCopy(msg Message) {
	r.t.Helper()
	envelope := msg.Envelope
	envelope.Topic = contracts.GitHubCICopyReferenceStreamSubject(envelope.Topic)
	if envelope.Topic == "" || envelope.Source != "github" {
		r.t.Fatalf("build a GitHub copy from subject %q and source %q", msg.Subject, envelope.Source)
	}
	ack, err := r.js.Publish(envelope.Topic, mustJSON(r.t, envelope), natsgo.ExpectStream(cievidence.CopiesStream))
	if err != nil || ack.Stream != cievidence.CopiesStream || ack.Sequence == 0 {
		r.t.Fatalf("publish copy on %s: ack=%v err=%v, want a sequence on %s", envelope.Topic, ack, err, cievidence.CopiesStream)
	}
}

type suiteProducerCopy struct {
	message bus.CIMessage
	outcome Outcome
	work    func() bool
}

func (r *suiteProducerRig) fetchCopy() suiteProducerCopy {
	t := r.t
	t.Helper()
	ctx := testnats.Context(t)
	messages, err := r.client.FetchCIFrom(ctx, cievidence.CopiesStream, bus.DispatchCIDurable, 1, 5*time.Second)
	if err != nil || len(messages) != 1 {
		t.Fatalf("fetch one copy from %s/%s: messages=%d err=%v", cievidence.CopiesStream, bus.DispatchCIDurable, len(messages), err)
	}
	copy := suiteProducerCopy{message: messages[0]}
	msg := copy.message
	raw := Raw{
		Stream: cievidence.CopiesStream, Subject: msg.Subject, Data: msg.Data,
		StreamEpoch: r.copyEpoch, StreamSeq: msg.StreamSeq, PublishedAt: msg.Published,
		CanHold: func() bool { return true },
		Hold: func(id, effect string, work func(HeldMessage)) {
			copy.work = func() bool {
				var handedBack bool
				work(HeldMessage{
					Ack: func() error {
						if _, err := r.pool.Exec(t.Context(), `delete from ci_event_held where delivery_id = $1 and effect = $2`, id, effect); err != nil {
							t.Fatal(err)
						}
						if err := msg.Ack(); err != nil {
							t.Fatal(err)
						}
						return nil
					},
					HandBack: func() error {
						handedBack = true
						if err := msg.Nak(); err != nil {
							t.Fatal(err)
						}
						return nil
					},
				})
				return handedBack
			}
		},
	}
	result := applyCommitted(t, r.pool, r.registry, raw)[0]
	if result.Refused != "" || result.Parked != "" || result.Err != nil {
		t.Fatalf("apply the copy: %+v", result)
	}
	copy.outcome = result.Outcome
	if result.Outcome == Acknowledge {
		if err := msg.Ack(); err != nil {
			t.Fatal(err)
		}
	}
	return copy
}

func (c suiteProducerCopy) run(t *testing.T) bool {
	t.Helper()
	if c.outcome != Hold || c.work == nil {
		t.Fatalf("copy %d did not hold for a suite read: outcome %d", c.message.StreamSeq, c.outcome)
	}
	return c.work()
}

func (r *suiteProducerRig) requireReads(n int) {
	r.t.Helper()
	var reads int
	for _, request := range r.app.requests() {
		if request.method == http.MethodGet && request.path == r.path && request.query == "" {
			reads++
		}
	}
	if reads != n {
		r.t.Fatalf("GET %s ran %d times, want %d", r.path, reads, n)
	}
}

func (r *suiteProducerRig) completedAnswers() (raws []Raw, reads []contracts.CIRepair) {
	return r.suiteAnswers(statusCompleted)
}

func (r *suiteProducerRig) suiteAnswers(status string) (raws []Raw, reads []contracts.CIRepair) {
	t := r.t
	t.Helper()
	info, err := r.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	owner, repo, _ := strings.Cut(testRepo, "/")
	repairSubject := contracts.GithubCIRepairSubject(owner, repo)
	for seq := info.State.FirstSeq; info.State.Msgs != 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := r.js.GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatal(err)
		}
		if msg.Subject != repairSubject {
			continue
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		answer, err := contracts.DecodeCIRepair([]byte(envelope.Payload))
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Status string `json:"status"`
		}
		if len(answer.Body) != 0 {
			if err := json.Unmarshal(answer.Body, &body); err != nil {
				t.Fatal(err)
			}
		}
		if body.Status == status {
			raws = append(raws, Raw{Stream: bus.Stream, Subject: msg.Subject, Data: msg.Data,
				StreamEpoch: r.repairEpoch, StreamSeq: seq, PublishedAt: msg.Time})
			reads = append(reads, answer)
		}
	}
	return raws, reads
}

func (r *suiteProducerRig) requireCurrentAnswer(suite testSuite, attempt int) {
	t := r.t
	t.Helper()
	raws, answers := r.completedAnswers()
	if len(answers) != 1 || answers[0].ObjectID != suite.id || answers[0].HeadSHA != suite.sha || answers[0].Attempt != attempt {
		t.Fatalf("stored completed answers = %+v, want suite %d on %s at attempt %d", answers, suite.id, suite.sha, attempt)
	}
	if result := applyCommitted(t, r.pool, NewRegistry(CheckSuiteHandler()), raws...)[0]; result.Refused != "" || result.Parked != "" || result.Err != nil {
		t.Fatalf("apply the completed suite answer: %+v", result)
	}
	got := mustSuite(t, readHead(t, r.pool, testRepo, suite.sha), suite.id)
	if !got.Current || got.Short || got.CompletedAttempt != attempt {
		t.Fatalf("stored suite = %+v, want a current complete suite of attempt %d", got, attempt)
	}
}

func TestACompletedWorkflowCopyAcknowledgesAnInProgressSuite(t *testing.T) {
	t.Parallel()
	for _, workflowFirst := range []bool{false, true} {
		name := "check-before-workflow"
		if workflowFirst {
			name = "workflow-before-check"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const suiteID, workflowID, jobID = 9010, 9011, 9012
			rig := newSuiteProducerRig(t, suiteID)
			attempt := newTestAttempt(workflowID, 1, suiteID, readerSHA, stamp(10))
			check := runDelivery(t, jobID, suiteID, readerSHA, "build", stamp(15), stamp(40), 100)
			complete := newTestSuite(suiteID, readerSHA, 1, stamp(72))
			pending := complete
			pending.status, pending.conclusion, pending.updated = "in_progress", nil, stamp(50)
			rig.answer(pending)
			if !workflowFirst {
				applyEach(t, rig.pool, check)
			}
			rig.publishCopy(attempt.delivery(t, 101))
			held := rig.fetchCopy()
			var other suiteProducerCopy
			if workflowFirst {
				rig.publishCopy(check)
				if held.outcome == Hold {
					other = rig.fetchCopy()
				} else {
					held = rig.fetchCopy()
				}
			}
			handedBack := held.run(t)
			rig.requireReads(1)
			if _, answers := rig.completedAnswers(); len(answers) != 0 {
				t.Fatalf("an in-progress suite GET published a completion: %+v", answers)
			}
			if handedBack {
				t.Fatalf("copy %d handed back the valid in-progress reply, want acknowledgement after one GET", held.message.StreamSeq)
			}
			if other.outcome == Hold && other.run(t) {
				t.Fatal("the other copy handed back the same in-progress evidence")
			}
			rig.requireAcknowledgedThrough(max(held.message.StreamSeq, other.message.StreamSeq))
			rig.requireReads(1)
			for _, duplicate := range []Message{attempt.delivery(t, 201), runDelivery(t, jobID, suiteID, readerSHA, "build", stamp(15), stamp(40), 202)} {
				rig.publishCopy(duplicate)
				copy := rig.fetchCopy()
				if copy.outcome == Hold && copy.run(t) {
					t.Fatal("a new delivery of the same evidence was handed back")
				}
				rig.requireAcknowledgedThrough(copy.message.StreamSeq)
				rig.requireReads(1)
			}
			if _, answers := rig.completedAnswers(); len(answers) != 0 {
				t.Fatalf("the same evidence published a completion: %+v", answers)
			}
			rig.requireRealSuiteSettlement(check, attempt, complete)
			rig.requireReads(1)
		})
	}
}

func (r *suiteProducerRig) requireAcknowledgedThrough(seq uint64) {
	t := r.t
	t.Helper()
	ctx := testnats.Context(t)
	testwait.Until(t, fmt.Sprintf("copy durable to acknowledge through sequence %d", seq), func() (bus.CIConsumerState, bool) {
		consumer, err := r.client.CIConsumerInfoOn(ctx, cievidence.CopiesStream, bus.DispatchCIDurable)
		if err != nil {
			t.Fatal(err)
		}
		return consumer, consumer.Exists && consumer.AckFloorStreamSeq >= seq && consumer.NumAckPending == 0
	})
	var held int
	if err := r.pool.QueryRow(t.Context(), `select count(*) from ci_event_held`).Scan(&held); err != nil || held != 0 {
		t.Fatalf("copy durable acknowledged through sequence %d but left %d held effects (err=%v)", seq, held, err)
	}
}

func (r *suiteProducerRig) requireRealSuiteSettlement(check Message, attempt testAttempt, suite testSuite) {
	t := r.t
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	logger := logging.New("repair-fixture")
	listener, err := cistore.Open(ctx, bustest.Fixture(r.client.Connection()), logger, cistore.WithReplicas(1), cistore.WithVerify(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(listener.StopWatch)
	if err := listener.WaitForCacheReady(ctx); err != nil {
		t.Fatal(err)
	}
	const number = "42"
	owner, repo, _ := strings.Cut(testRepo, "/")
	var delivery struct {
		CheckRun map[string]any `json:"check_run"`
	}
	if err := json.Unmarshal([]byte(check.Envelope.Payload), &delivery); err != nil {
		t.Fatal(err)
	}
	run, ok := contracts.GithubCIObservation(contracts.GithubCheckRun, delivery.CheckRun, owner, repo, number)
	if !ok {
		t.Fatal("the completed webhook did not describe a listener check run")
	}
	if err := listener.Record(ctx, run); err != nil {
		t.Fatal(err)
	}
	workflow, ok := contracts.GithubWorkflowRunObservation(owner, repo, attempt.object(t))
	if !ok {
		t.Fatal("the workflow webhook did not describe a listener workflow run")
	}
	workflow.Number = number
	if err := listener.RecordSuiteEvent(ctx, workflow); err != nil {
		t.Fatal(err)
	}
	reader, err := cistore.OpenReader(r.client.Connection(), r.js)
	if err != nil {
		t.Fatal(err)
	}
	done := cistore.StartSummaryLoop(ctx, listener, r.client, 0, 10*time.Millisecond, nil, logger)
	defer func() {
		cancel()
		testwait.Receive(t, "the listener summary loop to stop", done)
	}()
	subject := contracts.GithubSubject(owner, repo, "pr."+number+".checks")
	count := func() uint64 {
		t.Helper()
		info, err := r.js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			t.Fatal(err)
		}
		return info.State.Subjects[subject]
	}
	state, ok, err := reader.Head(ctx, owner, repo, number, suite.sha)
	if err != nil || !ok || cistore.SettlementReady(state) || count() != 0 {
		t.Fatalf("the listener should hold the head before the genuine suite delivery: state=%+v found=%t err=%v", state, ok, err)
	}
	if readHead(t, r.pool, testRepo, suite.sha).Whole() {
		t.Fatal("Dispatch's head was whole before the genuine suite delivery")
	}
	observation, ok := contracts.GithubCIObservation(contracts.GithubCheckSuite, suite.object(t), owner, repo, number)
	if !ok {
		t.Fatal("the completed webhook did not describe a listener check suite")
	}
	if err := listener.RecordSuite(ctx, observation); err != nil {
		t.Fatal(err)
	}
	r.publishCopy(suite.delivery(t, 301))
	if copy := r.fetchCopy(); copy.outcome != Acknowledge {
		t.Fatalf("a genuine suite delivery took outcome %d, want acknowledgement", copy.outcome)
	}
	if head := readHead(t, r.pool, testRepo, suite.sha); !head.Whole() {
		t.Fatalf("Dispatch's head stayed held after the genuine suite delivery: %+v", head.Missing)
	}
	testwait.Until(t, "the genuine suite delivery to publish a listener settlement", func() (cistore.State, bool) {
		state, ok, err := reader.Head(ctx, owner, repo, number, suite.sha)
		return state, err == nil && ok && state.SettledEmitted
	})
	if got := count(); got != 1 {
		t.Fatalf("the genuine suite delivery emitted %d settlements on %s, want one", got, subject)
	}
}

func TestATargetedSuiteReadCannotCompleteBeforeAnAttemptOneCheck(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		workflow bool
		updated  int
	}{
		{"check-trigger-without-workflow-rejects-stale-completion", false, 45},
		{"check-trigger-without-workflow-accepts-equal-timestamp", false, 50},
		{"workflow-trigger-rejects-stale-completion", true, 45},
		{"workflow-trigger-accepts-equal-timestamp", true, 50},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const suiteID, workflowID, jobID = 9050, 9051, 9052
			rig := newSuiteProducerRig(t, suiteID)
			latest := stamp(50)
			applyEach(t, rig.pool, runDelivery(t, jobID+1, suiteID, readerSHA, "lint", stamp(20), latest, 1))
			check := runDelivery(t, jobID, suiteID, readerSHA, "build", stamp(15), stamp(30), 100)
			trigger := check
			if row.workflow {
				applyEach(t, rig.pool, check)
				attempt := newTestAttempt(workflowID, 1, suiteID, readerSHA, stamp(10))
				attempt.updated = latest
				trigger = attempt.delivery(t, 101)
			}
			suite := newTestSuite(suiteID, readerSHA, 2, stamp(row.updated))
			rig.answer(suite)
			rig.publishCopy(trigger)
			copy := rig.fetchCopy()
			handedBack := copy.run(t)
			rig.requireReads(1)
			if suite.updated.Before(latest) {
				if _, answers := rig.completedAnswers(); len(answers) != 0 {
					t.Fatalf("attempt-one completion at %s was published before the held check finished at %s: %+v", suite.updated, latest, answers)
				}
				if handedBack {
					t.Fatal("the stale suite answer handed back the source copy for another GET")
				}
				rig.requireAcknowledgedThrough(copy.message.StreamSeq)
				rig.requireReads(1)
				return
			}
			if handedBack {
				t.Fatal("a suite completion at the held check's timestamp was handed back")
			}
			rig.requireCurrentAnswer(suite, 1)
		})
	}
}

func TestALateCheckInvalidatesATargetedSuiteCompletion(t *testing.T) {
	t.Parallel()
	const suiteID, firstID, lateID = 9060, 9061, 9062
	rig := newSuiteProducerRig(t, suiteID)
	listener := rig.openListener()
	first := runDelivery(t, firstID, suiteID, readerSHA, "build", stamp(15), stamp(30), 100)
	late := runDelivery(t, lateID, suiteID, readerSHA, "lint", stamp(20), stamp(60), 101)
	early := newTestSuite(suiteID, readerSHA, 2, stamp(45))

	listener.recordCheck(first)
	rig.answer(early)
	rig.publishCopy(first)
	copy := rig.fetchCopy()
	if copy.run(t) {
		t.Fatal("the first completed suite reply handed back the check")
	}
	rig.requireAcknowledgedThrough(copy.message.StreamSeq)
	rig.requireReads(1)
	listener.foldSuite(rig.applySuiteReply(early, 1))
	held := mustSuite(t, readHead(t, rig.pool, testRepo, readerSHA), suiteID)
	if !held.Short || !held.Current || held.Workflow != nil || cistore.SettlementReady(listener.state()) {
		t.Fatalf("the initial repair must be current and short with no workflow row, and the listener must be held: Dispatch suite=%+v", held)
	}

	rig.publishCopy(late)
	copy = rig.fetchCopy()
	listener.recordCheck(late)
	held = mustSuite(t, readHead(t, rig.pool, testRepo, readerSHA), suiteID)
	if held.Current {
		t.Errorf("Dispatch still treats the suite as current at %s after check %d completed at %s", held.UpdatedAt, lateID, stamp(60))
	}
	listener.startSummary()
	listener.requireUnsettled("after the late check completed")
	rig.requireReads(1)
	if copy.outcome != Hold {
		t.Errorf("late check %d took outcome %d, want one fresh suite GET", lateID, copy.outcome)
		return
	}

	fresh := newTestSuite(suiteID, readerSHA, 2, stamp(60))
	rig.answer(fresh)
	if copy.run(t) {
		t.Fatal("the suite reply at the late check's completion time handed back the check")
	}
	rig.requireAcknowledgedThrough(copy.message.StreamSeq)
	rig.requireReads(2)
	listener.foldSuite(rig.applySuiteReply(fresh, 2))
	held = mustSuite(t, readHead(t, rig.pool, testRepo, readerSHA), suiteID)
	if !held.Current || held.Short || held.Workflow != nil {
		t.Errorf("Dispatch should have a current, complete suite without a workflow row after the fresh read: %+v", held)
	}
	listener.requireSettlement(firstID, lateID)
}

func TestANewCheckAfterAnInProgressSuiteReadEarnsOneRead(t *testing.T) {
	t.Parallel()
	t.Run("in-progress-reply-covered-the-earlier-checks", testNewCheckAfterPublishedInProgressReply)
	t.Run("completed-reply-loses-to-newer-suite-delivery", testNewCheckAfterSupersededCompletionReply)
}

func testNewCheckAfterPublishedInProgressReply(t *testing.T) {
	const suiteID, workflowID, firstID, coveredID, lateID = 9070, 9071, 9072, 9073, 9074
	rig := newSuiteProducerRig(t, suiteID)
	listener := rig.openListener()
	attempt := newTestAttempt(workflowID, 1, suiteID, readerSHA, stamp(10))
	first := runDelivery(t, firstID, suiteID, readerSHA, "build", stamp(15), stamp(40), 100)
	covered := runDelivery(t, coveredID, suiteID, readerSHA, "lint", stamp(15), stamp(40), 102)
	late := runDelivery(t, lateID, suiteID, readerSHA, "test", stamp(15), stamp(40), 103)
	complete := newTestSuite(suiteID, readerSHA, 3, stamp(72))
	pending := complete
	pending.status, pending.conclusion, pending.updated = "in_progress", nil, stamp(70)

	applyEach(t, rig.pool, first)
	listener.recordCheck(first)
	listener.recordWorkflow(attempt)
	rig.answer(pending)
	rig.publishCopy(attempt.delivery(t, 101))
	workflowCopy := rig.fetchCopy()
	rig.publishCopy(covered)
	coveredCopy := rig.fetchCopy()
	listener.recordCheck(covered)
	if workflowCopy.run(t) {
		t.Fatal("the in-progress reply handed back the completed workflow copy")
	}
	if coveredCopy.outcome == Hold && coveredCopy.run(t) {
		t.Fatal("a check already stored before the GET was handed back")
	}
	rig.requireAcknowledgedThrough(coveredCopy.message.StreamSeq)
	rig.requireReads(1)
	rig.applySuiteReply(pending, 1)

	rig.answer(complete)
	listener.startSummary()
	listener.requireUnsettled("while GitHub has a completed reply and no new copy has arrived")
	rig.requireAcknowledgedThrough(coveredCopy.message.StreamSeq)
	rig.requireReads(1)
	if head := readHead(t, rig.pool, testRepo, readerSHA); head.Whole() {
		t.Error("Dispatch treats the head as whole after only an in-progress reply")
	}
	if _, answers := rig.completedAnswers(); len(answers) != 0 {
		t.Fatalf("a completed suite was published before a fresh copy: %+v", answers)
	}

	for _, duplicate := range []Message{
		attempt.delivery(t, 201),
		runDelivery(t, firstID, suiteID, readerSHA, "build", stamp(15), stamp(40), 202),
		runDelivery(t, coveredID, suiteID, readerSHA, "lint", stamp(15), stamp(40), 203),
	} {
		rig.publishCopy(duplicate)
		copy := rig.fetchCopy()
		if copy.outcome == Hold && copy.run(t) {
			t.Fatal("a new delivery of the same evidence was handed back")
		}
		rig.requireAcknowledgedThrough(copy.message.StreamSeq)
		rig.requireReads(1)
	}
	rig.publishCopy(late)
	copy := rig.fetchCopy()
	listener.recordCheck(late)
	if copy.outcome != Hold {
		t.Fatalf("new check %d at the same completion timestamp took outcome %d, want one fresh suite GET", lateID, copy.outcome)
	}
	if copy.run(t) {
		t.Fatal("the completed reply handed back the late check")
	}
	rig.requireAcknowledgedThrough(copy.message.StreamSeq)
	rig.requireReads(2)
	listener.foldSuite(rig.applySuiteReply(complete, 1))
	if head := readHead(t, rig.pool, testRepo, readerSHA); !head.Whole() {
		t.Errorf("Dispatch held the head after the completed reply: %+v", head.Missing)
	}
	listener.requireSettlement(firstID, coveredID, lateID)

	rig.publishCopy(runDelivery(t, lateID, suiteID, readerSHA, "test", stamp(15), stamp(40), 204))
	copy = rig.fetchCopy()
	if copy.outcome == Hold && copy.run(t) {
		t.Fatal("a duplicate of the late check was handed back")
	}
	rig.requireAcknowledgedThrough(copy.message.StreamSeq)
	rig.requireReads(2)
	if got := listener.count(); got != 1 {
		t.Errorf("listener published %d settlements after the duplicate late check, want one", got)
	}
}

func testNewCheckAfterSupersededCompletionReply(t *testing.T) {
	const suiteID, workflowID, firstID, lateID = 9080, 9081, 9082, 9083
	rig := newSuiteProducerRig(t, suiteID)
	listener := rig.openListener()
	attempt := newTestAttempt(workflowID, 1, suiteID, readerSHA, stamp(10))
	first := runDelivery(t, firstID, suiteID, readerSHA, "build", stamp(15), stamp(40), 100)
	lateAt := stamp(80)
	late := runDelivery(t, lateID, suiteID, readerSHA, "test", stamp(20), lateAt, 102)
	older := newTestSuite(suiteID, readerSHA, 2, stamp(85))
	newer := older
	newer.status, newer.conclusion, newer.updated = "in_progress", nil, stamp(90)
	fresh := newTestSuite(suiteID, readerSHA, 2, stamp(100))

	applyEach(t, rig.pool, first)
	listener.recordCheck(first)
	listener.recordWorkflow(attempt)
	started := make(chan struct{}, 1)
	waitForDelivery, release := context.WithCancel(t.Context())
	rig.answerAfter(older, func(ctx context.Context) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-waitForDelivery.Done():
		case <-ctx.Done():
		}
	})
	rig.publishCopy(attempt.delivery(t, 101))
	workflowCopy := rig.fetchCopy()
	if workflowCopy.outcome != Hold {
		release()
		t.Fatalf("the workflow copy took outcome %d, want it held for the first GET", workflowCopy.outcome)
	}
	done := make(chan struct{})
	var handedBack bool
	go func() {
		defer close(done)
		handedBack = workflowCopy.run(t)
	}()
	defer func() {
		release()
		testwait.ReceiveInCleanup(t, "the held workflow copy to finish", done)
	}()
	testwait.Receive(t, "the first suite GET to reach GitHub", started)

	rig.publishCopy(late)
	lateCopy := rig.fetchCopy()
	if lateCopy.outcome != Hold {
		t.Fatalf("check %d took outcome %d while the first GET was open, want it held", lateID, lateCopy.outcome)
	}
	listener.recordCheck(late)
	rig.publishCopy(deliveryOf(t, contracts.GithubCheckSuite, mustJSON(t, map[string]any{
		"action": "requested", "check_suite": newer.object(t), "repository": testRepository("main"),
	}), 103))
	suiteCopy := rig.fetchCopy()
	if suiteCopy.outcome != Acknowledge {
		t.Fatalf("the newer suite delivery took outcome %d, want acknowledgement", suiteCopy.outcome)
	}
	head := readHead(t, rig.pool, testRepo, readerSHA)
	held := mustSuite(t, head, suiteID)
	if !slices.ContainsFunc(head.Runs, func(run cievidence.CheckRun) bool {
		return run.ID == lateID && run.CheckSuiteID == suiteID && run.Status == statusCompleted && run.CompletedAt.Equal(lateAt)
	}) || held.Status != newer.status || !held.UpdatedAt.Equal(newer.updated) || held.Current {
		t.Fatalf("before releasing the GET, want completed check %d at %s and held suite %s at %s: head=%+v",
			lateID, lateAt, newer.status, newer.updated, head)
	}
	release()
	testwait.Receive(t, "the first GET to publish its bounded completed reply", done)
	if handedBack {
		t.Fatal("the first completed reply handed back the workflow copy")
	}
	rig.requireReads(1)
	rig.applySuiteReply(older, 1)
	head = readHead(t, rig.pool, testRepo, readerSHA)
	held = mustSuite(t, head, suiteID)
	if held.Status != newer.status || !held.UpdatedAt.Equal(newer.updated) || held.Current || head.Whole() {
		t.Fatalf("Dispatch accepted the reply at %s over the in-progress delivery at %s: suite=%+v, gaps=%+v",
			older.updated, newer.updated, held, head.Missing)
	}
	t.Logf("check %d at %s committed during the first GET. Its completed reply at %s left the newer %s suite at %s",
		lateID, lateAt, older.updated, held.Status, held.UpdatedAt)
	listener.startSummary()
	listener.requireUnsettled("before the late check's GET")

	rig.answer(fresh)
	if lateCopy.run(t) {
		t.Fatal("the late check's fresh reply handed it back")
	}
	rig.requireReads(2)
	rig.requireAcknowledgedThrough(suiteCopy.message.StreamSeq)
	listener.foldSuite(rig.applySuiteReply(fresh, 2))
	if head := readHead(t, rig.pool, testRepo, readerSHA); !head.Whole() {
		t.Errorf("Dispatch held the head after the fresh reply: %+v", head.Missing)
	}
	listener.requireSettlement(firstID, lateID)

	rig.publishCopy(runDelivery(t, lateID, suiteID, readerSHA, "test", stamp(20), lateAt, 104))
	duplicate := rig.fetchCopy()
	if duplicate.outcome == Hold && duplicate.run(t) {
		t.Fatal("a duplicate of the late check was handed back")
	}
	rig.requireAcknowledgedThrough(duplicate.message.StreamSeq)
	rig.requireReads(2)
	if got := listener.count(); got != 1 {
		t.Errorf("listener published %d settlements after the duplicate late check, want one", got)
	}
}

func (r *suiteProducerRig) applySuiteReply(suite testSuite, wantReplies int) contracts.CIRepair {
	t := r.t
	t.Helper()
	raws, replies := r.suiteAnswers(suite.status)
	if len(replies) != wantReplies {
		t.Fatalf("published %d suite replies with status %q, want %d", len(replies), suite.status, wantReplies)
	}
	reply := replies[wantReplies-1]
	var body struct {
		UpdatedAt time.Time `json:"updated_at"`
	}
	if err := json.Unmarshal(reply.Body, &body); err != nil || !body.UpdatedAt.Equal(suite.updated) ||
		reply.ObjectID != suite.id || reply.HeadSHA != suite.sha || reply.Attempt != 1 || reply.Status != http.StatusOK {
		t.Fatalf("unexpected reply for suite %d at %s: %+v, err=%v", suite.id, suite.updated, reply, err)
	}
	result := applyCommitted(t, r.pool, NewRegistry(CheckSuiteHandler()), raws[wantReplies-1])[0]
	if result.Refused != "" || result.Parked != "" || result.Err != nil {
		t.Fatalf("apply the published suite reply: %+v", result)
	}
	return reply
}

const suiteListenerPR = "42"

type suiteRepairListener struct {
	rig                  *suiteProducerRig
	store                *cistore.Store
	reader               *cistore.Reader
	logger               *logging.Logger
	owner, repo, subject string
	passes               chan struct{}
}

func (r *suiteProducerRig) openListener() *suiteRepairListener {
	t := r.t
	t.Helper()
	owner, repo, _ := strings.Cut(testRepo, "/")
	l := &suiteRepairListener{
		rig: r, logger: logging.New("repair-fixture"), owner: owner, repo: repo,
		subject: contracts.GithubSubject(owner, repo, "pr."+suiteListenerPR+".checks"),
		passes:  make(chan struct{}, 1),
	}
	var err error
	l.store, err = cistore.Open(t.Context(), bustest.Fixture(r.client.Connection()), l.logger,
		cistore.WithReplicas(1), cistore.WithVerify(false), cistore.WithSummaryObserver(l))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.store.StopWatch)
	if err := l.store.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	l.reader, err = cistore.OpenReader(r.client.Connection(), r.js)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func (*suiteRepairListener) SummaryScheduled(string, uint64, string) {}

func (l *suiteRepairListener) SummaryPassEnded() {
	select {
	case l.passes <- struct{}{}:
	default:
	}
}

func (l *suiteRepairListener) startSummary() {
	t := l.rig.t
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := cistore.StartSummaryLoop(ctx, l.store, l.rig.client, 0, 10*time.Millisecond, nil, l.logger)
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the listener summary loop to stop", done)
	})
	testwait.Receive(t, "the listener to complete a settlement pass", l.passes)
}

func (l *suiteRepairListener) recordCheck(copy Message) {
	t := l.rig.t
	t.Helper()
	var delivery struct {
		CheckRun map[string]any `json:"check_run"`
	}
	if err := json.Unmarshal([]byte(copy.Envelope.Payload), &delivery); err != nil {
		t.Fatal(err)
	}
	run, ok := contracts.GithubCIObservation(contracts.GithubCheckRun, delivery.CheckRun, l.owner, l.repo, suiteListenerPR)
	if !ok {
		t.Fatal("the check delivery did not describe a listener check run")
	}
	if err := l.store.Record(t.Context(), run); err != nil {
		t.Fatal(err)
	}
}

func (l *suiteRepairListener) recordWorkflow(attempt testAttempt) {
	t := l.rig.t
	t.Helper()
	workflow, ok := contracts.GithubWorkflowRunObservation(l.owner, l.repo, attempt.object(t))
	if !ok {
		t.Fatal("the workflow delivery did not describe a listener workflow run")
	}
	workflow.Number = suiteListenerPR
	if err := l.store.RecordSuiteEvent(t.Context(), workflow); err != nil {
		t.Fatal(err)
	}
}

func (l *suiteRepairListener) foldSuite(reply contracts.CIRepair) {
	t := l.rig.t
	t.Helper()
	var object map[string]any
	if err := json.Unmarshal(reply.Body, &object); err != nil {
		t.Fatal(err)
	}
	suite, ok := contracts.GithubCIObservation(reply.Kind, object, l.owner, l.repo, "")
	if !ok || suite.Status != statusCompleted {
		t.Fatalf("the reply did not describe a completed listener suite: %+v", reply)
	}
	suite.RunAttempt = reply.Attempt
	testwait.Until(t, "the listener to fold the targeted suite reply into its held head", func() ([]contracts.CIHead, bool) {
		heads, err := l.store.RecordHeld(t.Context(), suite)
		if err != nil {
			t.Fatal(err)
		}
		return heads, len(heads) == 1 && heads[0].Number == suiteListenerPR && heads[0].SHA == reply.HeadSHA
	})
}

func (l *suiteRepairListener) state() cistore.State {
	t := l.rig.t
	t.Helper()
	state, found, err := l.reader.Head(t.Context(), l.owner, l.repo, suiteListenerPR, readerSHA)
	if err != nil || !found {
		t.Fatalf("read the listener's head: found=%t err=%v", found, err)
	}
	return state
}

func (l *suiteRepairListener) count() uint64 {
	t := l.rig.t
	t.Helper()
	info, err := l.rig.js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: l.subject})
	if err != nil {
		t.Fatal(err)
	}
	return info.State.Subjects[l.subject]
}

func (l *suiteRepairListener) requireUnsettled(stage string) {
	t := l.rig.t
	t.Helper()
	state := l.state()
	if ready, count := cistore.SettlementReady(state), l.count(); ready || count != 0 || state.EmittedCount != 0 || state.Claim != nil {
		t.Errorf("listener %s: ready=%t, published=%d, emitted=%d, claim=%v, want a held head", stage, ready, count, state.EmittedCount, state.Claim)
	}
}

func (l *suiteRepairListener) requireSettlement(ids ...uint64) {
	t := l.rig.t
	t.Helper()
	testwait.Until(t, "the fresh suite reply to settle the listener head", func() (cistore.State, bool) {
		state := l.state()
		return state, state.SettledEmitted
	})
	if got := l.count(); got != 1 {
		t.Fatalf("listener published %d settlements on %s, want one", got, l.subject)
	}
	msg, err := l.rig.js.GetLastMsg(bus.Stream, l.subject)
	if err != nil {
		t.Fatal(err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(msg.Data, &envelope); err != nil {
		t.Fatal(err)
	}
	var summary cistore.Summary
	if err := json.Unmarshal([]byte(envelope.Payload), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Repo != testRepo || summary.SHA != readerSHA || summary.Number != suiteListenerPR || len(summary.CheckRuns) != len(ids) {
		t.Fatalf("unexpected settlement for the held head: %+v", summary)
	}
	for i, run := range summary.CheckRuns {
		if run.ID != ids[i] || run.Conclusion != "success" {
			t.Errorf("settlement run %d = %+v, want successful check %d", i, run, ids[i])
		}
	}
}

func TestATargetedSuiteReadCannotLabelAnOlderCompletionAsAttemptTwo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		updated int
		current bool
	}{
		{"stale-completion-after-rerun-start", 230, false},
		{"completion-after-rerun-work-finished", 285, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const suiteID, workflowID = 9030, 9031
			rig := newSuiteProducerRig(t, suiteID)
			var seq sequence
			first := newTestAttempt(workflowID, 1, suiteID, readerSHA, stamp(10))
			applyEach(t, rig.pool, first.delivery(t, seq.take()))
			placedRuns(t, rig.pool, &seq, suiteID, workflowID, 9032, 2, 2, readerSHA, stamp(215), stamp(270))
			second := newTestAttempt(workflowID, 2, suiteID, readerSHA, stamp(200))
			second.updated = stamp(280)
			suite := newTestSuite(suiteID, readerSHA, 2, stamp(row.updated))
			rig.answer(suite)
			rig.publishCopy(second.delivery(t, 110))
			handedBack := rig.fetchCopy().run(t)
			rig.requireReads(1)
			if row.current {
				if handedBack {
					t.Fatal("the current attempt-two answer was handed back")
				}
				rig.requireCurrentAnswer(suite, 2)
			} else if _, answers := rig.completedAnswers(); len(answers) != 0 {
				t.Fatalf("a suite completion at %s was published as attempt two before its jobs and workflow finished: %+v", suite.updated, answers)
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
