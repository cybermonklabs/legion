package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func deliveryIntake(t *testing.T) (url string, js nats.JetStreamContext) {
	t.Helper()
	_, url = testnats.Start(t)
	js, err := testnats.Connect(t, url).JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: bus.Stream, Subjects: []string{contracts.GithubTopicPrefix + ">"}, Storage: nats.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: bus.DispatchDeliveryDurable, AckPolicy: nats.AckExplicitPolicy, AckWait: time.Hour}); err != nil {
		t.Fatal(err)
	}
	return url, js
}

func publishDeliveries(t *testing.T, js nats.JetStreamContext, n int) {
	t.Helper()
	for range n {
		if _, err := js.Publish(contracts.GithubTopicPrefix+"acme.widgets.push", []byte("{}")); err != nil {
			t.Fatal(err)
		}
	}
	testwait.Eventually(t, "the server to count the published deliveries for the consumer", func() bool {
		info, err := js.ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.NumPending == uint64(n)
	})
}

func TestAReadingKeepsEachIntakeAndItsReasonApart(t *testing.T) {
	t.Parallel()
	url, js := deliveryIntake(t)
	publishDeliveries(t, js, 3)
	sub, err := js.PullSubscribe("", bus.DispatchDeliveryDurable, nats.Bind(bus.Stream, bus.DispatchDeliveryDurable))
	if err != nil {
		t.Fatal(err)
	}
	if msgs, err := sub.Fetch(1); err != nil || len(msgs) != 1 {
		t.Fatalf("the consumer gave %d deliveries and %v, want one", len(msgs), err)
	}
	reading := readWebhookIntakes(url)
	if got := reading.Consumers[bus.DispatchDeliveryDurable].text(); got != "2 not delivered and 1 unacknowledged" {
		t.Errorf("of three deliveries, one of them taken and not acknowledged, the reading says %s", got)
	}
	job := reading.Consumers[bus.DispatchJobDurable]
	if job.NotDelivered != nil || job.Unacknowledged != nil || !strings.Contains(job.NotRead, bus.DispatchJobDurable) || !strings.Contains(job.NotRead, "not found") {
		t.Errorf("the consumer the server does not hold reads %+v, want no count and the reason", job)
	}

	for name, consumer := range readWebhookIntakes("nats://127.0.0.1:1").Consumers {
		if consumer.NotDelivered != nil || !strings.Contains(consumer.NotRead, "nats connect") {
			t.Errorf("with no server %s reads %+v, want no count and the failed connection", name, consumer)
		}
	}
}

func TestTheSenderReadsWhatWaitsAfterItsLastAnswer(t *testing.T) {
	t.Parallel()
	url, js := deliveryIntake(t)
	listener := holdFirstWebhook(t)
	args, out := webhookCommandArgs(t, listener.url, "-duration", "100ms", "-nats", url)
	done := make(chan error, 1)
	go func() { done <- sendWebhooks(context.Background(), args) }()
	listener.awaitFirst(t, done)
	publishDeliveries(t, js, 4)
	listener.release()
	if err := testwait.Receive(t, "the sender to end", done); err != nil {
		t.Fatal(err)
	}
	rec := readTestJSON[webhooksRecord](t, out)
	if rec.Waiting == nil || len(rec.Waiting.Readings) < 2 || rec.Waiting.NotRead != "" {
		t.Fatalf("the record holds %+v of what waits, want a reading at the start and one at the end", rec.Waiting)
	}
	last := rec.Waiting.Readings[len(rec.Waiting.Readings)-1]
	if got := last.Consumers[bus.DispatchDeliveryDurable].text(); got != "4 not delivered and 0 unacknowledged" || last.At.Before(rec.Ended) {
		t.Errorf("the last reading, at %s, says %s; want the 4 deliveries, read after the last answer at %s", last.At, got, rec.Ended)
	}

	args, out = webhookCommandArgs(t, listener.url, "-duration", "100ms", "-nats", "nats://127.0.0.1:1")
	if err := sendWebhooks(context.Background(), args); err != nil {
		t.Fatalf("a NATS that does not answer ended the sender: %v", err)
	}
	rec = readTestJSON[webhooksRecord](t, out)
	if rec.Deliveries == 0 || rec.Waiting == nil || len(rec.Waiting.Readings) < 2 || rec.Waiting.Readings[0].Consumers[bus.DispatchJobDurable].NotRead == "" {
		t.Errorf("with no NATS the record holds %d deliveries and %+v, want the deliveries and why nothing was read", rec.Deliveries, rec.Waiting)
	}
}

