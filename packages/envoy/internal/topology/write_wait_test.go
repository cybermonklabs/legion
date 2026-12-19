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

// Apply waits for each create and update beyond the bound of its reads (requestTimeout). Each row
// holds one write's answer for lateAnswer: the stream's create, its durable's create, the stream's
// update that raises its byte limit, and the durable's update of its ack wait. Each Apply succeeds,
// waited at least lateAnswer, and leaves the declared store. A create whose answer never comes ends
// at the context's 2-second deadline, naming the stream.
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

// A write can be committed by the hub even when its answer is lost. Apply must report the
// unanswered request rather than waiting for the caller's much later deadline or sending it again.
func TestApplyStopsWhenAWriteAnswerIsLost(t *testing.T) {
	t.Parallel()
	row := revisionsRow(t)
	stores := []topology.Store{row}
	for _, tc := range []struct {
		name, prefix, contains string
		prepare                func(*testing.T, *hub)
	}{
		{name: "stream create", prefix: "$JS.API.STREAM.CREATE." + row.Name()},
		{name: "consumer create", prefix: "$JS.API.CONSUMER.CREATE." + row.Name() + ".", contains: `"action":"create"`},
		{name: "stream update", prefix: "$JS.API.STREAM.UPDATE." + row.Name(), prepare: func(t *testing.T, h *hub) {
			h.applied(t, stores)
			h.updateStream(t, row.Name(), func(c *nats.StreamConfig) { c.MaxBytes = row.Config().MaxBytes / 2 })
		}},
		{name: "consumer update", prefix: "$JS.API.CONSUMER.CREATE." + row.Name() + ".", contains: `"action":"update"`, prepare: func(t *testing.T, h *hub) {
			h.durableMade(t, func(c *nats.ConsumerConfig) { c.AckWait = time.Minute })
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			if tc.prepare != nil {
				tc.prepare(t, h)
			}
			dropped := &lateAnswers{Requester: h.api, prefix: tc.prefix, contains: tc.contains, delay: time.Hour}
			ctx, cancel := context.WithTimeout(testwait.Context(t), 20*time.Second)
			defer cancel()
			_, err := reconcile.Apply(ctx, dropped, stores, reconcile.FixedNames)
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), tc.prefix) ||
				!strings.Contains(err.Error(), "unanswered") || ctx.Err() != nil || dropped.held.Load() != 1 {
				t.Fatalf("Apply: err=%v, caller context=%v, writes=%d; want one unanswered %s within the caller's deadline", err, ctx.Err(), dropped.held.Load(), tc.prefix)
			}
		})
	}
}

// A hub refusal is an answer, not an unanswered write.
func TestApplyReturnsARefusedCreate(t *testing.T) {
	t.Parallel()
	row := revisionsRow(t)
	h := startHub(t)
	overlap := row.Config()
	overlap.Name = "OVERLAP_" + row.Name()
	h.cluster.CreateStream(t, overlap)
	counted := &lateAnswers{Requester: h.api, prefix: "$JS.API.STREAM.CREATE." + row.Name()}
	h.api = counted
	changes, err := h.apply(t, []topology.Store{row})
	var refusal *reconcile.APIError
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), "overlap") ||
		strings.Contains(err.Error(), "may have been applied") ||
		!strings.Contains(err.Error(), row.Name()) || len(changes) != 0 || counted.held.Load() != 1 {
		t.Fatalf("Apply returned changes %v, error %v, and %d creates; want the hub's overlap refusal naming %s, no ambiguous-write warning and one create", changes, err, counted.held.Load(), row.Name())
	}
}

// closedAfterCreate lets the hub create a stream, then reports the lost reply as a closed
// connection. It leaves every other request unchanged.
type closedAfterCreate struct {
	reconcile.Requester
	subject string
	sends   atomic.Int32
}

