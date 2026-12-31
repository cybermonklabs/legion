package mergebot_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/testforeigndelivery"
	"github.com/sjawhar/envoy/testnatsstream"
)

// runnerEventStore commits the handler, stream position and event identity together.
type runnerEventStore interface {
	ApplyRunnerEvent(ctx context.Context, streamID string, sequence uint64, runID, event string, apply func(context.Context, pgx.Tx) error) (bool, error)
}

// A lost acknowledgement and a republish after the server's duplicate window must not repeat
// the handler's database write. The second publish is checked to have reached the stream.
func TestRunnerEventTransactionDeduplicatesRedeliveryAndRepublish(t *testing.T) {
	requireDatabaseInCI(t)
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `create table runner_test_writes (run_id text not null)`); err != nil {
		t.Fatal(err)
	}
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	envoybustest.SetStreamDuplicateWindow(t, js, 100*time.Millisecond)
	streamID := streamIdentity(t, js)
	const durable = "merge-bot-runner-events"
	const subject = "notifications.legion.infra.mergebot.run.started"
	if _, err := js.AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable: durable, FilterSubject: "notifications.legion.infra.mergebot.run.>",
		AckPolicy: natsgo.AckExplicitPolicy, AckWait: 500 * time.Millisecond, MaxAckPending: 1,
	}); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe("notifications.legion.infra.mergebot.run.>", "", natsgo.Bind(testnatsstream.NotificationsStream, durable))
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
}

// streamIdentity is the stream's identity (consumernames.StreamIdentityMetadataKey).
func streamIdentity(t *testing.T, js natsgo.JetStreamContext) string {
	t.Helper()
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatal(err)
	}
	id := info.Config.Metadata[consumernames.StreamIdentityMetadataKey]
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
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	envoybustest.SetStreamDuplicateWindow(t, js, 100*time.Millisecond)
	return &runnerConsumerRig{pool: pool, conn: conn, js: js, url: url}
}

// newReconnectingRunnerConsumerRig is a rig on the stream provisioned on urls with s, whose client
// connects to connect and reconnects without end every 100 ms, as a long-lived Dispatch client does,
// with JetStream requests that wait 2 s.
func newReconnectingRunnerConsumerRig(t *testing.T, urls []string, connect string, s testnatsstream.Settings) *runnerConsumerRig {
	t.Helper()
	pool := runnerConsumerPool(t)
	envoybustest.ProvisionStream(t, urls, s)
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
	return r.consumerLogging(t, nil, repos...)
}

