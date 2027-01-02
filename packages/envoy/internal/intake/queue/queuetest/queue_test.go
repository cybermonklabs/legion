package queuetest

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"cloud.google.com/go/pubsub/v2/apiv1/pubsubpb"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/queue"
	"google.golang.org/api/option"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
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
			m.Attributes["retry_generation"] = "resend-generation"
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

func TestQueuePreservesProviderEnqueueTimeUntilRepublished(t *testing.T) {
	for _, tc := range transports {
		t.Run(tc.name, func(t *testing.T) {
			first := time.Now().UTC().Truncate(time.Millisecond)
			var clock atomic.Int64
			clock.Store(first.UnixMilli())
			fixture := tc.start(t, func() time.Time { return time.UnixMilli(clock.Load()).UTC() }, nil)
			writer, reader := fixture.Queue(t, "work")
			ctx := t.Context()
			stored := delivery.Stored{Route: delivery.GitHub, Received: first.Add(-8 * 24 * time.Hour)}.Message()
			if err := writer.Put(ctx, stored); err != nil {
				t.Fatal(err)
			}
			check := func(item queue.Taken, enqueued time.Time) {
				t.Helper()
				message := item.Message()
				if !message.EnqueuedAt.Equal(enqueued) {
					t.Errorf("provider enqueue: got %s, want %s", message.EnqueuedAt, enqueued)
				}
				if message.Attributes[delivery.AttrReceived] != stored.Attributes[delivery.AttrReceived] {
					t.Errorf("original receipt changed on take")
				}
			}
			item := takeOne(t, reader)
			check(item, first)
			if err := item.GiveBack(ctx, 0); err != nil {
				t.Fatal(err)
			}
			second := first.Add(2 * time.Minute)
			clock.Store(second.UnixMilli())
			item = takeOne(t, reader)
			check(item, first)
			if err := item.Confirm(ctx); err != nil {
				t.Fatal(err)
			}
			if err := writer.Put(ctx, item.Message().ForResend()); err != nil {
				t.Fatal(err)
			}
			check(takeOne(t, reader), second)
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

func TestPubSubDoesNotPublishAfterItsDeadline(t *testing.T) {
	var publishes atomic.Int32
	fixture := NewPubSub(t, func(_ context.Context, operation, _ string) error {
		if operation == "Publish" {
			publishes.Add(1)
		}
		return nil
	})
	writer, _ := fixture.Queue(t, "work")
	message := delivery.Message{Data: []byte("work"), Attributes: map[string]string{"id": "expired"}}
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer cancel()
	err := writer.Put(ctx, message)
	if !errors.Is(err, context.DeadlineExceeded) || !queue.DefinitelyNotStored(err) || publishes.Load() != 0 {
		t.Fatalf("expired publish: %v after %d wire attempts", err, publishes.Load())
	}
	if err := writer.Put(t.Context(), message); err != nil || publishes.Load() != 1 {
		t.Fatalf("live control: %v after %d wire attempts, want one", err, publishes.Load())
	}
}

func TestPubSubPublishPreservesStatusAndStorageOutcome(t *testing.T) {
	const providerText = "private provider text from a publish error"
	for _, tc := range []struct {
		code     codes.Code
		definite bool
	}{
		{codes.PermissionDenied, true},
		{codes.Unauthenticated, true},
		{codes.InvalidArgument, true},
		{codes.NotFound, true},
		{codes.FailedPrecondition, true},
		{codes.Unavailable, false},
	} {
		t.Run(tc.code.String(), func(t *testing.T) {
			fixture := NewPubSub(t, func(_ context.Context, operation, _ string) error {
				if operation == "Publish" {
					return status.Error(tc.code, providerText)
				}
				return nil
			})
			writer, _ := fixture.Queue(t, "work")
			err := writer.Put(t.Context(), delivery.Message{Data: []byte("work")})
			if err == nil {
				t.Fatal("Put succeeded despite the provider error")
			}
			if got := status.Code(err); got != tc.code {
				t.Errorf("Put status = %v, want %v", got, tc.code)
			}
			if got := queue.DefinitelyNotStored(err); got != tc.definite {
				t.Errorf("DefinitelyNotStored = %t, want %t", got, tc.definite)
			}
			var unconfirmed *queue.UnconfirmedPubSubPublish
			if got := errors.As(err, &unconfirmed); got != !tc.definite {
				t.Fatalf("unconfirmed publish = %t, want %t", got, !tc.definite)
			}
			if tc.definite {
				if strings.Contains(err.Error(), providerText) {
					t.Error("definite publish refusal exposed provider text")
				}
				if !strings.Contains(err.Error(), tc.code.String()) {
					t.Errorf("definite publish refusal = %q, want status %v in the error text", err, tc.code)
				}
			} else if unconfirmed.GRPCStatus != tc.code.String() {
				t.Errorf("unconfirmed publish diagnostic status = %q, want %v", unconfirmed.GRPCStatus, tc.code)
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
			fixture := visibilityFixture(t, c, func() time.Time { return base.Add(time.Duration(offset.Load())) })
			writer, reader := fixture.Queue(t, "work")
			ctx := t.Context()
			m := delivery.Message{Data: []byte("content")}
			if err := writer.Put(ctx, m); err != nil {
				t.Fatal(err)
			}
			msg := takeOne(t, reader)
			leaseSeconds := initialLeaseSeconds(t, fixture, c)
			lease := time.Duration(leaseSeconds) * time.Second
			offset.Store(int64(lease / 2))
			assertNotVisible(t, c, reader)
			if err := msg.Keep(ctx); err != nil {
				t.Fatal(err)
			}
			afterExpiry := lease + time.Millisecond
			offset.Store(int64(afterExpiry))
			assertNotVisible(t, c, reader)
			if err := msg.GiveBack(ctx, 8*time.Second+time.Nanosecond); err != nil {
				t.Fatal(err)
			}
			offset.Store(int64(afterExpiry + 8*time.Second + time.Millisecond))
			assertNotVisible(t, c, reader)
			offset.Store(int64(afterExpiry + 10*time.Second))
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
			want := []int32{leaseSeconds, 9, 600}
			if c.name == "PubSub" {
				want = []int32{leaseSeconds, leaseSeconds, 9, leaseSeconds, 600}
			}
			if !slices.Equal(deadlines, want) {
				t.Fatalf("lease changes = %v, want %v seconds", deadlines, want)
			}
		})
	}
}

func TestQueueConfirmAndImmediateGiveBack(t *testing.T) {
	for _, c := range transports {
		t.Run(c.name, func(t *testing.T) {
			base := time.Now()
			var offset atomic.Int64
			fixture := visibilityFixture(t, c, func() time.Time { return base.Add(time.Duration(offset.Load())) })
			writer, reader := fixture.Queue(t, "work")
			if err := writer.Put(t.Context(), delivery.Message{Data: []byte("x")}); err != nil {
				t.Fatal(err)
			}
			msg := takeOne(t, reader)
			if err := msg.GiveBack(t.Context(), -time.Second); err != nil {
				t.Fatal(err)
			}
			msg = takeOne(t, reader)
			lease := time.Duration(initialLeaseSeconds(t, fixture, c)) * time.Second
			if err := msg.Confirm(t.Context()); err != nil {
				t.Fatal(err)
			}
			offset.Store(int64(lease + time.Second))
			assertNotVisible(t, c, reader)
		})
	}
}

func TestPubSubConfirmationCanPassAHeldPull(t *testing.T) {
	var hold atomic.Bool
	pulling := make(chan struct{})
	fixture := newPubSub(t, func(ctx context.Context, operation, _ string) error {
		if operation == "Pull" && hold.CompareAndSwap(true, false) {
			close(pulling)
			<-ctx.Done()
			return ctx.Err()
		}
		return nil
	}, 1)
	writer, reader := fixture.Queue(t, "work")
	if err := writer.Put(t.Context(), delivery.Message{Data: []byte("confirm me")}); err != nil {
		t.Fatal(err)
	}
	item := takeOne(t, reader)
	hold.Store(true)
	poll, stopPoll := context.WithCancel(t.Context())
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		_, _ = reader.Take(poll, 1)
	}()
	defer func() {
		stopPoll()
		<-pollDone
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	select {
	case <-pulling:
	case <-ctx.Done():
		t.Fatal("the blocking Pull did not start")
	}
	confirm, stopConfirm := context.WithTimeout(t.Context(), 2*time.Second)
	defer stopConfirm()
	if err := item.Confirm(confirm); err != nil {
		t.Fatalf("confirmation could not reach the provider while another Pull was held: %v", err)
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
			const queued = 12
			for id := range queued {
				if err := writer.Put(t.Context(), delivery.Message{Data: []byte{byte(id)}}); err != nil {
					t.Fatal(err)
				}
			}
			if got, err := reader.Take(t.Context(), 0); err != nil || len(got) != 0 {
				t.Fatalf("Take(0) returned %d messages, %v", len(got), err)
			}
			most := 3
			if c.name == "SQS" {
				most = 40
			}
			got, err := reader.Take(t.Context(), most)
			if err != nil || len(got) == 0 || len(got) > most {
				t.Fatalf("Take(%d) returned %d messages, %v, want a nonempty batch within the requested limit", most, len(got), err)
			}
			var receives []callRecord
			for _, call := range fixture.calls() {
				if call.operation == c.receive {
					receives = append(receives, call)
				}
			}
			if len(receives) != 1 {
				t.Fatalf("receive requests = %+v, want one request", receives)
			}
			if maximum := int(receives[0].maximum); maximum < len(got) || maximum > most {
				t.Fatalf("requested up to %d messages on the wire, returned %d of at most %d requested by the caller", maximum, len(got), most)
			}
			if c.name == "SQS" && (receives[0].maximum != 10 || len(got) != 10) {
				t.Fatalf("SQS requested up to %d and returned %d messages, want its wire limit of 10", receives[0].maximum, len(got))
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

			var seen [queued]bool
			for i := range queued {
				var item queue.Taken
				if i < len(got) {
					item = got[i]
				} else {
					item = takeOne(t, reader)
				}
				data := item.Message().Data
				if len(data) != 1 || int(data[0]) >= queued || seen[data[0]] {
					t.Fatalf("delivery %d of %d has unexpected or repeated body %v", i+1, queued, data)
				}
				seen[data[0]] = true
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

func TestAnSQSReceiveGivenUpByItsClientTakesNothingOnceTheClockMoves(t *testing.T) {
	var offset atomic.Int64
	base := time.Now()
	store := &sqsFixture{
		queues:  map[string][]*sqsFixtureMessage{sqsAddress + "work": {{message: sqsReceived{Body: "content"}, visibleAt: base.Add(time.Minute)}}},
		now:     func() time.Time { return base.Add(time.Duration(offset.Load())) },
		fixture: &Fixture{},
		givenUp: make(map[string]bool),
	}
	late := make(chan *http.Request, 1)
	client := sqsClient{store: store, RoundTripper: roundTrip(func(req *http.Request) (*http.Response, error) {
		late <- req.WithContext(context.WithoutCancel(req.Context()))
		return nil, context.Canceled
	})}
	receive := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, sqsAddress, strings.NewReader(`{"QueueUrl":"`+sqsAddress+`work","MaxNumberOfMessages":1}`))
		req.Header.Set("X-Amz-Target", "AmazonSQS.ReceiveMessage")
		return req
	}
	if _, err := client.RoundTrip(receive()); !errors.Is(err, context.Canceled) {
		t.Fatalf("the receive ended with %v, want it given up", err)
	}
	offset.Store(int64(time.Hour))
	for _, c := range []struct {
		name string
		req  *http.Request
		want int
	}{{"given up", <-late, 0}, {"open", receive(), 1}} {
		answer := httptest.NewRecorder()
		store.ServeHTTP(answer, c.req)
		var got struct{ Messages []sqsReceived }
		if err := json.NewDecoder(answer.Body).Decode(&got); err != nil || len(got.Messages) != c.want {
			t.Fatalf("the %s receive answered %d messages, %v; want %d", c.name, len(got.Messages), err, c.want)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestSQSTakeLetsTheLongPollAnswer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		answered := false
		reader := sqsReceiveThrough(func(req *http.Request) (*http.Response, error) {
			var wire sqsWireRequest
			if err := json.NewDecoder(req.Body).Decode(&wire); err != nil {
				return nil, err
			}
			if wire.WaitTimeSeconds != 20 {
				t.Errorf("SQS poll waits %d seconds, want 20", wire.WaitTimeSeconds)
			}
			select {
			case <-req.Context().Done():
				return nil, req.Context().Err()
			case <-time.After(21 * time.Second):
				answered = true
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": {"application/x-amz-json-1.0"}},
					Body:       io.NopCloser(strings.NewReader(`{"Messages":[]}`)),
				}, nil
			}
		})
		if got, err := reader.Take(t.Context(), 1); !answered || err != nil || len(got) != 0 {
			t.Fatalf("SQS Take: provider answered %t, %d messages, error %v", answered, len(got), err)
		}
	})
}

func TestSQSTakeReturnsReadFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		deadline time.Duration
		cancel   bool
		refuse   bool
		want     error
	}{
		{name: "receive deadline", want: context.DeadlineExceeded},
		{name: "caller deadline", deadline: 22 * time.Second, want: context.DeadlineExceeded},
		{name: "caller canceled", cancel: true, want: context.Canceled},
		{name: "provider refused", refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				bound := time.Minute
				if tc.deadline != 0 {
					bound = tc.deadline
				}
				ctx, cancel := context.WithTimeout(t.Context(), bound)
				defer cancel()
				reader := sqsReceiveThrough(func(req *http.Request) (*http.Response, error) {
					if tc.refuse {
						return &http.Response{
							StatusCode: http.StatusBadRequest,
							Header:     http.Header{"Content-Type": {"application/x-amz-json-1.0"}},
							Body:       io.NopCloser(strings.NewReader(`{"__type":"AccessDenied","message":"provider refused the read"}`)),
						}, nil
					}
					if tc.cancel {
						cancel()
					}
					<-req.Context().Done()
					return nil, req.Context().Err()
				})
				got, err := reader.Take(ctx, 1)
				if tc.refuse {
					var apiErr interface{ ErrorCode() string }
					if len(got) != 0 || !errors.As(err, &apiErr) || apiErr.ErrorCode() != "AccessDenied" {
						t.Fatalf("SQS refusal: %d messages, error %v, want AccessDenied", len(got), err)
					}
				} else if len(got) != 0 || !errors.Is(err, tc.want) {
					t.Fatalf("SQS read failure: %d messages, error %v, want %v", len(got), err, tc.want)
				}
			})
		})
	}
}

type sqsReceiveFunc func(*http.Request) (*http.Response, error)

func (f sqsReceiveFunc) Do(req *http.Request) (*http.Response, error) {
	defer req.Body.Close()
	return f(req)
}

func sqsReceiveThrough(do sqsReceiveFunc) queue.Queue {
	return queue.NewSQS(sqsAddress+"failed", aws.Config{
		Region:      sqsRegion,
		Credentials: credentials.NewStaticCredentialsProvider(sqsKey, sqsSecret, ""),
		HTTPClient:  do,
	})
}

func TestPubSubTakeDistinguishesEmptyAnswerFromTimeout(t *testing.T) {
	for _, tc := range []struct {
		name    string
		noReply bool
		cancel  bool
		reply   codes.Code
		want    error
	}{
		{name: "confirmed empty"},
		{name: "provider deadline", reply: codes.DeadlineExceeded, want: queue.ErrUnanswered},
		{name: "provider canceled", reply: codes.Canceled, want: context.Canceled},
		{name: "caller canceled", cancel: true, noReply: true, want: context.Canceled},
		{name: "unanswered poll", noReply: true, want: queue.ErrUnanswered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				conn, err := grpc.NewClient("passthrough:///unused", grpc.WithTransportCredentials(insecure.NewCredentials()),
					grpc.WithUnaryInterceptor(func(ctx context.Context, method string, _, _ any, _ *grpc.ClientConn, _ grpc.UnaryInvoker, _ ...grpc.CallOption) error {
						if method != "/google.pubsub.v1.Subscriber/Pull" {
							t.Fatalf("unexpected Pub/Sub method %q", method)
						}
						if tc.cancel {
							cancel()
						}
						if tc.noReply {
							<-ctx.Done()
							return status.FromContextError(ctx.Err()).Err()
						}
						return status.Error(tc.reply, "provider reply")
					}))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := conn.Close(); err != nil {
						t.Error(err)
					}
				})
				reader, err := queue.OpenPubSub(t.Context(), pubsubProject, "failed", option.WithGRPCConn(conn))
				if err != nil {
					t.Fatal(err)
				}
				got, err := reader.Take(ctx, 1)
				if len(got) != 0 || !errors.Is(err, tc.want) {
					t.Fatalf("Pub/Sub read: %d messages, error %v, want %v", len(got), err, tc.want)
				}
			})
		})
	}
}

