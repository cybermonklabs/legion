package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsconn"
)

const (
	webhookIntakeConnectWait = 5 * time.Second
	webhookIntakeReadWait    = 10 * time.Second
	webhooksNoNATS           = "the sender was given no -nats"
)

var webhookIntakeConsumers = []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable}

type webhooksWaiting struct {
	NotRead  string                   `json:"not_read,omitempty"`
	Readings []webhooksWaitingReading `json:"readings,omitempty"`
}

type webhooksWaitingReading struct {
	At        time.Time                          `json:"at"`
	Consumers map[string]webhooksWaitingConsumer `json:"consumers"`
}

type webhooksWaitingConsumer struct {
	NotDelivered   *uint64 `json:"not_delivered,omitempty"`
	Unacknowledged *int    `json:"unacknowledged,omitempty"`
	NotRead        string  `json:"not_read,omitempty"`
}

func readWebhookIntakes(url string) webhooksWaitingReading {
	reading := webhooksWaitingReading{At: time.Now().UTC(), Consumers: map[string]webhooksWaitingConsumer{}}
	notRead := func(why string) webhooksWaitingReading {
		for _, consumer := range webhookIntakeConsumers {
			reading.Consumers[consumer] = webhooksWaitingConsumer{NotRead: why}
		}
		return reading
	}
	nc, err := nats.Connect(url, nats.Name("loadgen-webhooks"), nats.Timeout(webhookIntakeConnectWait))
	if err != nil {
		return notRead(fmt.Sprintf("nats connect: %v", natsconn.ConnectionError(err)))
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		return notRead(fmt.Sprintf("jetstream: %v", err))
	}
	ctx, stop := context.WithTimeout(context.Background(), webhookIntakeReadWait)
	defer stop()
	for _, consumer := range webhookIntakeConsumers {
		info, err := js.ConsumerInfo(bus.Stream, consumer, nats.Context(ctx))
		if err != nil {
			reading.Consumers[consumer] = webhooksWaitingConsumer{NotRead: fmt.Sprintf("consumer %s of %s: %v", consumer, bus.Stream, err)}
			continue
		}
		reading.Consumers[consumer] = webhooksWaitingConsumer{NotDelivered: &info.NumPending, Unacknowledged: &info.NumAckPending}
	}
	return reading
}

func watchWebhookIntakes(read func() webhooksWaitingReading) (end func() *webhooksWaiting) {
	ended, done := make(chan struct{}), make(chan struct{})
	waiting := &webhooksWaiting{}
	go func() {
		defer close(done)
		tick := time.NewTicker(time.Minute)
		defer tick.Stop()
		for {
			waiting.Readings = append(waiting.Readings, read())
			select {
			case <-tick.C:
			case <-ended:
				waiting.Readings = append(waiting.Readings, read())
				return
			}
		}
	}()
	return func() *webhooksWaiting {
		close(ended)
		<-done
		return waiting
	}
}

func (c webhooksWaitingConsumer) text() string {
	if c.NotDelivered == nil || c.Unacknowledged == nil {
		return "not read (" + c.NotRead + ")"
	}
	return fmt.Sprintf("%d not delivered and %d unacknowledged", *c.NotDelivered, *c.Unacknowledged)
}

func (w webhooksWaiting) largest(consumer string) string {
	var notDelivered uint64
	var unacknowledged int
	var notDeliveredAt, unacknowledgedAt time.Time
	for _, r := range w.Readings {
		c := r.Consumers[consumer]
		if c.NotDelivered == nil || c.Unacknowledged == nil {
			continue
		}
		if notDeliveredAt.IsZero() || *c.NotDelivered > notDelivered {
			notDelivered, notDeliveredAt = *c.NotDelivered, r.At
		}
		if unacknowledgedAt.IsZero() || *c.Unacknowledged > unacknowledged {
			unacknowledged, unacknowledgedAt = *c.Unacknowledged, r.At
		}
	}
	if notDeliveredAt.IsZero() {
		return "never read"
	}
	return fmt.Sprintf("%d not delivered at %s and %d unacknowledged at %s", notDelivered, notDeliveredAt.UTC().Format(time.RFC3339),
		unacknowledged, unacknowledgedAt.UTC().Format(time.RFC3339))
}

func renderWebhooksWaitingMarkdown(b *strings.Builder, w *webhooksWaiting) {
	switch {
	case w == nil:
		return
	case len(w.Readings) == 0:
		fmt.Fprintf(b, "\nThe deliveries that waited for Dispatch's intake were not read: %s.\n", w.NotRead)
		return
	}
	first, last := w.Readings[0], w.Readings[len(w.Readings)-1]
	consumers := sortedKeys(first.Consumers)
	fmt.Fprintf(b, "\nThe deliveries that waited for Dispatch's intake, on its consumers of %s, decide no line:\n\n", bus.Stream)
	header, rule := "| read at |", "| --- |"
	for _, consumer := range consumers {
		fmt.Fprintf(b, "- `%s`: at the start %s; at the end %s; the largest: %s.\n", consumer,
			first.Consumers[consumer].text(), last.Consumers[consumer].text(), w.largest(consumer))
		header += fmt.Sprintf(" %s |", consumer)
		rule += " --- |"
	}
	fmt.Fprintf(b, "\n%s\n%s\n", header, rule)
	for _, r := range w.Readings {
		fmt.Fprintf(b, "| %s |", r.At.UTC().Format(time.RFC3339))
		for _, consumer := range consumers {
			fmt.Fprintf(b, " %s |", strings.ReplaceAll(r.Consumers[consumer].text(), "|", "\\|"))
		}
		fmt.Fprintln(b)
	}
}
