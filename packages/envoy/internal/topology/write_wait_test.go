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

// lateAnswer is 6 seconds, past the 5 seconds that bound each of Apply's reads (requestTimeout):
// a three-copy group whose first vote is lost elects 4 to 9 seconds later, and nats-server
// answers the store's create or update only then.
const lateAnswer = 6 * time.Second

// lateAnswers forwards every request to the hub through Requester. A request whose subject starts
// with prefix and whose body holds want, when want is set, the hub answers at once, but its answer
// reaches the caller only delay later, or not at all when ctx ends first: from the caller's side,
// the server answered that write late, with the store already made or changed.
type lateAnswers struct {
	reconcile.Requester
	prefix, want string
	delay        time.Duration
	held         atomic.Int32
}

func (l *lateAnswers) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if !strings.HasPrefix(subject, l.prefix) || !strings.Contains(string(data), l.want) {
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
// 5-second bound of its reads, because nats-server answers the write of a three-copy store only
// once the store's group has a leader. Each row holds one write's answer for lateAnswer: the
// stream's create, its durable's create, the stream's update that raises its byte limit, and the
// durable's update of its ack wait. Each Apply within a 30-second deadline succeeds, waited at least
// lateAnswer, and leaves the declared store. A create whose answer never comes ends at the
// context's 2-second deadline, naming the stream.
func TestApplyWaitsForAWriteAnsweredAfterTheReadBound(t *testing.T) {
	t.Parallel()
	row := revisionsRow(t)
	stores := []topology.Store{row}
	durable := row.Consumers[0].Config.Durable
	for _, tc := range []struct {
		name, prefix, want string
		prepare            func(t *testing.T, h *hub)
	}{
		{name: "stream create", prefix: "$JS.API.STREAM.CREATE." + row.Name()},
		{name: "durable create", prefix: "$JS.API.CONSUMER.CREATE." + row.Name() + ".", want: `"action":"create"`},
		{name: "stream update", prefix: "$JS.API.STREAM.UPDATE." + row.Name(), prepare: func(t *testing.T, h *hub) {
			h.applied(t, stores)
			h.updateStream(t, row.Name(), func(c *nats.StreamConfig) { c.MaxBytes = row.Config().MaxBytes / 2 })
		}},
		{name: "durable update", prefix: "$JS.API.CONSUMER.CREATE." + row.Name() + ".", want: `"action":"update"`, prepare: func(t *testing.T, h *hub) {
			h.durableMade(t, func(c *nats.ConsumerConfig) { c.AckWait = time.Minute })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			if tc.prepare != nil {
				tc.prepare(t, h)
			}
			late := &lateAnswers{Requester: h.api, prefix: tc.prefix, want: tc.want, delay: lateAnswer}
			ctx, cancel := context.WithTimeout(testwait.Context(t), 30*time.Second)
			defer cancel()
			began := time.Now()
			changes, err := reconcile.Apply(ctx, late, stores, reconcile.FixedNames)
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
			if got := h.consumer(t, row.Name(), durable).AckWait; got != row.Consumers[0].Config.AckWait {
				t.Fatalf("after Apply %s's ack wait is %s, want the row's %s", durable, got, row.Consumers[0].Config.AckWait)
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
		if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), row.Name()) || len(changes) > 0 {
			t.Fatalf("Apply with the create never answered returned %v and changes %v, want the context's deadline naming %s and no change", err, changes, row.Name())
		}
		if elapsed < deadline || elapsed > deadline+lateAnswer {
			t.Fatalf("Apply with the create never answered ended after %s, want its context's %s deadline", elapsed, deadline)
		}
	})
}
