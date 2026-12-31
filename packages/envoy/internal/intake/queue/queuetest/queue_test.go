package queuetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/queue"
)

type transportCase struct {
	name, publish, receive, confirm, renew string
	maxData                                int
	start                                  func(testing.TB, func() time.Time, Hook) *Fixture
}

var transports = []transportCase{
	{"PubSub", "Publish", "Pull", "Acknowledge", "ModifyAckDeadline", 9_500_000,
		func(t testing.TB, now func() time.Time, hook Hook) *Fixture {
			fixture := NewPubSub(t, hook)
			if now != nil {
				fixture.pubsub.SetTimeNowFunc(now)
			}
			return fixture
		}},
	{"SQS", "SendMessage", "ReceiveMessage", "DeleteMessage", "ChangeMessageVisibility", 750_000, NewSQS},
}

func TestQueueRoundTripsUnusualHeadersAndFailure(t *testing.T) {
	for _, c := range transports {
		t.Run(c.name, func(t *testing.T) {
			fixture := c.start(t, nil, nil)
			writer, reader := fixture.Queue(t, "work")
			failed, failedReader := fixture.Queue(t, "failed")
			ctx := t.Context()
			m := delivery.Message{
				Data: []byte{0, 0xff, 5, 0x10},
				Attributes: map[string]string{
					"id": "delivery-123", "route": "github", "event": "push", "received": "2026-12-30T00:00:00Z",
					"Content-Type": "", "X-GitHub-Event": "line\t次🐈", "X-GitHub-Delivery": "delivery-123",
					"X-GitHub-Hook-ID": "a\u0001b", "X-GitHub-Hook-Installation-Target-Type": "integration",
					"X-GitHub-Hook-Installation-Target-ID": "777",
				},
			}
			if err := writer.Put(ctx, m); err != nil {
				t.Fatal(err)
			}
			recorded := takeOne(t, reader)
			assertMessage(t, recorded.Message(), m)
			rejected := recorded.Message()
			rejected.Attributes["failure"] = "unreadable"
			if err := failed.Put(ctx, rejected); err != nil {
				t.Fatal(err)
			}
			if err := recorded.Confirm(ctx); err != nil {
				t.Fatal(err)
			}
			assertMessage(t, takeOne(t, failedReader).Message(), rejected)
			if c.name == "SQS" {
				for _, call := range fixture.calls() {
					if call.operation == c.publish && (call.body != "AP8FEA==" || call.id != "delivery-123" || call.attributeCount > 10) {
						t.Fatalf("SendMessage body = %q, id = %q, attributes = %d", call.body, call.id, call.attributeCount)
					}
				}
			}
		})
	}
}

func TestQueueOpenRoundTripsAStoredDelivery(t *testing.T) {
	for _, c := range transports {
		t.Run(c.name, func(t *testing.T) {
			fixture := c.start(t, nil, nil)
			for _, setting := range fixture.Env() {
				key, value, _ := strings.Cut(setting, "=")
				t.Setenv(key, value)
			}
			pub, sub := fixture.Addresses(t, "work")
			open := func(address string) queue.Queue {
				q, err := queue.Open(t.Context(), address)
				if err != nil {
					t.Fatal(err)
				}
				if closer, ok := q.(interface{ Close() error }); ok {
					t.Cleanup(func() {
						if err := closer.Close(); err != nil {
							t.Error(err)
						}
					})
				}
				return q
			}
			writer, reader := open(pub), open(sub)
			want := delivery.Stored{
				Route: delivery.GitHub,
				Header: http.Header{
					"X-GitHub-Delivery": {strings.Repeat("猫", 900)},
					"X-GitHub-Event":    {"push"},
					"Content-Type":      {"", "text/plain; \xff"},
				},
				Body:     []byte{0, 2, 0xff, 4},
				Received: time.Now().UTC(),
			}
			if err := writer.Put(t.Context(), want.Message()); err != nil {
				t.Fatal(err)
			}
			got, err := delivery.Read(takeOne(t, reader).Message())
			if err != nil {
				t.Fatal(err)
			}
			if got.ID() != want.ID() || got.Event() != want.Event() || !slices.Equal(got.Header.Values("Content-Type"), want.Header["Content-Type"]) ||
				!bytes.Equal(got.Body, want.Body) || !got.Received.Equal(want.Received) {
				t.Fatal("the delivery's ID, event, headers, body or timestamp changed")
			}
		})
	}
}

