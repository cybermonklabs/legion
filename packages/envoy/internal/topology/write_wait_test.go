package topology_test

import (
	"context"
	"errors"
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

// droppedAnswer forwards every request to the hub through Requester. The first request whose
// subject starts with prefix and whose body holds contains, when contains is set, the hub takes and
// answers, but its answer never reaches the caller, which waits until its own context ends: from
// the caller's side, nats-server made the change and never answered it, as on the paths
// bus.SentAgain lists. Every later request passes, and sends counts the requests that matched.
type droppedAnswer struct {
	reconcile.Requester
	prefix, contains string
	sends            atomic.Int32
}

func (d *droppedAnswer) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if !strings.HasPrefix(subject, d.prefix) || !strings.Contains(string(data), d.contains) || d.sends.Add(1) > 1 {
		return d.Requester.RequestWithContext(ctx, subject, data)
	}
	if _, err := d.Requester.RequestWithContext(ctx, subject, data); err != nil {
		return nil, err
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

// Apply sends a create or an update again when the hub took it and its answer never came, and is
// answered by the second send: each row drops the answer to the first send of one write, the
// stream's create, its durable's create, the stream's update that raises its byte limit, and the
// durable's update of its ack wait. Each Apply succeeds under the test's own context, after two
// sends of that write and at least the first send's bound (WriteSendWait), and leaves the declared
// store. Sent once and waited on for as long as its context lasts, the write would hold Apply to
// the test binary's deadline, as envoy-infra topology apply's create of ENVOY_CI_REVISIONS held
// //packages/envoy/infra/topology:topology_test for 27 minutes.
func TestApplySendsAgainAWriteWhoseAnswerTheHubDropped(t *testing.T) {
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
			dropped := &droppedAnswer{Requester: h.api, prefix: tc.prefix, contains: tc.contains}
			h.api = dropped
			began := time.Now()
			changes, err := h.apply(t, stores)
			elapsed := time.Since(began)
			if err != nil {
				t.Fatalf("Apply with the first %s's answer dropped returned %v (changes %v), want the second send answered", tc.name, err, changes)
			}
			if dropped.sends.Load() != 2 || elapsed < reconcile.WriteSendWait {
				t.Fatalf("Apply sent the %s %d times and took %s, want 2 sends, the first waited for %s", tc.name, dropped.sends.Load(), elapsed, reconcile.WriteSendWait)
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
}

// A create the hub refuses is sent once and ends Apply with the hub's refusal: the stream's create
// draws "subjects overlap with an existing stream" from a hub where another stream already takes
// the row's subjects. The refusal is an answer, so no send waits for its bound (WriteSendWait).
func TestApplySendsARefusedCreateOnce(t *testing.T) {
	t.Parallel()
	row := revisionsRow(t)
	h := startHub(t)
	overlap := row.Config()
	overlap.Name = "OVERLAP_" + row.Name()
	h.cluster.CreateStream(t, overlap)
	counted := &droppedAnswer{Requester: h.api, prefix: "$JS.API.STREAM.CREATE." + row.Name()}
	counted.sends.Store(1) // every send passes; sends counts the creates from 1
	began := time.Now()
	changes, err := reconcile.Apply(testwait.Context(t), counted, []topology.Store{row}, reconcile.FixedNames)
	elapsed := time.Since(began)
	var refusal *reconcile.APIError
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), "overlap") || !strings.Contains(err.Error(), row.Name()) || len(changes) > 0 {
		t.Fatalf("Apply on a hub whose %s takes the row's subjects returned %v and changes %v, want the hub's refusal of the create naming %s and no change", overlap.Name, err, changes, row.Name())
	}
	if sent := counted.sends.Load() - 1; sent != 1 || elapsed >= reconcile.WriteSendWait {
		t.Fatalf("Apply sent the refused create %d times and took %s, want one send answered before its %s bound", sent, elapsed, reconcile.WriteSendWait)
	}
}
