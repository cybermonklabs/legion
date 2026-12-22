package topology_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// lateAnswer is a second past the bound of each of Apply's reads (requestTimeout), so a write
// bounded as a read fails on it.
const lateAnswer = reconcile.RequestTimeout + time.Second

// lateAnswers forwards every request to the hub through Requester. A request whose subject starts
// with prefix and whose body holds contains, when contains is set, the hub answers at once, but its
// answer reaches the caller only delay later, or not at all when ctx ends first: from the caller's
// side, the server answered that write late, with the store already made or changed.
type lateAnswers struct {
	reconcile.Requester
	prefix, contains string
	delay            time.Duration
	held             atomic.Int32
}

func (l *lateAnswers) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if !strings.HasPrefix(subject, l.prefix) || !strings.Contains(string(data), l.contains) {
		return l.Requester.RequestWithContext(ctx, subject, data)
	}
	l.held.Add(1)
	msg, err := l.Requester.RequestWithContext(ctx, subject, data)
	if err != nil {
		return nil, err
	}
	timer := time.NewTimer(l.delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		return msg, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Apply waits for the answer to each create and update as long as its context lasts, past the
// bound of its reads (requestTimeout). Each row holds one write's answer for lateAnswer: the
// stream's create, its durable's create, the stream's update that raises its byte limit, and the
// durable's update of its ack wait. Each Apply succeeds, waited at least lateAnswer, and leaves the
// declared store. A create whose answer never comes ends at the context's 2-second deadline,
// naming the stream.
func TestApplyWaitsForAWriteAnsweredAfterTheReadBound(t *testing.T) {
	t.Parallel()
	row := revisionsRow(t)
	stores := []topology.Store{row}
	for _, tc := range []struct {
		name, prefix, contains string
		prepare                func(t *testing.T, h *hub)
	}{
		{name: "stream create", prefix: "$JS.API.STREAM.CREATE." + row.Name()},
		{name: "durable create", prefix: "$JS.API.CONSUMER.CREATE." + row.Name() + ".", contains: `"action":"create"`},
		{name: "stream update", prefix: "$JS.API.STREAM.UPDATE." + row.Name(), prepare: func(t *testing.T, h *hub) {
			h.applied(t, stores)
			h.updateStream(t, row.Name(), func(c *nats.StreamConfig) { c.MaxBytes = row.Config().MaxBytes / 2 })
		}},
		{name: "durable update", prefix: "$JS.API.CONSUMER.CREATE." + row.Name() + ".", contains: `"action":"update"`, prepare: func(t *testing.T, h *hub) {
			h.durableMade(t, func(c *nats.ConsumerConfig) { c.AckWait = time.Minute })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			if tc.prepare != nil {
				tc.prepare(t, h)
			}
			late := &lateAnswers{Requester: h.api, prefix: tc.prefix, contains: tc.contains, delay: lateAnswer}
			h.api = late
			began := time.Now()
			changes, err := h.apply(t, stores)
			elapsed := time.Since(began)
			if err != nil {
				t.Fatalf("Apply with the %s answered after %s returned %v (changes %v), want it to wait for the answer", tc.name, lateAnswer, err, changes)
			}
			if late.held.Load() != 1 || elapsed < lateAnswer {
				t.Fatalf("Apply held %d answers and took %s, want the one %s answer held for %s", late.held.Load(), elapsed, tc.name, lateAnswer)
			}
			if len(changes) == 0 {
				t.Fatalf("Apply returned no change, want the %s it made", tc.name)
			}
			h.settle(t, stores)
			if differences := h.check(t, stores); len(differences) > 0 {
				t.Fatalf("after Apply Check returned %v, want the declared %s", differences, row.Name())
			}
		})
	}
	t.Run("a create never answered", func(t *testing.T) {
		t.Parallel()
		h := startHub(t)
		late := &lateAnswers{Requester: h.api, prefix: "$JS.API.STREAM.CREATE." + row.Name(), delay: time.Hour}
		const deadline = 2 * time.Second
		ctx, cancel := context.WithTimeout(testwait.Context(t), deadline)
		defer cancel()
		began := time.Now()
		changes, err := reconcile.Apply(ctx, late, stores, reconcile.FixedNames)
		elapsed := time.Since(began)
		if late.held.Load() != 1 || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), row.Name()) || len(changes) > 0 {
			t.Fatalf("Apply held %d answers and returned %v and changes %v, want the create's answer held and the context's deadline naming %s and no change", late.held.Load(), err, changes, row.Name())
		}
		if elapsed < deadline || elapsed > deadline+lateAnswer {
			t.Fatalf("Apply with the create never answered ended after %s, want its context's %s deadline", elapsed, deadline)
		}
	})
}

// leaderlessAnswers forwards every request to the hub through Requester, and answers a request
// whose subject starts with prefix and whose body holds contains, when contains is set, with
// nats-server's "temporarily unavailable" answer after the hub has taken it, as a member that knows
// no leader answers a write that the leader chosen next then makes.
type leaderlessAnswers struct {
	reconcile.Requester
	prefix, contains string
}

