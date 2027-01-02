package main

import (
	"context"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

type backlogReading struct {
	At             time.Time `json:"at"`
	Undelivered    int64     `json:"undelivered"`
	Unacknowledged int64     `json:"unacknowledged"`
}

func (r backlogReading) owed() int64 { return r.Undelivered + r.Unacknowledged }

// consumerBacklog is what one consumer of Dispatch on the bus had not yet taken, from the window's
// start to its end. Each of its Readings is the seconds since the window's start, the messages not
// delivered and the messages delivered and not acknowledged.
type consumerBacklog struct {
	Stream      string          `json:"stream"`
	Consumer    string          `json:"consumer"`
	Start       *backlogReading `json:"start"`
	End         *backlogReading `json:"end"`
	Largest     *backlogReading `json:"largest"`
	FailedReads int             `json:"failed_reads"`
	Error       string          `json:"error,omitempty"`
	Readings    [][3]int64      `json:"readings"`
}

func windowConsumers() []backgroundConsumer {
	return slices.Concat(boundConsumers(delivery.IntakeDuties()), boundConsumers(legion.Duties()))
}

type backlogWatch struct {
	mu         sync.Mutex
	start, end map[string]backlogReading
	readings   map[string][]backlogReading
	failed     map[string]int
	why        map[string]string
}

func newBacklogWatch() *backlogWatch {
	return &backlogWatch{start: map[string]backlogReading{}, end: map[string]backlogReading{}, readings: map[string][]backlogReading{},
		failed: map[string]int{}, why: map[string]string{}}
}

func (w *backlogWatch) read(ctx context.Context, spy *pullSpy, edge map[string]backlogReading) {
	if spy == nil {
		return
	}
	for _, c := range windowConsumers() {
		at := time.Now().UTC()
		info, err := spy.consumer(ctx, c)
		w.mu.Lock()
		switch {
		case err == nil:
			r := backlogReading{At: at, Undelivered: int64(info.NumPending), Unacknowledged: int64(info.NumAckPending)}
			w.readings[c.durable] = append(w.readings[c.durable], r)
			if edge != nil {
				edge[c.durable] = r
			}
		case ctx.Err() == nil:
			w.failed[c.durable]++
			w.why[c.durable] = err.Error()
		}
		w.mu.Unlock()
	}
}

func (p *pullSpy) consumer(ctx context.Context, c backgroundConsumer) (*nats.ConsumerInfo, error) {
	js, err := p.nc.JetStream()
	if err != nil {
		return nil, err
	}
	read, done := context.WithTimeout(ctx, sampleInterval)
	defer done()
	return js.ConsumerInfo(c.stream, c.durable, nats.Context(read))
}

func (w *backlogWatch) summary(from, to time.Time, lg *log.Logger) []consumerBacklog {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []consumerBacklog
	for _, c := range windowConsumers() {
		b := consumerBacklog{Stream: c.stream, Consumer: c.durable, FailedReads: w.failed[c.durable], Error: w.why[c.durable], Readings: [][3]int64{}}
		if r, ok := w.start[c.durable]; ok {
			b.Start = &r
		}
		if r, ok := w.end[c.durable]; ok {
			b.End = &r
			if r.At.After(to) {
				to = r.At
			}
		}
		readings := slices.SortedFunc(slices.Values(w.readings[c.durable]), func(a, b backlogReading) int { return a.At.Compare(b.At) })
		for _, r := range readings {
			if r.At.Before(from) || r.At.After(to) {
				continue
			}
			b.Readings = append(b.Readings, [3]int64{int64(r.At.Sub(from).Round(time.Second).Seconds()), r.Undelivered, r.Unacknowledged})
			if b.Largest == nil || r.owed() > b.Largest.owed() {
				b.Largest = &r
			}
		}
		if b.Start != nil && b.End != nil && b.Largest != nil {
			lg.Printf("consumer %s of %s had not yet taken %d messages at the window's start, %d at its end and %d at the most, over %d readings (%d failed)",
				c.durable, c.stream, b.Start.owed(), b.End.owed(), b.Largest.owed(), len(b.Readings), b.FailedReads)
		} else {
			lg.Printf("consumer %s of %s was not read at both edges of the window: %s", c.durable, c.stream, b.Error)
		}
		out = append(out, b)
	}
	return out
}
