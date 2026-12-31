// Package roombus is what Dispatch's processes say to each other about document rooms: the messages,
// the bound of each queue that holds them, and the questions that one process asks another. Every
// message but a query and its answer is a hint about stored state, so a lost one costs a reread and
// never an edit.
package roombus

import (
	"cmp"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"sync"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	sendsCounter = "envoy_dispatch_room_bus_sends_total"
	dropsCounter = "envoy_dispatch_room_bus_drops_total"
	resultSent   = "sent"
	resultFailed = "failed"

	issuesToken = "issues"
)

var sendBound = envoybus.QueueBound{Messages: 1024, Bytes: 16 << 20}

// Options is what a Bus takes beside its transport. Each may be left zero.
type Options struct {
	Faults  *Faults
	Metrics *metrics.Registry
	Logger  *slog.Logger
	Clock   clock.Clock
}

// Bus is one process's place on the room bus. Its Publish methods only add to a queue that one
// goroutine empties: a write to a frozen NATS socket holds the connection's lock, which even
// Transport.MaxPayload waits for, and no save may wait for the bus.
type Bus struct {
	transport    Transport
	process      string
	faults       *Faults
	logger       *slog.Logger
	clock        clock.Clock
	sends, drops *metrics.Counter

	mu      sync.Mutex
	queue   []outgoing
	bytes   int
	sending chan struct{}
	flushed bool
}

type outgoing struct {
	kind        Kind
	subject     string
	body, alone []byte
}

func (o outgoing) size() int { return len(o.body) + len(o.alone) }

// New makes the bus of the process with that id. It starts nothing: Run receives, and the first
// message published starts the sending.
func New(t Transport, process string, options Options) *Bus {
	b := &Bus{
		transport: t,
		process:   process,
		faults:    options.Faults,
		logger:    cmp.Or(options.Logger, slog.Default()),
		clock:     options.Clock,
	}
	if b.clock == nil {
		b.clock = clock.Real()
	}
	if options.Metrics != nil {
		b.sends = options.Metrics.NewCounter(sendsCounter,
			"Messages this process's room bus took off its sending queue, by kind: sent, or failed, which a lost connection makes them")
		b.drops = options.Metrics.NewCounter(dropsCounter,
			"Room messages this process dropped, by kind: past a bound of its sending queue or of a subscription, or not sealed by a Dispatch process")
		for _, kind := range publishedKinds {
			b.sends.Declare([2]string{"kind", string(kind)}, [2]string{"result", resultSent})
			b.sends.Declare([2]string{"kind", string(kind)}, [2]string{"result", resultFailed})
		}
		for _, kind := range everyKind {
			b.drops.Declare([2]string{"kind", string(kind)})
		}
	}
	b.faults.attach(b)
	return b
}

// PublishRelay announces a committed append. The other processes get the head alone when its rows
// pass what one message holds.
func (b *Bus) PublishRelay(relay Relay) {
	relay.Sender = b.process
	alone := relay
	alone.First, alone.Updates = 0, nil
	b.publish(KindRelay, relay.Room, relay, alone)
}

// PublishSignal announces a committed change of stored state.
func (b *Bus) PublishSignal(signal Signal) {
	signal.Sender = b.process
	document := signal.Room
	if signal.Change == ChangeIssue {
		document = issuesToken
	}
	b.publish(KindSignal, document, signal, nil)
}

// PublishAwareness sends body, a JSON object that holds this process's id under the key "s".
func (b *Bus) PublishAwareness(room string, body []byte) {
	b.publish(KindAwareness, room, json.RawMessage(body), nil)
}

func (b *Bus) publish(kind Kind, document string, message, alone any) {
	encoded := outgoing{kind: kind}
	var err error
	if encoded.subject, err = envoybus.RoomSubject(document, string(kind)); err == nil {
		encoded.body, err = json.Marshal(message)
	}
	if err == nil && alone != nil {
		encoded.alone, err = json.Marshal(alone)
	}
	if err != nil {
		b.logger.Error("dispatch: encode a room bus message; it is not sent", "kind", kind, "document", document, "error", err)
		return
	}
	if alone != nil && encoded.size() > sendBound.Bytes {
		encoded.body = encoded.alone
	}

	b.mu.Lock()
	defer b.mu.Unlock()
	if b.flushed || len(b.queue) == sendBound.Messages || encoded.size() > sendBound.Bytes-b.bytes {
		b.countDrops(kind, 1)
		return
	}
	b.queue = append(b.queue, encoded)
	b.bytes += encoded.size()
	b.startSendingLocked()
}

