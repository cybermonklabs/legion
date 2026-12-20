package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

// runnerEventStore commits the handler, stream position and event identity together.
type runnerEventStore interface {
	ApplyRunnerEvent(ctx context.Context, streamID string, sequence uint64, runID, event string, apply func(context.Context, pgx.Tx) error) (bool, error)
}

// A lost acknowledgement and a republish after the server's duplicate window must not repeat
// the handler's database write. The second publish is checked to have reached the stream. A second
// upload of one run and a re-run of the results workflow are new events, each applied once.
func TestRunnerEventTransactionDeduplicatesRedeliveryAndRepublish(t *testing.T) {
	requireDatabaseInCI(t)
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `create table runner_test_writes (run_id text not null)`); err != nil {
		t.Fatal(err)
	}
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	bustest.SetStreamDuplicateWindow(t, js, 100*time.Millisecond)
	streamID := streamIdentity(t, js)
	const durable = "merge-bot-runner-events"
	const subject = "notifications.legion.infra.mergebot.run.started"
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: durable, FilterSubject: "notifications.legion.infra.mergebot.run.>",
		AckPolicy: natsgo.AckExplicitPolicy, AckWait: 500 * time.Millisecond, MaxAckPending: 1,
	}); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe("notifications.legion.infra.mergebot.run.>", "", natsgo.Bind(bus.Stream, durable))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	publish := func() *natsgo.PubAck {
		t.Helper()
		ack, err := js.PublishMsg(&natsgo.Msg{Subject: subject, Data: []byte(`{"run_id":"run-a"}`), Header: natsgo.Header{natsgo.MsgIdHdr: {"run-a:started"}}})
		if err != nil {
			t.Fatal(err)
		}
		return ack
	}
	if ack := publish(); ack.Duplicate {
		t.Fatal("first event was already in the stream")
	}
	fetch := func() *natsgo.Msg {
		t.Helper()
		msgs, err := sub.Fetch(1, natsgo.MaxWait(5*time.Second))
		if err != nil || len(msgs) != 1 {
			t.Fatalf("fetch event: %d messages, %v", len(msgs), err)
		}
		return msgs[0]
	}
	first := fetch()
	writer, ok := any(mergebotstore.New(pool)).(runnerEventStore)
	if !ok {
		t.Fatal("merge bot store does not apply runner events atomically")
	}
	apply := func(msg *natsgo.Msg, want bool) {
		t.Helper()
		metadata, err := msg.Metadata()
		if err != nil {
			t.Fatal(err)
		}
		applied, err := writer.ApplyRunnerEvent(t.Context(), streamID, metadata.Sequence.Stream, "run-a", "started", func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into runner_test_writes (run_id) values ('run-a')`)
			return err
		})
		if err != nil || applied != want {
			var writes int
			countErr := pool.QueryRow(t.Context(), `select count(*) from runner_test_writes`).Scan(&writes)
			t.Fatalf("apply stream sequence %d = %t, %v, want %t; handler writes %d (count error %v)", metadata.Sequence.Stream, applied, err, want, writes, countErr)
		}
	}
	apply(first, true)
	metadata, err := first.Metadata()
	if err != nil {
		t.Fatal(err)
	}
	applied, err := writer.ApplyRunnerEvent(t.Context(), streamID, metadata.Sequence.Stream, "another-run", "started", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into runner_test_writes (run_id) values ('another-run')`)
		return err
	})
	if err != nil || applied {
		t.Fatalf("event at the stored position applied = %t, %v, want false", applied, err)
	}
	// The first message is left unacknowledged, as after a crash after commit.
	again := fetch()
	meta, err := again.Metadata()
	if err != nil || meta.NumDelivered < 2 {
		t.Fatalf("redelivery metadata = %+v, %v", meta, err)
	}
	apply(again, false)
	if err := again.AckSync(); err != nil {
		t.Fatal(err)
	}
	if ack := publish(); ack.Duplicate {
		t.Fatal("the republish did not pass the server's duplicate window")
	}
	republished := fetch()
	apply(republished, false)
	if err := republished.AckSync(); err != nil {
		t.Fatal(err)
	}
	// Losing only the position after the commit still leaves the identity row to stop a repeat.
	tag, err := pool.Exec(t.Context(), `delete from merge_bot_runner_event_positions`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("plant lost position: %v, %v", tag, err)
	}
	apply(again, false)
	var writes, identities int
	if err := pool.QueryRow(t.Context(), `select (select count(*) from runner_test_writes), (select count(*) from merge_bot_runner_events where run_id = 'run-a' and event = 'started')`).Scan(&writes, &identities); err != nil {
		t.Fatal(err)
	}
	if writes != 1 || identities != 1 {
		t.Fatalf("handler writes = %d, identity rows = %d, want one each", writes, identities)
	}

	// published carries the uploading workflow run, and a workflow envelope its run attempt, in the
	// event's identity: a new upload or a re-run keeps the run ID and is not a repeat. Each message is
	// left unacknowledged once applied, and its redelivery changes nothing.
	r := newRunnerConsumerRig(t)
	c := r.consumer(t, "acme/widgets")
	if err := c.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	for i, step := range []struct {
		name    string
		publish func()
	}{
		{"run-p's upload by workflow run 111", func() { r.publishPublished(t, "run-p", "111") }},
		{"run-p's second upload, by workflow run 222", func() { r.publishPublished(t, "run-p", "222") }},
		{"runner-results run 1234, attempt 1", func() { r.publishWorkflow(t, "acme", "widgets", "1234", "1") }},
		{"the re-run of runner-results run 1234, attempt 2", func() { r.publishWorkflow(t, "acme", "widgets", "1234", "2") }},
	} {
		step.publish()
		if err := c.Apply(t.Context(), r.fetch(t)); err != nil {
			t.Fatalf("apply %s: %v", step.name, err)
		}
		if writes, identities := r.counts(t); writes != i+1 || identities != i+1 {
			t.Fatalf("after %s: handler writes %d, identity rows %d, want %d each", step.name, writes, identities, i+1)
		}
		again := r.fetch(t)
		if meta, err := again.Metadata(); err != nil || meta.NumDelivered < 2 {
			t.Fatalf("%s: redelivery metadata = %+v, %v", step.name, meta, err)
		}
		if err := c.Apply(t.Context(), again); err != nil {
			t.Fatalf("apply the redelivery of %s: %v", step.name, err)
		}
		if writes, identities := r.counts(t); writes != i+1 || identities != i+1 {
			t.Fatalf("after the redelivery of %s: handler writes %d, identity rows %d, want %d each", step.name, writes, identities, i+1)
		}
		if err := again.AckSync(); err != nil {
			t.Fatal(err)
		}
	}
}