func (c *closedAfterCreate) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if subject != c.subject {
		return c.Requester.RequestWithContext(ctx, subject, data)
	}
	c.sends.Add(1)
	msg, err := c.Requester.RequestWithContext(ctx, subject, data)
	if err != nil {
		return msg, err
	}
	return nil, nats.ErrConnectionClosed
}

// A connection that closes after a create leaves its outcome unknown, even though the hub may
// already hold the stream. The error must preserve the connection error and name the request.
func TestApplyNamesAWriteWhoseConnectionClosed(t *testing.T) {
	t.Parallel()
	row := revisionsRow(t)
	h := startHub(t)
	subject := "$JS.API.STREAM.CREATE." + row.Name()
	closed := &closedAfterCreate{Requester: h.api, subject: subject}
	changes, err := reconcile.Apply(testwait.Context(t), closed, []topology.Store{row}, reconcile.FixedNames)
	if !errors.Is(err, nats.ErrConnectionClosed) || !strings.Contains(err.Error(), subject) ||
		!strings.Contains(err.Error(), "may have been applied") || len(changes) != 0 || closed.sends.Load() != 1 {
		t.Fatalf("Apply returned changes %v, error %v and %d creates; want one %s with an unknown outcome and the connection error", changes, err, closed.sends.Load(), subject)
	}
	h.cluster.AwaitStreamApplied(t, "$G", row.Name())
	if _, err := h.admin.StreamInfo(row.Name()); err != nil {
		t.Fatalf("hub did not hold stream %s after its create answer was lost: %v", row.Name(), err)
	}
}

// cancelAfterRead cancels the caller after the missing-stream read is answered, before Apply sends
// its create. It counts a create if Apply nevertheless tries to send one.
type cancelAfterRead struct {
	reconcile.Requester
	subject string
	cancel  context.CancelFunc
	creates atomic.Int32
}

func (c *cancelAfterRead) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	if strings.HasPrefix(subject, "$JS.API.STREAM.CREATE.") {
		c.creates.Add(1)
	}
	msg, err := c.Requester.RequestWithContext(ctx, subject, data)
	if subject == c.subject && err == nil {
		c.cancel()
	}
	return msg, err
}

// An already cancelled caller cannot send the create and must not be told it may have applied.
func TestApplyDoesNotMarkAnUnsentWriteAmbiguous(t *testing.T) {
	t.Parallel()
	row := revisionsRow(t)
	h := startHub(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	conn := &cancelAfterRead{Requester: h.api, subject: "$JS.API.STREAM.INFO." + row.Name(), cancel: cancel}
	changes, err := reconcile.Apply(ctx, conn, []topology.Store{row}, reconcile.FixedNames)
	if !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "may have been applied") ||
		len(changes) != 0 || conn.creates.Load() != 0 {
		t.Fatalf("Apply returned changes %v, error %v and %d create sends; want cancellation before any create without an ambiguous-write warning", changes, err, conn.creates.Load())
	}
}

// If the caller cancels after the hub applied the create, the returned cancellation still names the
// request and warns that the write may have been applied.
func TestApplyNamesAWriteInterruptedAfterItWasSent(t *testing.T) {
	t.Parallel()
	row := revisionsRow(t)
	h := startHub(t)
	subject := "$JS.API.STREAM.CREATE." + row.Name()
	dropped := &lateAnswers{Requester: h.api, prefix: subject, delay: time.Hour}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		_, err := reconcile.Apply(ctx, dropped, []topology.Store{row}, reconcile.FixedNames)
		returned <- err
	}()
	h.cluster.AwaitStreamApplied(t, "$G", row.Name())
	cancel()
	err := testwait.Receive(t, "the interrupted apply to return", returned)
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), subject) ||
		!strings.Contains(err.Error(), "may have been applied") || dropped.held.Load() != 1 {
		t.Fatalf("Apply returned error %v after %d creates; want one %s, the cancellation and an ambiguous-write warning", err, dropped.held.Load(), subject)
	}
}
