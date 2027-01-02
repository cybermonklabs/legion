package delivery

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func olderBuildsJobConsumer() jetstream.ConsumerConfig {
	return jetstream.ConsumerConfig{
		Durable:        consumernames.DispatchJobDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubject:  "notifications.github.*.*.job.>",
		DeliverPolicy:  jetstream.DeliverNewPolicy,
		AckPolicy:      jetstream.AckExplicitPolicy,
		AckWait:        30 * time.Second,
		MaxAckPending:  64,
	}
}

func makeJobConsumer(t *testing.T, client *envoybustest.Client) {
	t.Helper()
	js, err := jetstream.New(client.Connection())
	if err != nil {
		t.Fatalf("open the JetStream client of an older build: %v", err)
	}
	if _, err := js.CreateOrUpdatePushConsumer(testwait.Context(t), testnatsstream.NotificationsStream, olderBuildsJobConsumer()); err != nil {
		t.Fatalf("make the job consumer as an older build does: %v", err)
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAPassWritesTheLineOfTheAnswerThatTheJobConsumerIsGone(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	client := intakeTestClient(t)
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).
		RetireJobConsumer(client).runOnce(ctx)
	want := []eventlinetest.APIError{{Family: "CONSUMER.DELETE", Caller: "Reconcile.deleteJobConsumerNobodyHolds", Code: 10014}}
	if got := lines.APIErrors(t); !slices.Equal(got, want) {
		t.Fatalf("the pass wrote the API error lines %v, want %v", got, want)
	}
}

func TestAPassDeletesTheJobConsumerNobodyHolds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	logs, logger := captureTestLogs(t)
	client := intakeTestClient(t)
	leases := deliveryTestLeases(t, pool)
	reconcile := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).RetireJobConsumer(client)
	reconcile.log = logger

	exists := func(t *testing.T) bool {
		t.Helper()
		_, err := client.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchJobDurable)
		if err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
			t.Fatalf("read the job consumer: %v", err)
		}
		return err == nil
	}
	pass := func(t *testing.T, wantLevels ...string) {
		t.Helper()
		before := len(logs())
		reconcile.runOnce(ctx)
		var levels []string
		for _, record := range logs()[before:] {
			if record["name"] == consumernames.DispatchJobDurable {
				levels = append(levels, record["level"].(string))
			}
		}
		if !slices.Equal(levels, wantLevels) {
			t.Errorf("the pass wrote lines of the levels %v about the job consumer, want %v", levels, wantLevels)
		}
	}
	hold := func(t *testing.T) *duty.Hold {
		t.Helper()
		held, err := duty.TryHold(ctx, leases, intakeHoldName(consumernames.DispatchJobDurable), uuid.New(),
			duty.HoldOptions{TTL: time.Hour, Renew: 30 * time.Minute, Margin: intakeHoldMargin, Logger: logger})
		if err != nil || held == nil {
			t.Fatalf("take the job consumer's hold as an older build does = %v, %v", held, err)
		}
		return held
	}

	t.Run("held", func(t *testing.T) {
		makeJobConsumer(t, client)
		held := hold(t)
		pass(t)
		if !exists(t) {
			t.Error("the pass deleted the job consumer that a process holds")
		}
		if err := held.Release(ctx); err != nil {
			t.Fatalf("release the hold: %v", err)
		}
	})
	t.Run("not held", func(t *testing.T) {
		makeJobConsumer(t, client)
		if err := hold(t).Lapse(ctx); err != nil {
			t.Fatalf("lapse the hold: %v", err)
		}
		pass(t, "INFO")
		if exists(t) {
			t.Error("the pass left the job consumer whose hold had lapsed")
		}
	})
	t.Run("already gone", func(t *testing.T) {
		if exists(t) {
			t.Fatal("the job consumer is there before the pass")
		}
		pass(t)
	})
	t.Run("made again after a deletion", func(t *testing.T) {
		makeJobConsumer(t, client)
		pass(t, "INFO")
		makeJobConsumer(t, client)
		pass(t, "INFO")
		if exists(t) {
			t.Error("the next pass left the job consumer that was made again")
		}
	})
	t.Run("a pass without an App", func(t *testing.T) {
		makeJobConsumer(t, client)
		withoutApp := NewReconcile(pool, nil, events.NewBroker(), NewAttributor()).ReadWithoutApp(newFakeGitHub(t).newTestClient()).RetireJobConsumer(client)
		withoutApp.log = logger
		withoutApp.runOnce(ctx)
		if exists(t) {
			t.Error("the pass without an App left the job consumer")
		}
	})
	t.Run("a deletion that fails is tried again", func(t *testing.T) {
		makeJobConsumer(t, client)
		closed, err := envoybustest.Connect([]string{testnats.URL(t)})
		if err != nil {
			t.Fatalf("connect the client that the test closes: %v", err)
		}
		closed.Close()
		step := reconcile.jobConsumer
		step.nats = closed
		pass(t, "WARN")
		step.nats = client
		pass(t, "INFO")
		if exists(t) {
			t.Error("the pass after the failed one left the job consumer")
		}
	})
}
