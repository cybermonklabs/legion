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
			replay := func(t *testing.T, lost bool) {
				next, delayed := 0, 0
				conn := requestFunc(func(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
					if next >= len(replies) || subject != replies[next].subject || string(data) != replies[next].body {
						t.Fatalf("unexpected request %d: %s %s", next, subject, data)
					}
					reply := replies[next].reply
					next++
					if strings.HasPrefix(subject, tc.prefix) && strings.Contains(string(data), tc.contains) {
						delayed++
						if lost {
							<-ctx.Done()
							return nil, ctx.Err()
						}
						return delayReply(ctx, reply)
					}
					return reply, nil
				})
				start := time.Now()
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				changes, err := reconcile.Apply(ctx, conn, stores)
				if lost {
					if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil || reconcile.IsMomentary(err) ||
						!strings.Contains(err.Error(), tc.prefix) || !strings.Contains(err.Error(), "may have been applied") ||
						delayed != 1 || time.Since(start) != 10*time.Second {
						t.Fatalf("Apply with lost %s: error %v, caller %v, sends %d, elapsed %s; want one ambiguous write after 10s without retry", tc.name, err, ctx.Err(), delayed, time.Since(start))
					}
					return
				}
				if err != nil || !slices.Equal(changes, made) {
					t.Fatalf("Apply with delayed %s: changes %v, error %v; want %v", tc.name, changes, err, made)
				}
				if elapsed := time.Since(start); delayed != 1 || next != len(replies) || elapsed != lateAnswer {
					t.Fatalf("delayed %d answers out of %d/%d in %s, want one delay of %s", delayed, next, len(replies), elapsed, lateAnswer)
				}
			}
			synctest.Test(t, func(t *testing.T) { replay(t, false) })
			synctest.Test(t, func(t *testing.T) { replay(t, true) })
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

func TestApplyReportsInterruptedWrites(t *testing.T) {
	t.Parallel()
	row := eventsRow(t)
	create := "$JS.API.STREAM.CREATE." + row.Name()
	var cases []hubRow
	for _, tc := range []struct {
		name      string
		interrupt string
		want      error
		creates   int
	}{
		{"cancel before create", "$JS.API.STREAM.INFO." + row.Name(), context.Canceled, 0},
		{"cancel after create", create, context.Canceled, 1},
		{"connection lost after create", create, nats.ErrConnectionClosed, 1},
	} {
		cases = append(cases, hubRow{tc.name, func(t *testing.T, h *hub) {
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			creates := 0
			conn := requestFunc(func(req context.Context, subject string, data []byte) (*nats.Msg, error) {
				if subject == create {
					creates++
				}
				reply, err := h.api.RequestWithContext(req, subject, data)
				if err == nil && subject == tc.interrupt {
					if tc.want == context.Canceled {
						cancel()
					}
					if subject == create {
						return nil, tc.want
					}
				}
				return reply, err
			})
			changes, err := reconcile.Apply(ctx, conn, []topology.Store{row})
			if !errors.Is(err, tc.want) || reconcile.IsMomentary(err) || len(changes) != 0 || creates != tc.creates ||
				strings.Contains(err.Error(), "may have been applied") != (tc.creates == 1) {
				t.Fatalf("Apply: changes %v, error %v, creates %d; want %v and %d creates", changes, err, creates, tc.want, tc.creates)
			}
			if tc.creates == 1 {
				if !strings.Contains(err.Error(), create) {
					t.Fatalf("error %v does not name %s", err, create)
				}
				h.cluster.AwaitStream(t, row.Name(), strings.TrimSuffix(row.Config().Subjects[0], ">")+"settled")
			}
		}})
	}
	onHubs(t, 1, cases)
}

func TestApplyReturnsARefusedCreate(t *testing.T) {
	t.Parallel()
	row := eventsRow(t)
	h := startHub(t)
	overlap := row.Config()
	overlap.Name = "OVERLAP_" + row.Name()
	h.cluster.CreateStream(t, overlap)
	var replies []recordedReply
	h.api = rememberReplies(h.api, &replies)
	changes, err := h.apply(t, []topology.Store{row})
	var refusal *reconcile.APIError
	if !errors.As(err, &refusal) || !strings.Contains(err.Error(), "overlap") ||
		strings.Contains(err.Error(), "may have been applied") || !strings.Contains(err.Error(), row.Name()) ||
		len(changes) != 0 || len(replies) != 2 || replies[1].subject != "$JS.API.STREAM.CREATE."+row.Name() {
		t.Fatalf("Apply: changes %v, error %v, replies %v; want one refused create without an ambiguous-write warning", changes, err, replies)
	}
}