func TestPubSubLogsPhysicalMessageIDThroughAcknowledgment(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	ctx := queue.WithPubSubLogger(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)))
	const ackToken = "opaque-PubSub-acknowledgment-token:"
	published, rejected := make(chan string, 1), make(chan string, 1)
	var rejects atomic.Bool
	f := newPubSub(t, nil, 0, func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handle grpc.UnaryHandler) (any, error) {
		switch typed := req.(type) {
		case *pubsubpb.AcknowledgeRequest:
			if rejects.CompareAndSwap(false, true) {
				rejected <- typed.GetAckIds()[0]
				return nil, status.Error(codes.InvalidArgument, "expired token: "+typed.GetAckIds()[0])
			}
			typed.AckIds[0] = strings.TrimPrefix(typed.AckIds[0], ackToken)
		case *pubsubpb.ModifyAckDeadlineRequest:
			typed.AckIds[0] = strings.TrimPrefix(typed.AckIds[0], ackToken)
		}
		reply, err := handle(ctx, req)
		if err == nil {
			switch result := reply.(type) {
			case *pubsubpb.PublishResponse:
				published <- result.GetMessageIds()[0]
			case *pubsubpb.PullResponse:
				msg := result.GetReceivedMessages()[0]
				reply = &pubsubpb.PullResponse{ReceivedMessages: []*pubsubpb.ReceivedMessage{
					{AckId: ackToken + msg.GetAckId(), Message: msg.GetMessage()},
				}}
			}
		}
		return reply, err
	})
	writer, work := f.Queue(t, "work")
	const senderID, body = "signed-delivery-id", "private webhook body"
	if err := writer.Put(ctx, delivery.Message{Data: []byte(body), Attributes: map[string]string{delivery.AttrID: senderID}}); err != nil {
		t.Fatal(err)
	}
	items, err := work.Take(ctx, 1)
	if err != nil || len(items) != 1 {
		t.Fatalf("pull = %d messages, %v, want one message", len(items), err)
	}
	item := items[0]
	if err := item.Confirm(ctx); !errors.Is(err, queue.ErrLeaseLost) {
		t.Fatalf("stale acknowledgment = %v, want lost lease", err)
	}
	if err := item.Confirm(ctx); err != nil {
		t.Fatal(err)
	}
	if len(published) != 1 || len(rejected) != 1 {
		t.Fatal("the fixture did not observe one publish and one rejected acknowledgment")
	}
	publishedID, ackID := <-published, <-rejected
	if publishedID == "" || ackID != ackToken+publishedID {
		t.Fatal("the fixture did not observe a physical message ID and acknowledgment token")
	}
	encodedBody := base64.StdEncoding.EncodeToString([]byte(body))
	if strings.Contains(logs.String(), body) || strings.Contains(logs.String(), encodedBody) || strings.Contains(logs.String(), ackID) {
		t.Fatal("the Pub/Sub diagnostic exposed body data or an acknowledgment token")
	}
	source := json.NewDecoder(&logs)
	for _, want := range []struct{ msg, status string }{
		{"intake Pub/Sub published", ""},
		{"intake Pub/Sub pulled", ""},
		{"intake Pub/Sub acknowledgment", "InvalidArgument"},
		{"intake Pub/Sub acknowledgment", "OK"},
	} {
		var got struct {
			Msg        string `json:"msg"`
			Status     string `json:"status"`
			MessageID  string `json:"message_id"`
			DeliveryID string `json:"delivery_id"`
		}
		if err := source.Decode(&got); err != nil {
			t.Fatalf("decode Pub/Sub diagnostic for %q: %v", want.msg, err)
		}
		if got.Msg != want.msg || got.Status != want.status || got.MessageID != publishedID || got.DeliveryID != senderID {
			t.Errorf("diagnostic = %+v, want %q, status %q, physical ID %q and delivery ID %q", got, want.msg, want.status, publishedID, senderID)
		}
	}
	if source.More() {
		t.Error("unexpected extra Pub/Sub diagnostics")
	}
}