func TestQueueLimitRefusesBeforeSending(t *testing.T) {
	for _, c := range transports {
		t.Run(c.name, func(t *testing.T) {
			var published atomic.Int32
			fixture := c.start(t, nil, func(_ context.Context, operation, _ string) error {
				if operation == c.publish {
					published.Add(1)
				}
				return nil
			})
			writer, reader := fixture.Queue(t, "work")
			m := delivery.Message{Data: bytes.Repeat([]byte{0xff}, c.maxData), Attributes: map[string]string{"id": "near-limit"}}
			if err := writer.Put(t.Context(), m); err != nil {
				t.Fatalf("Put at %d data bytes: %v", c.maxData, err)
			}
			assertMessage(t, takeOne(t, reader).Message(), m)
			m.Data = append(m.Data, 0xff)
			if err := writer.Put(t.Context(), m); !errors.Is(err, queue.ErrTooLarge) {
				t.Fatalf("Put at %d data bytes = %v, want ErrTooLarge", c.maxData+1, err)
			}
			if got := published.Load(); got != 1 {
				t.Fatalf("wire publishes = %d, want 1", got)
			}
		})
	}
}

func TestSQSSizeCountsBase64AndAttributesAtTheWireLimit(t *testing.T) {
	fixture := NewSQS(t, nil, nil)
	writer, _ := fixture.Queue(t, "work")
	m := delivery.Message{
		Data:       bytes.Repeat([]byte{0xff}, 750_000),
		Attributes: map[string]string{"id": strings.Repeat("é", 24_284)},
	}
	if err := writer.Put(t.Context(), m); err != nil {
		t.Fatalf("Put at 1,048,576 wire bytes: %v", err)
	}
	m.Attributes["id"] += "x"
	if err := writer.Put(t.Context(), m); !errors.Is(err, queue.ErrTooLarge) {
		t.Fatalf("Put at 1,048,577 wire bytes = %v, want ErrTooLarge", err)
	}
	if calls := fixture.calls(); len(calls) != 1 {
		t.Fatalf("wire sends = %d, want 1", len(calls))
	}
}

func TestQueuePutAndConfirmWaitForTheService(t *testing.T) {
	for _, c := range transports {
		t.Run(c.name, func(t *testing.T) {
			entered := make(chan string, 3)
			answer := make(chan error, 3)
			fixture := c.start(t, nil, func(ctx context.Context, operation, _ string) error {
				if operation != c.publish && operation != c.confirm {
					return nil
				}
				entered <- operation
				select {
				case err := <-answer:
					return err
				case <-ctx.Done():
					return ctx.Err()
				}
			})
			writer, reader := fixture.Queue(t, "work")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			m := delivery.Message{Data: []byte("content")}
			put := func() error { return writer.Put(ctx, m) }
			awaitReply(t, ctx, entered, answer, c.publish, put, true)
			awaitReply(t, ctx, entered, answer, c.publish, put, false)
			msg := takeOne(t, reader)
			awaitReply(t, ctx, entered, answer, c.confirm, func() error { return msg.Confirm(ctx) }, false)
		})
	}
}

func awaitReply(t *testing.T, ctx context.Context, entered <-chan string, answer chan<- error, operation string, call func() error, refuse bool) {
	t.Helper()
	result := make(chan error, 1)
	go func() { result <- call() }()
	select {
	case got := <-entered:
		if got != operation {
			t.Fatalf("got wire %s, want %s", got, operation)
		}
	case <-ctx.Done():
		t.Fatalf("wire %s did not arrive: %v", operation, ctx.Err())
	}
	select {
	case err := <-result:
		t.Fatalf("%s returned %v without a reply", operation, err)
	case <-time.After(15 * time.Millisecond):
	}
	var reply error
	if refuse {
		reply = errors.New("refused by queue")
	}
	answer <- reply
	select {
	case err := <-result:
		if (err != nil) != refuse {
			t.Fatalf("%s returned %v after the wire reply was %v", operation, err, reply)
		}
	case <-ctx.Done():
		t.Fatalf("%s did not return: %v", operation, ctx.Err())
	}
}

func TestQueueKeepAndGiveBackChangeVisibility(t *testing.T) {
	for _, c := range transports {
		t.Run(c.name, func(t *testing.T) {
			base := time.Now()
			var offset atomic.Int64
			fixture := c.start(t, func() time.Time { return base.Add(time.Duration(offset.Load())) }, nil)
			writer, reader := fixture.Queue(t, "work")
			ctx := t.Context()
			m := delivery.Message{Data: []byte("content")}
			if err := writer.Put(ctx, m); err != nil {
				t.Fatal(err)
			}
			msg := takeOne(t, reader)
			offset.Store(int64(45 * time.Second))
			if err := msg.Keep(ctx); err != nil {
				t.Fatal(err)
			}
			offset.Store(int64(61 * time.Second))
			assertNotVisible(t, reader)
			if err := msg.GiveBack(ctx, 8*time.Second+time.Nanosecond); err != nil {
				t.Fatal(err)
			}
			offset.Store(int64(69*time.Second + time.Millisecond))
			assertNotVisible(t, reader)
			offset.Store(int64(71 * time.Second))
			msg = takeOne(t, reader)
			if err := msg.GiveBack(ctx, 11*time.Minute); err != nil {
				t.Fatal(err)
			}
			var deadlines []int32
			for _, call := range fixture.calls() {
				if call.operation == c.renew {
					deadlines = append(deadlines, call.visibilitySeconds)
				}
			}
			want := "[60 9 600]"
			if c.name == "PubSub" {
				want = "[60 60 9 60 600]"
			}
			if got := fmt.Sprint(deadlines); got != want {
				t.Fatalf("lease changes = %s, want %s seconds", got, want)
			}
		})
	}
}

