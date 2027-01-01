package docstest

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roombus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// SignalRecorder is a room bus transport that keeps the signals its process publishes, in the order
// the bus sends them, and reaches no other process.
type SignalRecorder struct {
	roombus.Transport
	mu      sync.Mutex
	signals []roombus.Signal
}

func NewSignalRecorder() *SignalRecorder {
	return &SignalRecorder{Transport: roombus.None()}
}

func (r *SignalRecorder) Publish(subject string, body []byte) error {
	tokens := strings.Split(subject, ".")
	if tokens[len(tokens)-1] != string(roombus.KindSignal) {
		return nil
	}
	var signal roombus.Signal
	if err := json.Unmarshal(body, &signal); err != nil {
		return fmt.Errorf("decode the signal published on %s: %w", subject, err)
	}
	if signal.Change != roombus.ChangeIssue {
		signal.Room = tokens[len(tokens)-2]
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.signals = append(r.signals, signal)
	return nil
}

// Signals returns what the recorder holds. A shut-down document service has flushed its bus, so
// after its shutdown that is each signal it published.
func (r *SignalRecorder) Signals() []roombus.Signal {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.signals)
}

// TakeBefore waits for fence, a signal the test published through the same bus, and takes the
// signals sent before it. The bus sends in the order of publication, so a change missing from the
// answer had published nothing when the test published fence.
func (r *SignalRecorder) TakeBefore(t testing.TB, fence roombus.Signal) []roombus.Signal {
	t.Helper()
	var before []roombus.Signal
	testwait.Eventually(t, "the bus to send the test's fence for room "+fence.Room, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		at := slices.IndexFunc(r.signals, func(signal roombus.Signal) bool { return signal.Room == fence.Room })
		if at < 0 {
			return false
		}
		before = slices.Clone(r.signals[:at])
		r.signals = slices.Delete(r.signals, 0, at+1)
		return true
	})
	return before
}

// SignalWire is a room bus transport that several document services of one test share. It carries
// their signals and nothing else, and reports no connection, so a service on it sends its awareness
// on PostgreSQL and gets no answer to a question.
type SignalWire struct {
	roombus.Transport
	mu        sync.Mutex
	receivers map[*wiredReceiver]struct{}
	processes map[string]struct{}
	fences    map[string]chan struct{}
	fenced    int
}

func NewSignalWire() *SignalWire {
	return &SignalWire{
		Transport: roombus.Unreachable(),
		receivers: map[*wiredReceiver]struct{}{},
		processes: map[string]struct{}{},
		fences:    map[string]chan struct{}{},
	}
}

func (w *SignalWire) Publish(subject string, body []byte) error {
	if !ofKind(subject, roombus.KindSignal) {
		return w.Transport.Publish(subject, body)
	}
	w.mu.Lock()
	receivers := slices.Collect(maps.Keys(w.receivers))
	w.mu.Unlock()
	for _, receiver := range receivers {
		receiver.take(envoybus.RoomMessage{Subject: subject, Data: slices.Clone(body)})
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if passed := w.fences[subject]; passed != nil {
		close(passed)
		delete(w.fences, subject)
	}
	return nil
}

func (w *SignalWire) Subscribe(pattern string, bound envoybus.QueueBound, handler, dropped func(envoybus.RoomMessage)) (roombus.Subscription, error) {
	subscription, err := w.Transport.Subscribe(pattern, bound, handler, dropped)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case ofKind(pattern, roombus.KindSignal):
		receiver := &wiredReceiver{Subscription: subscription, wire: w, handler: handler}
		w.receivers[receiver] = struct{}{}
		return receiver, nil
	case ofKind(pattern, roombus.KindOwner):
		tokens := strings.Split(pattern, ".")
		w.processes[tokens[len(tokens)-2]] = struct{}{}
	}
	return subscription, nil
}

// AwaitReceiver waits until the process's bus receives on the wire. A bus subscribes to its own
// owner subject last, so by then it takes signals too.
func (w *SignalWire) AwaitReceiver(t testing.TB, process string) {
	t.Helper()
	testwait.Eventually(t, "process "+process+" to receive on the signal wire", func() bool {
		w.mu.Lock()
		defer w.mu.Unlock()
		_, receives := w.processes[process]
		return receives
	})
}

// Fence waits until every receiver has returned from each signal that bus published before the call.
func (w *SignalWire) Fence(t testing.TB, bus *roombus.Bus) {
	t.Helper()
	w.mu.Lock()
	w.fenced++
	fence := roombus.Signal{Room: fmt.Sprintf("signal-wire-fence-%d", w.fenced), Change: roombus.ChangeHead}
	subject, err := envoybus.RoomSubject(fence.Room, string(roombus.KindSignal))
	passed := make(chan struct{})
	w.fences[subject] = passed
	w.mu.Unlock()
	if err != nil {
		t.Fatalf("name the signal wire's fence: %v", err)
	}
	bus.PublishSignal(fence)
	testwait.Receive(t, "the signal wire to carry the fence behind the signals before it", passed)
}

func ofKind(subject string, kind roombus.Kind) bool {
	return strings.HasSuffix(subject, "."+string(kind))
}

type wiredReceiver struct {
	roombus.Subscription
	wire    *SignalWire
	handler func(envoybus.RoomMessage)
	mu      sync.Mutex
	closed  bool
}

func (r *wiredReceiver) take(message envoybus.RoomMessage) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.closed {
		r.handler(message)
	}
}

func (r *wiredReceiver) Close() error {
	r.wire.mu.Lock()
	delete(r.wire.receivers, r)
	r.wire.mu.Unlock()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closed = true
	return r.Subscription.Close()
}
