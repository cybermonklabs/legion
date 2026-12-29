package mergebot_test

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testforeigndelivery"
)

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
		if err := r.conn.PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+bus.DispatchMergeBotRunnerDurable, others, []byte(`{"batch":1,"expires":3600000000000}`)); err != nil {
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
		info, err := r.js.ConsumerInfo(bus.Stream, bus.DispatchMergeBotRunnerDurable)
		if err != nil {
			t.Fatal(err)
		}
		return info.NumWaiting, info.NumWaiting == 3
	})
}

// The durable starts after the first event, which another durable holds, so that event is not its own.
func TestRunnerConsumerLeavesWhatAnotherConsumerDelivered(t *testing.T) {
	r := newRunnerConsumerRig(t)
	const other = "runner-events-of-another"
	durable := func(name string, from natsgo.DeliverPolicy) {
		t.Helper()
		if _, err := r.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
			Durable: name, FilterSubjects: []string{contracts.MergeBotRunSubject("infra", ">")}, DeliverPolicy: from,
			AckPolicy: natsgo.AckExplicitPolicy, AckWait: time.Hour, MaxDeliver: -1,
		}); err != nil {
			t.Fatalf("make %s: %v", name, err)
		}
	}
	durable(other, natsgo.DeliverAllPolicy)
	r.publish(t, "started", "run-of-another")
	durable(bus.DispatchMergeBotRunnerDurable, natsgo.DeliverNewPolicy)

	var log logtest.Buffer
	handed := testforeigndelivery.OnNextPull(t, testnats.Connect(t, r.url), bus.Stream, bus.DispatchMergeBotRunnerDurable, other)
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
					if _, err := r.js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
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
				sub, err := r.js.PullSubscribe(waitingSubject, "", natsgo.Bind(bus.Stream, waiting))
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
					durable(bus.DispatchMergeBotRunnerDurable, events, natsgo.DeliverNewPolicy)
					if err := consumer.Bind(t.Context()); err != nil {
						t.Fatal(err)
					}
					handed := testforeigndelivery.OnNextPull(t, testnats.Connect(t, r.url), bus.Stream, bus.DispatchMergeBotRunnerDurable, other)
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
				info, err := r.js.ConsumerInfo(bus.Stream, waiting)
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