func (r *runnerConsumerRig) consumerLogging(t *testing.T, logger *slog.Logger, repos ...string) *mergebot.RunnerConsumer {
	t.Helper()
	consumer, err := mergebot.NewRunnerConsumer(r.conn, r.js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: repos, AckWait: 500 * time.Millisecond, Logger: logger,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"started", "finished"} {
		kind := kind
		if err := consumer.Register(kind, func(ctx context.Context, tx pgx.Tx, event mergebot.RunnerConsumerEvent) error {
			if event.Runner == nil || string(event.Runner.Kind) != kind || event.Runner.Repository != "acme/widgets" || event.Runner.StagingID != "stage-a" {
				return fmt.Errorf("wrong runner event: %+v", event.Runner)
			}
			_, err := tx.Exec(ctx, `insert into runner_consumer_writes (run_id, event) values ($1, $2)`, event.Runner.RunID, kind)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return consumer
}

func (r *runnerConsumerRig) publish(t *testing.T, kind, run string) *natsgo.PubAck {
	t.Helper()
	return r.publishRunner(t, kind, run, "acme/widgets")
}

// publishRunner publishes run's kind event of repository under the identity the runner gives it,
// "<run id>:<kind>".
func (r *runnerConsumerRig) publishRunner(t *testing.T, kind, run, repository string, change ...func(*listenerwire.Envelope)) *natsgo.PubAck {
	t.Helper()
	id := run + ":" + kind
	// The runner writes push as a JSON number, not as a string.
	body := []byte(fmt.Sprintf(`{"source_event_id":%q,"run_id":%q,"repository":%q,"staging_id":"stage-a","push":1,"sha":"a","arch":"x86_64","occurred_at":"2026-12-20T08:00:00Z"}`, id, run, repository))
	return r.publishEnvelope(t, contracts.MergeBotRunSubject("infra", kind), "envoy", id, body, change...)
}

func (r *runnerConsumerRig) publishEnvelope(t *testing.T, subject, source, id string, body []byte, change ...func(*listenerwire.Envelope)) *natsgo.PubAck {
	t.Helper()
	envelope := listenerwire.Envelope{
		EventID: id, Source: source, SourceEventID: id, Topic: subject, DedupeKey: id,
		IssuedAt: 1, PayloadSummary: "test event", Payload: string(body), TraceID: id,
	}
	for _, c := range change {
		c(&envelope)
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
	sub, err := r.js.PullSubscribe("", "", natsgo.Bind(testnatsstream.NotificationsStream, "merge-bot-runner-events"))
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
	for name := range r.js.ConsumerNames(testnatsstream.NotificationsStream) {
		names = append(names, name)
	}
	slices.Sort(names)
	if !slices.Contains(names, "merge-bot-runner-events") {
		t.Fatalf("consumer listing did not include the runner durable: %v", names)
	}
	return names
}

// run starts c.Run until the test ends, and returns a check that fails the test once Run returned.
func (r *runnerConsumerRig) run(t testing.TB, c *mergebot.RunnerConsumer) func() {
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
		info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, envoybustest.DispatchMergeBotRunnerDurable)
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
// once each.
func TestRunnerConsumerRestartsWithoutReplacingDurable(t *testing.T) {
	r := newRunnerConsumerRig(t)
	first := r.consumer(t, "acme/widgets")
	if err := first.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	before, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, "merge-bot-runner-events")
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
	second := r.consumer(t, "acme/widgets")
	if err := second.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, "merge-bot-runner-events")
	if err != nil || !after.Created.Equal(before.Created) {
		t.Fatalf("restart changed durable creation time: before %v, after %+v, %v", before.Created, after, err)
	}
	if names := r.consumerNames(t); !slices.Equal(names, namesBefore) {
		t.Fatalf("restart changed consumer list: before %v, after %v", namesBefore, names)
	}
	if err := second.ReadOne(t.Context()); err != nil {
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
	if writes, identities := r.counts(t); writes != 2 || identities != 2 {
		t.Fatalf("writes %d, identities %d, want 2 each", writes, identities)
	}
}

// A failed handler must leave neither its write nor its identity and must not be acknowledged.
func TestRunnerConsumerRollsBackAndRedeliversHandlerFailure(t *testing.T) {
	t.Parallel()
	r := newRunnerConsumerRig(t)
	c, err := mergebot.NewRunnerConsumer(r.conn, r.js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: []string{"acme/widgets"}, AckWait: 2 * time.Minute,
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
	start := time.Now()
	if err := c.ReadOne(t.Context()); err == nil {
		t.Fatal("handler failure was swallowed")
	}
	if writes, identities := r.counts(t); writes != 0 || identities != 0 {
		t.Fatalf("failed handler left %d writes and %d identities", writes, identities)
	}
	fail = false
	if err := c.ReadOne(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited < 10*time.Second {
		t.Fatalf("failed event redelivered in %s, before the 10s retry delay", waited)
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
	before, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, "merge-bot-runner-events")
	if err != nil {
		t.Fatal(err)
	}
	streamBefore, err := r.js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatal(err)
	}
	second := r.consumer(t, "acme/other")
	if err := second.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, "merge-bot-runner-events")
	if err != nil || !after.Created.Equal(before.Created) {
		t.Fatalf("takeover replaced the durable: before %v, after %+v, %v", before.Created, after, err)
	}
	want := []string{"notifications.legion.infra.mergebot.run.>"}
	if !slices.Equal(after.Config.FilterSubjects, want) {
		t.Fatalf("filters = %v, want %v", after.Config.FilterSubjects, want)
	}
	streamAfter, err := r.js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil || streamAfter.State.Msgs != streamBefore.State.Msgs {
		t.Fatalf("takeover changed stream messages: before %d, after %+v, %v", streamBefore.State.Msgs, streamAfter, err)
	}
	if _, err := r.js.GetMsg(testnatsstream.NotificationsStream, ack.Sequence); err != nil {
		t.Fatalf("takeover removed the runner event: %v", err)
	}
	// The control is a real delete and recreate on this test's server, not production's path.
	if err := r.js.DeleteConsumer(testnatsstream.NotificationsStream, "merge-bot-runner-events"); err != nil {
		t.Fatal(err)
	}
	control, err := r.js.AddConsumer(testnatsstream.NotificationsStream, &after.Config)
	if err != nil || control.Created.Equal(before.Created) {
		t.Fatalf("delete/recreate control did not change creation time: %+v, %v", control, err)
	}
}

// The durable's one filter is the deployment's run subject: it overlaps no GitHub subject, CI's
// included, and lies under the keeper's Legion subjects. The control, the runner-results.yaml
// workflow filter that INFRA-6469 root plan v301 cut, overlaps GitHub's subjects.
func TestRunnerConsumerFilterIsTheRunSubjectAlone(t *testing.T) {
	r := newRunnerConsumerRig(t)
	c := r.consumer(t, "acme/widgets")
	if err := c.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, "merge-bot-runner-events")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"notifications.legion.infra.mergebot.run.>"}
	if info.Config.FilterSubject != "" || !slices.Equal(info.Config.FilterSubjects, want) {
		t.Fatalf("filters %q %v, want %v alone", info.Config.FilterSubject, info.Config.FilterSubjects, want)
	}
	github := contracts.GithubTopicPrefix + ">"
	if natsserver.SubjectsCollide(want[0], github) {
		t.Fatalf("the run filter %s overlaps GitHub's subjects %s", want[0], github)
	}
	if !natsserver.SubjectsCollide(contracts.GithubTopicPrefix+"*.*.workflow.runner-results_yaml.>", github) {
		t.Fatal("the control, the cut runner-results.yaml filter, did not overlap GitHub's subjects")
	}
	if !slices.Contains(testnatsstream.Subjects(), "notifications.legion.>") {
		t.Fatal("the keeper's source subjects do not cover Legion events")
	}
}

// The durable reads the runner's run events alone (INFRA-6469 root plan v301: test output reaches
// its readers through Bazel's Build Event Protocol upload). The consumer refuses a handler for a
// runner-results.yaml workflow envelope or a published event; such an envelope on the stream never
// reaches the durable, and a published event on the run subject is refused as an unknown kind and
// not applied.
func TestRunnerConsumerReadsNoWorkflowEnvelopeAndNoPublishedEvent(t *testing.T) {
	r := newRunnerConsumerRig(t)
	c := r.consumer(t, "acme/widgets")
	for _, kind := range []string{"workflow", "published"} {
		if err := c.Register(kind, func(context.Context, pgx.Tx, mergebot.RunnerConsumerEvent) error { return nil }); err == nil {
			t.Errorf("Register(%q) took a handler, want it refused", kind)
		}
	}
	if err := c.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.publishWorkflow(t, "acme", "widgets", "1234", "1")
	info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, "merge-bot-runner-events")
	if err != nil {
		t.Fatal(err)
	}
	if info.NumPending != 0 {
		t.Fatalf("the durable holds %d pending messages after a runner-results.yaml workflow envelope, want 0", info.NumPending)
	}
	r.publish(t, "published", "run-p")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := c.ReadOne(ctx); err == nil || !strings.Contains(err.Error(), `unknown runner event "published"`) {
		t.Fatalf("read a published event: %v, want it refused as an unknown runner event", err)
	}
	if writes, identities := r.counts(t); writes != 0 || identities != 0 {
		t.Fatalf("a published event wrote %d times and %d identities, want none", writes, identities)
	}
}

