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

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/publishertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

type runnerEventStore interface {
	ApplyRunnerEvent(ctx context.Context, streamID string, sequence uint64, runID, event string, apply func(context.Context, pgx.Tx) error) (bool, error)
}

func TestRunnerEventTransactionDeduplicatesRedeliveryAndRepublish(t *testing.T) {
	requireDatabaseInCI(t)
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `create table runner_test_writes (run_id text not null)`); err != nil {
		t.Fatal(err)
	}
	_, url := testnats.Start(t)
	publishertest.ProvisionRunnerStream(t, []string{url}, testnatsstream.Settings{})
	publisher, hub := publishertest.OpenRunnerHub(t, []string{url}, nil, "", 5*time.Second)
	hub.SetDuplicateWindow(t, 100*time.Millisecond)
	streamID := streamIdentity(t, hub)
	const subject = "notifications.legion.infra.mergebot.run.started"
	if _, err := hub.CreateRunner(t.Context(), envoybus.ConsumerConfig{
		FilterSubject: "notifications.legion.infra.mergebot.run.>",
		AckPolicy:     envoybus.AckExplicitPolicy, AckWait: 500 * time.Millisecond, MaxAckPending: 1,
	}); err != nil {
		t.Fatal(err)
	}
	sub, err := publisher.MergeBotRunnerConsumer().Bind(t.Context(), "notifications.legion.infra.mergebot.run.>")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Close() })
	publish := func() *publishertest.RunnerAck {
		t.Helper()
		ack, err := hub.Publish(subject, []byte(`{"run_id":"run-a"}`), "run-a:started")
		if err != nil {
			t.Fatal(err)
		}
		return ack
	}
	if ack := publish(); ack.Duplicate {
		t.Fatal("first event was already in the stream")
	}
	fetch := func() *envoybus.DurableMessage {
		t.Helper()
		msgs, err := sub.Fetch(testwait.Context(t), 1)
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
	apply := func(msg *envoybus.DurableMessage, want bool) {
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
	again := fetch()
	meta, err := again.Metadata()
	if err != nil || meta.NumDelivered < 2 {
		t.Fatalf("redelivery metadata = %+v, %v", meta, err)
	}
	apply(again, false)
	if err := again.AckSync(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if ack := publish(); ack.Duplicate {
		t.Fatal("the republish did not pass the server's duplicate window")
	}
	republished := fetch()
	apply(republished, false)
	if err := republished.AckSync(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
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

func streamIdentity(t *testing.T, hub *publishertest.RunnerHub) string {
	t.Helper()
	info, err := hub.Stream()
	if err != nil {
		t.Fatal(err)
	}
	id := info.Identity
	if id == "" {
		t.Fatal("the stream has no identity")
	}
	return id
}

type runnerConsumerRig struct {
	pool      *store.Pool
	publisher *envoybus.Publisher
	hub       *publishertest.RunnerHub
	url       string
}

func newRunnerConsumerRig(t *testing.T) *runnerConsumerRig {
	t.Helper()
	pool := runnerConsumerPool(t)
	_, url := testnats.Start(t)
	publishertest.ProvisionRunnerStream(t, []string{url}, testnatsstream.Settings{})
	publisher, hub := publishertest.OpenRunnerHub(t, []string{url}, nil, "", 0)
	hub.SetDuplicateWindow(t, 100*time.Millisecond)
	return &runnerConsumerRig{pool: pool, publisher: publisher, hub: hub, url: url}
}

func newReconnectingRunnerConsumerRig(t *testing.T, urls []string, connect string, s testnatsstream.Settings) *runnerConsumerRig {
	t.Helper()
	pool := runnerConsumerPool(t)
	publishertest.ProvisionRunnerStream(t, urls, s)
	publisher, hub := publishertest.OpenRunnerHub(t, []string{connect}, nil, "", 2*time.Second)
	return &runnerConsumerRig{pool: pool, publisher: publisher, hub: hub, url: urls[0]}
}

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
	consumer, err := mergebot.NewRunnerConsumer(r.publisher, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: repos, AckWait: 500 * time.Millisecond,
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

func (r *runnerConsumerRig) publish(t *testing.T, kind, run string) *publishertest.RunnerAck {
	t.Helper()
	return r.publishRunner(t, kind, run, "acme/widgets")
}

func (r *runnerConsumerRig) publishRunner(t *testing.T, kind, run, repository string) *publishertest.RunnerAck {
	t.Helper()
	id := run + ":" + kind
	body := []byte(fmt.Sprintf(`{"source_event_id":%q,"run_id":%q,"repository":%q,"staging_id":"stage-a","push":1,"sha":"a","arch":"x86_64","occurred_at":"2026-12-20T08:00:00Z"}`, id, run, repository))
	return r.publishEnvelope(t, contracts.MergeBotRunSubject("infra", kind), "envoy", id, body)
}

func (r *runnerConsumerRig) publishEnvelope(t *testing.T, subject, source, id string, body []byte) *publishertest.RunnerAck {
	t.Helper()
	envelope := listenerwire.Envelope{
		EventID: id, Source: source, SourceEventID: id, Topic: subject, DedupeKey: id,
		IssuedAt: 1, PayloadSummary: "test event", Payload: string(body), TraceID: id,
	}
	wire, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := r.hub.Publish(subject, wire, id)
	if err != nil {
		t.Fatal(err)
	}
	return ack
}

func (r *runnerConsumerRig) fetch(t *testing.T) *envoybus.DurableMessage {
	t.Helper()
	sub, err := r.publisher.MergeBotRunnerConsumer().Bind(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sub.Close() })
	msgs, err := sub.Fetch(testwait.Context(t), 1)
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
	names := r.hub.ConsumerNames()
	slices.Sort(names)
	if !slices.Contains(names, "merge-bot-runner-events") {
		t.Fatalf("consumer listing did not include the runner durable: %v", names)
	}
	return names
}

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

func (r *runnerConsumerRig) awaitPull(t *testing.T, running func()) {
	t.Helper()
	testwait.Until(t, "the reader to wait in a pull", func() (string, bool) {
		running()
		info, err := r.hub.RunnerInfo(t.Context())
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d pulls waiting", info.NumWaiting), info.NumWaiting > 0
	})
}

func (r *runnerConsumerRig) awaitWrites(t *testing.T, want int, running func()) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("%d handler writes", want), func() bool {
		running()
		writes, _ := r.counts(t)
		return writes == want
	})
}

func TestRunnerConsumerRestartsWithoutReplacingDurable(t *testing.T) {
	r := newRunnerConsumerRig(t)
	first := r.consumer(t, "acme/widgets")
	if err := first.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	before, err := r.hub.RunnerInfo(t.Context())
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
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second := r.consumer(t, "acme/widgets")
	if err := second.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := r.hub.RunnerInfo(t.Context())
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
	if writes, identities := r.counts(t); writes != 2 || identities != 2 {
		t.Fatalf("writes %d, identities %d, want 2 each", writes, identities)
	}
}

func TestRunnerConsumerRollsBackAndRedeliversHandlerFailure(t *testing.T) {
	t.Parallel()
	r := newRunnerConsumerRig(t)
	c, err := mergebot.NewRunnerConsumer(r.publisher, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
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
	if err := c.ReadOne(t.Context()); err != nil {
		t.Fatal(err)
	}
	if waited := time.Since(start); waited < 10*time.Second {
		t.Fatalf("failed event redelivered in %s, before the 10s retry delay", waited)
	}
	if writes, identities := r.counts(t); writes != 1 || identities != 1 {
		t.Fatalf("redelivery left %d writes and %d identities, want one each", writes, identities)
	}
}

func TestRunnerConsumerTakeoverKeepsDurableAndMessages(t *testing.T) {
	r := newRunnerConsumerRig(t)
	first := r.consumer(t, "acme/widgets")
	if err := first.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	ack := r.publish(t, "started", "run-a")
	before, err := r.hub.RunnerInfo(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	streamBefore, err := r.hub.Stream()
	if err != nil {
		t.Fatal(err)
	}
	second := r.consumer(t, "acme/other")
	if err := second.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	after, err := r.hub.RunnerInfo(t.Context())
	if err != nil || !after.Created.Equal(before.Created) {
		t.Fatalf("takeover replaced the durable: before %v, after %+v, %v", before.Created, after, err)
	}
	want := []string{"notifications.legion.infra.mergebot.run.>"}
	if !slices.Equal(after.Config.FilterSubjects, want) {
		t.Fatalf("filters = %v, want %v", after.Config.FilterSubjects, want)
	}
	streamAfter, err := r.hub.Stream()
	if err != nil || streamAfter.Messages != streamBefore.Messages {
		t.Fatalf("takeover changed stream messages: before %d, after %+v, %v", streamBefore.Messages, streamAfter, err)
	}
	if err := r.hub.MessageExists(ack.Sequence); err != nil {
		t.Fatalf("takeover removed the runner event: %v", err)
	}
	if err := r.hub.DeleteRunner(t.Context()); err != nil {
		t.Fatal(err)
	}
	control, err := r.hub.CreateRunner(t.Context(), after.Config)
	if err != nil || control.Created.Equal(before.Created) {
		t.Fatalf("delete/recreate control did not change creation time: %+v, %v", control, err)
	}
}

func TestRunnerConsumerFilterIsTheRunSubjectAlone(t *testing.T) {
	r := newRunnerConsumerRig(t)
	c := r.consumer(t, "acme/widgets")
	if err := c.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	info, err := r.hub.RunnerInfo(t.Context())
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
	if !slices.Contains(publishertest.RunnerSourceSubjects(), "notifications.legion.>") {
		t.Fatal("the keeper's source subjects do not cover Legion events")
	}
}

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
	info, err := r.hub.RunnerInfo(t.Context())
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
	if _, err := r.hub.Publish(subject, data, ""); err != nil {
		t.Fatal(err)
	}
}

func TestRunnerConsumerSelectsMixedCaseAndDottedRepositories(t *testing.T) {
	r := newRunnerConsumerRig(t)
	c, err := mergebot.NewRunnerConsumer(r.publisher, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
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
	r.publishRunner(t, "started", "run-1236", "Other/Repo")
	if err := c.ReadOne(t.Context()); err != nil {
		t.Fatalf("acknowledge an unconfigured repository: %v", err)
	}
	if writes, identities := r.counts(t); writes != 2 || identities != 2 {
		t.Fatalf("an unconfigured repository changed %d writes and %d identities", writes, identities)
	}
}

func TestRunnerConsumerRunSurvivesIdlePulls(t *testing.T) {
	r := newRunnerConsumerRig(t)
	publisher, _ := publishertest.OpenRunnerHub(t, []string{r.url}, nil, "", 250*time.Millisecond)
	c, err := mergebot.NewRunnerConsumer(publisher, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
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
		_, err := r.hub.RunnerInfo(t.Context())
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

func TestRunnerConsumerRunKeepsReadingThroughAConsumerLeaderChange(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	r := newReconnectingRunnerConsumerRig(t, cluster.URLs(), cluster.URL(), testnatsstream.Settings{Replicas: 3})
	running := r.run(t, r.consumer(t, "acme/widgets"))
	r.publish(t, "started", "run-before")
	r.awaitWrites(t, 1, running)
	r.awaitPull(t, running)
	before, err := r.hub.RunnerLeader(t.Context())
	if err != nil || before == "" {
		t.Fatalf("the durable's leader before the step-down: %q, %v", before, err)
	}
	if err := r.hub.StepDown(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "another member to lead the durable", func() (string, bool) {
		running()
		leader, err := r.hub.RunnerLeader(t.Context())
		if err != nil {
			return fmt.Sprint(err), false
		}
		return leader, leader != "" && leader != before
	})
	r.publish(t, "started", "run-after")
	r.awaitWrites(t, 2, running)
}

func TestRunnerConsumerRunKeepsReadingThroughAReconnect(t *testing.T) {
	_, url := testnats.Start(t)
	r := newReconnectingRunnerConsumerRig(t, []string{url}, url, testnatsstream.Settings{})
	running := r.run(t, r.consumer(t, "acme/widgets"))
	r.awaitPull(t, running)
	reconnects := r.hub.Reconnects()
	if err := r.hub.Reconnect(); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the client to reconnect", func() (string, bool) {
		running()
		status, connected := r.hub.ConnectionState()
		return status, r.hub.Reconnects() > reconnects && connected
	})
	r.publish(t, "started", "run-after-reconnect")
	r.awaitWrites(t, 1, running)
}

func TestRunnerConsumerUsesDispatchGrantWithoutDelete(t *testing.T) {
	requireDatabaseInCI(t)
	pool := storetest.Open(t).Pool
	if _, err := pool.Exec(t.Context(), `create table runner_consumer_writes (run_id text not null, event text not null)`); err != nil {
		t.Fatal(err)
	}
	seed, public := testnats.User(t)
	grant := natsgrant.Dispatch("runner-consumer-test")
	const prefix = "_INBOX_envoy.dispatch.runner-consumer-test"
	grant.Subscribe = append(slices.DeleteFunc(grant.Subscribe, func(subject string) bool { return subject == "_INBOX.>" }), prefix+".>")
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	publishertest.ProvisionRunnerStream(t, []string{server.AdminURL}, testnatsstream.Settings{Environment: testnats.SeedOnly("")})
	_, admin := publishertest.OpenRunnerHub(t, []string{server.AdminURL}, nil, "", 2*time.Second)
	publisher, hub := publishertest.OpenRunnerHub(t, []string{server.URL()}, testnats.SeedOnly(seed), prefix, 2*time.Second)
	c, err := mergebot.NewRunnerConsumer(publisher, mergebotstore.New(pool), mergebot.RunnerConsumerSettings{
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
	r := &runnerConsumerRig{pool: pool, hub: admin}
	r.publish(t, "started", "run-grant")
	if err := c.ReadOne(t.Context()); err != nil {
		t.Fatalf("Dispatch could not pull and acknowledge the event: %v", err)
	}
	info, err := admin.RunnerInfo(t.Context())
	if err != nil || info.NumAckPending != 0 || info.AckFloor.Stream == 0 {
		t.Fatalf("the event was not acknowledged: info %+v, error %v", info, err)
	}
	if writes, identities := r.counts(t); writes != 1 || identities != 1 {
		t.Fatalf("Dispatch wrote %d handler rows and %d identities, want one each", writes, identities)
	}
	hub.AssertRunnerDeleteRefused(t)
	if _, err := admin.RunnerInfo(t.Context()); err != nil {
		t.Fatalf("the refused delete changed the durable: %v", err)
	}
	control, _ := publishertest.OpenRunnerHub(t, []string{server.URL()}, testnats.SeedOnly(seed), "", 2*time.Second)
	request, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := control.MergeBotRunnerConsumer().Info(request); err == nil {
		t.Fatal("the runner connection without its prefix received a reply")
	}
}