// streamIdentity is the stream's identity (bus.StreamIDMetadataKey).
func streamIdentity(t *testing.T, js natsgo.JetStreamContext) string {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	id := info.Config.Metadata[bus.StreamIDMetadataKey]
	if id == "" {
		t.Fatal("the stream has no identity")
	}
	return id
}

type runnerConsumerRig struct {
	pool *store.Pool
	conn *natsgo.Conn
	js   natsgo.JetStreamContext
	url  string
}

func newRunnerConsumerRig(t *testing.T) *runnerConsumerRig {
	t.Helper()
	pool := runnerConsumerPool(t)
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	bustest.SetStreamDuplicateWindow(t, js, 100*time.Millisecond)
	return &runnerConsumerRig{pool: pool, conn: conn, js: js, url: url}
}

// newReconnectingRunnerConsumerRig is a rig on the stream provisioned on urls with s, whose client
// connects to connect and reconnects without end every 100 ms, as a long-lived Dispatch client does,
// with JetStream requests that wait 2 s.
func newReconnectingRunnerConsumerRig(t *testing.T, urls []string, connect string, s testnatsstream.Settings) *runnerConsumerRig {
	t.Helper()
	pool := runnerConsumerPool(t)
	bustest.ProvisionStream(t, urls, s)
	conn, err := natsgo.Connect(connect, natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(natsgo.MaxWait(2 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	return &runnerConsumerRig{pool: pool, conn: conn, js: js, url: urls[0]}
}

// runnerConsumerPool is the test's database, with the table the rig's handlers write.
func runnerConsumerPool(t *testing.T) *store.Pool {
	t.Helper()
	requireDatabaseInCI(t)
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `create table runner_consumer_writes (run_id text not null, event text not null)`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func (r *runnerConsumerRig) consumer(t *testing.T, repos ...string) *mergebot.RunnerConsumer {
	t.Helper()
	consumer, err := mergebot.NewRunnerConsumer(r.js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: repos, AckWait: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"started", "finished", "published", "workflow"} {
		kind := kind
		if err := consumer.Register(kind, func(ctx context.Context, tx pgx.Tx, event mergebot.RunnerConsumerEvent) error {
			var run string
			if kind == "workflow" {
				if event.Workflow == nil || event.Workflow.Action != "completed" || event.Workflow.Fields["repo"] != "acme/widgets" {
					return fmt.Errorf("wrong workflow event: %+v", event.Workflow)
				}
				run = event.Workflow.RunID
			} else {
				if event.Runner == nil || string(event.Runner.Kind) != kind || event.Runner.Repository != "acme/widgets" || event.Runner.StagingID != "stage-a" {
					return fmt.Errorf("wrong runner event: %+v", event.Runner)
				}
				run = event.Runner.RunID
			}
			_, err := tx.Exec(ctx, `insert into runner_consumer_writes (run_id, event) values ($1, $2)`, run, kind)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return consumer
}

func (r *runnerConsumerRig) publish(t *testing.T, kind, run string) *natsgo.PubAck {
	t.Helper()
	subject := contracts.MergeBotRunSubject("infra", kind)
	source, id := "envoy", run+":"+kind
	var body []byte
	var err error
	if kind == "workflow" {
		subject = contracts.GithubWorkflowSubject("acme", "widgets", "runner-results.yaml", "completed")
		source, id = "github", "delivery-"+run
		body, err = json.Marshal(map[string]string{"kind": "workflow", "action": "completed", "run_id": run, "run_attempt": "1", "repo": "acme/widgets", "path": ".github/workflows/runner-results.yaml"})
	} else {
		// The runner writes push as a JSON number, not as a string.
		body = []byte(fmt.Sprintf(`{"source_event_id":%q,"run_id":%q,"repository":"acme/widgets","staging_id":"stage-a","push":1,"sha":"a","arch":"x86_64","occurred_at":"2026-12-20T08:00:00Z"}`, id, run))
	}
	if err != nil {
		t.Fatal(err)
	}
	return r.publishEnvelope(t, subject, source, id, body)
}

// publishPublished publishes run's published event for the workflow run that uploaded it, under
// the identity the runner gives it, "<run id>:published:<workflow run id>".
func (r *runnerConsumerRig) publishPublished(t *testing.T, run, workflowRun string) *natsgo.PubAck {
	t.Helper()
	id := run + ":published:" + workflowRun
	body := []byte(fmt.Sprintf(`{"source_event_id":%q,"run_id":%q,"repository":"acme/widgets","staging_id":"stage-a","push":1,"sha":"a","arch":"x86_64","occurred_at":"2026-12-20T08:00:00Z","artifact_name":"merge-bot-runner-x86_64","artifact_digest":"sha256:a","workflow_run_id":%q}`, id, run, workflowRun))
	return r.publishEnvelope(t, contracts.MergeBotRunSubject("infra", "published"), "envoy", id, body)
}

func (r *runnerConsumerRig) publishEnvelope(t *testing.T, subject, source, id string, body []byte) *natsgo.PubAck {
	t.Helper()
	envelope := listenerwire.Envelope{
		EventID: id, Source: source, SourceEventID: id, Topic: subject, DedupeKey: id,
		IssuedAt: 1, PayloadSummary: "test event", Payload: string(body), TraceID: id,
	}
	wire, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := r.js.PublishMsg(&natsgo.Msg{Subject: subject, Data: wire, Header: natsgo.Header{natsgo.MsgIdHdr: {id}}})
	if err != nil {
		t.Fatal(err)
	}
	return ack
}

func (r *runnerConsumerRig) fetch(t *testing.T) *natsgo.Msg {
	t.Helper()
	sub, err := r.js.PullSubscribe("", "", natsgo.Bind(bus.Stream, "merge-bot-runner-events"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	msgs, err := sub.Fetch(1, natsgo.MaxWait(5*time.Second))
	if err != nil || len(msgs) != 1 {
		t.Fatalf("fetch runner event: %d messages, %v", len(msgs), err)
	}
	return msgs[0]
}

func (r *runnerConsumerRig) counts(t *testing.T) (int, int) {
	t.Helper()
	var writes, identities int
	if err := r.pool.QueryRow(t.Context(), `select (select count(*) from runner_consumer_writes), (select count(*) from merge_bot_runner_events)`).Scan(&writes, &identities); err != nil {
		t.Fatal(err)
	}
	return writes, identities
}

// position is the durable's stored position: its sequence and the identity of its stream.
func (r *runnerConsumerRig) position(t *testing.T) (int64, string) {
	t.Helper()
	var sequence int64
	var stream string
	if err := r.pool.QueryRow(t.Context(), `select stream_sequence, stream_id from merge_bot_runner_event_positions`).Scan(&sequence, &stream); err != nil {
		t.Fatal(err)
	}
	return sequence, stream
}

func (r *runnerConsumerRig) consumerNames(t *testing.T) []string {
	t.Helper()
	var names []string
	for name := range r.js.ConsumerNames(bus.Stream) {
		names = append(names, name)
	}
	slices.Sort(names)
	if !slices.Contains(names, "merge-bot-runner-events") {
		t.Fatalf("consumer listing did not include the runner durable: %v", names)
	}
	return names
}

// run starts c.Run until the test ends, and returns a check that fails the test once Run returned.
func (r *runnerConsumerRig) run(t *testing.T, c *mergebot.RunnerConsumer) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	return func() {
		t.Helper()
		select {
		case err := <-done:
			t.Fatalf("the reader stopped: %v", err)
		default:
		}
	}
}

// awaitPull waits until the durable holds a pull request of the reader, so a change that follows
// reaches a pull in flight.
func (r *runnerConsumerRig) awaitPull(t *testing.T, running func()) {
	t.Helper()
	testwait.Until(t, "the reader to wait in a pull", func() (string, bool) {
		running()
		info, err := r.js.ConsumerInfo(bus.Stream, bus.DispatchMergeBotRunnerDurable)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d pulls waiting", info.NumWaiting), info.NumWaiting > 0
	})
}

// awaitWrites waits up to a minute until the handlers wrote want times, with the reader running.
func (r *runnerConsumerRig) awaitWrites(t *testing.T, want int, running func()) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%d handler writes", want), func() bool {
		running()
		writes, _ := r.counts(t)
		return writes == want
	})
}

// A process that dies after committing but before acknowledging leaves the durable and its
// creation time unchanged. The next process binds it and applies the redelivery and later event
// once each; a workflow envelope is routed through the same durable.
func TestRunnerConsumerRestartsWithoutReplacingDurable(t *testing.T) {
	r := newRunnerConsumerRig(t)
	first := r.consumer(t, "acme/widgets")
	if err := first.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	before, err := r.js.ConsumerInfo(bus.Stream, "merge-bot-runner-events")
	if err != nil {
		t.Fatal(err)
	}
	namesBefore := r.consumerNames(t)
	if ack := r.publish(t, "started", "run-a"); ack.Duplicate {
		t.Fatal("first event was a duplicate")
	}
	msg := r.fetch(t)
	if err := first.Apply(t.Context(), msg); err != nil {
		t.Fatal(err)
	}
	// No acknowledgement: this is the crash between the transaction and the ack.
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second := r.consumer(t, "acme/widgets")
	if err := second.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := r.js.ConsumerInfo(bus.Stream, "merge-bot-runner-events")
	if err != nil || !after.Created.Equal(before.Created) {
		t.Fatalf("restart changed durable creation time: before %v, after %+v, %v", before.Created, after, err)
	}
	if names := r.consumerNames(t); !slices.Equal(names, namesBefore) {
		t.Fatalf("restart changed consumer list: before %v, after %v", namesBefore, names)
	}
	if err := second.ReadOne(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	third := r.consumer(t, "acme/widgets")
	if err := third.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	if names := r.consumerNames(t); !slices.Equal(names, namesBefore) {
		t.Fatalf("restart between messages changed consumer list: before %v, after %v", namesBefore, names)
	}
	if ack := r.publish(t, "finished", "run-b"); ack.Duplicate {
		t.Fatal("second event was a duplicate")
	}
	if err := third.ReadOne(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ack := r.publish(t, "workflow", "1234"); ack.Duplicate {
		t.Fatal("workflow event was a duplicate")
	}
	if err := third.ReadOne(t.Context()); err != nil {
		t.Fatal(err)
	}
	if writes, identities := r.counts(t); writes != 3 || identities != 3 {
		t.Fatalf("writes %d, identities %d, want 3 each", writes, identities)
	}
}

// A failed handler must leave neither its write nor its identity and must not be acknowledged.
func TestRunnerConsumerRollsBackAndRedeliversHandlerFailure(t *testing.T) {
	r := newRunnerConsumerRig(t)
	c, err := mergebot.NewRunnerConsumer(r.js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: []string{"acme/widgets"}, AckWait: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	fail := true
	if err := c.Register("started", func(ctx context.Context, tx pgx.Tx, event mergebot.RunnerConsumerEvent) error {
		if _, err := tx.Exec(ctx, `insert into runner_consumer_writes values ($1, 'started')`, event.Runner.RunID); err != nil {
			return err
		}
		if fail {
			return errors.New("planted handler failure")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.publish(t, "started", "run-a")
	if err := c.ReadOne(t.Context()); err == nil {
		t.Fatal("handler failure was swallowed")
	}
	if writes, identities := r.counts(t); writes != 0 || identities != 0 {
		t.Fatalf("failed handler left %d writes and %d identities", writes, identities)
	}
	fail = false
	if err := c.ReadOne(t.Context()); err != nil {
		t.Fatal(err)
	}
	if writes, identities := r.counts(t); writes != 1 || identities != 1 {
		t.Fatalf("redelivery left %d writes and %d identities, want one each", writes, identities)
	}
}

// Taking the durable over with a different repository list preserves the consumer and retained
// messages. The control deletes and recreates it and must change its creation time.
func TestRunnerConsumerTakeoverKeepsDurableAndMessages(t *testing.T) {
	r := newRunnerConsumerRig(t)
	first := r.consumer(t, "acme/widgets")
	if err := first.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	ack := r.publish(t, "started", "run-a")
	workflow := r.publish(t, "workflow", "1234")
	before, err := r.js.ConsumerInfo(bus.Stream, "merge-bot-runner-events")
	if err != nil {
		t.Fatal(err)
	}
	streamBefore, err := r.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	second := r.consumer(t, "acme/other")
	if err := second.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := r.js.ConsumerInfo(bus.Stream, "merge-bot-runner-events")
	if err != nil || !after.Created.Equal(before.Created) {
		t.Fatalf("takeover replaced the durable: before %v, after %+v, %v", before.Created, after, err)
	}
	want := []string{"notifications.legion.infra.mergebot.run.>", "notifications.github.*.*.workflow.runner-results_yaml.>"}
	if !slices.Equal(after.Config.FilterSubjects, want) {
		t.Fatalf("filters = %v, want %v", after.Config.FilterSubjects, want)
	}
	streamAfter, err := r.js.StreamInfo(bus.Stream)
	if err != nil || streamAfter.State.Msgs != streamBefore.State.Msgs {
		t.Fatalf("takeover changed stream messages: before %d, after %+v, %v", streamBefore.State.Msgs, streamAfter, err)
	}
	if _, err := r.js.GetMsg(bus.Stream, ack.Sequence); err != nil {
		t.Fatalf("takeover removed the runner event: %v", err)
	}
	if _, err := r.js.GetMsg(bus.Stream, workflow.Sequence); err != nil {
		t.Fatalf("takeover removed the workflow event: %v", err)
	}
	// The control is a real delete and recreate on this test's server, not production's path.
	if err := r.js.DeleteConsumer(bus.Stream, "merge-bot-runner-events"); err != nil {
		t.Fatal(err)
	}
	control, err := r.js.AddConsumer(bus.Stream, &after.Config)
	if err != nil || control.Created.Equal(before.Created) {
		t.Fatalf("delete/recreate control did not change creation time: %+v, %v", control, err)
	}
}

func TestRunnerConsumerFiltersDoNotOverlapCI(t *testing.T) {
	r := newRunnerConsumerRig(t)
	c := r.consumer(t, "acme/widgets")
	if err := c.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	info, err := r.js.ConsumerInfo(bus.Stream, "merge-bot-runner-events")
	if err != nil {
		t.Fatal(err)
	}
	filters := info.Config.FilterSubjects
	if len(filters) != 2 {
		t.Fatalf("got %d filters, want runner and workflow: %v", len(filters), filters)
	}
	const ci = "notifications.github.*.*.ci.>"
	if natsserver.SubjectsCollide(filters[0], filters[1]) || natsserver.SubjectsCollide(filters[0], ci) || natsserver.SubjectsCollide(filters[1], ci) {
		t.Fatalf("runner filters overlap one another or CI: %v", filters)
	}
	if !natsserver.SubjectsCollide("notifications.github.acme.widgets.>", ci) {
		t.Fatal("the broad GitHub filter control did not overlap CI")
	}
	if !slices.Contains(contracts.GithubTopicKinds, "workflow") || !slices.Contains(bus.StreamCarriedSubjects(), "notifications.legion.>") {
		t.Fatal("the keeper's source subjects do not cover workflow and Legion events")
	}
}

func (r *runnerConsumerRig) publishWorkflow(t *testing.T, owner, repo, run, attempt string) {
	t.Helper()
	subject := contracts.GithubWorkflowSubject(owner, repo, "runner-results.yaml", "completed")
	payload, err := json.Marshal(map[string]string{
		"kind": "workflow", "action": "completed", "run_id": run, "run_attempt": attempt,
		"repo": owner + "/" + repo, "path": ".github/workflows/runner-results.yaml",
	})
	if err != nil {
		t.Fatal(err)
	}
	id := "delivery-" + run + "-" + attempt
	envelope := listenerwire.Envelope{EventID: id, Source: "github", SourceEventID: id,
		Topic: subject, DedupeKey: id, IssuedAt: 1, PayloadSummary: "workflow", Payload: string(payload), TraceID: id}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.js.Publish(subject, data); err != nil {
		t.Fatal(err)
	}
}

// Both mixed-case and dotted repository names are selected from the payload, not the sanitized
// subject. A per-repository filter built from the lowercased setting receives neither event.
func TestRunnerConsumerWorkflowSelectsMixedCaseAndDottedRepositories(t *testing.T) {
	r := newRunnerConsumerRig(t)
	c, err := mergebot.NewRunnerConsumer(r.js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: []string{"acme/widgets", "acme/dot.repo"}, AckWait: 500 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Register("workflow", func(ctx context.Context, tx pgx.Tx, event mergebot.RunnerConsumerEvent) error {
		_, err := tx.Exec(ctx, `insert into runner_consumer_writes values ($1, 'workflow')`, event.Workflow.RunID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ owner, repo, run string }{
		{"Acme", "Widgets", "1234"},
		{"Acme", "Dot.Repo", "1235"},
	} {
		filter := contracts.GithubWorkflowSubject("acme", strings.ToLower(row.repo), "runner-results.yaml", ">")
		name := "case-control-" + row.run
		if _, err := r.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: name, FilterSubject: filter, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
			t.Fatal(err)
		}
		control, err := r.js.PullSubscribe(filter, "", natsgo.Bind(bus.Stream, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = control.Unsubscribe() })
		r.publishWorkflow(t, row.owner, row.repo, row.run, "1")
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		err = c.ReadOne(ctx)
		cancel()
		if err != nil {
			t.Fatalf("read %s/%s: %v", row.owner, row.repo, err)
		}
		if messages, err := control.Fetch(1, natsgo.MaxWait(500*time.Millisecond)); !errors.Is(err, natsgo.ErrTimeout) || len(messages) != 0 {
			t.Fatalf("lowercased per-repository control received %d messages, error %v", len(messages), err)
		}
	}
	if writes, identities := r.counts(t); writes != 2 || identities != 2 {
		t.Fatalf("mixed-case and dotted workflows wrote %d times and %d identities, want 2 each", writes, identities)
	}
	// A workflow from a repository without shadow or runner mode is acknowledged but not applied.
	r.publishWorkflow(t, "Other", "Repo", "1236", "1")
	if err := c.ReadOne(t.Context()); err != nil {
		t.Fatalf("acknowledge an unconfigured repository: %v", err)
	}
	if writes, identities := r.counts(t); writes != 2 || identities != 2 {
		t.Fatalf("unconfigured workflow changed %d writes and %d identities", writes, identities)
	}
}

// An idle pull expires at the JetStream client's wait, but the reader must remain running.
func TestRunnerConsumerRunSurvivesIdlePulls(t *testing.T) {
	r := newRunnerConsumerRig(t)
	js, err := r.conn.JetStream(natsgo.MaxWait(250 * time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	c, err := mergebot.NewRunnerConsumer(js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: []string{"acme/widgets"}, AckWait: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Register("started", func(ctx context.Context, tx pgx.Tx, event mergebot.RunnerConsumerEvent) error {
		_, err := tx.Exec(ctx, `insert into runner_consumer_writes values ($1, 'started')`, event.Runner.RunID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()
	testwait.Until(t, "the runner durable to be created", func() (string, bool) {
		select {
		case err := <-done:
			t.Fatalf("reader stopped before the idle period: %v", err)
		default:
		}
		_, err := r.js.ConsumerInfo(bus.Stream, "merge-bot-runner-events")
		return fmt.Sprint(err), err == nil
	})
	testwait.Span(t, time.Second, "the NATS pull's own 250ms expiry has no signal exposed to the test")
	select {
	case err := <-done:
		t.Fatalf("reader stopped when an idle pull expired: %v", err)
	default:
	}
	r.publish(t, "started", "run-idle")
	testwait.Until(t, "the reader to commit the event after idle pulls", func() (string, bool) {
		select {
		case err := <-done:
			t.Fatalf("reader stopped before applying the event: %v", err)
		default:
		}
		var count int
		err := r.pool.QueryRow(t.Context(), `select count(*) from runner_consumer_writes where run_id = 'run-idle'`).Scan(&count)
		return fmt.Sprintf("count %d, error %v", count, err), err == nil && count == 1
	})
	cancel()
	if err := testwait.Receive(t, "the cancelled runner reader to stop", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("reader stopped with %v after cancellation", err)
	}
}

// A consumer leader change on a three-member cluster answers the reader's pull in flight with
// nats.go's ErrConsumerLeadershipChanged; the reader binds again and commits the next event.
// Regression test from Review11351Deep's probe.
func TestRunnerConsumerRunKeepsReadingThroughAConsumerLeaderChange(t *testing.T) {
	cluster := testnats.StartCluster(t, 3)
	r := newReconnectingRunnerConsumerRig(t, cluster.URLs(), cluster.URL(), testnatsstream.Settings{Replicas: 3})
	running := r.run(t, r.consumer(t, "acme/widgets"))
	r.publish(t, "started", "run-before")
	r.awaitWrites(t, 1, running)
	r.awaitPull(t, running)
	before, err := r.js.ConsumerInfo(bus.Stream, bus.DispatchMergeBotRunnerDurable)
	if err != nil || before.Cluster == nil || before.Cluster.Leader == "" {
		t.Fatalf("the durable's leader before the step-down: %+v, %v", before, err)
	}
	reply, err := r.conn.Request("$JS.API.CONSUMER.LEADER.STEPDOWN."+bus.Stream+"."+bus.DispatchMergeBotRunnerDurable, nil, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	var answer struct {
		Success bool `json:"success"`
	}
	if err := json.Unmarshal(reply.Data, &answer); err != nil || !answer.Success {
		t.Fatalf("the step-down answered %s: %v", reply.Data, err)
	}
	testwait.Until(t, "another member to lead the durable", func() (string, bool) {
		running()
		info, err := r.js.ConsumerInfo(bus.Stream, bus.DispatchMergeBotRunnerDurable)
		if err != nil || info.Cluster == nil {
			return fmt.Sprint(err), false
		}
		return info.Cluster.Leader, info.Cluster.Leader != "" && info.Cluster.Leader != before.Cluster.Leader
	})
	r.publish(t, "started", "run-after")
	r.awaitWrites(t, 2, running)
}

// A NATS reconnect, as a hub member's restart causes, ends the reader's pull in flight with
// nats.go's ErrFetchDisconnected; the reader binds again and commits the next event. Regression
// test from Review11351Deep's probe.
func TestRunnerConsumerRunKeepsReadingThroughAReconnect(t *testing.T) {
	_, url := testnats.Start(t)
	r := newReconnectingRunnerConsumerRig(t, []string{url}, url, testnatsstream.Settings{})
	running := r.run(t, r.consumer(t, "acme/widgets"))
	r.awaitPull(t, running)
	reconnects := r.conn.Stats().Reconnects
	if err := r.conn.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the client to reconnect", func() (string, bool) {
		running()
		return r.conn.Status().String(), r.conn.Stats().Reconnects > reconnects && r.conn.IsConnected()
	})
	r.publish(t, "started", "run-after-reconnect")
	r.awaitWrites(t, 1, running)
}

// Dispatch's actual grant can create the two-filter pull consumer and acknowledge its delivery,
// but the server refuses its request to delete that same durable.
func TestRunnerConsumerUsesDispatchGrantWithoutDelete(t *testing.T) {
	requireDatabaseInCI(t)
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `create table runner_consumer_writes (run_id text not null, event text not null)`); err != nil {
		t.Fatal(err)
	}
	seed, public := testnats.User(t)
	grant := natsgrant.Dispatch("runner-consumer-test")
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{Environment: testnats.SeedOnly("")})
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	adminJS, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	conn, err := testnats.AwaitConnectSeed(t, server.URL(), seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	dispatchJS, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	c, err := mergebot.NewRunnerConsumer(dispatchJS, mergebotstore.New(pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: []string{"acme/widgets"}, AckWait: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Register("started", func(ctx context.Context, tx pgx.Tx, event mergebot.RunnerConsumerEvent) error {
		_, err := tx.Exec(ctx, `insert into runner_consumer_writes values ($1, 'started')`, event.Runner.RunID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.Bind(t.Context()); err != nil {
		t.Fatalf("Dispatch could not create and bind the two-filter durable: %v", err)
	}
	r := &runnerConsumerRig{pool: pool, conn: admin, js: adminJS}
	r.publish(t, "started", "run-grant")
	if err := c.ReadOne(t.Context()); err != nil {
		t.Fatalf("Dispatch could not pull and acknowledge the event: %v", err)
	}
	info, err := adminJS.ConsumerInfo(bus.Stream, "merge-bot-runner-events")
	if err != nil || info.NumAckPending != 0 || info.AckFloor.Stream == 0 {
		t.Fatalf("the event was not acknowledged: info %+v, error %v", info, err)
	}
	if writes, identities := r.counts(t); writes != 1 || identities != 1 {
		t.Fatalf("Dispatch wrote %d handler rows and %d identities, want one each", writes, identities)
	}
	if err := conn.LastError(); err != nil {
		t.Fatalf("Dispatch connection had an earlier error: %v", err)
	}
	subject := "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.merge-bot-runner-events"
	reply := natsgo.NewInbox()
	replySub, err := conn.SubscribeSync(reply)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = replySub.Unsubscribe() })
	if err := conn.PublishRequest(subject, reply, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := conn.LastError(); err == nil {
		reply, readErr := replySub.NextMsg(10 * time.Second)
		if readErr != nil {
			t.Fatalf("delete was not refused and returned no response: %v", readErr)
		}
		var answer struct {
			Success bool `json:"success"`
		}
		if err := json.Unmarshal(reply.Data, &answer); err != nil || !answer.Success {
			t.Fatalf("delete was not refused, but did not succeed: %s (%v)", reply.Data, err)
		}
		t.Fatalf("Dispatch deleted the durable: %s", reply.Data)
	} else if !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), subject) {
		t.Fatalf("delete refusal = %v, want a permission violation for %s", err, subject)
	}
	if _, err := adminJS.ConsumerInfo(bus.Stream, "merge-bot-runner-events"); err != nil {
		t.Fatalf("the refused delete changed the durable: %v", err)
	}
}