func TestRunnerConsumerAppliesAStoredEventThatASendNowRefuses(t *testing.T) {
	r := newRunnerConsumerRig(t)
	c := r.consumer(t, "acme/widgets")
	var applied listenerwire.Envelope
	if err := c.Register("started", func(_ context.Context, _ pgx.Tx, event mergebot.RunnerConsumerEvent) error {
		applied = event.Envelope
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	past := int64(1 << 53)
	r.publishRunner(t, "started", "run-a", "acme/widgets", func(stored *listenerwire.Envelope) {
		stored.ExpiresAt, stored.GithubBody = &past, "x"
		if err := stored.ValidateSend(); err == nil {
			t.Fatal("a send takes the event, so it is no event that a send refuses")
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := c.ReadOne(ctx); err != nil {
		t.Fatalf("read the stored event: %v", err)
	}
	if writes, identities := r.counts(t); writes != 1 || identities != 1 {
		t.Fatalf("the stored event wrote %d times and %d identities, want one of each", writes, identities)
	}
	if applied.ExpiresAt == nil {
		t.Fatalf("the handler got no expires_at, want %d", past)
	}
	if *applied.ExpiresAt != past || applied.GithubBody != "x" {
		t.Fatalf("the handler got expires_at %d and github_body %q, want %d and x", *applied.ExpiresAt, applied.GithubBody, past)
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

// A run event's repository is matched without its case against the lowercased setting: events of
// Acme/Widgets and of the dotted acme/Dot.Repo reach the handler once each, and an event of a
// repository with no shadow or runner setting is acknowledged and not applied.
func TestRunnerConsumerSelectsMixedCaseAndDottedRepositories(t *testing.T) {
	r := newRunnerConsumerRig(t)
	c, err := mergebot.NewRunnerConsumer(r.conn, r.js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: []string{"acme/widgets", "acme/dot.repo"}, AckWait: 500 * time.Millisecond,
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
		t.Fatal(err)
	}
	for _, row := range []struct{ repository, run string }{
		{"Acme/Widgets", "run-1234"},
		{"acme/Dot.Repo", "run-1235"},
	} {
		r.publishRunner(t, "started", row.run, row.repository)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		err := c.ReadOne(ctx)
		cancel()
		if err != nil {
			t.Fatalf("read %s: %v", row.repository, err)
		}
	}
	if writes, identities := r.counts(t); writes != 2 || identities != 2 {
		t.Fatalf("mixed-case and dotted repositories wrote %d times and %d identities, want 2 each", writes, identities)
	}
	// An event of a repository without shadow or runner mode is acknowledged but not applied.
	r.publishRunner(t, "started", "run-1236", "Other/Repo")
	if err := c.ReadOne(t.Context()); err != nil {
		t.Fatalf("acknowledge an unconfigured repository: %v", err)
	}
	if writes, identities := r.counts(t); writes != 2 || identities != 2 {
		t.Fatalf("an unconfigured repository changed %d writes and %d identities", writes, identities)
	}
}

func TestRunnerConsumerWaitsLongerAfterEachFailedBind(t *testing.T) {
	t.Parallel()
	r := newRunnerConsumerRig(t)
	var logged logtest.Recorder
	c := r.consumerLogging(t, slog.New(&logged), "acme/widgets")
	r.conn.Close()
	want := []time.Duration{
		100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond,
		1600 * time.Millisecond, 3200 * time.Millisecond, 5 * time.Second, 5 * time.Second,
	}
	testwait.Bubble(t, func(t testing.TB) {
		began := time.Now()
		var due []time.Duration
		var until time.Duration
		for _, wait := range want {
			due, until = append(due, until), until+wait
		}
		running := r.run(t, c)
		testwait.Idle(t, until-time.Nanosecond, "the reader's waits after its failed binds, all but the last one's end")
		running()
		var failed, waits []time.Duration
		for _, record := range logged.Records() {
			record.Attrs(func(attr slog.Attr) bool {
				if attr.Key == "wait" {
					failed, waits = append(failed, record.Time.Sub(began)), append(waits, attr.Value.Duration())
				}
				return true
			})
		}
		if !slices.Equal(waits, want) {
			t.Errorf("the failed binds announced the waits %v, want %v", waits, want)
		}
		if !slices.Equal(failed, due) {
			t.Errorf("the binds failed %v after the start, want %v", failed, due)
		}
	})
}

// An idle pull ends with no message, and the reader pulls again.
func TestRunnerConsumerRunSurvivesIdlePulls(t *testing.T) {
	r := newRunnerConsumerRig(t)
	c := r.consumer(t, "acme/widgets")
	mergebot.SetRunnerConsumerReadWaitForTest(c, 250*time.Millisecond)
	pulls, err := r.conn.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT." + testnatsstream.NotificationsStream + "." + envoybustest.DispatchMergeBotRunnerDurable)
	if err != nil {
		t.Fatal(err)
	}
	running := r.run(t, c)
	for pull := 1; pull <= 2; pull++ {
		if _, err := pulls.NextMsgWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("wait for pull %d of the idle reader: %v", pull, err)
		}
	}
	r.publish(t, "started", "run-idle")
	r.awaitWrites(t, 1, running)
}

// While one event is in flight and another waits, more pulls can wait than events. The server refuses
// a no_wait pull then at once, which would have Run pull again and again without a pause.
func TestRunnerConsumerWaitsBesideThePullsOfOthers(t *testing.T) {
	t.Parallel()
	r := newRunnerConsumerRig(t)
	c, err := mergebot.NewRunnerConsumer(r.conn, r.js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: []string{"acme/widgets"}, AckWait: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.publish(t, "started", "run-in-flight")
	r.publish(t, "started", "run-waiting")
	r.fetch(t)
	others := r.conn.NewInbox()
	if _, err := r.conn.SubscribeSync(others); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := r.conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+testnatsstream.NotificationsStream+"."+envoybustest.DispatchMergeBotRunnerDurable, others, []byte(`{"batch":1,"expires":3600000000000}`)); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(testnats.Context(t))
	t.Cleanup(cancel)
	read := make(chan error, 1)
	go func() { read <- c.ReadOne(ctx) }()
	testwait.Until(t, "the reader's pull to wait beside the two others", func() (int, bool) {
		select {
		case err := <-read:
			t.Fatalf("the read ended beside two waiting pulls: %v", err)
		default:
		}
		info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, envoybustest.DispatchMergeBotRunnerDurable)
		if err != nil {
			t.Fatal(err)
		}
		return info.NumWaiting, info.NumWaiting == 3
	})
}

// A consumer leader change on a three-member cluster answers the reader's pull in flight with a 409;
// the reader binds again and commits the next event.
// Regression test from Review11351Deep's probe.
func TestRunnerConsumerRunKeepsReadingThroughAConsumerLeaderChange(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	r := newReconnectingRunnerConsumerRig(t, cluster.URLs(), cluster.URL(), testnatsstream.Settings{Replicas: 3})
	running := r.run(t, r.consumer(t, "acme/widgets"))
	r.publish(t, "started", "run-before")
	r.awaitWrites(t, 1, running)
	r.awaitPull(t, running)
	before, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, envoybustest.DispatchMergeBotRunnerDurable)
	if err != nil || before.Cluster == nil || before.Cluster.Leader == "" {
		t.Fatalf("the durable's leader before the step-down: %+v, %v", before, err)
	}
	reply, err := r.conn.Request("$JS.API.CONSUMER.LEADER.STEPDOWN."+testnatsstream.NotificationsStream+"."+envoybustest.DispatchMergeBotRunnerDurable, nil, 10*time.Second)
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
		info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, envoybustest.DispatchMergeBotRunnerDurable)
		if err != nil || info.Cluster == nil {
			return fmt.Sprint(err), false
		}
		return info.Cluster.Leader, info.Cluster.Leader != "" && info.Cluster.Leader != before.Cluster.Leader
	})
	r.publish(t, "started", "run-after")
	r.awaitWrites(t, 2, running)
}

// A NATS reconnect, as a hub member's restart causes, loses the reader's pull in flight; the reader
// pulls again once that one's time ends and commits the next event.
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

// Dispatch's actual grant can create the pull consumer and acknowledge its delivery, but the
// server refuses its request to delete that same durable.
func TestRunnerConsumerUsesDispatchGrantWithoutDelete(t *testing.T) {
	requireDatabaseInCI(t)
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `create table runner_consumer_writes (run_id text not null, event text not null)`); err != nil {
		t.Fatal(err)
	}
	seed, public := testnats.User(t)
	grant := natsgrant.Dispatch("runner-consumer-test", natslayout.StoreAccountWords())
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	envoybustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{Environment: testnats.SeedOnly("")})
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
	c, err := mergebot.NewRunnerConsumer(conn, dispatchJS, mergebotstore.New(pool), mergebot.RunnerConsumerSettings{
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
		t.Fatalf("Dispatch could not create and bind the durable: %v", err)
	}
	r := &runnerConsumerRig{pool: pool, conn: admin, js: adminJS}
	r.publish(t, "started", "run-grant")
	if err := c.ReadOne(t.Context()); err != nil {
		t.Fatalf("Dispatch could not pull and acknowledge the event: %v", err)
	}
	info, err := adminJS.ConsumerInfo(testnatsstream.NotificationsStream, "merge-bot-runner-events")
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
	if _, err := adminJS.ConsumerInfo(testnatsstream.NotificationsStream, "merge-bot-runner-events"); err != nil {
		t.Fatalf("the refused delete changed the durable: %v", err)
	}
}