func TestWhatWaitsIsReadAtTheStartEachMinuteAndAtTheEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		from := time.Now()
		end := watchWebhookIntakes(func() webhooksWaitingReading { return webhooksWaitingReading{At: time.Now()} })
		time.Sleep(2*time.Minute + 30*time.Second)
		var at []time.Duration
		for _, r := range end().Readings {
			at = append(at, r.At.Sub(from))
		}
		if want := []time.Duration{0, time.Minute, 2 * time.Minute, 2*time.Minute + 30*time.Second}; !slices.Equal(at, want) {
			t.Errorf("in 2m30s what waits was read after %v, want after %v", at, want)
		}
	})
}

func TestTheReportGivesTheSendersCapAndWhatWaited(t *testing.T) {
	t.Parallel()
	counts := func(notDelivered uint64, unacknowledged int) webhooksWaitingConsumer {
		return webhooksWaitingConsumer{NotDelivered: &notDelivered, Unacknowledged: &unacknowledged}
	}
	var readings []webhooksWaitingReading
	for i, c := range []webhooksWaitingConsumer{counts(5, 1), counts(40, 3), counts(2, 9)} {
		readings = append(readings, webhooksWaitingReading{At: winStart.Add(time.Duration(i) * time.Minute), Consumers: map[string]webhooksWaitingConsumer{
			bus.DispatchDeliveryDurable: c, bus.DispatchJobDurable: {NotRead: "consumer not found"}}})
	}
	until := winStart.Add(150 * time.Second)
	rendered := func(w *webhooksSummary) string {
		var b strings.Builder
		renderWebhooksMarkdown(&b, "The sender", w)
		return b.String()
	}
	text := rendered(&webhooksSummary{Started: winStart, PlannedUntil: &until, Dropped: 7, MaxInFlight: 512, Waiting: &webhooksWaiting{Readings: readings}})
	for _, want := range []string{
		"It planned deliveries until 2026-12-01T12:02:30Z. It dropped 7 deliveries at its cap of 512 in flight.",
		"- `" + bus.DispatchDeliveryDurable + "`: at the start 5 not delivered and 1 unacknowledged; at the end 2 not delivered and 9 unacknowledged; " +
			"the largest: 40 not delivered at 2026-12-01T12:01:00Z and 9 unacknowledged at 2026-12-01T12:02:00Z.\n",
		"- `" + bus.DispatchJobDurable + "`: at the start not read (consumer not found); at the end not read (consumer not found); the largest: never read.\n",
		"| 2026-12-01T12:00:00Z | 5 not delivered and 1 unacknowledged | not read (consumer not found) |\n",
		"| 2026-12-01T12:01:00Z | 40 not delivered and 3 unacknowledged | not read (consumer not found) |\n",
		"| 2026-12-01T12:02:00Z | 2 not delivered and 9 unacknowledged | not read (consumer not found) |\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the report does not hold %q:\n%s", want, text)
		}
	}
	if text := rendered(&webhooksSummary{Started: winStart, Waiting: &webhooksWaiting{NotRead: webhooksNoNATS}}); !strings.Contains(text, "were not read: "+webhooksNoNATS) {
		t.Errorf("the report of a sender without -nats does not say so:\n%s", text)
	}
	if text := rendered(&webhooksSummary{Started: winStart}); strings.Contains(text, "intake") || strings.Contains(text, "planned deliveries until") || !strings.Contains(text, "at its cap of 256 in flight") {
		t.Errorf("the report of an old record says more than the record holds:\n%s", text)
	}
}