func (b *Bus) startSendingLocked() {
	if b.sending == nil && b.nextLocked() >= 0 {
		b.sending = make(chan struct{})
		go b.send()
	}
}

func (b *Bus) nextLocked() int {
	return slices.IndexFunc(b.queue, func(o outgoing) bool { return !b.faults.holds(o.kind) })
}

func (b *Bus) send() {
	for {
		b.mu.Lock()
		next := b.nextLocked()
		if next < 0 {
			close(b.sending)
			b.sending = nil
			b.mu.Unlock()
			return
		}
		message := b.queue[next]
		copy(b.queue[1:next+1], b.queue[:next])
		b.queue[0] = outgoing{}
		b.queue = b.queue[1:]
		b.bytes -= message.size()
		b.mu.Unlock()
		b.sendOne(message)
	}
}

func (b *Bus) sendOne(message outgoing) {
	if b.faults.dropsSent(message.kind) {
		return
	}
	body := message.body
	if message.alone != nil && int64(len(body)) > b.transport.MaxPayload() {
		body = message.alone
	}
	result := resultSent
	if err := b.transport.Publish(message.subject, body); err != nil {
		result = resultFailed
		b.logger.Debug("dispatch: send a room bus message; the other processes reread the stored state", "kind", message.kind, "error", err)
	}
	b.sends.Inc([2]string{"kind", string(message.kind)}, [2]string{"result", result})
}

func (b *Bus) countDrops(kind Kind, n uint64) {
	b.drops.Add(int64(n), [2]string{"kind", string(kind)})
}

// Connected reports whether this process has its connection to the bus. It never waits.
func (b *Bus) Connected() bool { return b.transport.Connected() }

// Alone reports that the deployment has no bus, so this process has no other to ask.
func (b *Bus) Alone() bool { return b.transport.Alone() }

// ConnectionChanged reports changes in this process's connection to the bus.
func (b *Bus) ConnectionChanged() <-chan struct{} { return b.transport.ConnectionChanged() }

// Flush sends what is queued, until ctx ends, and drops what is left and all that is published
// after. Close the transport's connection only once it has returned.
func (b *Bus) Flush(ctx context.Context) {
	b.mu.Lock()
	b.flushed = true
	sending := b.sending
	b.mu.Unlock()
	if sending != nil {
		select {
		case <-sending:
		case <-ctx.Done():
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, message := range b.queue {
		b.countDrops(message.kind, 1)
	}
	b.queue, b.bytes = nil, 0
}

// Snapshot is what a Bus held at one instant: the messages not yet taken off its queue, their bytes
// as the queue's bound counts them, whether a send ran, and whether Flush had run.
type Snapshot struct {
	Queue   []Queued
	Bytes   int
	Sending bool
	Flushed bool
}

// Queued is one message of a Bus's queue, as it goes to the transport.
type Queued struct {
	Kind        Kind
	Subject     string
	Body, Alone []byte
}

// Snapshot copies what b holds, under b's lock, for a reader that compares two processes. It changes
// nothing.
func (b *Bus) Snapshot() Snapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	held := Snapshot{Bytes: b.bytes, Sending: b.sending != nil, Flushed: b.flushed}
	for _, message := range b.queue {
		held.Queue = append(held.Queue, Queued{Kind: message.kind, Subject: message.subject, Body: slices.Clone(message.body), Alone: slices.Clone(message.alone)})
	}
	return held
}

// Idle answers a channel that is closed once b runs no send: at once where it runs none. It changes
// nothing; a publish after it closes may start another send.
func (b *Bus) Idle() <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sending != nil {
		return b.sending
	}
	return closedIdle
}

var closedIdle = func() chan struct{} {
	idle := make(chan struct{})
	close(idle)
	return idle
}()

func signal(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