func TestQueueConfirmAndImmediateGiveBack(t *testing.T) {
	for _, c := range transports {
		t.Run(c.name, func(t *testing.T) {
			base := time.Now()
			var offset atomic.Int64
			fixture := c.start(t, func() time.Time { return base.Add(time.Duration(offset.Load())) }, nil)
			writer, reader := fixture.Queue(t, "work")
			if err := writer.Put(t.Context(), delivery.Message{Data: []byte("x")}); err != nil {
				t.Fatal(err)
			}
			msg := takeOne(t, reader)
			if err := msg.GiveBack(t.Context(), -time.Second); err != nil {
				t.Fatal(err)
			}
			msg = takeOne(t, reader)
			if err := msg.Confirm(t.Context()); err != nil {
				t.Fatal(err)
			}
			offset.Store(int64(61 * time.Second))
			assertNotVisible(t, reader)
		})
	}
}

func TestQueueTakeBoundsFirstWaitAndRequestCount(t *testing.T) {
	for _, c := range transports {
		t.Run(c.name, func(t *testing.T) {
			var wait, initialHold atomic.Int64
			fixture := c.start(t, nil, func(ctx context.Context, operation, _ string) error {
				if deadline, ok := ctx.Deadline(); ok {
					switch operation {
					case c.receive:
						wait.Store(int64(time.Until(deadline)))
					case c.renew:
						initialHold.Store(int64(time.Until(deadline)))
					}
				}
				return nil
			})
			writer, reader := fixture.Queue(t, "work")
			for range 12 {
				if err := writer.Put(t.Context(), delivery.Message{Data: []byte("queued")}); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := reader.Take(t.Context(), 0); err != nil || len(got) != 0 {
				t.Fatalf("Take(0) returned %d messages, %v", len(got), err)
			}
			got, err := reader.Take(t.Context(), 40)
			if err != nil || len(got) != 10 {
				t.Fatalf("Take(40) returned %d messages, %v, want 10", len(got), err)
			}
			var receives []callRecord
			for _, call := range fixture.calls() {
				if call.operation == c.receive {
					receives = append(receives, call)
				}
			}
			if len(receives) != 1 || receives[0].maximum != 10 {
				t.Fatalf("receive requests = %+v, want one request for at most 10", receives)
			}
			if c.name == "SQS" && receives[0].waitSeconds != 20 {
				t.Fatalf("first SQS wait = %d seconds, want 20", receives[0].waitSeconds)
			}
			if c.name == "PubSub" && (wait.Load() <= 0 || time.Duration(wait.Load()) > 20*time.Second) {
				t.Fatalf("first Pub/Sub request deadline in %v, want at most 20s", time.Duration(wait.Load()))
			}
			if c.name == "PubSub" && (initialHold.Load() <= 0 || initialHold.Load() > wait.Load()) {
				t.Fatalf("initial Pub/Sub lease deadline in %v, want the remaining Take budget", time.Duration(initialHold.Load()))
			}
		})
	}
}

func TestQueueTakeCancellation(t *testing.T) {
	for _, c := range transports {
		t.Run(c.name, func(t *testing.T) {
			fixture := c.start(t, nil, nil)
			_, reader := fixture.Queue(t, "work")
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if got, err := reader.Take(ctx, 1); !errors.Is(err, context.Canceled) || len(got) != 0 {
				t.Fatalf("canceled Take = %d messages, %v", len(got), err)
			}
			ctx, cancel = context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			if got, err := reader.Take(ctx, 1); !errors.Is(err, context.DeadlineExceeded) || len(got) != 0 {
				t.Fatalf("empty Take at caller deadline = %d messages, %v", len(got), err)
			}
			if calls := fixture.calls(); len(calls) != 1 || calls[0].operation != c.receive {
				t.Fatalf("requests = %+v, want one receive", calls)
			}
		})
	}
}

func takeOne(t *testing.T, reader queue.Queue) queue.Taken {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	got, err := reader.Take(ctx, 1)
	if err != nil || len(got) != 1 {
		t.Fatalf("Take(1) = %d messages, %v", len(got), err)
	}
	return got[0]
}

func assertMessage(t *testing.T, got, want delivery.Message) {
	t.Helper()
	if !bytes.Equal(got.Data, want.Data) || !maps.Equal(got.Attributes, want.Attributes) {
		t.Fatalf("got %d data bytes and attrs %v, want %d bytes and attrs %v", len(got.Data), got.Attributes, len(want.Data), want.Attributes)
	}
}

func assertNotVisible(t *testing.T, reader queue.Queue) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 70*time.Millisecond)
	defer cancel()
	if got, err := reader.Take(ctx, 1); len(got) != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Take while invisible = %d messages, %v, want no messages before deadline", len(got), err)
	}
}