// The durable starts after the first event, which another durable holds, so that event is not its own.
func TestRunnerConsumerLeavesWhatAnotherConsumerDelivered(t *testing.T) {
	r := newRunnerConsumerRig(t)
	const other = "runner-events-of-another"
	durable := func(name string, from natsgo.DeliverPolicy) {
		t.Helper()
		if _, err := r.js.AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
			Durable: name, FilterSubjects: []string{contracts.MergeBotRunSubject("infra", ">")}, DeliverPolicy: from,
			AckPolicy: natsgo.AckExplicitPolicy, AckWait: time.Hour, MaxDeliver: -1,
		}); err != nil {
			t.Fatalf("make %s: %v", name, err)
		}
	}
	durable(other, natsgo.DeliverAllPolicy)
	r.publish(t, "started", "run-of-another")
	durable(envoybustest.DispatchMergeBotRunnerDurable, natsgo.DeliverNewPolicy)

	var log logtest.Buffer
	handed := testforeigndelivery.OnNextPull(t, testnats.Connect(t, r.url), testnatsstream.NotificationsStream, envoybustest.DispatchMergeBotRunnerDurable, other)
	running := r.run(t, r.consumerLogging(t, slog.New(slog.NewTextHandler(&log, nil)), "acme/widgets"))
	handed.Await(t)
	own := r.publish(t, "started", "run-of-its-own")
	handed.RequireLeft(t)
	running()
	var applied []string
	rows, err := r.pool.Query(t.Context(), `select run_id from runner_consumer_writes`)
	if err != nil {
		t.Fatal(err)
	}
	if applied, err = pgx.CollectRows(rows, pgx.RowTo[string]); err != nil || !slices.Equal(applied, []string{"run-of-its-own"}) {
		t.Fatalf("the reader applied %v, %v; want its own event alone", applied, err)
	}
	if sequence, _ := r.position(t); uint64(sequence) != own.Sequence {
		t.Fatalf("the reader's position is %d, want its own event's %d", sequence, own.Sequence)
	}
	handed.RequireOneLine(t, log.String())
}

