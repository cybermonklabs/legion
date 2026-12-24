package topology_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

const lateAnswer = reconcile.RequestTimeout + time.Second

type requestFunc func(context.Context, string, []byte) (*nats.Msg, error)

func (f requestFunc) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	return f(ctx, subject, body)
}

type recordedReply struct {
	subject, body string
	reply         *nats.Msg
}

func rememberReplies(conn reconcile.Requester, replies *[]recordedReply) requestFunc {
	return func(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
		reply, err := conn.RequestWithContext(ctx, subject, body)
		if err == nil {
			*replies = append(*replies, recordedReply{subject: subject, body: string(body), reply: reply})
		}
		return reply, err
	}
}

func delayReply(ctx context.Context, reply *nats.Msg) (*nats.Msg, error) {
	timer := time.NewTimer(lateAnswer)
	defer timer.Stop()
	select {
	case <-timer.C:
		return reply, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestApplyWaitsForAWriteAnsweredAfterTheReadBound(t *testing.T) {
	t.Parallel()
	row := eventsRow(t)
	stores := []topology.Store{row}
	var cases []hubRow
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
			h.durableMade(t, func(c *nats.ConsumerConfig) { c.AckWait = 2 * time.Minute })
		}},
	} {
		cases = append(cases, hubRow{tc.name, func(t *testing.T, h *hub) {
			if tc.prepare != nil {
				tc.prepare(t, h)
			}
			var replies []recordedReply
			api := h.api
			h.api = rememberReplies(api, &replies)
			made, err := h.apply(t, stores)
			h.api = api
			if err != nil || len(made) == 0 {
				t.Fatalf("measure %s on broker: changes %v, error %v", tc.name, made, err)
			}
			synctest.Test(t, func(t *testing.T) {
				next, delayed := 0, 0
				conn := requestFunc(func(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
					if next >= len(replies) || subject != replies[next].subject || string(data) != replies[next].body {
						t.Fatalf("unexpected request %d: %s %s", next, subject, data)
					}
					reply := replies[next].reply
					next++
					if strings.HasPrefix(subject, tc.prefix) && strings.Contains(string(data), tc.contains) {
						delayed++
						return delayReply(ctx, reply)
					}
					return reply, nil
				})
				start := time.Now()
				changes, err := reconcile.Apply(t.Context(), conn, stores)
				if err != nil || !slices.Equal(changes, made) {
					t.Fatalf("Apply with delayed %s: changes %v, error %v; want %v", tc.name, changes, err, made)
				}
				if elapsed := time.Since(start); delayed != 1 || next != len(replies) || elapsed != lateAnswer {
					t.Fatalf("delayed %d answers out of %d/%d in %s, want one delay of %s", delayed, next, len(replies), elapsed, lateAnswer)
				}
			})
			h.settle(t, stores)
			if differences := h.check(t, stores); len(differences) > 0 {
				t.Fatalf("after Apply Check returned %v, want the declared %s", differences, row.Name())
			}
		}})
	}
	onHubs(t, 1, cases)
	t.Run("a create never answered", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var sent bool
			conn := requestFunc(func(ctx context.Context, subject string, _ []byte) (*nats.Msg, error) {
				switch subject {
				case "$JS.API.STREAM.INFO." + row.Name():
					return &nats.Msg{Data: []byte(`{"error":{"code":404,"err_code":10059,"description":"stream not found"}}`)}, nil
				case "$JS.API.STREAM.CREATE." + row.Name():
					sent = true
					<-ctx.Done()
					return nil, ctx.Err()
				default:
					t.Fatalf("unexpected request %s", subject)
					return nil, nil
				}
			})
			const deadline = 2 * time.Second
			ctx, cancel := context.WithTimeout(t.Context(), deadline)
			defer cancel()
			start := time.Now()
			changes, err := reconcile.Apply(ctx, conn, stores)
			if !sent || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), row.Name()) || len(changes) > 0 {
				t.Fatalf("Apply with create unanswered: sent %v, changes %v, error %v; want deadline naming %s", sent, changes, err, row.Name())
			}
			if elapsed := time.Since(start); elapsed != deadline {
				t.Fatalf("Apply returned after %s, want %s", elapsed, deadline)
			}
		})
	})
}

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

func TestApplyNamesTheChangeOfAWriteAnsweredTemporarilyUnavailable(t *testing.T) {
	t.Parallel()
	row := eventsRow(t)
	stores := []topology.Store{row}
	stream, durable := reconcile.Change{Stream: row.Name()}, reconcile.Change{Stream: row.Name(), Consumer: topology.ClickHouseCIDurable}
	var cases []hubRow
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
			h.applied(t, stores)
			if err := h.admin.DeleteConsumer(row.Name(), topology.ClickHouseCIDurable, nats.Context(testwait.Context(t))); err != nil {
				t.Fatalf("delete %s's durable: %v", row.Name(), err)
			}
		}},
	} {
		cases = append(cases, hubRow{tc.name, func(t *testing.T, h *hub) {
			carried := tc.carried
			if tc.prepare != nil {
				tc.prepare(t, h)
				changes, err := h.apply(t, stores)
				if err != nil || len(changes) == 0 {
					t.Fatalf("Apply of the prepared hub returned %v and changes %v, want the update's changes", err, changes)
				}
				carried = changes
				h.clear(t)
			}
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
		}})
	}
	onHubs(t, 1, cases)
}

func TestApplyTellsAReadItsBoundEndedFromOneTheCallerEnded(t *testing.T) {
	t.Parallel()
	row := eventsRow(t)
	info := "$JS.API.STREAM.INFO." + row.Name()
	for _, tc := range []struct {
		name       string
		deadline   time.Duration
		returned   bool
		unanswered bool
		wantWait   time.Duration
	}{
		{name: "the read's own bound", unanswered: true, wantWait: reconcile.RequestTimeout},
		{name: "the caller's deadline", deadline: time.Second, wantWait: time.Second},
		{name: "a deadline error the bound did not cause", returned: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				conn := requestFunc(func(ctx context.Context, subject string, _ []byte) (*nats.Msg, error) {
					if subject != info {
						t.Fatalf("requested %q, want %q", subject, info)
					}
					if tc.returned {
						return nil, context.DeadlineExceeded
					}
					<-ctx.Done()
					return nil, ctx.Err()
				})
				ctx := t.Context()
				if tc.deadline > 0 {
					var cancel context.CancelFunc
					ctx, cancel = context.WithTimeout(ctx, tc.deadline)
					defer cancel()
				}
				began := time.Now()
				_, err := reconcile.Apply(ctx, conn, []topology.Store{row})
				var read *reconcile.UnansweredRead
				if errors.As(err, &read) != tc.unanswered || reconcile.IsMomentary(err) != tc.unanswered || !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("Apply whose read ended by %s = %v, want deadline, unanswered and momentary: %v", tc.name, err, tc.unanswered)
				}
				if got := time.Since(began); got != tc.wantWait {
					t.Fatalf("Apply returned after %s, want %s", got, tc.wantWait)
				}
			})
		})
	}
}
