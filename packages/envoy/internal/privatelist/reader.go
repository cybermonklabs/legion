package privatelist

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/visible"
)

const (
	countsFor  = 60 * time.Second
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
// whole list, ErrUnsynced or ErrProvenance for a partial one, and another error for none. One error holds all faults that
// the reading found, and the key of each. stored may be nil. It hears each entry of the list, synced and deletes among
// them, once for each stream number and stored time, also where the list does not count. Its Header is the stored header
// block, byte for byte. A reading waits for both, and no two calls of them overlap.
func New(conn *nats.Conn, c clock.Clock, ended func(error), stored func(bus.StreamValue)) *Reader {
	if stored == nil {
		stored = func(bus.StreamValue) {}
	}
	return &Reader{
		conn: conn, clock: c, ended: ended, stored: stored, told: map[string]version{}, next: make(chan struct{}),
		questions: bus.JetStreamAPI{Requests: confirmed{conn}},
		values:    bus.JetStreamAPI{Requests: limited{confirmed{conn}, answerWait}},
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

// Now returns the list that counts at this moment. It never waits. Each key is a private project, whatever its value says.
// The list is unread while it is behind a change that the leader has shown, and once the last question that the leader
// answered went out more than 60 seconds ago. It goes by the larger age of two clocks: the monotonic one stands still while
// the machine sleeps, and the wall clock can be set back. All who judge by the list share it, so nobody may change it.
//
// A list that was never written is a partial one here, since a store that was restored empty looks the same.
func (r *Reader) Now() visible.PrivateList { return unfinished(r.NowOrAbsent()) }

// NowOrAbsent is Now, but tells a list that was never written from one that is not finished.
func (r *Reader) NowOrAbsent() visible.PrivateList {
	connection, now := r.connection(), r.clock.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.counting(connection, now)
}

// Await is Now, but waits, until ctx ends, for the first reading of this connection to end, or for NATS to deny its
// question.
func (r *Reader) Await(ctx context.Context) visible.PrivateList {
	for {
		connection, now := r.connection(), r.clock.Now()
		r.mu.Lock()
		list, read, next := r.counting(connection, now), r.last.connection == connection, r.next
		r.mu.Unlock()
		if read {
			return unfinished(list)
		}
		select {
		case <-next:
		case <-ctx.Done():
			return visible.PrivateList{}
		}
	}
}

func unfinished(list visible.PrivateList) visible.PrivateList {
	if list.State == visible.ListAbsent {
		list.State = visible.ListPartial
	}
	return list
}

func (r *Reader) connection() uint64 { return r.conn.Stats().Reconnects + 1 }

func (r *Reader) counting(connection uint64, now time.Time) visible.PrivateList {
	if r.last.connection != connection || r.last.version != r.shown.version || ranOut(r.shown.asked, now) {
		return visible.PrivateList{}
	}
	return r.last.PrivateList
}

func ranOut(asked, now time.Time) bool {
	return max(now.Sub(asked), now.Round(0).Sub(asked.Round(0))) > countsFor
}

func (r *Reader) ask(ctx context.Context, asked time.Time) {
	info, err := bus.ReadStreamInfo(ctx, fromLeader(r.questions), stream)
	switch {
	case errors.Is(err, jetstream.ErrStreamNotFound), errors.Is(err, bus.ErrNoStreamID):
		r.answered(version{}, asked)
	case errors.Is(err, bus.ErrPublishDenied):
		r.denied()
	case err == nil && r.answered(versionOf(info), asked):
		r.readWhole(ctx)
	}
}

func (r *Reader) denied() {
	connection := r.connection()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last.connection != connection {
		r.ends(outcome{connection: connection})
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
	case r.shown.asked.After(asked) && (at.store != r.shown.store || at.last == r.shown.last):
		return false
	}
	r.shown = shown{connection, at, asked}
	return true
}

func (r *Reader) readWhole(ctx context.Context) {
	began := r.connection()
	got, err := read(ctx, fromLeader(r.values), r.clock.Now, r.tell)
	r.ended(err)
	connection, now := r.connection(), r.clock.Now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if began == connection && got.version != (version{}) {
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
	if at := (version{store, value.Seq, value.StoredAt.UTC()}); r.told[value.Subject] != at {
		r.told[value.Subject] = at
		r.stored(value)
	}
}

func fromLeader(api bus.JetStreamAPI) bus.JetStreamAPI {
	api.Requests = askedAgain{api.Requests, new(bus.LeaderAsks)}
	return api
}

type askedAgain struct {
	bus.Requester
	asks *bus.LeaderAsks
}

func (a askedAgain) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	family := "STREAM.MSG.GET"
	if strings.HasPrefix(subject, jetstream.DefaultAPIPrefix+"STREAM.INFO.") {
		family = "STREAM.INFO"
	}
	return a.asks.Request(ctx, family, func(ctx context.Context) (*nats.Msg, error) {
		return a.Requester.RequestWithContext(ctx, subject, body)
	})
}

type limited struct {
	bus.Requester
	wait time.Duration
}

func (l limited) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	ctx, cancel := context.WithTimeout(ctx, l.wait)
	defer cancel()
	return l.Requester.RequestWithContext(ctx, subject, body)
}

type confirmed struct{ *nats.Conn }

func (c confirmed) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	return bus.RequestConfirmedOnConn(ctx, c.Conn, subject, body)
}
