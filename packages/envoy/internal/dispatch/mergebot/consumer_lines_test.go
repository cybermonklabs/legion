package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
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
		// A failed apply comes back after its 10 s delay.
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
}
