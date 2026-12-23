// Package jsapitap records delivered JetStream API requests for tests and load harnesses.
// It observes a caller's NATS account without changing the programs that send the requests.
package jsapitap

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
)

// Unattributed is the entry for requests whose reply belongs to none of the named inbox prefixes.
const Unattributed = "unattributed"

// Recorder keeps API requests, each subject with its reply subject, by the sending program's
// inbox prefix. Pull requests are excluded because delivery counters measure them separately.
// Its methods can run concurrently. The caller owns the connection and closes it after Close.
// The record grows with the number of requests; the recorder keeps no separate request index.
// Use a connection in the same account as the programs, with permission to subscribe to $JS.API.>.
// The recorder publishes nothing: its connection's user needs no permission to publish, and a
// Flush adds no request to the server's API counts.
type Recorder struct {
	conn     *nats.Conn
	sub      *nats.Subscription
	prefixes []string
	flushing chan struct{}
	mu       sync.Mutex
	requests map[string][]Request
	closed   chan struct{}
	isClosed bool
}

// Request is one recorded API request: its subject, and the reply subject it was sent with, ""
// for a request sent with none.
type Request struct {
	Subject string
	Reply   string
}

// New subscribes before returning, so programs started afterward cannot outrun the recorder.
// A reply belongs to prefix P only when it starts with P followed by a dot.
// When prefixes overlap, the longest matching prefix owns the request.
func New(conn *nats.Conn, prefixes ...string) (*Recorder, error) {
	r := &Recorder{
		conn: conn, prefixes: slices.Clone(prefixes),
		requests: make(map[string][]Request, len(prefixes)+1),
		flushing: make(chan struct{}, 1), closed: make(chan struct{}),
	}
	for _, prefix := range prefixes {
		r.requests[prefix] = []Request{}
	}
	r.requests[Unattributed] = []Request{}
	slices.SortFunc(r.prefixes, func(a, b string) int { return len(b) - len(a) })
	sub, err := conn.Subscribe("$JS.API.>", r.record)
	if err != nil {
		return nil, err
	}
	r.sub = sub
	// The record itself is unbounded. A separate pending limit would silently omit requests.
	if err := sub.SetPendingLimits(-1, -1); err != nil {
		_ = sub.Unsubscribe()
		return nil, err
	}
	if err := conn.Flush(); err != nil {
		_ = sub.Unsubscribe()
		return nil, err
	}
	return r, nil
}

func (r *Recorder) record(msg *nats.Msg) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.isClosed {
		return
	}
	if strings.HasPrefix(msg.Subject, "$JS.API.CONSUMER.MSG.NEXT.") {
		return
	}
	owner := Unattributed
	for _, prefix := range r.prefixes {
		if strings.HasPrefix(msg.Reply, prefix) && len(msg.Reply) > len(prefix) && msg.Reply[len(prefix)] == '.' {
			owner = prefix
			break
		}
	}
	r.requests[owner] = append(r.requests[owner], Request{Subject: msg.Subject, Reply: msg.Reply})
}

// Counts returns a detached count of the requests recorded under each prefix, including zeroes.
func (r *Recorder) Counts() map[string]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	counts := make(map[string]int, len(r.requests))
	for prefix, requests := range r.requests {
		counts[prefix] = len(requests)
	}
	return counts
}

// Subjects returns a detached copy of the recorded subjects in receive order for each prefix.
func (r *Recorder) Subjects() map[string][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	subjects := make(map[string][]string, len(r.requests))
	for prefix, requests := range r.requests {
		recorded := make([]string, len(requests))
		for i, request := range requests {
			recorded[i] = request.Subject
		}
		subjects[prefix] = recorded
	}
	return subjects
}

// Requests returns a detached copy of the recorded requests, each subject with its reply subject,
// in receive order for each prefix, with the same prefixes and Unattributed entry as Subjects.
func (r *Recorder) Requests() map[string][]Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	requests := make(map[string][]Request, len(r.requests))
	for prefix, recorded := range r.requests {
		requests[prefix] = slices.Clone(recorded)
	}
	return requests
}

// Flush waits until the server has answered a ping on the recorder's connection and every
// asynchronous subscription of that connection, the recorder's among them, has handled each
// message the server sent before that answer (nats.go's FlushWithContext, then Barrier). It
// publishes nothing. On one server this records every request the server had routed to the
// recorder's connection before it read the ping, since the server sends a connection those
// messages before its answer to a later ping. A request the server has received but is still
// routing is not among them: the server hands a program's $JS.API request to JetStream and then to
// the recorder's subscription on that program's own read goroutine, so the program can hold its
// answer before the recorder's copy is queued. Flush each sender's connection after its last
// request, before Flush, to record every request it sent. A handler of another asynchronous
// subscription of the connection that does not return holds Flush until its context ends.
// In a cluster it orders only this connection's server and proves neither delivery from other
// members nor cluster-wide quiescence.
// A caller must not reconnect across the observation window.
// Flushes run one at a time; one queued behind another still ends at its own context or at Close.
func (r *Recorder) Flush(ctx context.Context) error {
	select {
	case r.flushing <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	case <-r.closed:
		return nats.ErrBadSubscription
	}
	defer func() { <-r.flushing }()
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case <-r.closed:
		return nats.ErrBadSubscription
	default:
	}
	// nats.go refuses a flush whose context reports no deadline; the view bounds nothing ctx does
	// not, and arms nothing to release.
	shown, _ := clock.WithShownDeadline(ctx)
	if err := r.conn.FlushWithContext(shown); err != nil {
		return err
	}
	handled := make(chan struct{})
	if err := r.conn.Barrier(func() { close(handled) }); err != nil {
		return err
	}
	select {
	case <-handled:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-r.closed:
		return nats.ErrBadSubscription
	}
}

// Close stops recording without closing the caller's connection. Repeated calls do nothing.
func (r *Recorder) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.isClosed {
		return nil
	}
	r.isClosed = true
	close(r.closed)
	return r.sub.Unsubscribe()
}
