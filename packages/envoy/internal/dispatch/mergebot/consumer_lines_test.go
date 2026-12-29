package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/linequery"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The runner consumer writes one line for each answer it sends its durable: the acknowledgement of
// an event that applied, the nak of each failed apply it sends back for a retry, and the
// acknowledgement that parks an event at its third failed apply, which is a give_up line and no ack
// line.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheRunnerConsumerWritesALineForEachAnswerToItsDurable(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	r := newRunnerConsumerRig(t)
	c, err := mergebot.NewRunnerConsumer(r.js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{
		ProjectToken: "infra", Repositories: []string{"acme/widgets"}, AckWait: 2 * time.Minute,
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
	if err := c.Register("finished", func(context.Context, pgx.Tx, mergebot.RunnerConsumerEvent) error {
		return errors.New("planted poison")
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.Bind(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	read := func() error {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
		defer cancel()
		return c.ReadOne(ctx)
	}

	applied := r.publish(t, "started", "run-good")
	if err := read(); err != nil {
		t.Fatalf("read the event that applies: %v", err)
	}
	poisoned := r.publish(t, "finished", "run-bad")
	for attempt := 1; attempt <= 3; attempt++ {
		err := read()
		if attempt < 3 && err == nil {
			t.Fatalf("failed apply %d of the poisoned event returned no error", attempt)
		}
		if attempt == 3 && err != nil {
			t.Fatalf("the third failed apply did not park the poisoned event: %v", err)
		}
	}

	started := eventline.SubjectFamily(contracts.MergeBotRunSubject("infra", "started"))
	finished := eventline.SubjectFamily(contracts.MergeBotRunSubject("infra", "finished"))
	want := []string{
		fmt.Sprintf("%d %s ack 1", applied.Sequence, started),
		fmt.Sprintf("%d %s nak 1", poisoned.Sequence, finished),
		fmt.Sprintf("%d %s nak 2", poisoned.Sequence, finished),
		fmt.Sprintf("%d %s give_up 3", poisoned.Sequence, finished),
	}
	var got []string
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.durable_ack" && entry["durable"] == bus.DispatchMergeBotRunnerDurable {
			got = append(got, fmt.Sprintf("%v %v %v %v", entry["stream_seq"], entry["subject_family"], entry["outcome"], entry["delivery_count"]))
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the runner durable's lines are %q, want %q", got, want)
	}

	in := linequery.Input{WindowStart: time.Now().Add(-time.Hour), WindowEnd: time.Now().Add(time.Minute)}
	for line := range strings.Lines(string(lines.Bytes())) {
		in.Entries = append(in.Entries, linequery.Entry{Line: line})
	}
	acked := []string{fmt.Sprintf(`{"durable":%q,"subject_family":%q,"acks":1}`, bus.DispatchMergeBotRunnerDurable, started)}
	if rows := linequery.Run(t, "durable_acks.sql", in); !slices.Equal(rows, acked) {
		t.Errorf("durable_acks.sql over the runner consumer's own lines answers %q, want the event that applied alone: %q", rows, acked)
	}
}

// Bind reads the durable, then binds it with nats.go's PullSubscribe, which reads the consumer
// again and returns that read's error. Bind writes the line of that answer, of family CONSUMER.INFO
// and caller RunnerConsumer.Bind: here the first read finds the durable and writes none, and the
// bind's own read is answered 10008.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheRunnerConsumerWritesTheLineOfItsBindsOwnConsumerRead(t *testing.T) {
	r := newRunnerConsumerRig(t)
	first := r.consumer(t)
	if err := first.Bind(t.Context()); err != nil {
		t.Fatalf("create the runner durable: %v", err)
	}
	t.Cleanup(func() { _ = first.Close() })
	const misdirected = "envoy.test.runner_bind.read"
	testnats.RespondOn(t, r.conn, misdirected, testnats.ConsumerReadUnavailable)
	relay := testnats.StartUnansweredRelayOn(t, r.url, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+bus.DispatchMergeBotRunnerDurable)
	js, err := testnats.Connect(t, relay.URL()).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	c, err := mergebot.NewRunnerConsumer(js, mergebotstore.New(r.pool), mergebot.RunnerConsumerSettings{ProjectToken: "infra", AckWait: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}

	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	relay.Misdirect(1, 1, misdirected)
	var refusal *natsgo.APIError
	if err := c.Bind(t.Context()); !errors.As(err, &refusal) || refusal.ErrorCode != 10008 {
		t.Fatalf("the bind whose own read was answered 10008 = %v, want that answer", err)
	}
	want := []eventlinetest.APIError{{Family: "CONSUMER.INFO", Caller: "RunnerConsumer.Bind", Code: 10008}}
	if got := lines.APIErrors(t); !slices.Equal(got, want) {
		t.Errorf("the bind wrote the API error lines %+v, want %+v", got, want)
	}
	if sends := relay.Sent(); sends != 2 {
		t.Errorf("reads of the runner durable sent = %d, want 2", sends)
	}
}