func TestRunnerConsumerTakesNoStoredMessageForAnAnswerOfTheServer(t *testing.T) {
	for _, header := range []string{"503", "a stalled heartbeat"} {
		for _, whose := range []string{"its own", "another consumer's"} {
			t.Run(header+", "+whose, func(t *testing.T) {
				r := newRunnerConsumerRig(t)
				durable := func(name, filter string, from natsgo.DeliverPolicy) {
					t.Helper()
					if _, err := r.js.AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
						Durable: name, FilterSubjects: []string{filter}, DeliverPolicy: from, AckPolicy: natsgo.AckExplicitPolicy, AckWait: time.Hour, MaxDeliver: -1,
					}); err != nil {
						t.Fatalf("make %s: %v", name, err)
					}
				}
				const waiting, waitingSubject, other = "a-waiting-reader", "notifications.github.acme.widgets.ci.check_run.completed", "runner-events-of-another"
				events := contracts.MergeBotRunSubject("infra", ">")
				durable(waiting, waitingSubject, natsgo.DeliverAllPolicy)
				if _, err := r.js.Publish(waitingSubject, nil); err != nil {
					t.Fatal(err)
				}
				sub, err := r.js.PullSubscribe(waitingSubject, "", natsgo.Bind(testnatsstream.NotificationsStream, waiting))
				if err != nil {
					t.Fatal(err)
				}
				held, err := sub.Fetch(1, natsgo.Context(testnats.Context(t)))
				if err != nil {
					t.Fatal(err)
				}
				stalled, err := r.conn.SubscribeSync(held[0].Reply)
				if err != nil {
					t.Fatal(err)
				}
				message := &natsgo.Msg{Subject: contracts.MergeBotRunSubject("infra", "started"), Header: natsgo.Header{"Status": {"503"}}}
				if header != "503" {
					message.Header = natsgo.Header{"Status": {"100"}, "Description": {"Idle Heartbeat"}, "Nats-Consumer-Stalled": {held[0].Reply}}
				}
				store := func() {
					t.Helper()
					if _, err := r.js.PublishMsg(message); err != nil {
						t.Fatal(err)
					}
				}
				consumer := r.consumer(t, "acme/widgets")
				if whose == "its own" {
					if err := consumer.Bind(t.Context()); err != nil {
						t.Fatal(err)
					}
					store()
					mergebot.SetRunnerConsumerWaitsForTest(consumer, nil, func(msg *natsgo.Msg, _ time.Duration, options ...natsgo.AckOpt) error { return msg.Nak(options...) })
					for range 2 {
						if err := consumer.ReadOne(testnats.Context(t)); err == nil || !strings.Contains(err.Error(), "decode runner envelope") {
							t.Fatalf("ReadOne of an event with no body = %v, want the failure of its decode", err)
						}
					}
					if err := consumer.ReadOne(testnats.Context(t)); err != nil {
						t.Fatalf("the third ReadOne of an event with no body = %v, want it parked and acknowledged", err)
					}
					r.publish(t, "started", "run-of-its-own")
					if err := consumer.ReadOne(testnats.Context(t)); err != nil {
						t.Fatalf("ReadOne of the next event = %v, want it applied", err)
					}
				} else {
					durable(other, events, natsgo.DeliverAllPolicy)
					store()
					durable(envoybustest.DispatchMergeBotRunnerDurable, events, natsgo.DeliverNewPolicy)
					if err := consumer.Bind(t.Context()); err != nil {
						t.Fatal(err)
					}
					handed := testforeigndelivery.OnNextPull(t, testnats.Connect(t, r.url), testnatsstream.NotificationsStream, envoybustest.DispatchMergeBotRunnerDurable, other)
					read := make(chan error, 1)
					ctx := testnats.Context(t)
					go func() { read <- consumer.ReadOne(ctx) }()
					handed.Await(t)
					r.publish(t, "started", "run-of-its-own")
					if err := testwait.Receive(t, "ReadOne's answer", read); err != nil {
						t.Fatalf("ReadOne past another consumer's message = %v, want its own event applied", err)
					}
					handed.RequireLeft(t)
				}
				if writes, _ := r.counts(t); writes != 1 {
					t.Fatalf("the reader applied %d events, want the one with a body", writes)
				}
				info, err := r.js.ConsumerInfo(testnatsstream.NotificationsStream, waiting)
				if err != nil {
					t.Fatal(err)
				}
				if answer, err := stalled.NextMsg(0); err == nil || info.NumAckPending != 1 {
					t.Fatalf("the subject that the header names got %+v, and its consumer waits for %d acknowledgements; want nothing there and 1", answer, info.NumAckPending)
				}
			})
		}
	}
}