type blockedDiagnostic struct {
	entered chan<- string
	release <-chan struct{}
}

func (w blockedDiagnostic) Write(p []byte) (int, error) {
	w.entered <- string(p)
	<-w.release
	return len(p), nil
}

func TestConfirmedPubSubPublishDoesNotWaitForDiagnostic(t *testing.T) {
	_, restore := eventline.InstallForTest(eventline.IntakeReceiver, "publish-test", io.Discard, eventline.AwaitRolesHeld())
	t.Cleanup(restore)
	writes := make(chan string, 1)
	release := make(chan struct{})
	defer close(release)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ctx = queue.WithPubSubLogger(ctx, slog.New(slog.NewJSONHandler(blockedDiagnostic{writes, release}, nil)))
	fixture := NewPubSub(t, nil)
	writer, _ := fixture.Queue(t, "work")
	done := make(chan error, 1)
	go func() {
		done <- writer.Put(ctx, delivery.Message{Data: []byte("signed delivery"), Attributes: map[string]string{delivery.AttrID: "test-delivery"}})
	}()

	select {
	case line := <-writes:
		var entry struct {
			Message   string `json:"msg"`
			MessageID string `json:"message_id"`
		}
		if err := json.Unmarshal([]byte(line), &entry); err != nil || entry.Message != "intake Pub/Sub published" || entry.MessageID == "" {
			t.Fatalf("expected a confirmed publish diagnostic, got %s (%v)", line, err)
		}
	case <-ctx.Done():
		t.Fatal("the confirmed diagnostic did not reach the writer")
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("the native publish was confirmed but Put returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("the confirmed publish waited for the diagnostic writer")
	}
}

func initialLeaseSeconds(t *testing.T, fixture *Fixture, c transportCase) int32 {
	t.Helper()
	want := c.receive
	if c.name == "PubSub" {
		want = c.renew
	}
	calls := fixture.calls()
	lease := calls[len(calls)-1]
	if lease.operation != want || lease.visibilitySeconds <= 0 {
		t.Fatalf("Take's last call = %s with a %d-second lease, want %s with a positive lease", lease.operation, lease.visibilitySeconds, want)
	}
	return lease.visibilitySeconds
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

func visibilityFixture(t *testing.T, c transportCase, now func() time.Time) *Fixture {
	t.Helper()
	if c.name == "SQS" {
		// An empty answer shows that the server looked. A poll that reaches its
		// deadline may never have arrived.
		return newSQS(t, now, nil, false)
	}
	return c.start(t, now, nil)
}

func assertNotVisible(t *testing.T, c transportCase, reader queue.Queue) {
	t.Helper()
	wait, wantErr := 70*time.Millisecond, error(context.DeadlineExceeded)
	if c.name == "SQS" {
		wait, wantErr = 2*time.Second, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), wait)
	defer cancel()
	if got, err := reader.Take(ctx, 1); len(got) != 0 || !errors.Is(err, wantErr) {
		t.Fatalf("Take while invisible = %d messages, %v, want no messages and %v", len(got), err, wantErr)
	}
}
