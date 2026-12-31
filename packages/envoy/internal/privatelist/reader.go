package privatelist

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

// CountsFor is how long a reading counts after the sending of the last question that the leader answered. Its age is the
// larger one by two clocks: the monotonic one stands still while the machine sleeps, and the wall clock can be set back.
const CountsFor = 60 * time.Second

const (
	askEvery   = time.Second
	answerWait = 2 * time.Second
)

// Reader keeps the list of private projects of one connection in memory. A lost and restored connection has no list until
// it has read the whole one again.
type Reader struct {
	conn      *nats.Conn
	clock     clock.Clock
	questions bus.JetStreamAPI
	values    bus.JetStreamAPI
	ended     func(error)
	stored    func(bus.StreamValue)
	told      map[string]version

	mu      sync.Mutex
	shown   shown
	last    outcome
	reading bool
	next    chan struct{}
}

type shown struct {
	connection uint64
	version
	asked time.Time
}

type outcome struct {
	connection uint64
	reading
}

// New makes a Reader that has no list until Run runs. ended hears how each reading of the whole list ended: nil for a
// whole list, ErrUnsynced or ErrProvenance for a partial one, and another error for none. stored may be nil. It hears each
// entry of the list, synced and deletes among them, once for each stream number, also where the list does not count. Its
// Header is the stored header block, byte for byte. A reading waits for both, and no two calls of them overlap.
func New(conn *nats.Conn, c clock.Clock, ended func(error), stored func(bus.StreamValue)) *Reader {
	if stored == nil {
		stored = func(bus.StreamValue) {}
	}
	return &Reader{
		conn: conn, clock: c, ended: ended, stored: stored, told: map[string]version{}, next: make(chan struct{}),
		questions: bus.JetStreamAPI{Requests: requests{conn, bus.RequestTimeout}},
		values:    bus.JetStreamAPI{Requests: requests{conn, answerWait}},
	}
}

// Run asks the leader for the state of the list every second until ctx ends, also while an earlier question is open. An
// answer that shows a change leads to a reading of the whole list. After Run the list is unread. Run it once.
func (r *Reader) Run(ctx context.Context) {
	var open sync.WaitGroup
	defer func() {
		open.Wait()
		r.mu.Lock()
		defer r.mu.Unlock()
		r.shown = shown{}
	}()
	for {
		asked := r.clock.Now()
		open.Go(func() { r.ask(ctx, asked) })
		if r.clock.Sleep(ctx, askEvery) != nil {
			return
		}
	}
}

// Now returns the list that counts at this moment. It never waits. A list whose reading is older than CountsFor, or older
// than a change that the leader has shown, is unread.
func (r *Reader) Now() List {
	connection, now := r.connection(), r.clock.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counting(connection, now)
}

// Await is Now, but waits, until ctx ends, for the first reading of this connection to end.
func (r *Reader) Await(ctx context.Context) List {
	for {
		connection, now := r.connection(), r.clock.Now()
		r.mu.Lock()
		list, read, next := r.counting(connection, now), r.last.connection == connection, r.next
		r.mu.Unlock()
		if read {
			return list
		}
		select {
		case <-next:
		case <-ctx.Done():
			return List{}
		}
	}
}

func (r *Reader) connection() uint64 { return r.conn.Stats().Reconnects + 1 }

func (r *Reader) counting(connection uint64, now time.Time) List {
	if r.last.connection != connection || r.last.version != r.shown.version || ranOut(r.shown.asked, now) {
		return List{}
	}
	return r.last.List
}

func ranOut(asked, now time.Time) bool {
	return max(now.Sub(asked), now.Round(0).Sub(asked.Round(0))) > CountsFor
}

func (r *Reader) ask(ctx context.Context, asked time.Time) {
	info, err := bus.ReadStreamInfo(ctx, r.questions, stream)
	switch {
	case errors.Is(err, jetstream.ErrStreamNotFound), errors.Is(err, bus.ErrStreamUnnamed):
		r.answered(version{}, asked)
	case err == nil && r.answered(version{info.ID, info.State.LastSeq}, asked):
		r.readWhole(ctx)
	}
}

func (r *Reader) answered(at version, asked time.Time) (read bool) {
	connection, now := r.connection(), r.clock.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case !r.shows(connection, at, asked, now):
		return false
	case at == version{}:
		r.ends(outcome{connection: connection})
		return false
	case r.reading, r.last.connection == connection && r.last.version == at:
		return false
	}
	r.reading = true
	return true
}

func (r *Reader) shows(connection uint64, at version, asked, now time.Time) bool {
	counts := r.shown.connection == connection && !ranOut(r.shown.asked, now)
	switch {
	case !counts:
		r.last = outcome{connection: r.last.connection}
	case at.store == r.shown.store && at.last < r.shown.last:
		return false
	case at == r.shown.version && r.shown.asked.After(asked):
		asked = r.shown.asked
	}
	r.shown = shown{connection, at, asked}
	return true
}

func (r *Reader) readWhole(ctx context.Context) {
	began := r.connection()
	got, err := read(ctx, r.values, r.clock.Now, r.tell)
	r.ended(err)
	connection, now := r.connection(), r.clock.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	outdated := got.store != r.shown.store && r.shown.asked.After(got.asked)
	if began == connection && got.version != (version{}) && !outdated {
		r.shows(connection, got.version, got.asked, now)
	}
	r.reading = false
	r.ends(outcome{began, got})
}

func (r *Reader) ends(last outcome) {
	r.last = last
	close(r.next)
	r.next = make(chan struct{})
}

func (r *Reader) tell(store string, value bus.StreamValue) {
	if at := (version{store, value.Seq}); r.told[value.Subject] != at {
		r.told[value.Subject] = at
		r.stored(value)
	}
}

type requests struct {
	conn *nats.Conn
	wait time.Duration
}

func (r requests) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	ctx, cancel := context.WithTimeout(ctx, r.wait)
	defer cancel()
	return bus.RequestConfirmedOnConn(ctx, r.conn, subject, body)
}