const temporarilyUnavailable = `{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`

type replacedAnswers struct {
	reconcile.Requester
	prefix, contains, answer string
}

func (r *replacedAnswers) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	msg, err := r.Requester.RequestWithContext(ctx, subject, data)
	if err != nil || !strings.HasPrefix(subject, r.prefix) || !strings.Contains(string(data), r.contains) {
		return msg, err
	}
	return &nats.Msg{Subject: subject, Data: []byte(r.answer)}, nil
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
				tc.prepare(t, h)
			}
			h.api = &replacedAnswers{Requester: h.api, prefix: tc.prefix, contains: tc.contains, answer: temporarilyUnavailable}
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

func TestApplyNamesTheChangeOfAWriteAnsweredPeerOffline(t *testing.T) {
	t.Parallel()
	row := eventsRow(t)
	stores := []topology.Store{row}
	const (
		peerOffline         = `{"error":{"code":400,"err_code":10005,"description":"no suitable peers for placement, peer offline"}}`
		insufficientStorage = `{"error":{"code":400,"err_code":10005,"description":"no suitable peers for placement, insufficient storage"}}`
	)
	var cases []hubRow
	for _, tc := range []struct {
		name, prefix, answer string
		possiblyMade         bool
		prepare              func(t *testing.T, h *hub)
	}{
		{name: "stream create", prefix: "$JS.API.STREAM.CREATE." + row.Name(), answer: peerOffline, possiblyMade: true},
		{name: "stream update", prefix: "$JS.API.STREAM.UPDATE." + row.Name(), answer: peerOffline, possiblyMade: true, prepare: func(t *testing.T, h *hub) {
			h.applied(t, stores)
			h.updateStream(t, row.Name(), func(c *nats.StreamConfig) { c.MaxBytes = row.Config().MaxBytes / 2 })
		}},
		{name: "stream create answered insufficient storage", prefix: "$JS.API.STREAM.CREATE." + row.Name(), answer: insufficientStorage},
	} {
		cases = append(cases, hubRow{tc.name, func(t *testing.T, h *hub) {
			carried := []reconcile.Change{{Stream: row.Name()}}
			if tc.prepare != nil {
				tc.prepare(t, h)
				changes, err := h.apply(t, stores)
				if err != nil || len(changes) == 0 {
					t.Fatalf("Apply of the prepared hub returned %v and changes %v, want the update's changes", err, changes)
				}
				carried = changes
				h.clear(t)
				tc.prepare(t, h)
			}
			h.api = &replacedAnswers{Requester: h.api, prefix: tc.prefix, answer: tc.answer}
			changes, err := h.apply(t, stores)
			if held := h.stream(t, row.Name()).MaxBytes; held != row.Config().MaxBytes {
				t.Fatalf("the hub holds %s with max_bytes %d after the %s, want the write made: %d", row.Name(), held, tc.name, row.Config().MaxBytes)
			}
			var answer *reconcile.APIError
			if !errors.As(err, &answer) || answer.ErrCode != reconcile.ErrCodeNoSuitablePeers || len(changes) != 0 {
				t.Fatalf("Apply with the %s answered %s returned changes %v and %v, want no changes and that answer", tc.name, tc.answer, changes, err)
			}
			var write *reconcile.UnansweredWrite
			if errors.As(err, &write) != tc.possiblyMade {
				t.Fatalf("Apply with the %s answered %s returned %v, want an UnansweredWrite: %t", tc.name, tc.answer, err, tc.possiblyMade)
			}
			if tc.possiblyMade && !slices.Equal(write.Changes, carried) {
				t.Fatalf("Apply with the %s answered %s returned an UnansweredWrite carrying %v, want %v", tc.name, tc.answer, write.Changes, carried)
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