func (l *leaderlessAnswers) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	msg, err := l.Requester.RequestWithContext(ctx, subject, data)
	if err != nil || !strings.HasPrefix(subject, l.prefix) || !strings.Contains(string(data), l.contains) {
		return msg, err
	}
	return &nats.Msg{Subject: subject, Data: []byte(`{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)}, nil
}

// A create or an update the hub answers "temporarily unavailable" ends Apply with an
// UnansweredWrite that carries the changes the write would have made, the stream's, its durable's
// or the update's own, which an Apply on a twin hub with no such answer reports, beside the changes
// made before it.
func TestApplyNamesTheChangeOfAWriteAnsweredTemporarilyUnavailable(t *testing.T) {
	t.Parallel()
	row := revisionsRow(t)
	stores := []topology.Store{row}
	stream, durable := reconcile.Change{Stream: row.Name()}, reconcile.Change{Stream: row.Name(), Consumer: topology.DispatchCIRevisionsDurable}
	for _, tc := range []struct {
		name, prefix, contains string
		made, carried          []reconcile.Change
		prepare                func(t *testing.T, h *hub)
	}{
		{name: "stream create", prefix: "$JS.API.STREAM.CREATE." + row.Name(), carried: []reconcile.Change{stream}},
		{name: "durable create", prefix: "$JS.API.CONSUMER.CREATE." + row.Name() + ".", contains: `"action":"create"`, made: []reconcile.Change{stream}, carried: []reconcile.Change{durable}},
		{name: "stream update", prefix: "$JS.API.STREAM.UPDATE." + row.Name(), prepare: func(t *testing.T, h *hub) {
			h.applied(t, stores)
			h.updateStream(t, row.Name(), func(c *nats.StreamConfig) { c.MaxBytes = row.Config().MaxBytes / 2 })
		}},
		{name: "durable create on a held stream", prefix: "$JS.API.CONSUMER.CREATE." + row.Name() + ".", contains: `"action":"create"`, prepare: func(t *testing.T, h *hub) {
			if _, err := h.applyIn(t, stores, reconcile.FreshNames); err != nil {
				t.Fatalf("Apply in the fresh mode returned %v, want the stream without its durable", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			carried := tc.carried
			if tc.prepare != nil {
				twin := startHub(t)
				tc.prepare(t, twin)
				changes, err := twin.apply(t, stores)
				if err != nil || len(changes) == 0 {
					t.Fatalf("Apply on the twin hub returned %v and changes %v, want the update's changes", err, changes)
				}
				carried = changes
			}
			h := startHub(t)
			if tc.prepare != nil {
				tc.prepare(t, h)
			}
			h.api = &leaderlessAnswers{Requester: h.api, prefix: tc.prefix, contains: tc.contains}
			changes, err := h.apply(t, stores)
			var write *reconcile.UnansweredWrite
			if !errors.As(err, &write) || !reconcile.IsMomentary(err) {
				t.Fatalf("Apply with the %s answered temporarily unavailable returned %v, want an UnansweredWrite", tc.name, err)
			}
			if !slices.Equal(write.Changes, carried) || !slices.Equal(changes, tc.made) {
				t.Fatalf("Apply returned changes %v and an UnansweredWrite carrying %v, want %v and %v", changes, write.Changes, tc.made, carried)
			}
		})
	}
}

// deadlineAnswers answers a request whose subject starts with prefix with context.DeadlineExceeded
// at once, as a transport could, while no context has ended.
type deadlineAnswers struct {
	reconcile.Requester
	prefix string
}

func (d *deadlineAnswers) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if strings.HasPrefix(subject, d.prefix) {
		return nil, context.DeadlineExceeded
	}
	return d.Requester.RequestWithContext(ctx, subject, data)
}

// A read no member answers ends at its own bound (requestTimeout) as an UnansweredRead, which is
// momentary, while the caller's context lasts; a read the caller's deadline ends first, and a
// deadline error the read's bound did not cause, are neither.
func TestApplyTellsAReadItsBoundEndedFromOneTheCallerEnded(t *testing.T) {
	t.Parallel()
	row := revisionsRow(t)
	info := "$JS.API.STREAM.INFO." + row.Name()
	for _, tc := range []struct {
		name       string
		deadline   time.Duration
		requester  func(h *hub) reconcile.Requester
		unanswered bool
	}{
		{name: "the read's own bound", unanswered: true, requester: func(h *hub) reconcile.Requester {
			return &lateAnswers{Requester: h.api, prefix: info, delay: time.Hour}
		}},
		{name: "the caller's deadline", deadline: time.Second, requester: func(h *hub) reconcile.Requester {
			return &lateAnswers{Requester: h.api, prefix: info, delay: time.Hour}
		}},
		{name: "a deadline error the bound did not cause", requester: func(h *hub) reconcile.Requester {
			return &deadlineAnswers{Requester: h.api, prefix: info}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			ctx := testwait.Context(t)
			if tc.deadline > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.deadline)
				defer cancel()
			}
			began := time.Now()
			_, err := reconcile.Apply(ctx, tc.requester(h), []topology.Store{row}, reconcile.FixedNames)
			elapsed := time.Since(began)
			var read *reconcile.UnansweredRead
			if errors.As(err, &read) != tc.unanswered || reconcile.IsMomentary(err) != tc.unanswered || !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Apply whose read ended by %s returned %v, want an UnansweredRead and a momentary error: %t", tc.name, err, tc.unanswered)
			}
			if tc.unanswered && elapsed < reconcile.RequestTimeout {
				t.Fatalf("Apply's unanswered read ended after %s, before its bound of %s", elapsed, reconcile.RequestTimeout)
			}
		})
	}
}
